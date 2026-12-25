package apache_combined

import (
	"context"
	"fmt"
	"math/rand"
	"regexp"
	"sync"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/generator/resource"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/generator/pacing"
	"github.com/observiq/blitz/internal/traffic"
	"github.com/observiq/blitz/internal/useragent"
	"github.com/observiq/blitz/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
)

const componentName = "apache-combined"

// apacheCombinedLogData represents the data needed to generate an Apache Combined Log Format entry
type apacheCombinedLogData struct {
	remoteHost string
	identity   string
	userID     string
	timestamp  time.Time
	request    string
	statusCode int
	size       int
	referer    string
	userAgent  string
	severity   string
}

// ApacheCombinedLogGenerator generates Apache Combined Log Format log data
type ApacheCombinedLogGenerator struct {
	embed.ProducerMarker

	logger   *zap.Logger
	load     *pacing.Load
	consumer embed.LogConsumer
	static   *resource.StaticResources
	requests *traffic.Requests // nil to make every one up
	wg       sync.WaitGroup
	stopCh   chan struct{}
	tracker  *count.Tracker
	metrics  *generator.Metrics
}

// New creates a new Apache Combined log generator. The consumer receives
// each generated record as a size-1 batch via ConsumeLogs.
func New(logger *zap.Logger, workers int, rate time.Duration, consumer embed.LogConsumer, tel embed.TelemetrySettings, opts ...generator.Option) (*ApacheCombinedLogGenerator, error) {
	if logger == nil {
		return nil, fmt.Errorf("logger cannot be nil")
	}

	if workers < 1 {
		return nil, fmt.Errorf("workers must be 1 or greater, got %d", workers)
	}

	if consumer == nil {
		return nil, fmt.Errorf("consumer cannot be nil")
	}

	metrics, err := generator.NewMetrics(tel.MeterProvider)
	if err != nil {
		return nil, fmt.Errorf("build generator metrics: %w", err)
	}

	o := generator.NewOptions(opts...)
	return &ApacheCombinedLogGenerator{
		logger:   logger,
		load:     pacing.NewLoad(workers, rate),
		consumer: consumer,
		static:   resource.FromIdentity(o.Identity, "apache", "apache.format", "combined").Under(o.Hook),
		requests: o.Requests,
		metrics:  metrics,
		stopCh:   make(chan struct{}),
	}, nil
}

// Name returns the module identifier.
func (g *ApacheCombinedLogGenerator) Name() string { return componentName }

// Start launches the worker goroutines that push generated records to
// the configured consumer.
func (g *ApacheCombinedLogGenerator) Start(_ context.Context) error {
	workers, rate := g.load.Get()
	g.logger.Info("Starting Apache Combined log generator",
		zap.Int("workers", workers),
		zap.Duration("rate", rate),
	)

	g.load.Start(func(id int) {
		g.wg.Add(1)
		go g.worker(id) // #nosec G118 -- workers are bounded by Stop() and the WaitGroup, not the Start context
	}, g.metrics.WorkersRecorder(componentName))

	return nil
}

// Stop stops the Apache Combined log generator and waits for all workers to finish.
func (g *ApacheCombinedLogGenerator) Stop(ctx context.Context) error {
	g.logger.Info("Stopping Apache Combined log generator")
	g.load.Stop()
	g.metrics.BlitzGeneratorActiveWorkersGauge.Record(ctx, 0, componentName)

	close(g.stopCh)

	done := make(chan struct{})
	go func() {
		g.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		g.logger.Info("Apache Combined log generator stopped")
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Load is how much the generator sends, which can change while it runs.
func (g *ApacheCombinedLogGenerator) Load() *pacing.Load { return g.load }

// SetCountTracker sets the finite generation count tracker.
func (g *ApacheCombinedLogGenerator) SetCountTracker(t *count.Tracker) {
	g.tracker = t
}

// worker is the main worker loop that generates and writes logs
func (g *ApacheCombinedLogGenerator) worker(workerID int) {
	defer g.wg.Done()

	backoffConfig := g.load.Backoff(workerID, g.static.Hook())

	// Drive the timer from this goroutine only. backoff.ExponentialBackOff is
	// not safe for concurrent use, so we never hand it to backoff.NewTicker's
	// internal goroutine; instead we own every NextBackOff/Reset call here.
	timer := time.NewTimer(backoffConfig.NextBackOff())
	defer timer.Stop()

	for {
		select {
		case <-g.stopCh:
			g.logger.Debug("Worker stopping", zap.Int("worker_id", workerID))
			return
		case <-backoffConfig.Changed():
			if !backoffConfig.Adapt(g.stopCh, timer) {
				return
			}
		case <-timer.C:
			if backoffConfig.Hold(timer) {
				continue
			}
			permit, wait, ok := g.tracker.Acquire()
			if !ok {
				if !pacing.AwaitWake(g.stopCh, wait, backoffConfig, timer) {
					return
				}
				continue
			}
			err := g.generateAndWriteLog(count.WithPermit(context.Background(), permit), workerID)
			if err != nil {
				g.logger.Error("Failed to write log",
					zap.Int("worker_id", workerID),
					zap.Error(err))
				permit.Release()
				timer.Reset(backoffConfig.NextBackOff())
				continue
			}
			permit.Commit()
			backoffConfig.Reset()
			timer.Reset(backoffConfig.NextBackOff())
		}
	}
}

// generateAndWriteLog generates a random log and pushes it as a
// single-record batch to the configured consumer.
func (g *ApacheCombinedLogGenerator) generateAndWriteLog(ctx context.Context, _ int) error {
	// Generate Apache Combined log data
	logData, err := g.generateApacheCombinedLogData()
	if err != nil {
		g.recordWriteError("unknown", err)
		return fmt.Errorf("generate Apache Combined log data: %w", err)
	}

	// Format log data as Apache Combined Log Format
	logRecord, err := formatAsApacheCombined(logData, g.static)
	if err != nil {
		g.recordWriteError("unknown", err)
		return fmt.Errorf("format log as Apache Combined: %w", err)
	}

	// Record logs generated counter
	g.metrics.BlitzGeneratorEntriesCounter.Add(context.Background(), 1, componentName)

	// Push as a size-1 batch with timeout
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if err := g.consumer.ConsumeLogs(ctx, []embed.LogRecord{logRecord}); err != nil {
		// Classify error type
		errorType := "unknown"
		if ctx.Err() == context.DeadlineExceeded {
			errorType = "timeout"
		}
		g.recordWriteError(errorType, err)
		return err
	}

	return nil
}

// generateApacheCombinedLogData generates random Apache Combined log data
func (g *ApacheCombinedLogGenerator) generateApacheCombinedLogData() (*apacheCombinedLogData, error) {
	// Use fast random generator with gosec nosec comment
	r := rand.New(rand.NewSource(time.Now().UnixNano())) // #nosec G404

	data := &apacheCombinedLogData{
		timestamp: time.Now(),
	}

	// Generate remote host IP address
	data.remoteHost = datagen.RandomIPv4(r)

	// Identity is typically "-" in CLF
	data.identity = "-"

	// Generate request
	data.request = generateRequest(r)

	// Generate status code and severity
	data.statusCode, data.severity = generateStatusAndSeverity(r)
	if g.static.Hook().Now().Fails(r) {
		data.statusCode, data.severity = datagen.Status5xx.Random(r), "ERROR"
	}

	// Generate response size (100 bytes to 10MB, or nothing)
	data.size = r.Intn(10000000) + 100 // #nosec G404
	data.statusCode, data.size = datagen.FitResponse(data.request, data.statusCode, data.size)

	// User ID is typically "-" in CLF
	data.userID = "-"

	// Generate referer
	data.referer = generateReferer(r)

	// Generate user agent
	data.userAgent = useragent.RandomUserAgent(r)

	osType, _, _ := g.requests.Fill(&data.request, &data.remoteHost, &data.statusCode, &data.severity, &data.size)
	data.userAgent = useragent.On(r, osType, data.userAgent) // any without traffic
	return data, nil
}

// generateRequest generates a random HTTP request string
func generateRequest(r *rand.Rand) string {
	method := datagen.Methods.Random(r)
	path := datagen.APIPaths.Random(r)
	protocol := datagen.Protocols.Random(r)
	return fmt.Sprintf("%s %s %s", method, path, protocol)
}

// generateStatusAndSeverity generates a random HTTP status code and corresponding severity
func generateStatusAndSeverity(r *rand.Rand) (int, string) {
	status := datagen.RandomStatusCode(r)
	switch {
	case status >= 500:
		return status, "ERROR"
	case status >= 400:
		return status, "WARN"
	default:
		return status, "INFO"
	}
}

// generateReferer generates a random referer URL
func generateReferer(r *rand.Rand) string {
	// Sometimes no referer (direct access)
	if r.Float64() < 0.3 { // #nosec G404
		return "-"
	}

	domain := datagen.RefererDomains.Random(r)
	path := datagen.APIPaths.Random(r)
	return fmt.Sprintf("https://%s%s", domain, path)
}

// formatAsApacheCombined converts apacheCombinedLogData to Apache Combined Log Format
// Format: remotehost rfc931 authuser [date] "request" status bytes "referer" "user-agent"
// Example: 127.0.0.1 - frank [10/Oct/2000:13:55:36 -0700] "GET /apache_pb.gif HTTP/1.0" 200 2326 "http://www.example.com/start.html" "Mozilla/4.08 [en] (Win98; I ;Nav)"
func formatAsApacheCombined(data *apacheCombinedLogData, static *resource.StaticResources) (embed.LogRecord, error) {
	// Format timestamp as [dd/MMM/yyyy:HH:mm:ss -TZ]
	timestampStr := data.timestamp.Format("02/Jan/2006:15:04:05 -0700")

	// Build Combined Log Format line
	combinedLine := fmt.Sprintf(`%s %s %s [%s] "%s" %d %s "%s" "%s"`,
		data.remoteHost,
		data.identity,
		data.userID,
		timestampStr,
		data.request,
		data.statusCode,
		datagen.CLFSize(data.size),
		data.referer,
		data.userAgent,
	)

	return embed.LogRecord{
		Message:   combinedLine,
		ParseFunc: parseApacheCombined,
		Metadata: embed.LogRecordMetadata{
			Timestamp:        data.timestamp,
			Severity:         data.severity,
			Resource:         static.Record(),
			SplunkSourceType: "access_combined",
		},
	}, nil
}

// combinedRe matches a line in Combined Log Format. Apache escapes a quote in a quoted
// field with a backslash.
var combinedRe = regexp.MustCompile(`^(\S+) (\S+) (.+?) \[([^\]]+)\] "((?:[^"\\]|\\.)*)" (\d{3}) (\d+|-) "((?:[^"\\]|\\.)*)" "((?:[^"\\]|\\.)*)"$`)

// parseApacheCombined parses a line into a map. Quoted fields stay as they are written,
// escapes included.
func parseApacheCombined(line string) (map[string]any, error) {
	m := combinedRe.FindStringSubmatch(line)
	if m == nil {
		return nil, fmt.Errorf("invalid Apache Combined log format: %q", line)
	}
	return map[string]any{
		"remote_host": m[1], "identity": m[2], "user_id": m[3], "timestamp": m[4], "request": m[5],
		"status_code": m[6], "size": datagen.CLFBytes(m[7]), "referer": m[8], "user_agent": m[9],
	}, nil
}

// recordWriteError records a write error metric
func (g *ApacheCombinedLogGenerator) recordWriteError(errorType string, err error) {
	g.metrics.BlitzGeneratorWriteErrorsCounter.Add(context.Background(), 1, componentName,
		metric.WithAttributeSet(attribute.NewSet(attribute.String("error_type", errorType))),
	)
	g.logger.Debug("Recorded write error",
		zap.String("error_type", errorType),
		zap.Error(err),
	)
}

// SupportedTelemetry returns the telemetry types this generator produces.
func (g *ApacheCombinedLogGenerator) SupportedTelemetry() []telemetry.Type {
	return []telemetry.Type{telemetry.Logs}
}

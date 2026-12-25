package nginx

import (
	"context"
	"fmt"
	"math/rand"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/generator/resource"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/generator/pacing"
	"github.com/observiq/blitz/internal/generator/security"
	"github.com/observiq/blitz/internal/traffic"
	"github.com/observiq/blitz/internal/useragent"
	"github.com/observiq/blitz/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
)

const (
	componentName = "nginx"

	// error types
	errorTypeUnknown = "unknown"
	errorTypeTimeout = "timeout"

	// severity levels
	severityInfo  = "INFO"
	severityWarn  = "WARN"
	severityError = "ERROR"

	// empty value indicator
	emptyValue = "-"
)

// nginxLogData represents the data needed to generate an NGINX Combined Log Format entry
type nginxLogData struct {
	remoteAddr    string
	remoteUser    string
	timestamp     time.Time
	request       string
	statusCode    int
	bodyBytes     int
	referer       string
	userAgent     string
	severity      string
	requestTime   float64
	xForwardedFor string
}

// nginxLogRe matches the extended NGINX Combined Log Format with request_time and x_forwarded_for.
var nginxLogRe = regexp.MustCompile(`^(\S+) - (\S+) \[([^\]]+)\] "([^"]*)" (\d+) (\d+) "([^"]*)" "([^"]*)" ([\d.]+) "([^"]*)"$`)

// Generator generates NGINX Combined Log Format log data
type Generator struct {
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

// remoteUsers is nginx-specific user values used in the $remote_user log field;
// not generic enough to live in datagen.
var remoteUsers = []string{"-", "admin", "user1", "user2", "guest"}

// New creates a new NGINX log generator. The consumer receives each
// generated record as a size-1 batch via ConsumeLogs.
func New(logger *zap.Logger, workers int, rate time.Duration, consumer embed.LogConsumer, tel embed.TelemetrySettings, opts ...generator.Option) (*Generator, error) {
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
	return &Generator{
		logger:   logger,
		load:     pacing.NewLoad(workers, rate),
		consumer: consumer,
		static:   resource.FromIdentity(o.Identity, componentName).Under(o.Hook),
		requests: o.Requests,
		metrics:  metrics,
		stopCh:   make(chan struct{}),
	}, nil
}

// Name returns the module identifier.
func (g *Generator) Name() string { return componentName }

// Start launches the worker goroutines that push generated records to
// the configured consumer.
func (g *Generator) Start(_ context.Context) error {
	workers, rate := g.load.Get()
	g.logger.Info("Starting NGINX log generator",
		zap.Int("workers", workers),
		zap.Duration("rate", rate),
	)

	g.load.Start(func(id int) {
		g.wg.Add(1)
		go g.worker(id) // #nosec G118 -- workers are bounded by Stop() and the WaitGroup, not the Start context
	}, g.metrics.WorkersRecorder(componentName))

	return nil
}

// Stop stops the NGINX log generator and waits for all workers to finish.
func (g *Generator) Stop(ctx context.Context) error {
	g.logger.Info("Stopping NGINX log generator")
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
		g.logger.Info("NGINX log generator stopped")
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Load is how much the generator sends, which can change while it runs.
func (g *Generator) Load() *pacing.Load { return g.load }

// SetCountTracker sets the finite generation count tracker.
func (g *Generator) SetCountTracker(t *count.Tracker) {
	g.tracker = t
}

// worker is the main worker loop that generates and writes logs
func (g *Generator) worker(workerID int) {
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
func (g *Generator) generateAndWriteLog(ctx context.Context, _ int) error {
	logData, err := g.generateNginxLogData()
	if err != nil {
		g.recordWriteError(errorTypeUnknown, err)
		return fmt.Errorf("generate NGINX log data: %w", err)
	}

	logRecord, err := formatAsNginxCombined(logData, g.static)
	if err != nil {
		g.recordWriteError(errorTypeUnknown, err)
		return fmt.Errorf("format log as NGINX Combined: %w", err)
	}

	g.metrics.BlitzGeneratorEntriesCounter.Add(context.Background(), 1, componentName)

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if err := g.consumer.ConsumeLogs(ctx, []embed.LogRecord{logRecord}); err != nil {
		errorType := errorTypeUnknown
		if ctx.Err() == context.DeadlineExceeded {
			errorType = errorTypeTimeout
		}
		g.recordWriteError(errorType, err)
		return err
	}

	return nil
}

// generateNginxLogData generates random NGINX Combined log data
func (g *Generator) generateNginxLogData() (*nginxLogData, error) {
	r := rand.New(rand.NewSource(time.Now().UnixNano())) // #nosec G404

	data := &nginxLogData{
		timestamp: time.Now(),
	}

	data.remoteAddr = datagen.RandomIPv4(r)
	data.remoteUser = remoteUsers[r.Intn(len(remoteUsers))] // #nosec G404
	data.request = generateRequest(r)
	data.statusCode, data.severity = generateStatusAndSeverity(r)
	state := g.static.Hook().Now()
	if state.Fails(r) {
		data.statusCode, data.severity = datagen.Status5xx.Random(r), severityError
	}
	data.bodyBytes = r.Intn(10000000) + 100 // #nosec G404
	data.statusCode, data.bodyBytes = datagen.FitResponse(data.request, data.statusCode, data.bodyBytes)
	data.referer = generateReferer(r)
	data.userAgent = useragent.RandomUserAgent(r)
	data.requestTime = float64(r.Intn(5000)+1) / 1000.0 * state.Latency // #nosec G404
	data.xForwardedFor = generateXForwardedFor(r)
	osType, took, ok := g.requests.Fill(&data.request, &data.remoteAddr, &data.statusCode, &data.severity, &data.bodyBytes)
	if ok {
		data.requestTime = took.Seconds()
	}
	if g.requests != nil {
		data.userAgent = useragent.On(r, osType, data.userAgent)
		data.xForwardedFor = emptyValue // no proxy in between
	}

	return data, nil
}

// generateXForwardedFor generates a comma-separated chain of 1-4 proxy IPs.
func generateXForwardedFor(r *rand.Rand) string {
	n := r.Intn(4) + 1 // #nosec G404
	ips := make([]string, n)
	for i := range ips {
		ips[i] = datagen.RandomIPv4(r)
	}
	return strings.Join(ips, ", ")
}

// generateRequest generates a random HTTP request string.
func generateRequest(r *rand.Rand) string {
	method := datagen.Methods.Random(r)

	// 20% chance of generating a security-focused path
	var path string
	if r.Float64() < 0.20 { // #nosec G404
		path = security.RandomAttackPath(r)
	} else {
		path = datagen.APIPaths.Random(r)
	}

	// Attach a query string 85% of the time for non-root, non-static paths
	if r.Float64() < 0.85 && path != "/" && !strings.HasSuffix(path, ".html") { // #nosec G404
		path += datagen.QueryStrings.Random(r)
	}

	protocol := datagen.Protocols.Random(r)

	return fmt.Sprintf("%s %s %s", method, path, protocol)
}

// generateStatusAndSeverity generates a random HTTP status code and
// corresponding severity. Uses nginx-specific weighting (85% 2xx / 10% 4xx /
// 5% 5xx) rather than datagen.RandomStatusCode's generic distribution.
func generateStatusAndSeverity(r *rand.Rand) (int, string) {
	roll := r.Float64() // #nosec G404

	switch {
	case roll < 0.85:
		return datagen.Status2xx.Random(r), severityInfo
	case roll < 0.95:
		return datagen.Status4xx.Random(r), severityWarn
	default:
		return datagen.Status5xx.Random(r), severityError
	}
}

// generateReferer generates a random referer URL.
func generateReferer(r *rand.Rand) string {
	if r.Float64() < 0.3 { // #nosec G404
		return emptyValue
	}

	return fmt.Sprintf("%s%s", datagen.RefererURLs.Random(r), datagen.RefererPages.Random(r))
}

// formatAsNginxCombined converts nginxLogData to NGINX Combined Log Format
// Format: $remote_addr - $remote_user [$time_local] "$request" $status $body_bytes_sent "$http_referer" "$http_user_agent"
// Example: 127.0.0.1 - - [25/Dec/2023:10:15:30 -0800] "GET /index.html HTTP/1.1" 200 2326 "https://www.example.com/" "Mozilla/5.0..."
func formatAsNginxCombined(data *nginxLogData, static *resource.StaticResources) (embed.LogRecord, error) {
	timestampStr := data.timestamp.Format("02/Jan/2006:15:04:05 -0700")

	nginxLine := fmt.Sprintf(`%s - %s [%s] "%s" %d %d "%s" "%s" %.3f "%s"`,
		data.remoteAddr,
		data.remoteUser,
		timestampStr,
		data.request,
		data.statusCode,
		data.bodyBytes,
		data.referer,
		data.userAgent,
		data.requestTime,
		data.xForwardedFor,
	)

	return embed.LogRecord{
		Message: nginxLine,
		ParseFunc: func(message string) (map[string]any, error) {
			m := nginxLogRe.FindStringSubmatch(message)
			if m == nil {
				return nil, fmt.Errorf("invalid NGINX Combined log format: %q", message)
			}
			return map[string]any{
				"remote_addr":     m[1],
				"remote_user":     m[2],
				"time_local":      m[3],
				"request":         m[4],
				"status":          m[5],
				"body_bytes_sent": m[6],
				"http_referer":    m[7],
				"http_user_agent": m[8],
				"request_time":    m[9],
				"x_forwarded_for": m[10],
			}, nil
		},
		Metadata: embed.LogRecordMetadata{
			Timestamp: data.timestamp,
			Severity:  data.severity,
			Resource:  static.Record(),
			// Not nginx:plus:access: its field extraction does not allow for the
			// request time in this line.
			SplunkSourceType: "access_combined",
		},
	}, nil
}

// recordWriteError records a write error metric
func (g *Generator) recordWriteError(errorType string, err error) {
	g.metrics.BlitzGeneratorWriteErrorsCounter.Add(context.Background(), 1, componentName,
		metric.WithAttributeSet(attribute.NewSet(attribute.String("error_type", errorType))),
	)
	g.logger.Debug("Recorded write error",
		zap.String("error_type", errorType),
		zap.Error(err),
	)
}

// SupportedTelemetry returns the telemetry types this generator produces.
func (g *Generator) SupportedTelemetry() []telemetry.Type {
	return []telemetry.Type{telemetry.Logs}
}

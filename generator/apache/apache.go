package apache

import (
	"context"
	"fmt"
	"math/rand"
	"regexp"
	"strconv"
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
	"github.com/observiq/blitz/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
)

const componentName = "apache"

// apacheLogData represents the data needed to generate an Apache CLF log entry
type apacheLogData struct {
	remoteHost string
	identity   string
	userID     string
	timestamp  time.Time
	request    string
	statusCode int
	size       int
	severity   string
}

// ApacheLogGenerator generates Apache Common Log Format (CLF) log data
type ApacheLogGenerator struct {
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

// New creates a new Apache log generator. The consumer receives each
// generated record as a size-1 batch via ConsumeLogs.
func New(logger *zap.Logger, workers int, rate time.Duration, consumer embed.LogConsumer, tel embed.TelemetrySettings, opts ...generator.Option) (*ApacheLogGenerator, error) {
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
	return &ApacheLogGenerator{
		logger:   logger,
		load:     pacing.NewLoad(workers, rate),
		consumer: consumer,
		static:   resource.FromIdentity(o.Identity, componentName, "apache.format", "common").Under(o.Hook),
		requests: o.Requests,
		metrics:  metrics,
		stopCh:   make(chan struct{}),
	}, nil
}

// Name returns the module identifier.
func (g *ApacheLogGenerator) Name() string { return componentName }

// Start launches the worker goroutines that push generated records to
// the configured consumer. Start returns once workers are running.
func (g *ApacheLogGenerator) Start(_ context.Context) error {
	workers, rate := g.load.Get()
	g.logger.Info("Starting Apache log generator",
		zap.Int("workers", workers),
		zap.Duration("rate", rate))

	g.load.Start(func(id int) {
		g.wg.Add(1)
		go g.worker(id) // #nosec G118 -- workers are bounded by Stop() and the WaitGroup, not the Start context
	}, g.metrics.WorkersRecorder(componentName))

	return nil
}

// Stop stops the Apache log generator.
// This function expects to be called exactly once.
func (g *ApacheLogGenerator) Stop(ctx context.Context) error {
	g.logger.Info("Stopping Apache log generator")
	g.load.Stop()

	// Record zero active workers
	g.metrics.BlitzGeneratorActiveWorkersGauge.Record(ctx, 0, componentName)

	close(g.stopCh)

	done := make(chan struct{})
	go func() {
		g.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		g.logger.Info("All workers stopped gracefully")
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop cancelled due to context cancellation: %w", ctx.Err())
	}
}

// Load is how much the generator sends, which can change while it runs.
func (g *ApacheLogGenerator) Load() *pacing.Load { return g.load }

// SetCountTracker sets the finite generation count tracker.
func (g *ApacheLogGenerator) SetCountTracker(t *count.Tracker) {
	g.tracker = t
}

// worker runs a single worker goroutine
func (g *ApacheLogGenerator) worker(workerID int) {
	defer g.wg.Done()

	g.logger.Debug("Starting worker", zap.Int("worker_id", workerID))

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
func (g *ApacheLogGenerator) generateAndWriteLog(ctx context.Context, _ int) error {
	// Generate Apache log data
	logData, err := g.generateApacheLogData()
	if err != nil {
		g.recordWriteError("unknown", err)
		return fmt.Errorf("generate Apache log data: %w", err)
	}

	// Format log data as Apache CLF
	logRecord, err := formatAsApacheCLF(logData, g.static)
	if err != nil {
		g.recordWriteError("unknown", err)
		return fmt.Errorf("format log as Apache CLF: %w", err)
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

// generateApacheLogData generates random Apache log data
func (g *ApacheLogGenerator) generateApacheLogData() (*apacheLogData, error) {
	// Use fast random generator with gosec nosec comment
	r := rand.New(rand.NewSource(time.Now().UnixNano())) // #nosec G404

	data := &apacheLogData{
		timestamp: time.Now(),
	}

	// Generate remote host IP address
	data.remoteHost = generateRandomIP(r)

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

	g.requests.Fill(&data.request, &data.remoteHost, &data.statusCode, &data.severity, &data.size)
	return data, nil
}

// generateRandomIP generates a random IP address
func generateRandomIP(r *rand.Rand) string {
	return fmt.Sprintf("%d.%d.%d.%d",
		r.Intn(256), // #nosec G404
		r.Intn(256), // #nosec G404
		r.Intn(256), // #nosec G404
		r.Intn(256)) // #nosec G404
}

// generateRequest generates a random HTTP request string
func generateRequest(r *rand.Rand) string {
	methods := []string{"GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS"}
	method := methods[r.Intn(len(methods))] // #nosec G404

	// Normal paths
	normalPaths := []string{
		"/api/v1/users",
		"/api/v1/orders",
		"/health",
		"/status",
		"/api/v2/data",
		"/index.html",
		"/api/v1/auth",
		"/api/v1/payments",
		"/api/v1/transactions",
		"/api/v1/accounts",
		"/api/v1/products",
		"/api/v1/inventory",
		"/api/v1/customers",
		"/api/v1/loans",
		"/api/v1/transfers",
		"/api/v1/verification",
	}

	// 20% chance of generating a security-focused path
	var path string
	if r.Float64() < 0.20 { // #nosec G404
		path = security.RandomAttackPath(r)
	} else {
		path = normalPaths[r.Intn(len(normalPaths))] // #nosec G404
	}

	protocols := []string{"HTTP/1.0", "HTTP/1.1", "HTTP/2.0"}
	protocol := protocols[r.Intn(len(protocols))] // #nosec G404

	return fmt.Sprintf("%s %s %s", method, path, protocol)
}

// generateStatusAndSeverity generates a random HTTP status code and corresponding severity
func generateStatusAndSeverity(r *rand.Rand) (int, string) {
	// Weight status codes to be more realistic (mostly 2xx, some 4xx, few 5xx)
	roll := r.Float64() // #nosec G404

	switch {
	case roll < 0.85: // 85% success
		statusCodes := []int{200, 201, 204}
		status := statusCodes[r.Intn(len(statusCodes))] // #nosec G404
		return status, "INFO"
	case roll < 0.95: // 10% client errors
		statusCodes := []int{400, 401, 403, 404, 429}
		status := statusCodes[r.Intn(len(statusCodes))] // #nosec G404
		return status, "WARN"
	default: // 5% server errors
		statusCodes := []int{500, 502, 503, 504}
		status := statusCodes[r.Intn(len(statusCodes))] // #nosec G404
		return status, "ERROR"
	}
}

// formatAsApacheCLF converts apacheLogData to Apache Common Log Format
// Format: remotehost rfc931 authuser [date] "request" status bytes
// Example: 127.0.0.1 - - [10/Oct/2000:13:55:36 -0700] "GET /apache_pb.gif HTTP/1.0" 200 2326
func formatAsApacheCLF(data *apacheLogData, static *resource.StaticResources) (embed.LogRecord, error) {
	// Format timestamp as [dd/MMM/yyyy:HH:mm:ss -TZ]
	timestampStr := data.timestamp.Format("02/Jan/2006:15:04:05 -0700")

	// Build CLF line
	clfLine := fmt.Sprintf(`%s %s %s [%s] "%s" %d %s`,
		data.remoteHost,
		data.identity,
		data.userID,
		timestampStr,
		data.request,
		data.statusCode,
		datagen.CLFSize(data.size),
	)

	return embed.LogRecord{
		Message: clfLine,
		ParseFunc: func(message string) (map[string]any, error) {
			return parseApacheCLF(message)
		},
		Metadata: embed.LogRecordMetadata{
			Timestamp:        data.timestamp,
			Severity:         data.severity,
			Resource:         static.Record(),
			SplunkSourceType: "access_common",
		},
	}, nil
}

// clfRe matches a line in Common Log Format. Apache escapes a quote in the request with
// a backslash.
var clfRe = regexp.MustCompile(`^(\S+) (\S+) (.+?) \[([^\]]+)\] "((?:[^"\\]|\\.)*)" (\d{3}) (\d+|-)$`)

// parseApacheCLF parses an Apache CLF line into a map. The request stays as it is
// written, escapes included.
func parseApacheCLF(line string) (map[string]any, error) {
	m := clfRe.FindStringSubmatch(line)
	if m == nil {
		return nil, fmt.Errorf("invalid CLF format: %q", line)
	}
	result := map[string]any{"remote_host": m[1], "identity": m[2], "user_id": m[3], "timestamp": m[4], "request": m[5]}
	if method, rest, ok := strings.Cut(m[5], " "); ok {
		if end := strings.LastIndexByte(rest, ' '); end >= 0 {
			result["method"], result["path"], result["protocol"] = method, rest[:end], rest[end+1:]
		}
	}
	for name, digits := range map[string]string{"status": m[6], "size": datagen.CLFBytes(m[7])} {
		n, err := strconv.Atoi(digits)
		if err != nil {
			return nil, fmt.Errorf("invalid %s in CLF line: %w", name, err)
		}
		result[name] = n
	}
	return result, nil
}

// recordWriteError records metrics for write errors
func (g *ApacheLogGenerator) recordWriteError(errorType string, _ error) {
	g.metrics.BlitzGeneratorWriteErrorsCounter.Add(context.Background(), 1, componentName,
		metric.WithAttributeSet(attribute.NewSet(attribute.String("error_type", errorType))),
	)
}

// SupportedTelemetry returns the telemetry types this generator produces.
func (g *ApacheLogGenerator) SupportedTelemetry() []telemetry.Type {
	return []telemetry.Type{telemetry.Logs}
}

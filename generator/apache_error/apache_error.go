package apache_error

import (
	"context"
	"fmt"
	"math/rand"
	"regexp"
	"slices"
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
	"github.com/observiq/blitz/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
)

const componentName = "apache-error"

// apacheErrorLogData represents the data needed to generate an Apache error log entry
type apacheErrorLogData struct {
	timestamp time.Time
	level     string
	pid       int
	tid       int
	client    string
	message   string
	severity  string
}

// ApacheErrorLogGenerator generates Apache Error Log Format log data
type ApacheErrorLogGenerator struct {
	embed.ProducerMarker

	logger   *zap.Logger
	load     *pacing.Load
	consumer embed.LogConsumer
	static   *resource.StaticResources
	wg       sync.WaitGroup
	stopCh   chan struct{}
	tracker  *count.Tracker
	metrics  *generator.Metrics
	messages map[string][]errorMessage // by log level
}

// New creates a new Apache Error log generator. The consumer receives
// each generated record as a size-1 batch via ConsumeLogs.
func New(logger *zap.Logger, workers int, rate time.Duration, consumer embed.LogConsumer, tel embed.TelemetrySettings, opts ...generator.Option) (*ApacheErrorLogGenerator, error) {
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
	return &ApacheErrorLogGenerator{
		logger:   logger,
		load:     pacing.NewLoad(workers, rate),
		consumer: consumer,
		static:   resource.FromIdentity(o.Identity, "apache", "apache.format", "error").Under(o.Hook),
		metrics:  metrics,
		stopCh:   make(chan struct{}),
		messages: messagesOn(o.Identity),
	}, nil
}

// Name returns the module identifier.
func (g *ApacheErrorLogGenerator) Name() string { return componentName }

// Start launches the worker goroutines that push generated records to
// the configured consumer.
func (g *ApacheErrorLogGenerator) Start(_ context.Context) error {
	workers, rate := g.load.Get()
	g.logger.Info("Starting Apache Error log generator",
		zap.Int("workers", workers),
		zap.Duration("rate", rate),
	)

	g.load.Start(func(id int) {
		g.wg.Add(1)
		go g.worker(id) // #nosec G118 -- workers are bounded by Stop() and the WaitGroup, not the Start context
	}, g.metrics.WorkersRecorder(componentName))

	return nil
}

// Stop stops the Apache Error log generator and waits for all workers to finish.
func (g *ApacheErrorLogGenerator) Stop(ctx context.Context) error {
	g.logger.Info("Stopping Apache Error log generator")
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
		g.logger.Info("Apache Error log generator stopped")
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Load is how much the generator sends, which can change while it runs.
func (g *ApacheErrorLogGenerator) Load() *pacing.Load { return g.load }

// SetCountTracker sets the finite generation count tracker.
func (g *ApacheErrorLogGenerator) SetCountTracker(t *count.Tracker) {
	g.tracker = t
}

// worker is the main worker loop that generates and writes logs
func (g *ApacheErrorLogGenerator) worker(workerID int) {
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
func (g *ApacheErrorLogGenerator) generateAndWriteLog(ctx context.Context, _ int) error {
	// Generate Apache Error log data
	logData, err := g.generateApacheErrorLogData()
	if err != nil {
		g.recordWriteError("unknown", err)
		return fmt.Errorf("generate Apache Error log data: %w", err)
	}

	// Format log data as Apache Error Log Format
	logRecord, err := formatAsApacheError(logData, g.static)
	if err != nil {
		g.recordWriteError("unknown", err)
		return fmt.Errorf("format log as Apache Error: %w", err)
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

// generateApacheErrorLogData generates random Apache Error log data
func (g *ApacheErrorLogGenerator) generateApacheErrorLogData() (*apacheErrorLogData, error) {
	// Use fast random generator with gosec nosec comment
	r := rand.New(rand.NewSource(time.Now().UnixNano())) // #nosec G404

	data := &apacheErrorLogData{
		timestamp: time.Now(),
	}

	// Generate log level (error, warn, info, debug, notice, crit, alert, emerg)
	levels := []struct {
		level    string
		severity string
		weight   float64
	}{
		{"error", "ERROR", 0.40},
		{"warn", "WARN", 0.20},
		{"info", "INFO", 0.15},
		{"notice", "INFO", 0.10},
		{"debug", "DEBUG", 0.08},
		{"crit", "ERROR", 0.04},
		{"alert", "ERROR", 0.02},
		{"emerg", "ERROR", 0.01},
	}

	roll := r.Float64() // #nosec G404
	if g.static.Hook().Now().Fails(r) {
		roll = 0 // the first level, error
	}
	cumulative := 0.0
	for _, l := range levels {
		cumulative += l.weight
		if roll < cumulative {
			data.level = l.level
			data.severity = l.severity
			break
		}
	}

	// Generate process ID and thread ID
	data.pid = r.Intn(65535) + 1 // #nosec G404
	data.tid = r.Intn(10000)     // #nosec G404

	// Generate client IP (sometimes empty for non-client errors)
	if r.Float64() < 0.8 { // #nosec G404
		data.client = datagen.RandomIPv4(r)
	} else {
		data.client = ""
	}

	// Generate error message
	data.message = generateErrorMessage(r, g.messages, data.level)

	return data, nil
}

// errorMessage is a text with a %s for each blank, and the values that httpd can put
// there. Blanks of one text get different values.
type errorMessage struct {
	text   string
	values []string
}

var (
	files       = []string{"/var/www/html/index.php", "/export/home/live/ap/htdocs/test", "/usr/local/apache2/htdocs/config.php", "/home/user/public_html/.htaccess", "/var/www/example.com/public/index.html"}
	backends    = []string{"192.168.1.100:8080", "10.0.0.1:443", "example.com:80"}
	startFailed = []errorMessage{
		{text: "AH00016: Configuration Failed"},
		{text: "AH00017: Pre-configuration failed, exiting"},
		{text: "AH00018: Unable to open logs"},
		{text: "AH00019: Couldn't create pchild mutex"},
	}

	// errorMessages has the messages of each log level.
	errorMessages = map[string][]errorMessage{
		"error": {
			{"File does not exist: %s", files},
			{"Permission denied: %s", files},
			{"AH00111: Config variable %s is not defined", []string{"${APACHE_RUN_DIR}", "${APACHE_LOCK_DIR}", "${APACHE_LOG_DIR}", "${APACHE_PID_FILE}"}},
			{text: "AH00558: httpd: Could not reliably determine the server's fully qualified domain name"},
			{"AH00098: pid file %s overwritten -- Unclean shutdown", []string{"/run/httpd/httpd.pid", "/var/run/apache2/apache2.pid", "/usr/local/apache2/logs/httpd.pid"}},
			{"client denied by server configuration: %s", files},
			// The first bytes of a TLS handshake, and methods that httpd does not know.
			{"Invalid method in request %s", []string{`\x16\x03\x01`, "TRACK / HTTP/1.1", "DEBUG / HTTP/1.1"}},
			{text: "Request exceeded the limit of 10 internal redirects"},
		},
		"warn": {
			{"Hostname %s provided via SNI and hostname %s provided via HTTP are different", []string{"example.com", "www.example.com", "api.example.com", "shop.example.com"}},
			{text: "mod_rewrite: maximum number of internal redirects reached"},
			{"Long running script detected: %s", []string{"/var/www/html/report.php", "/var/www/example.com/public/export.php", "/usr/local/apache2/cgi-bin/backup.cgi"}},
			{text: "Request header exceeds server limit"},
			// A path has to start with a slash.
			{"Invalid URI in request %s", []string{"GET index.html HTTP/1.1", "GET ../../etc/passwd HTTP/1.1", "GET api/v1/users HTTP/1.1"}},
		},
		"crit": {
			{text: "Server ran out of threads to serve requests"},
			{text: "Fatal error: Out of memory"},
			{text: "AH00052: child pid %d exit signal Segmentation fault (11)"},
			{"AH00020: ConfigDirectory %s/.htaccess cannot be accessed", []string{"/var/www", "/etc/apache2", "/usr/local/apache2"}},
		},
		"alert": startFailed,
		"emerg": startFailed,
		"notice": {
			{text: "Graceful restart requested, doing restart"},
			{text: "Resuming normal operations"},
			{text: "Server configured -- resuming normal operations"},
			{text: "caught SIGTERM, shutting down"},
		},
		"info": {
			{"Server built: %s", []string{"Jan 15 2024 10:30:00", "Jul 18 2024 08:12:45", "2024-07-17T18:57:26"}},
			{"AH00094: Command line: '%s'", []string{"/usr/sbin/httpd -D FOREGROUND", "httpd -D FOREGROUND", "/usr/sbin/apache2"}},
			{"AH00012: httpd: Could not open error log file %s", []string{"/var/log/apache2/error.log", "/var/log/httpd/error_log", "/usr/local/apache2/logs/error_log"}},
		},
		"debug": {
			{"proxy: HTTP: connection established with %s", backends},
			{"proxy: HTTP: connection closed to %s", backends},
			{"proxy: HTTP: connection established with %s", backends},
		},
	}
)

// messagesOn returns errorMessages as a host logs them. The packages of a Linux
// distribution decide the name of the program and where its files are. Without a Linux host,
// all of them can occur.
func messagesOn(host *datagen.SystemIdentity) map[string][]errorMessage {
	if host == nil || host.OSInfo.Type != datagen.OSLinux {
		return errorMessages
	}
	// The variables are from the envvars file that only Debian and Ubuntu have.
	name, foreign := "httpd", []string{"apache2", "${APACHE_"}
	if host.OSInfo.DebianFamily() {
		name, foreign = "apache2", []string{"httpd", "/usr/local/apache2"}
	}
	out := map[string][]errorMessage{}
	for level, messages := range errorMessages {
		for _, m := range messages {
			values := slices.DeleteFunc(slices.Clone(m.values), func(v string) bool {
				return slices.ContainsFunc(foreign, func(part string) bool { return strings.Contains(v, part) })
			})
			if len(values) == 0 && len(m.values) > 0 {
				continue
			}
			out[level] = append(out[level], errorMessage{strings.Replace(m.text, ": httpd: ", ": "+name+": ", 1), values})
		}
	}
	return out
}

// generateErrorMessage generates a random error message of a log level
func generateErrorMessage(r *rand.Rand, from map[string][]errorMessage, level string) string {
	messages, ok := from[level]
	if !ok {
		messages = from["debug"] // Safety net: every level has messages.
	}
	m := messages[r.Intn(len(messages))] // #nosec G404
	if strings.Contains(m.text, "%d") {
		return fmt.Sprintf(m.text, r.Intn(10000)+1000) // #nosec G404
	}
	if len(m.values) == 0 {
		return m.text
	}
	text := m.text
	for i := r.Intn(len(m.values)); strings.Contains(text, "%s"); i++ { // #nosec G404
		text = strings.Replace(text, "%s", m.values[i%len(m.values)], 1)
	}
	return text
}

// formatAsApacheError converts apacheErrorLogData to Apache Error Log Format
// Format: [timestamp] [level] [pid:tid] [client] message
// Example: [Wed Oct 11 14:32:52 2000] [error] [client 127.0.0.1] client denied by server configuration: /export/home/live/ap/htdocs/test
func formatAsApacheError(data *apacheErrorLogData, static *resource.StaticResources) (embed.LogRecord, error) {
	// Format timestamp as [Day Mon DD HH:MM:SS YYYY]
	timestampStr := data.timestamp.Format("[Mon Jan 02 15:04:05 2006]")

	// Build error log line
	var errorLine string
	if data.client != "" {
		errorLine = fmt.Sprintf(`%s [%s] [pid %d:tid %d] [client %s] %s`,
			timestampStr,
			data.level,
			data.pid,
			data.tid,
			data.client,
			data.message,
		)
	} else {
		// Some errors don't have a client (e.g., server startup/shutdown)
		errorLine = fmt.Sprintf(`%s [%s] [pid %d:tid %d] %s`,
			timestampStr,
			data.level,
			data.pid,
			data.tid,
			data.message,
		)
	}

	return embed.LogRecord{
		Message:   errorLine,
		ParseFunc: parseApacheError,
		Metadata: embed.LogRecordMetadata{
			Timestamp:        data.timestamp,
			Severity:         data.severity,
			Resource:         static.Record(),
			SplunkSourceType: "apache_error",
		},
	}, nil
}

// errorLineRe matches the lines that formatAsApacheError writes. The message can have
// brackets of its own.
var errorLineRe = regexp.MustCompile(`^\[([^\]]+)\] \[([^\]]+)\] \[(pid (\d+):tid (\d+))\](?: \[client ([^\]]+)\])? (.*)$`)

// parseApacheError parses a line of an Apache error log into a map.
func parseApacheError(line string) (map[string]any, error) {
	m := errorLineRe.FindStringSubmatch(line)
	if m == nil {
		return nil, fmt.Errorf("invalid Apache error log format: %q", line)
	}
	parsed := map[string]any{"timestamp": m[1], "level": m[2], "pid_tid": m[3], "message": m[7]}
	for name, digits := range map[string]string{"pid": m[4], "tid": m[5]} {
		n, err := strconv.Atoi(digits)
		if err != nil {
			return nil, fmt.Errorf("invalid %s in Apache error log: %w", name, err)
		}
		parsed[name] = n
	}
	if m[6] != "" {
		parsed["client"] = m[6]
	}
	return parsed, nil
}

// recordWriteError records a write error metric
func (g *ApacheErrorLogGenerator) recordWriteError(errorType string, err error) {
	g.metrics.BlitzGeneratorWriteErrorsCounter.Add(context.Background(), 1, componentName,
		metric.WithAttributeSet(attribute.NewSet(attribute.String("error_type", errorType))),
	)
	g.logger.Debug("Recorded write error",
		zap.String("error_type", errorType),
		zap.Error(err),
	)
}

// SupportedTelemetry returns the telemetry types this generator produces.
func (g *ApacheErrorLogGenerator) SupportedTelemetry() []telemetry.Type {
	return []telemetry.Type{telemetry.Logs}
}

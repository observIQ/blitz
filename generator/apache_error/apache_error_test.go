package apache_error

import (
	"context"
	"errors"
	"math/rand"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/generator/resource"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
)

// mockConsumer implements embed.LogConsumer for testing.
type mockConsumer struct {
	mu         sync.Mutex
	records    []embed.LogRecord
	errors     []error
	consumeErr error
	delay      time.Duration
}

func newMockConsumer() *mockConsumer {
	return &mockConsumer{
		records: make([]embed.LogRecord, 0),
		errors:  make([]error, 0),
	}
}

func (m *mockConsumer) ConsumeLogs(ctx context.Context, records []embed.LogRecord) error {
	if m.delay > 0 {
		select {
		case <-time.After(m.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.consumeErr != nil {
		err := m.consumeErr
		m.errors = append(m.errors, err)
		return err
	}

	for i := range records {
		m.records = append(m.records, records[i])
	}
	return nil
}

func (m *mockConsumer) writes() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]byte, len(m.records))
	for i, rec := range m.records {
		out[i] = []byte(rec.Message)
	}
	return out
}

func (m *mockConsumer) getErrors() []error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]error(nil), m.errors...)
}

func (m *mockConsumer) setConsumeError(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.consumeErr = err
}

func TestNew(t *testing.T) {
	logger := zaptest.NewLogger(t)
	workers := 5
	rate := 100 * time.Millisecond

	generator, err := New(logger, workers, rate, newMockConsumer(), embed.NopTelemetry())

	assert.NoError(t, err)
	assert.NotNil(t, generator)
	assert.Equal(t, logger, generator.logger)
	gotWorkers, gotRate := generator.Load().Get()
	assert.Equal(t, workers, gotWorkers)
	assert.Equal(t, rate, gotRate)
	assert.NotNil(t, generator.stopCh)
	assert.NotNil(t, generator.consumer)
}

func TestNew_NilLogger(t *testing.T) {
	generator, err := New(nil, 5, 100*time.Millisecond, newMockConsumer(), embed.NopTelemetry())

	assert.Error(t, err)
	assert.Nil(t, generator)
	assert.Contains(t, err.Error(), "logger cannot be nil")
}

func TestNew_NilConsumer(t *testing.T) {
	logger := zaptest.NewLogger(t)
	generator, err := New(logger, 5, 100*time.Millisecond, nil, embed.NopTelemetry())

	assert.Error(t, err)
	assert.Nil(t, generator)
	assert.Contains(t, err.Error(), "consumer cannot be nil")
}

func TestNew_InvalidWorkers(t *testing.T) {
	logger := zaptest.NewLogger(t)

	// Test zero workers
	generator, err := New(logger, 0, 100*time.Millisecond, newMockConsumer(), embed.NopTelemetry())
	assert.Error(t, err)
	assert.Nil(t, generator)
	assert.Contains(t, err.Error(), "workers must be 1 or greater")

	// Test negative workers
	generator, err = New(logger, -1, 100*time.Millisecond, newMockConsumer(), embed.NopTelemetry())
	assert.Error(t, err)
	assert.Nil(t, generator)
	assert.Contains(t, err.Error(), "workers must be 1 or greater")
}

func TestApacheErrorGenerator_Name(t *testing.T) {
	logger := zaptest.NewLogger(t)
	generator, err := New(logger, 1, 100*time.Millisecond, newMockConsumer(), embed.NopTelemetry())
	require.NoError(t, err)
	assert.Equal(t, componentName, generator.Name())
}

// Compile-time assertion: the migrated generator satisfies embed.ProducerModule.
var _ embed.ProducerModule = (*ApacheErrorLogGenerator)(nil)

func TestApacheErrorGenerator_Start(t *testing.T) {
	logger := zaptest.NewLogger(t)
	consumer := newMockConsumer()
	generator, err := New(logger, 2, 50*time.Millisecond, consumer, embed.NopTelemetry())
	require.NoError(t, err)

	err = generator.Start(context.Background())
	assert.NoError(t, err)

	// Poll until logs have been generated, then stop.
	require.Eventually(t, func() bool {
		return len(consumer.writes()) > 0
	}, 5*time.Second, 10*time.Millisecond)

	// Stop the generator
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = generator.Stop(ctx)
	assert.NoError(t, err)

	// Verify logs were written
	writes := consumer.writes()
	assert.Greater(t, len(writes), 0, "Expected some logs to be written")

	// Verify Apache Error Log Format - should start with [timestamp] [level]
	for _, write := range writes {
		line := string(write)
		assert.True(t, strings.HasPrefix(line, "["), "Error log should start with timestamp in brackets: %s", line)
	}
}

func TestApacheErrorGenerator_Stop_GracefulShutdown(t *testing.T) {
	logger := zaptest.NewLogger(t)
	consumer := newMockConsumer()
	generator, err := New(logger, 3, 10*time.Millisecond, consumer, embed.NopTelemetry())
	require.NoError(t, err)

	err = generator.Start(context.Background())
	require.NoError(t, err)

	// Poll until logs have been generated, then stop.
	require.Eventually(t, func() bool {
		return len(consumer.writes()) > 0
	}, 5*time.Second, 10*time.Millisecond)

	// Stop with context
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	start := time.Now()
	err = generator.Stop(ctx)
	duration := time.Since(start)

	assert.NoError(t, err)
	assert.Less(t, duration, 500*time.Millisecond, "Stop should complete quickly")

	// Verify some logs were written before stopping
	writes := consumer.writes()
	assert.Greater(t, len(writes), 0, "Expected some logs to be written before stopping")
}

func TestApacheErrorGenerator_WriteErrors_Backoff(t *testing.T) {
	logger := zaptest.NewLogger(t)
	consumer := newMockConsumer()
	consumer.setConsumeError(errors.New("write failed"))
	generator, err := New(logger, 1, 10*time.Millisecond, consumer, embed.NopTelemetry())
	require.NoError(t, err)

	err = generator.Start(context.Background())
	require.NoError(t, err)

	// Poll until write errors have been recorded, then stop.
	require.Eventually(t, func() bool {
		return len(consumer.getErrors()) > 0
	}, 5*time.Second, 10*time.Millisecond)

	// Stop the generator
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	err = generator.Stop(ctx)
	assert.NoError(t, err)

	// Verify errors were logged
	errs := consumer.getErrors()
	assert.Greater(t, len(errs), 0, "Expected some write errors")
}

func TestApacheErrorGenerator_ConcurrentWorkers(t *testing.T) {
	logger := zaptest.NewLogger(t)
	consumer := newMockConsumer()
	generator, err := New(logger, 5, 20*time.Millisecond, consumer, embed.NopTelemetry())
	require.NoError(t, err)

	err = generator.Start(context.Background())
	require.NoError(t, err)

	// Poll until many logs have been written by the workers, then stop.
	require.Eventually(t, func() bool {
		return len(consumer.writes()) > 10
	}, 5*time.Second, 10*time.Millisecond)

	// Stop the generator
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = generator.Stop(ctx)
	assert.NoError(t, err)

	// Verify logs were written by multiple workers
	writes := consumer.writes()
	assert.Greater(t, len(writes), 10, "Expected many logs from multiple workers")
}

func TestFormatAsApacheError_Structure(t *testing.T) {
	logger := zaptest.NewLogger(t)
	consumer := newMockConsumer()
	generator, err := New(logger, 1, 10*time.Millisecond, consumer, embed.NopTelemetry())
	require.NoError(t, err)

	err = generator.Start(context.Background())
	require.NoError(t, err)

	// Poll until logs have been generated, then stop.
	require.Eventually(t, func() bool {
		return len(consumer.writes()) > 0
	}, 5*time.Second, 10*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	err = generator.Stop(ctx)
	assert.NoError(t, err)

	writes := consumer.writes()
	require.Greater(t, len(writes), 0)

	// Verify Error Log Format structure
	line := string(writes[0])
	// Should start with [timestamp] [level]
	assert.True(t, strings.HasPrefix(line, "["), "Error log should start with timestamp in brackets")

	// Should contain multiple bracketed fields
	bracketCount := strings.Count(line, "[")
	assert.GreaterOrEqual(t, bracketCount, 2, "Error log should have at least 2 bracketed fields (timestamp, level)")

	// Verify it contains a log level
	levels := []string{"error", "warn", "info", "debug", "notice", "crit", "alert", "emerg"}
	foundLevel := false
	for _, level := range levels {
		if strings.Contains(line, level) {
			foundLevel = true
			break
		}
	}
	assert.True(t, foundLevel, "Error log should contain a valid log level")
}

func TestFormatAsApacheError_ParseFunc(t *testing.T) {
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	for name, data := range map[string]*apacheErrorLogData{
		"client":           {timestamp: at, level: "error", pid: 12, tid: 34, client: "10.0.0.5", message: "File does not exist: /srv/a b"},
		"no client":        {timestamp: at, level: "notice", pid: 12, tid: 34, message: "caught SIGTERM, shutting down"},
		"brackets in text": {timestamp: at, level: "error", pid: 12, tid: 34, client: "10.0.0.5", message: "Invalid URI in request /a?b[c]=d"},
	} {
		t.Run(name, func(t *testing.T) {
			record, err := formatAsApacheError(data, resource.NewStaticResources(nil))
			require.NoError(t, err)
			fields, err := record.ParseFunc(record.Message)
			require.NoError(t, err)
			want := map[string]any{
				"timestamp": "Fri May 01 12:00:00 2026", "level": data.level, "pid_tid": "pid 12:tid 34",
				"pid": 12, "tid": 34, "message": data.message,
			}
			if data.client != "" {
				want["client"] = data.client
			}
			require.Equal(t, want, fields)
		})
	}

	g, err := New(zaptest.NewLogger(t), 1, time.Second, newMockConsumer(), embed.NopTelemetry())
	require.NoError(t, err)
	for range 1000 {
		data, err := g.generateApacheErrorLogData()
		require.NoError(t, err)
		record, err := formatAsApacheError(data, g.static)
		require.NoError(t, err)
		fields, err := record.ParseFunc(record.Message)
		require.NoError(t, err)
		require.Equal(t, data.level, fields["level"])
		require.Equal(t, data.pid, fields["pid"])
		require.Equal(t, data.message, fields["message"])
	}

	record, err := formatAsApacheError(&apacheErrorLogData{}, resource.NewStaticResources(nil))
	require.NoError(t, err)
	_, err = record.ParseFunc("something else")
	require.Error(t, err)
}

func TestApacheErrorLogGenerator_SetCountTracker(t *testing.T) {
	logger := zaptest.NewLogger(t)
	gen, err := New(logger, 1, 50*time.Millisecond, newMockConsumer(), embed.NopTelemetry())
	require.NoError(t, err)

	assert.Nil(t, gen.tracker, "tracker should be nil initially")

	tracker := count.NewTracker(10)
	gen.SetCountTracker(tracker)
	assert.Equal(t, tracker, gen.tracker)
}

func TestApacheErrorLogGenerator_CountLimited(t *testing.T) {
	logger := zaptest.NewLogger(t)
	consumer := newMockConsumer()

	gen, err := New(logger, 2, 10*time.Millisecond, consumer, embed.NopTelemetry())
	require.NoError(t, err)

	tracker := count.NewTracker(5)
	gen.SetCountTracker(tracker)

	err = gen.Start(context.Background())
	require.NoError(t, err)

	select {
	case <-tracker.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("tracker should have been exhausted")
	}

	// Poll until all 5 writes have landed (the tracker caps at 5, so it will not
	// exceed), then stop.
	require.Eventually(t, func() bool {
		return len(consumer.writes()) == 5
	}, 5*time.Second, 10*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = gen.Stop(ctx)
	require.NoError(t, err)

	writes := consumer.writes()
	assert.Equal(t, 5, len(writes), "Expected exactly 5 logs with count tracker")
}

// discardConsumer implements embed.LogConsumer for benchmarking — discards all data
type discardConsumer struct{}

func (d *discardConsumer) ConsumeLogs(_ context.Context, _ []embed.LogRecord) error {
	return nil
}

func BenchmarkApacheErrorGenerator(b *testing.B) {
	logger := zaptest.NewLogger(b)
	consumer := &discardConsumer{}
	generator, err := New(logger, 1, 1*time.Millisecond, consumer, embed.NopTelemetry())
	require.NoError(b, err)

	err = generator.Start(context.Background())
	require.NoError(b, err)

	b.ResetTimer()
	time.Sleep(time.Duration(b.N) * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = generator.Stop(ctx)
}

// TestApacheErrorLogGenerator_RefusedWorkerWakesOnReset pins that a worker
// refused a permit waits for the tracker, then generates again once Reset is
// called.
func TestApacheErrorLogGenerator_RefusedWorkerWakesOnReset(t *testing.T) {
	consumer := newMockConsumer()
	gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, consumer, embed.NopTelemetry())
	require.NoError(t, err)
	tracker := count.NewTracker(1)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(context.Background()))
	t.Cleanup(func() { _ = gen.Stop(context.Background()) })
	counttest.WakesOnReset(t, tracker, func() int { return len(consumer.writes()) })
}

// TestApacheErrorLogGenerator_RefusedWorkerStops pins that a worker refused a
// permit stops when the generator stops.
func TestApacheErrorLogGenerator_RefusedWorkerStops(t *testing.T) {
	consumer := newMockConsumer()
	gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, consumer, embed.NopTelemetry())
	require.NoError(t, err)
	tracker := count.NewTracker(1)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(context.Background()))
	counttest.StopsWhileRefused(t, tracker, func() int { return len(consumer.writes()) }, gen.Stop)
}

// TestGenerateErrorMessageFillsItsBlanks pins that a message with no blank, or
// with two, comes out whole instead of with a formatting error in it.
func TestGenerateErrorMessageFillsItsBlanks(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for _, level := range []string{"error", "warn", "crit", "alert", "emerg", "notice", "info", "debug"} {
		for range 500 {
			require.NotContains(t, generateErrorMessage(r, errorMessages, level), "%", level)
		}
	}
}

// TestGenerateErrorMessageFitsItsBlanks pins that each blank gets a value of the
// kind that httpd puts there.
func TestGenerateErrorMessageFitsItsBlanks(t *testing.T) {
	const (
		file = `/\S+/[^/\s]+`
		host = `([a-z0-9-]+(?:\.[a-z0-9-]+)+)`
		addr = `[a-z0-9.-]+:\d+`
	)
	sni := regexp.MustCompile(`^Hostname ` + host + ` provided via SNI and hostname ` + host + ` provided via HTTP are different$`)
	blanks := map[string][]*regexp.Regexp{
		"error": {
			regexp.MustCompile(`^File does not exist: ` + file + `$`),
			regexp.MustCompile(`^Permission denied: ` + file + `$`),
			regexp.MustCompile(`^client denied by server configuration: ` + file + `$`),
			regexp.MustCompile(`^AH00111: Config variable \$\{[A-Z_]+\} is not defined$`),
			regexp.MustCompile(`^AH00098: pid file /\S+\.pid overwritten -- Unclean shutdown$`),
			// A TLS handshake on a port without TLS, or a method that httpd does not know.
			regexp.MustCompile(`^Invalid method in request (\\x16\\x03\\x01|(TRACK|DEBUG) /\S* HTTP/1\.1)$`),
		},
		"warn": {
			sni,
			regexp.MustCompile(`^Long running script detected: /\S+\.(php|pl|cgi)$`),
			// The path has no slash at its start.
			regexp.MustCompile(`^Invalid URI in request GET [^/\s]\S* HTTP/1\.1$`),
		},
		"crit": {
			regexp.MustCompile(`^AH00052: child pid \d+ exit signal Segmentation fault \(11\)$`),
			regexp.MustCompile(`^AH00020: ConfigDirectory (/[a-z0-9]+)+/\.htaccess cannot be accessed$`),
		},
		"info": {
			regexp.MustCompile(`^Server built: ([A-Z][a-z]{2} [ \d]\d \d{4} |\d{4}-\d\d-\d\dT)\d\d:\d\d:\d\d$`),
			regexp.MustCompile(`^AH00094: Command line: '(/usr/sbin/)?(httpd|apache2)( -D FOREGROUND)?'$`),
			regexp.MustCompile(`^AH00012: httpd: Could not open error log file /\S+log$`),
		},
		"debug": {
			regexp.MustCompile(`^proxy: HTTP: connection established with ` + addr + `$`),
			regexp.MustCompile(`^proxy: HTTP: connection closed to ` + addr + `$`),
		},
	}
	whole := map[string][]string{
		"error": {
			"AH00558: httpd: Could not reliably determine the server's fully qualified domain name",
			"Request exceeded the limit of 10 internal redirects",
		},
		"warn": {"mod_rewrite: maximum number of internal redirects reached", "Request header exceeds server limit"},
		"crit": {"Server ran out of threads to serve requests", "Fatal error: Out of memory"},
	}
	r := rand.New(rand.NewSource(1))
	for level, patterns := range blanks {
		seen := map[int]bool{}
		for range 2000 {
			msg := generateErrorMessage(r, errorMessages, level)
			if slices.Contains(whole[level], msg) {
				continue
			}
			i := slices.IndexFunc(patterns, func(p *regexp.Regexp) bool { return p.MatchString(msg) })
			if assert.GreaterOrEqual(t, i, 0, "%s: %s", level, msg) {
				seen[i] = true
			}
			if hosts := sni.FindStringSubmatch(msg); hosts != nil {
				assert.NotEqual(t, hosts[1], hosts[2], msg)
			}
		}
		assert.Len(t, seen, len(patterns), level)
	}
	require.Contains(t, generateErrorMessage(r, errorMessages, "no such level"), "proxy: HTTP: ")
}

// The name of the program and its paths are those of the distribution of the host.
func TestMessagesFitTheDistribution(t *testing.T) {
	const debian, redHat = `apache2|\$\{APACHE_`, `httpd`
	for _, tc := range []struct {
		host    *datagen.SystemIdentity
		has     []string
		foreign string
	}{
		{&datagen.SystemIdentity{OSInfo: datagen.OSInfo{Type: datagen.OSLinux, Name: "Ubuntu"}}, []string{"AH00558: apache2: ", "'/usr/sbin/apache2'", "/var/log/apache2/error.log", "${APACHE_RUN_DIR}"}, redHat + `|/usr/local/apache2`},
		{&datagen.SystemIdentity{OSInfo: datagen.OSInfo{Type: datagen.OSLinux, Name: "Debian GNU/Linux"}}, []string{"/var/run/apache2/apache2.pid", "/etc/apache2/.htaccess"}, redHat + `|/usr/local/apache2`},
		{&datagen.SystemIdentity{OSInfo: datagen.OSInfo{Type: datagen.OSLinux, Name: "Rocky Linux"}}, []string{"AH00558: httpd: ", "'/usr/sbin/httpd -D FOREGROUND'", "/var/log/httpd/error_log", "/run/httpd/httpd.pid"}, debian},
		{&datagen.SystemIdentity{OSInfo: datagen.OSInfo{Type: datagen.OSSolaris}}, []string{"/usr/local/apache2", "httpd"}, "^$"},
		{nil, []string{"/usr/local/apache2", "/var/log/httpd/error_log", "${APACHE_RUN_DIR}"}, "^$"},
	} {
		g, err := New(zap.NewNop(), 1, time.Second, newMockConsumer(), embed.NopTelemetry(), generator.WithIdentity(tc.host))
		require.NoError(t, err)
		r := rand.New(rand.NewSource(1)) // #nosec G404
		var all strings.Builder
		for level := range errorMessages {
			require.NotEmpty(t, g.messages[level])
			for range 400 {
				text := generateErrorMessage(r, g.messages, level)
				require.NotRegexp(t, tc.foreign, text)
				all.WriteString(text + "\n")
			}
		}
		for _, part := range tc.has {
			require.Contains(t, all.String(), part)
		}
	}
}

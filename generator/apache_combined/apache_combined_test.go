package apache_combined

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/generator/resource"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

func TestApacheCombinedGenerator_Name(t *testing.T) {
	logger := zaptest.NewLogger(t)
	generator, err := New(logger, 1, 100*time.Millisecond, newMockConsumer(), embed.NopTelemetry())
	require.NoError(t, err)
	assert.Equal(t, componentName, generator.Name())
}

// Compile-time assertion: the migrated generator satisfies embed.ProducerModule.
var _ embed.ProducerModule = (*ApacheCombinedLogGenerator)(nil)

func TestApacheCombinedGenerator_Start(t *testing.T) {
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

	// Verify Combined Log Format - should have referer and user-agent
	combinedPattern := regexp.MustCompile(`^\d+\.\d+\.\d+\.\d+ - - \[.*\] ".*" \d+ (\d+|-) ".*" ".*"$`)
	for _, write := range writes {
		line := string(write)
		assert.True(t, combinedPattern.MatchString(line), "Log should match Combined Log Format: %s", line)
		// Verify it contains referer and user-agent (quoted strings at the end)
		assert.Contains(t, line, `"`, "Log should contain quoted referer and user-agent")
	}
}

func TestApacheCombinedGenerator_Stop_GracefulShutdown(t *testing.T) {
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

func TestApacheCombinedGenerator_WriteErrors_Backoff(t *testing.T) {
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

func TestApacheCombinedGenerator_ConcurrentWorkers(t *testing.T) {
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

func TestFormatAsApacheCombined_Structure(t *testing.T) {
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

	// Verify Combined Log Format structure
	line := string(writes[0])
	parts := strings.Fields(line)
	assert.GreaterOrEqual(t, len(parts), 9, "Combined Log Format should have at least 9 fields")

	// Verify IP address format
	ipPattern := regexp.MustCompile(`^\d+\.\d+\.\d+\.\d+$`)
	assert.True(t, ipPattern.MatchString(parts[0]), "First field should be IP address")

	// Verify request is quoted
	assert.True(t, strings.Contains(line, `"`), "Request should be quoted")
	// Verify referer and user-agent are quoted
	quotedFields := strings.Count(line, `"`)
	assert.GreaterOrEqual(t, quotedFields, 3, "Should have at least 3 quoted fields (request, referer, user-agent)")
}

func TestFormatAsApacheCombined_ParseFunc(t *testing.T) {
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

	// Test that we can parse it (basic validation)
	line := string(writes[0])
	parts := strings.Fields(line)
	assert.GreaterOrEqual(t, len(parts), 9, "Combined Log Format should have enough fields to parse")
}

// discardConsumer implements embed.LogConsumer for benchmarking — discards all data
type discardConsumer struct{}

func (d *discardConsumer) ConsumeLogs(_ context.Context, _ []embed.LogRecord) error {
	return nil
}

func TestApacheCombinedLogGenerator_SetCountTracker(t *testing.T) {
	logger := zaptest.NewLogger(t)
	gen, err := New(logger, 1, 50*time.Millisecond, newMockConsumer(), embed.NopTelemetry())
	require.NoError(t, err)

	assert.Nil(t, gen.tracker, "tracker should be nil initially")

	tracker := count.NewTracker(10)
	gen.SetCountTracker(tracker)
	assert.Equal(t, tracker, gen.tracker)
}

func TestApacheCombinedLogGenerator_CountLimited(t *testing.T) {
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

func BenchmarkApacheCombinedGenerator(b *testing.B) {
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

// TestApacheCombinedLogGenerator_RefusedWorkerWakesOnReset pins that a worker
// refused a permit waits for the tracker, then generates again once Reset is
// called.
func TestApacheCombinedLogGenerator_RefusedWorkerWakesOnReset(t *testing.T) {
	consumer := newMockConsumer()
	gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, consumer, embed.NopTelemetry())
	require.NoError(t, err)
	tracker := count.NewTracker(1)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(context.Background()))
	t.Cleanup(func() { _ = gen.Stop(context.Background()) })
	counttest.WakesOnReset(t, tracker, func() int { return len(consumer.writes()) })
}

// TestApacheCombinedLogGenerator_RefusedWorkerStops pins that a worker refused
// a permit stops when the generator stops.
func TestApacheCombinedLogGenerator_RefusedWorkerStops(t *testing.T) {
	consumer := newMockConsumer()
	gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, consumer, embed.NopTelemetry())
	require.NoError(t, err)
	tracker := count.NewTracker(1)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(context.Background()))
	counttest.StopsWhileRefused(t, tracker, func() int { return len(consumer.writes()) }, gen.Stop)
}

func TestTheTimeZoneIsThatOfTheTimestamp(t *testing.T) {
	for offset, want := range map[int]string{-5 * 3600: "-0500", -(3*3600 + 1800): "-0330", 5*3600 + 2700: "+0545", 0: "+0000"} {
		line, err := formatAsApacheCombined(&apacheCombinedLogData{timestamp: time.Date(2026, 5, 1, 12, 0, 9, 0, time.FixedZone("", offset))}, resource.FromIdentity(nil, componentName))
		require.NoError(t, err)
		require.Contains(t, line.Message, "[01/May/2026:12:00:09 "+want+"]")
	}
}

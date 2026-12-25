package json

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/generator/logtypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
)

// Compile-time assertion: the migrated generator satisfies embed.ProducerModule.
var _ embed.ProducerModule = (*JSONLogGenerator)(nil)

// jsonLog represents a log entry for testing purposes
type jsonLog struct {
	Timestamp   time.Time `json:"timestamp"`
	Level       string    `json:"level"`
	Environment string    `json:"environment"`
	Location    string    `json:"location"`
	Message     string    `json:"message"`
}

// mockWriter implements embed.LogConsumer for testing.
type mockWriter struct {
	mu       sync.Mutex
	writes   [][]byte
	errors   []error
	writeErr error
	delay    time.Duration
}

func newMockWriter() *mockWriter {
	return &mockWriter{
		writes: make([][]byte, 0),
		errors: make([]error, 0),
	}
}

func (m *mockWriter) ConsumeLogs(ctx context.Context, records []embed.LogRecord) error {
	if m.delay > 0 {
		select {
		case <-time.After(m.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.writeErr != nil {
		err := m.writeErr
		m.errors = append(m.errors, err)
		return err
	}

	for i := range records {
		m.writes = append(m.writes, append([]byte(nil), records[i].Message...))
	}
	return nil
}

func (m *mockWriter) getWrites() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]byte(nil), m.writes...)
}

func (m *mockWriter) getErrors() []error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]error(nil), m.errors...)
}

func (m *mockWriter) setWriteError(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writeErr = err
}

func (m *mockWriter) setDelay(delay time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.delay = delay
}

func TestNew(t *testing.T) {
	logger := zaptest.NewLogger(t)
	workers := 5
	rate := 100 * time.Millisecond

	generator, err := New(logger, workers, rate, "default", newMockWriter(), embed.NopTelemetry())

	assert.NoError(t, err)
	assert.NotNil(t, generator)
	assert.Equal(t, logger, generator.logger)
	gotWorkers, gotRate := generator.Load().Get()
	assert.Equal(t, workers, gotWorkers)
	assert.Equal(t, rate, gotRate)
	assert.NotNil(t, generator.stopCh)
}

func TestNew_NilLogger(t *testing.T) {
	generator, err := New(nil, 5, 100*time.Millisecond, "default", newMockWriter(), embed.NopTelemetry())

	assert.Error(t, err)
	assert.Nil(t, generator)
	assert.Contains(t, err.Error(), "logger cannot be nil")
}

func TestNew_InvalidWorkers(t *testing.T) {
	logger := zaptest.NewLogger(t)

	// Test zero workers
	generator, err := New(logger, 0, 100*time.Millisecond, "default", newMockWriter(), embed.NopTelemetry())
	assert.Error(t, err)
	assert.Nil(t, generator)
	assert.Contains(t, err.Error(), "workers must be 1 or greater")

	// Test negative workers
	generator, err = New(logger, -1, 100*time.Millisecond, "default", newMockWriter(), embed.NopTelemetry())
	assert.Error(t, err)
	assert.Nil(t, generator)
	assert.Contains(t, err.Error(), "workers must be 1 or greater")
}

func TestJSONGenerator_Start(t *testing.T) {
	logger := zaptest.NewLogger(t)
	writer := newMockWriter()
	generator, err := New(logger, 2, 50*time.Millisecond, "default", writer, embed.NopTelemetry())
	require.NoError(t, err)

	err = generator.Start(context.Background())
	assert.NoError(t, err)

	// Poll until logs have been generated, then stop.
	require.Eventually(t, func() bool {
		return len(writer.getWrites()) > 0
	}, 5*time.Second, 10*time.Millisecond)

	// Stop the generator
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = generator.Stop(ctx)
	assert.NoError(t, err)

	// Verify logs were written
	writes := writer.getWrites()
	assert.Greater(t, len(writes), 0, "Expected some logs to be written")

	// Verify log structure
	for _, write := range writes {
		var log jsonLog
		err := json.Unmarshal(write, &log)
		assert.NoError(t, err, "Log should be valid JSON")

		// Verify required fields
		assert.NotZero(t, log.Timestamp, "Timestamp should be set")
		assert.NotEmpty(t, log.Level, "Level should not be empty")
		assert.NotEmpty(t, log.Environment, "Environment should not be empty")
		assert.NotEmpty(t, log.Location, "Location should not be empty")
		assert.NotEmpty(t, log.Message, "Message should not be empty")
	}
}

func TestJSONGenerator_Stop_GracefulShutdown(t *testing.T) {
	logger := zaptest.NewLogger(t)
	writer := newMockWriter()
	generator, err := New(logger, 3, 10*time.Millisecond, "default", writer, embed.NopTelemetry())
	require.NoError(t, err)

	err = generator.Start(context.Background())
	require.NoError(t, err)

	// Poll until logs have been generated, then stop.
	require.Eventually(t, func() bool {
		return len(writer.getWrites()) > 0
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
	writes := writer.getWrites()
	assert.Greater(t, len(writes), 0, "Expected some logs to be written before stopping")
}
func TestJSONGenerator_WriteErrors_Backoff(t *testing.T) {
	logger := zaptest.NewLogger(t)
	writer := newMockWriter()
	writer.setWriteError(errors.New("write failed"))
	generator, err := New(logger, 1, 10*time.Millisecond, "default", writer, embed.NopTelemetry())
	require.NoError(t, err)

	err = generator.Start(context.Background())
	require.NoError(t, err)

	// Poll until write errors have been recorded, then stop.
	require.Eventually(t, func() bool {
		return len(writer.getErrors()) > 0
	}, 5*time.Second, 10*time.Millisecond)

	// Stop the generator
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	err = generator.Stop(ctx)
	assert.NoError(t, err)

	// Verify errors were logged
	errors := writer.getErrors()
	assert.Greater(t, len(errors), 0, "Expected some write errors")
}

func TestJSONGenerator_ConcurrentWorkers(t *testing.T) {
	logger := zaptest.NewLogger(t)
	writer := newMockWriter()
	generator, err := New(logger, 5, 20*time.Millisecond, "default", writer, embed.NopTelemetry())
	require.NoError(t, err)

	err = generator.Start(context.Background())
	require.NoError(t, err)

	// Poll until many logs have been written by the workers, then stop.
	require.Eventually(t, func() bool {
		return len(writer.getWrites()) > 10
	}, 5*time.Second, 10*time.Millisecond)

	// Stop the generator
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = generator.Stop(ctx)
	assert.NoError(t, err)

	// Verify logs were written by multiple workers
	writes := writer.getWrites()
	assert.Greater(t, len(writes), 10, "Expected many logs from multiple workers")

	// Verify logs have different timestamps (indicating concurrent generation)
	timestamps := make(map[string]int)
	for _, write := range writes {
		var log jsonLog
		err := json.Unmarshal(write, &log)
		require.NoError(t, err)
		timestamps[log.Timestamp.Format(time.RFC3339Nano)]++
	}
	assert.Greater(t, len(timestamps), 1, "Expected logs with different timestamps")
}

func TestJSONGenerator_LogMessageVariety(t *testing.T) {
	logger := zaptest.NewLogger(t)
	writer := newMockWriter()
	generator, err := New(logger, 1, 5*time.Millisecond, "default", writer, embed.NopTelemetry())
	require.NoError(t, err)

	err = generator.Start(context.Background())
	require.NoError(t, err)

	// Some fields have only two values, so any fixed number of logs can have the same
	// one in all of them. Poll until each field has varied.
	assert.Eventually(t, func() bool {
		levels, environments := map[string]bool{}, map[string]bool{}
		locations, messages := map[string]bool{}, map[string]bool{}
		for _, write := range writer.getWrites() {
			var log jsonLog
			if !assert.NoError(t, json.Unmarshal(write, &log)) {
				return false
			}
			levels[log.Level], environments[log.Environment] = true, true
			locations[log.Location], messages[log.Message] = true, true
		}
		return min(len(levels), len(environments), len(locations), len(messages)) > 1
	}, 5*time.Second, 10*time.Millisecond, "Expected variety in levels, environments, locations and messages")

	// Stop the generator
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	err = generator.Stop(ctx)
	assert.NoError(t, err)
}

func TestJSONGenerator_LogMessageSize(t *testing.T) {
	logger := zaptest.NewLogger(t)
	writer := newMockWriter()
	generator, err := New(logger, 1, 10*time.Millisecond, "default", writer, embed.NopTelemetry())
	require.NoError(t, err)

	err = generator.Start(context.Background())
	require.NoError(t, err)

	// Poll until logs have been generated, then stop.
	require.Eventually(t, func() bool {
		return len(writer.getWrites()) > 0
	}, 5*time.Second, 10*time.Millisecond)

	// Stop the generator
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	err = generator.Stop(ctx)
	assert.NoError(t, err)

	// Verify log message sizes are substantial
	writes := writer.getWrites()
	assert.Greater(t, len(writes), 0, "Expected some logs")

	for _, write := range writes {
		var log jsonLog
		err := json.Unmarshal(write, &log)
		require.NoError(t, err)

		// The total JSON should be substantial due to other fields
		assert.Greater(t, len(write), 200, "Total JSON should be substantial")
		assert.Greater(t, len(log.Message), 100, "Message should be substantial")
		assert.Less(t, len(log.Message), 1000, "Message should not be too large")
	}
}

func TestJSONGenerator_MultipleStartStop(t *testing.T) {
	logger := zaptest.NewLogger(t)
	writer := newMockWriter()

	// Start and stop multiple times with new generator instances
	for range 3 {
		generator, err := New(logger, 2, 20*time.Millisecond, "default", writer, embed.NopTelemetry())
		require.NoError(t, err)

		err = generator.Start(context.Background())
		assert.NoError(t, err)

		// Poll until this cycle has written at least one more log, then stop.
		before := len(writer.getWrites())
		require.Eventually(t, func() bool {
			return len(writer.getWrites()) > before
		}, 5*time.Second, 10*time.Millisecond)

		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		err = generator.Stop(ctx)
		cancel()
		assert.NoError(t, err)
	}

	// Verify logs were written in each cycle
	writes := writer.getWrites()
	assert.Greater(t, len(writes), 0, "Expected logs from multiple start/stop cycles")
}

func TestNew_ZeroWorkers(t *testing.T) {
	logger := zaptest.NewLogger(t)
	generator, err := New(logger, 0, 10*time.Millisecond, "default", newMockWriter(), embed.NopTelemetry())

	assert.Error(t, err)
	assert.Nil(t, generator)
	assert.Contains(t, err.Error(), "workers must be 1 or greater")
}

func TestJSONGenerator_VeryFastRate(t *testing.T) {
	logger := zaptest.NewLogger(t)
	writer := newMockWriter()
	generator, err := New(logger, 1, 1*time.Millisecond, "default", writer, embed.NopTelemetry())
	require.NoError(t, err)

	err = generator.Start(context.Background())
	require.NoError(t, err)

	// Poll until enough logs have been generated, then stop. Polling removes the
	// scheduler-jitter flakiness a fixed window had at the assertion threshold.
	require.Eventually(t, func() bool {
		return len(writer.getWrites()) > 5
	}, 5*time.Second, 10*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	err = generator.Stop(ctx)
	assert.NoError(t, err)

	// Should have generated many logs
	writes := writer.getWrites()
	assert.Greater(t, len(writes), 5, "Expected many logs with fast rate")
}

func TestJSONGenerator_SetCountTracker(t *testing.T) {
	logger := zaptest.NewLogger(t)
	gen, err := New(logger, 1, 50*time.Millisecond, "default", newMockWriter(), embed.NopTelemetry())
	require.NoError(t, err)

	assert.Nil(t, gen.tracker, "tracker should be nil initially")

	tracker := count.NewTracker(10)
	gen.SetCountTracker(tracker)
	assert.Equal(t, tracker, gen.tracker)
}

func TestJSONGenerator_CountLimited(t *testing.T) {
	logger := zaptest.NewLogger(t)
	writer := newMockWriter()

	gen, err := New(logger, 2, 10*time.Millisecond, "default", writer, embed.NopTelemetry())
	require.NoError(t, err)

	tracker := count.NewTracker(5)
	gen.SetCountTracker(tracker)

	err = gen.Start(context.Background())
	require.NoError(t, err)

	// Wait for tracker to be exhausted
	select {
	case <-tracker.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("tracker should have been exhausted")
	}

	// Poll until all 5 writes have landed (the tracker caps at 5, so it will not
	// exceed), then stop.
	require.Eventually(t, func() bool {
		return len(writer.getWrites()) == 5
	}, 5*time.Second, 10*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = gen.Stop(ctx)
	require.NoError(t, err)

	writes := writer.getWrites()
	assert.Equal(t, 5, len(writes), "Expected exactly 5 logs with count tracker")
}

// discardWriter implements embed.LogConsumer for benchmarking - discards all data
type discardWriter struct{}

func (d *discardWriter) ConsumeLogs(_ context.Context, _ []embed.LogRecord) error {
	// Discard the data - do nothing
	return nil
}

// failing returns a generator on a machine where half of what it does fails, slowly.
func failing(tb testing.TB) *JSONLogGenerator {
	tb.Helper()
	on := datagen.Endpoint{MachineID: "system/web-01"}
	hook := condition.NewSet(zap.NewNop(), clockwork.NewRealClock(), []condition.Effect{{Target: on, ErrorShare: 0.5, Latency: 2}}).Hook(on)
	g, err := New(zap.NewNop(), 1, time.Second, "", &discardWriter{}, embed.NopTelemetry(), generator.WithHook(hook))
	require.NoError(tb, err)
	return g
}

// What a machine's state adds to a record is not worth a source of random numbers for
// each, which is 5 KB.
func TestStateCostsNoMemory(t *testing.T) {
	g := failing(t)
	r := rand.New(rand.NewSource(1)) // #nosec G404
	failed, d := 0, &logtypes.DefaultLogData{}
	require.Zero(t, testing.AllocsPerRun(1000, func() {
		d.LevelVal, d.DurationMsVal = "INFO", 10
		g.applyState(d, r)
		if d.LevelVal == "ERROR" {
			failed++
		}
	}))
	assert.InDelta(t, 500, failed, 100)
	assert.Equal(t, 20, d.DurationMsVal)
}

func BenchmarkApplyState(b *testing.B) {
	g := failing(b)
	r := rand.New(rand.NewSource(1)) // #nosec G404
	d := &logtypes.DefaultLogData{}
	b.ReportAllocs()
	for b.Loop() {
		d.DurationMsVal = 10
		g.applyState(d, r)
	}
}

func BenchmarkGenerateDefaultLog(b *testing.B) {
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := logtypes.GenerateDefaultLogData()
		// Prevent compiler optimization
		_ = err
	}
}

// TestJSONGenerator_RefusedWorkerWakesOnReset pins that a worker refused a
// permit waits for the tracker, then generates again once Reset is called.
func TestJSONGenerator_RefusedWorkerWakesOnReset(t *testing.T) {
	writer := newMockWriter()
	gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, "default", writer, embed.NopTelemetry())
	require.NoError(t, err)
	tracker := count.NewTracker(1)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(context.Background()))
	t.Cleanup(func() { _ = gen.Stop(context.Background()) })
	counttest.WakesOnReset(t, tracker, func() int { return len(writer.getWrites()) })
}

// TestJSONGenerator_RefusedWorkerStops pins that a worker refused a permit
// stops when the generator stops.
func TestJSONGenerator_RefusedWorkerStops(t *testing.T) {
	writer := newMockWriter()
	gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, "default", writer, embed.NopTelemetry())
	require.NoError(t, err)
	tracker := count.NewTracker(1)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(context.Background()))
	counttest.StopsWhileRefused(t, tracker, func() int { return len(writer.getWrites()) }, gen.Stop)
}

package winevt

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/internal/generators/winevt/templates"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap/zaptest"
)

// Compile-time assertion: the generator satisfies embed.ProducerModule.
var _ embed.ProducerModule = (*WinevtGenerator)(nil)

// mockWriter implements embed.LogConsumer for testing
type mockWriter struct {
	mu     sync.Mutex
	writes [][]byte
}

func newMockWriter() *mockWriter {
	return &mockWriter{
		writes: make([][]byte, 0),
	}
}

func (m *mockWriter) ConsumeLogs(_ context.Context, records []embed.LogRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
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

func TestNew(t *testing.T) {
	logger := zaptest.NewLogger(t)
	g, err := New(logger, 2, 50*time.Millisecond, newMockWriter(), embed.NopTelemetry())
	assert.NoError(t, err)
	assert.NotNil(t, g)

	_, err = New(logger, 2, 50*time.Millisecond, nil, embed.NopTelemetry())
	require.EqualError(t, err, "consumer cannot be nil")
}

func TestWinevtGenerator_GeneratesAndWrites(t *testing.T) {
	logger := zaptest.NewLogger(t)
	writer := newMockWriter()
	g, err := New(logger, 2, 20*time.Millisecond, writer, embed.NopTelemetry())
	require.NoError(t, err)

	err = g.Start(t.Context())
	require.NoError(t, err)

	// Poll until at least one emitted event contains an IP in both the rendered
	// message body and the EventData payload. Only the 4625 (logon failure)
	// template populates both fields; the other two templates the renderer can
	// pick produce neither match. Polling avoids the fixed-sleep flake where
	// random template selection happened to miss 4625 in a short window.
	require.Eventually(t, func() bool {
		for _, b := range writer.getWrites() {
			out := string(b)
			containsA := false
			containsB := false
			for _, ip := range templates.DefaultIPs {
				if strings.Contains(out, "Source Network Address:\t"+ip) {
					containsA = true
				}
				if strings.Contains(out, "<Data Name='IpAddress'>"+ip+"</Data>") {
					containsB = true
				}
			}
			if containsA && containsB {
				return true
			}
		}
		return false
	}, 30*time.Second, 20*time.Millisecond, "expected to find IP address in both message and EventData")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = g.Stop(ctx)
	require.NoError(t, err)
}

func TestRenderTemplate_RandomSelection(t *testing.T) {
	// Test that random template selection actually works by generating many templates
	// and verifying we get all template types
	exampleCount := 0
	serviceControlManagerCount := 0
	successfulLogonCount := 0

	// Generate 150 templates with random selection
	for range 150 {
		result, err := templates.RenderTemplate(templates.RenderOptions{})
		require.NoError(t, err)

		// Check which template was used by looking for unique identifiers
		if strings.Contains(result, "EventID>4625</EventID") {
			exampleCount++
		} else if strings.Contains(result, "Service Control Manager") {
			serviceControlManagerCount++
		} else if strings.Contains(result, "EventID>4624</EventID") {
			successfulLogonCount++
			// Verify hostname templating worked
			assert.Contains(t, result, "$", "expected hostname with trailing $ in SubjectUserName")
			assert.Contains(t, result, "Account Name:\t\t", "expected account name field")
		}
	}

	// We should have gotten all templates (with high probability)
	// If random selection wasn't working, we'd only get one type
	assert.Greater(t, exampleCount, 0, "expected to see example template at least once")
	assert.Greater(t, serviceControlManagerCount, 0, "expected to see service control manager template at least once")
	assert.Greater(t, successfulLogonCount, 0, "expected to see successful logon template at least once")

	// Log the distribution for debugging
	t.Logf("Template distribution: example=%d, service_control_manager=%d, successful_logon=%d", exampleCount, serviceControlManagerCount, successfulLogonCount)
}

func TestWinevtGenerator_SetCountTracker(t *testing.T) {
	logger := zaptest.NewLogger(t)
	gen, err := New(logger, 1, 50*time.Millisecond, newMockWriter(), embed.NopTelemetry())
	require.NoError(t, err)

	assert.Nil(t, gen.tracker, "tracker should be nil initially")

	tracker := count.NewTracker(10)
	gen.SetCountTracker(tracker)
	assert.Equal(t, tracker, gen.tracker)
}

func TestWinevtGenerator_CountLimited(t *testing.T) {
	logger := zaptest.NewLogger(t)
	writer := newMockWriter()

	gen, err := New(logger, 2, 10*time.Millisecond, writer, embed.NopTelemetry())
	require.NoError(t, err)

	tracker := count.NewTracker(5)
	gen.SetCountTracker(tracker)

	err = gen.Start(t.Context())
	require.NoError(t, err)

	select {
	case <-tracker.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("tracker should have been exhausted")
	}

	// After tracker exhaustion, no additional records should be produced.
	require.Never(t, func() bool {
		return len(writer.getWrites()) > 5
	}, 100*time.Millisecond, 10*time.Millisecond, "tracker should have halted further writes")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = gen.Stop(ctx)
	require.NoError(t, err)

	writes := writer.getWrites()
	assert.Equal(t, 5, len(writes), "Expected exactly 5 logs with count tracker")
}

func TestRenderTemplate_SuccessfulLogonHostname(t *testing.T) {
	// Test that the successful logon template properly templates hostnames
	result, err := templates.RenderTemplate(templates.RenderOptions{
		TemplateName: templates.SuccessfulLogonTemplateName,
		Hostnames:    []string{"test-host-123"},
	})
	require.NoError(t, err)

	// Verify hostname appears in uppercase with $ in SubjectUserName
	assert.Contains(t, result, "<Data Name='SubjectUserName'>TEST-HOST-123$</Data>")
	// Verify hostname appears in lowercase in Computer field
	assert.Contains(t, result, "<Computer>test-host-123</Computer>")
	// Verify hostname appears in message
	assert.Contains(t, result, "Account Name:\t\tTEST-HOST-123$")
}

// flakyWriter rejects its first failFirst writes, then accepts every one.
type flakyWriter struct {
	mockWriter
	failFirst int
	calls     int
}

func (f *flakyWriter) ConsumeLogs(ctx context.Context, records []embed.LogRecord) error {
	f.mu.Lock()
	f.calls++
	failed := f.calls <= f.failFirst
	f.mu.Unlock()
	if failed {
		return errors.New("destination unavailable")
	}
	return f.mockWriter.ConsumeLogs(ctx, records)
}

// TestWinevtGenerator_FailedWriteReleasesPermit pins that a rejected write
// gives its permit back, so the count ends on delivered records.
func TestWinevtGenerator_FailedWriteReleasesPermit(t *testing.T) {
	writer := &flakyWriter{failFirst: 2}
	gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, writer, embed.NopTelemetry())
	require.NoError(t, err)
	tracker := count.NewTracker(3)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(t.Context()))
	t.Cleanup(func() { _ = gen.Stop(context.Background()) })

	select {
	case <-tracker.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("count never completed")
	}
	assert.Len(t, writer.getWrites(), 3, "every counted record was delivered")
}

// TestWinevtGenerator_RefusedWorkerWakesOnReset pins that a worker refused a
// permit waits for the tracker, then generates again once Reset is called.
func TestWinevtGenerator_RefusedWorkerWakesOnReset(t *testing.T) {
	writer := &mockWriter{}
	gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, writer, embed.NopTelemetry())
	require.NoError(t, err)
	tracker := count.NewTracker(1)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(t.Context()))
	t.Cleanup(func() { _ = gen.Stop(context.Background()) })
	counttest.WakesOnReset(t, tracker, func() int { return len(writer.getWrites()) })
}

// TestWinevtGenerator_RefusedWorkerStops pins that a worker refused a permit
// stops when the generator stops.
func TestWinevtGenerator_RefusedWorkerStops(t *testing.T) {
	writer := &mockWriter{}
	gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, writer, embed.NopTelemetry())
	require.NoError(t, err)
	tracker := count.NewTracker(1)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(t.Context()))
	counttest.StopsWhileRefused(t, tracker, func() int { return len(writer.getWrites()) }, gen.Stop)
}

// TestWinevtGenerator_ChangesItsLoad pins that the workers and the rate change during a
// run, and that the count still ends exactly.
func TestWinevtGenerator_ChangesItsLoad(t *testing.T) {
	consumer := &mockWriter{}
	reader := sdkmetric.NewManualReader()
	tel := embed.TelemetrySettings{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))}
	gen, err := New(zaptest.NewLogger(t), 1, time.Hour, consumer, tel)
	require.NoError(t, err)
	active := func() int64 {
		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(context.Background(), &rm))
		for _, scope := range rm.ScopeMetrics {
			for _, m := range scope.Metrics {
				if m.Name == "blitz.generator.active_workers" {
					return m.Data.(metricdata.Gauge[int64]).DataPoints[0].Value
				}
			}
		}
		return -1
	}
	const want = 40
	tracker := count.NewTracker(want)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(context.Background()))
	require.EqualValues(t, 1, active())
	for i, workers := range []int{3, 1, 4} {
		require.NoError(t, gen.Load().Set(workers, time.Duration(1+i%2)*time.Millisecond))
		require.EqualValues(t, workers, active())
		require.Eventually(t, func() bool { return tracker.Emitted() >= int64(10*(i+1)) }, 30*time.Second, time.Millisecond)
	}
	require.Eventually(t, func() bool { return tracker.Emitted() >= want }, 30*time.Second, time.Millisecond)
	require.NoError(t, gen.Stop(context.Background()))
	require.Len(t, consumer.getWrites(), want)
	require.EqualValues(t, 0, active())
	require.EqualError(t, gen.Load().Set(1, time.Second), "the generator has stopped")
}

package config_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/observiq/blitz/config"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/telemetry"
)

// countingConsumer takes every signal, and counts records and calls by signal.
type countingConsumer struct {
	pause time.Duration
	err   error

	mu      sync.Mutex
	records map[string]int64
	calls   map[string]int64
}

func (c *countingConsumer) take(ctx context.Context, signal telemetry.Type, n int) error {
	if c.pause > 0 {
		pause := time.NewTimer(c.pause)
		defer pause.Stop()
		select {
		case <-pause.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.records == nil {
		c.records, c.calls = map[string]int64{}, map[string]int64{}
	}
	c.records[string(signal)] += int64(n)
	c.calls[string(signal)]++
	return c.err
}

func (c *countingConsumer) seen() (records, calls map[string]int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	records, calls = map[string]int64{}, map[string]int64{}
	for signal := range c.records {
		records[signal], calls[signal] = c.records[signal], c.calls[signal]
	}
	return records, calls
}

func (c *countingConsumer) ConsumeLogs(ctx context.Context, r []embed.LogRecord) error {
	return c.take(ctx, telemetry.Logs, len(r))
}

func (c *countingConsumer) ConsumeMetrics(ctx context.Context, r []embed.MetricPoint) error {
	return c.take(ctx, telemetry.Metrics, len(r))
}

func (c *countingConsumer) ConsumeTraces(ctx context.Context, r []embed.Span) error {
	return c.take(ctx, telemetry.Traces, len(r))
}

func (c *countingConsumer) ConsumeFlows(ctx context.Context, r []embed.FlowRecord) error {
	return c.take(ctx, telemetry.Flows, len(r))
}

// sums returns the values of a counter by the value of one of its attributes.
func sums(t *testing.T, reader sdkmetric.Reader, name, attribute string) map[string]int64 {
	t.Helper()
	var all metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &all))
	got := map[string]int64{}
	for _, scope := range all.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != name {
				continue
			}
			for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
				for _, kv := range p.Attributes.ToSlice() {
					if string(kv.Key) == attribute {
						got[kv.Value.AsString()] += p.Value
					}
				}
			}
		}
	}
	return got
}

var everySignal = []byte(`
generators:
  - {type: json, json: {workers: 4, rate: 1ms}}
  - {type: hostmetrics, hostmetrics: {rate: 1ms, os: linux}}
  - {type: traces, traces: {workers: 2, rate: 1ms}}
  - {type: flow, flow: {workers: 4, rate: 1ms}}
output: {type: nop}
`)

func hostOf(consumer *countingConsumer, reader sdkmetric.Reader) embed.Host {
	return embed.Host{
		Logs: consumer, Metrics: consumer, Traces: consumer, Flows: consumer,
		Telemetry: embed.TelemetrySettings{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))},
	}
}

func optsOf(host embed.Host) config.EmbedOpts {
	return config.EmbedOpts{
		LogConsumer: host.Logs, MetricConsumer: host.Metrics, TraceConsumer: host.Traces, FlowConsumer: host.Flows,
		Telemetry: host.Telemetry,
	}
}

func runEverySignal(t *testing.T, cfg embed.Config, host embed.Host, enough func() bool) {
	t.Helper()
	var err error
	cfg.Modules, err = config.LoadModules(everySignal, optsOf(host))
	require.NoError(t, err)
	runner, err := embed.New(cfg)
	require.NoError(t, err)
	require.NoError(t, runner.Start(t.Context(), host))
	require.Eventually(t, enough, 20*time.Second, 5*time.Millisecond)
	require.NoError(t, runner.Stop(t.Context()))
}

// TestLoadModulesFollowsTheBackpressureOfTheHost checks the books of the real generators: what
// they made has arrived, or is counted as dropped.
func TestLoadModulesFollowsTheBackpressureOfTheHost(t *testing.T) {
	for name, b := range map[string]embed.ConsumerBackpressure{
		"drop":   {Mode: embed.BackpressureDrop},
		"buffer": {Mode: embed.BackpressureBuffer, BufferSize: 16},
	} {
		t.Run(name, func(t *testing.T) {
			consumer, reader := &countingConsumer{pause: 2 * time.Millisecond}, sdkmetric.NewManualReader()
			host := hostOf(consumer, reader)
			cfg := embed.Config{Logs: b, Metrics: b, Traces: b, Flows: b}
			require.NoError(t, cfg.Wire(&host))
			runEverySignal(t, cfg, host, func() bool {
				_, calls := consumer.seen()
				dropped := sums(t, reader, "blitz.embed.records_dropped", "telemetry_type")
				for _, signal := range []string{"logs", "metrics", "traces", "flows"} {
					if calls[signal] < 20 || name == "drop" && dropped[signal] == 0 {
						return false
					}
				}
				return true
			})
			records, _ := consumer.seen()
			dropped := sums(t, reader, "blitz.embed.records_dropped", "telemetry_type")
			made := sums(t, reader, "blitz.generator.entries", "generator_type")
			for signal, generator := range map[string]string{"logs": "json", "metrics": "hostmetrics", "traces": "traces", "flows": "flow"} {
				require.Equal(t, made[generator], records[signal]+dropped[signal], signal)
			}
			if name == "buffer" {
				require.Empty(t, dropped)
			}
			require.Empty(t, sums(t, reader, "blitz.generator.write_errors", "generator_type"))
		})
	}
}

// TestLoadModulesCountsConsumerErrors: a host that wires nothing has the counter too.
func TestLoadModulesCountsConsumerErrors(t *testing.T) {
	consumer, reader := &countingConsumer{err: errors.New("refused")}, sdkmetric.NewManualReader()
	runEverySignal(t, embed.Config{}, hostOf(consumer, reader), func() bool {
		_, calls := consumer.seen()
		return len(calls) == 4
	})
	_, calls := consumer.seen()
	require.Equal(t, calls, sums(t, reader, "blitz.embed.consumer_errors", "telemetry_type"))
}

// TestAGeneratorDeliversItsCountToASlowHost runs a real generator with a finite count.
func TestAGeneratorDeliversItsCountToASlowHost(t *testing.T) {
	for name, b := range map[string]embed.ConsumerBackpressure{
		"drop":   {Mode: embed.BackpressureDrop},
		"buffer": {Mode: embed.BackpressureBuffer, BufferSize: 16},
	} {
		t.Run(name, func(t *testing.T) {
			consumer := &countingConsumer{pause: time.Millisecond}
			host := embed.Host{Logs: consumer}
			cfg := embed.Config{Logs: b}
			require.NoError(t, cfg.Wire(&host))
			var err error
			cfg.Modules, err = config.LoadModules([]byte("generator: {type: json, json: {workers: 4, rate: 1ms}}\noutput: {type: nop}\n"), optsOf(host))
			require.NoError(t, err)
			tracker := count.NewTracker(100)
			cfg.Modules[0].(interface{ SetCountTracker(*count.Tracker) }).SetCountTracker(tracker)
			runner, err := embed.New(cfg)
			require.NoError(t, err)
			require.NoError(t, runner.Start(t.Context(), host))
			select {
			case <-tracker.Done():
			case <-time.After(20 * time.Second):
				require.FailNow(t, "the count is not reached")
			}
			require.NoError(t, runner.Stop(t.Context()))
			records, _ := consumer.seen()
			require.Equal(t, map[string]int64{"logs": 100}, records)
			require.EqualValues(t, 100, tracker.Emitted())
		})
	}
}

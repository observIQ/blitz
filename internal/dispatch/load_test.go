package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/generator/pacing"
)

// oneWorker are the generators that describe one machine in one stream.
var oneWorker = map[config.GeneratorType]string{
	config.GeneratorTypeHostMetrics: "the number of workers cannot change, because a simulated host has one",
	config.GeneratorTypeHardware:    "the number of workers cannot change, because a machine has one that reads its sensors",
}

// TestEveryGeneratorChangesItsLoad pins for each type that the rate and the workers
// change during a run, that the count still ends exactly, and that the metric tells
// how many workers there are.
func TestEveryGeneratorChangesItsLoad(t *testing.T) {
	source := filepath.Join(t.TempDir(), "in.log")
	require.NoError(t, os.WriteFile(source, []byte("a\nb\nc\n"), 0o600))
	hardware := config.Generator{Type: config.GeneratorTypeHardware}
	env := hookEnv(t, hardware)

	for _, typ := range append([]config.GeneratorType{config.GeneratorTypeHardware}, countTypes...) {
		t.Run(string(typ), func(t *testing.T) {
			genCfg := fastDefaults(t)
			genCfg.Type, genCfg.Filegen.Source = typ, source
			hour := time.Hour
			setRate(&genCfg, hour)

			reader := sdkmetric.NewManualReader()
			tel := embed.TelemetrySettings{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))}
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
			c := &flakyConsumer{failFirst: 3}
			consumers := EmbedConsumers{LogConsumer: c, MetricConsumer: c, TraceConsumer: c, FlowConsumer: c}
			mod, err := ForEmbedAt(zap.NewNop(), genCfg, 0, consumers, nil, env, nil, tel)
			require.NoError(t, err)
			load := mod.(interface{ Load() *pacing.Load }).Load()
			const want = 60
			tracker := count.NewTracker(want)
			mod.(interface{ SetCountTracker(*count.Tracker) }).SetCountTracker(tracker)
			require.NoError(t, mod.Start(context.Background()))
			require.EqualValues(t, 1, active())

			workers := []int{3, 1, 4, 2}
			if why, fixed := oneWorker[typ]; fixed {
				require.EqualError(t, load.Set(2, hour), why)
				workers = []int{1}
			}
			reached := func(n int64) {
				t.Helper()
				require.Eventually(t, func() bool { return tracker.Emitted() >= n }, 30*time.Second, time.Millisecond)
			}
			for i, n := range workers {
				require.NoError(t, load.Set(n, time.Duration(1+i%2)*time.Millisecond))
				require.EqualValues(t, n, active())
				reached(int64(10 * (i + 1)))
			}
			reached(want)
			require.Never(t, func() bool { return tracker.Emitted() > want }, 20*time.Millisecond, time.Millisecond)

			// Also while every worker waits for more permits.
			if len(workers) > 1 {
				require.NoError(t, load.Set(5, time.Millisecond))
			}
			tracker.Reset()
			reached(want)
			require.NoError(t, mod.Stop(context.Background()))
			require.EqualValues(t, 0, active())
			require.EqualError(t, load.Set(1, time.Second), "the generator has stopped")
		})
	}
}

// setRate sets the rate of the generator's own type.
func setRate(g *config.Generator, rate time.Duration) {
	for _, r := range []*time.Duration{
		&g.JSON.Rate, &g.PaloAlto.Rate, &g.Apache.Rate, &g.ApacheCombined.Rate, &g.ApacheError.Rate, &g.Nginx.Rate,
		&g.Postgres.Rate, &g.Kubernetes.Rate, &g.Filegen.Rate, &g.Okta.Rate, &g.HostMetrics.Rate, &g.Hardware.Rate,
		&g.Traces.Rate, &g.Wel.Rate, &g.FIX.Rate, &g.Flow.Rate, &g.F5.Rate,
	} {
		*r = rate
	}
}

// TestReplayHasOneWorker pins that a replay takes another rate, but no second worker.
func TestReplayHasOneWorker(t *testing.T) {
	source := filepath.Join(t.TempDir(), "in.log")
	require.NoError(t, os.WriteFile(source, []byte("a\nb\nc\n"), 0o600))
	genCfg := fastDefaults(t)
	genCfg.Type, genCfg.Filegen.Source, genCfg.Filegen.Mode, genCfg.Filegen.Rate = config.GeneratorTypeFile, source, config.FileModeReplay, time.Hour
	c := &flakyConsumer{}
	mod, err := ForEmbed(zap.NewNop(), genCfg, EmbedConsumers{LogConsumer: c}, nil, nil, embed.TelemetrySettings{})
	require.NoError(t, err)
	require.NoError(t, mod.Start(context.Background()))
	t.Cleanup(func() { _ = mod.Stop(context.Background()) })
	load := mod.(interface{ Load() *pacing.Load }).Load()
	require.EqualError(t, load.Set(2, time.Millisecond), "the number of workers cannot change, because a replay sends its lines in order")
	require.NoError(t, load.Set(1, time.Millisecond))
	require.Eventually(t, func() bool { return c.delivered.Load() == 3 }, 10*time.Second, time.Millisecond)
}

// TestARunningWorkerTakesAnotherRate pins that a change reaches a worker that waits for
// its next record. A change right after the start can come before the worker does, which
// then begins with the new rate and shows nothing.
func TestARunningWorkerTakesAnotherRate(t *testing.T) {
	source := filepath.Join(t.TempDir(), "in.log")
	require.NoError(t, os.WriteFile(source, []byte(strings.Repeat("a\n", 200_000)), 0o600))
	env := hookEnv(t, config.Generator{Type: config.GeneratorTypeHardware})
	replay := func(g *config.Generator) { g.Type, g.Filegen.Mode = config.GeneratorTypeFile, config.FileModeReplay }
	cases := map[string]func(*config.Generator){"filegen replay": replay}
	for _, typ := range append([]config.GeneratorType{config.GeneratorTypeHardware}, countTypes...) {
		cases[string(typ)] = func(g *config.Generator) { g.Type = typ }
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			genCfg := fastDefaults(t) // a record each millisecond
			genCfg.Filegen.Source = source
			setRate(&genCfg, time.Millisecond)
			change(&genCfg)
			c := &flakyConsumer{}
			mod, err := ForEmbedAt(zap.NewNop(), genCfg, 0, EmbedConsumers{LogConsumer: c, MetricConsumer: c, TraceConsumer: c, FlowConsumer: c}, nil, env, nil, embed.TelemetrySettings{})
			require.NoError(t, err)
			require.NoError(t, mod.Start(context.Background()))
			t.Cleanup(func() { _ = mod.Stop(context.Background()) })
			load := mod.(interface{ Load() *pacing.Load }).Load()
			workers, _ := load.Get()
			require.Eventually(t, func() bool { return c.delivered.Load() > 0 }, 30*time.Second, time.Millisecond, "it runs")

			require.NoError(t, load.Set(workers, time.Hour))
			last, since := c.delivered.Load(), time.Now()
			require.Eventually(t, func() bool {
				if n := c.delivered.Load(); n != last {
					last, since = n, time.Now()
				}
				return time.Since(since) > 300*time.Millisecond
			}, 10*time.Second, time.Millisecond, "it has to wait for an hour")

			require.NoError(t, load.Set(workers, time.Millisecond))
			require.Eventually(t, func() bool { return c.delivered.Load() > last }, 30*time.Second, time.Millisecond, "the wait has to end")
		})
	}
}

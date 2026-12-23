package routing

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	jsongen "github.com/observiq/blitz/generator/json"
	"github.com/observiq/blitz/internal/generator/logtypes"
	"github.com/observiq/blitz/internal/pluginhost"
	"github.com/observiq/blitz/internal/recordwire"
	"github.com/observiq/blitz/internal/service"
	"github.com/observiq/blitz/output"
	"github.com/observiq/blitz/output/file"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/telemetry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// launch starts real plugin processes, which end with the test.
func launch(t *testing.T, o *observed, dir string, names ...string) []PluginProducer {
	t.Helper()
	host, err := pluginhost.New(pluginhost.Options{
		Logger: o.Logger, MeterProvider: o.MeterProvider,
		Restart: pluginhost.RestartPolicy{InitialDelay: moment, MaxDelay: moment},
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, host.Stop(context.Background())) })
	self, err := os.Executable()
	require.NoError(t, err)
	var plugins []PluginProducer
	for _, name := range names {
		p, err := host.Launch(context.Background(), pluginhost.Spec{Path: self, Env: []string{
			envPlugin + "=" + name, envDir + "=" + dir, "GORACE=atexit_sleep_ms=0",
		}})
		require.NoError(t, err)
		require.NoError(t, p.Run(context.Background(), &pluginv1.InitializeRequest{}))
		plugins = append(plugins, PluginProducer{Plugin: p, Rate: 5 * moment})
	}
	return plugins
}

func startModule(t *testing.T, opts Options) *Producers {
	t.Helper()
	m, err := NewProducers(opts)
	require.NoError(t, err)
	require.NoError(t, m.Start(context.Background()))
	t.Cleanup(func() { assert.NoError(t, m.Stop(context.Background())) })
	return m
}

// TestEverySignalOfAPlugin routes a plugin's records by type to native consumers
// and to one that takes a type of its own, and drops the type it did not declare.
func TestEverySignalOfAPlugin(t *testing.T) {
	o, c := observe(), &collector{}
	pumps := &sink{urls: []string{pumpURL, alarmURL}}
	m := startModule(t, Options{
		Plugins: launch(t, o, "", "mixed", "idle"), Native: c.native(), Consumers: []Consumer{pumps}, Telemetry: o.TelemetrySettings,
	})
	assert.Len(t, m.producers, 1, "the other plugin makes no records")
	eventually(t, "three ticks", func() bool { return len(pumps.records()) >= 3 })
	// The drops of a tick count after its records have arrived.
	eventually(t, "three drops", func() bool {
		return o.counter(t, "blitz.routing.records_dropped", "mixed", "undeclared") >= 3
	})

	assert.Equal(t, []string{"0", "1", "2"}, payloads(pumps.records())[:3], "the bytes are the plugin's")
	for _, rec := range pumps.records() {
		assert.Equal(t, pumpURL, rec.GetPayload().GetTypeUrl())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	assert.Equal(t, "tick 1 line 0", c.logs[1].Message)
	assert.Equal(t, 1.0, *c.metrics[1].DoubleValue)
	assert.WithinDuration(t, time.Now(), c.metrics[1].Metadata.Timestamp, patience)
	assert.Equal(t, "tick", c.spans[1].Name)
	assert.EqualValues(t, 1, c.flows[1].Packets)
	assert.Equal(t, 1, o.logs.FilterField(zap.String("type_url", alarmURL)).Len())
}

// TestDeclaredTypesWithoutAConsumer pins what is said at the start.
func TestDeclaredTypesWithoutAConsumer(t *testing.T) {
	o := observe()
	c := &collector{}
	m := startModule(t, Options{Plugins: launch(t, o, "", "mixed"), Native: Native{Logs: c}, Telemetry: o.TelemetrySettings})
	assert.Equal(t, []UnconsumedType{
		{"mixed", pumpURL}, {"mixed", recordwire.FlowsURL}, {"mixed", recordwire.MetricsURL}, {"mixed", recordwire.TracesURL},
	}, m.Unconsumed())
	assert.Equal(t, 4, o.logs.FilterMessageSnippet("no output takes").Len())
	assert.Equal(t, []telemetry.Type{telemetry.Logs, telemetry.Metrics, telemetry.Traces, telemetry.Flows}, m.Signals())
	eventually(t, "a log", func() bool { return len(c.messages()) > 0 })
}

// TestCheckCount pins when a run with a count is refused: when nothing can use the
// count up, and only then.
func TestCheckCount(t *testing.T) {
	o := observe()
	plugins := launch(t, o, "", "mixed", "logs")
	module := func(counted bool, native Native, plugins ...PluginProducer) *Producers {
		m, err := NewProducers(Options{Plugins: plugins, Native: native, Telemetry: o.TelemetrySettings})
		require.NoError(t, err)
		if counted {
			m.SetCountTracker(count.NewTracker(1))
		}
		return m
	}
	c := &collector{}
	nobody, flows := Native{}, Native{Flows: c}

	err := module(true, nobody, plugins...).CheckCount(false)
	require.ErrorContains(t, err, `plugin "mixed" makes `+pumpURL)
	require.ErrorContains(t, err, `plugin "logs" makes `+recordwire.LogsURL)

	assert.NoError(t, module(true, nobody, plugins...).CheckCount(true), "a generator reaches the count")
	assert.NoError(t, module(true, flows, plugins...).CheckCount(false), "one type is enough")
	assert.Error(t, module(true, flows, plugins[1]).CheckCount(false))
	assert.NoError(t, module(false, nobody, plugins...).CheckCount(false), "there is no count")
	assert.NoError(t, module(true, nobody).CheckCount(false), "no plugin is to blame")
}

// TestFiniteRun has a plugin share a count with a native generator, in a service
// with a real output, as blitz runs them.
func TestFiniteRun(t *testing.T) {
	for name, outputs := range map[string]int{"one output": 1, "fan-out": 2} {
		t.Run(name, func(t *testing.T) {
			o, dir := observe(), t.TempDir()
			var children []output.FanOutChild
			var paths []string
			for i := range outputs {
				path := filepath.Join(dir, string(rune('a'+i))+".log")
				out, err := file.New(o.Logger, path, 1, file.RotationOptions{}, o.TelemetrySettings)
				require.NoError(t, err)
				children, paths = append(children, output.FanOutChild{Type: "file", Output: out}), append(paths, path)
			}
			var out output.Output = children[0].Output
			native := Native{}
			if outputs > 1 {
				fan, err := output.NewMultiOutput(o.Logger, o.TelemetrySettings, children...)
				require.NoError(t, err)
				out, native.Logs = fan, fan
			} else {
				native.Logs = output.WriterAsLogConsumer(out.(output.LogWriter), o.TelemetrySettings)
			}
			producers, err := NewProducers(Options{Plugins: launch(t, o, "", "logs"), Native: native, Telemetry: o.TelemetrySettings})
			require.NoError(t, err)
			generator, err := jsongen.New(o.Logger, 2, moment, logtypes.LogTypeDefault, native.Logs, o.TelemetrySettings)
			require.NoError(t, err)

			const want = 200
			tracker := count.NewTracker(want)
			producers.SetCountTracker(tracker)
			generator.SetCountTracker(tracker)
			svc, err := service.New(o.Logger, []embed.ProducerModule{generator, producers}, out, o.TelemetrySettings)
			require.NoError(t, err)
			require.NoError(t, svc.Start())
			finished(t, tracker)
			require.NoError(t, svc.Stop())

			assert.EqualValues(t, want, tracker.Emitted())
			for _, path := range paths {
				data, err := os.ReadFile(path)
				require.NoError(t, err)
				lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
				assert.Len(t, lines, want)
				plugin := 0
				for _, line := range lines {
					if strings.HasPrefix(line, "tick ") {
						plugin++
					}
				}
				assert.Positive(t, plugin)
				assert.Less(t, plugin, want, "both made records")
			}
		})
	}
}

// TestCrash pins that the records before a crash count, that the next tick comes
// after the restart, and that another plugin does not notice.
func TestCrash(t *testing.T) {
	o, c, dir := observe(), &collector{}, t.TempDir()
	plugins := launch(t, o, dir, "crashes", "dies", "logs")
	startModule(t, Options{Plugins: plugins, Native: c.native(), Telemetry: o.TelemetrySettings})
	has := func(line string) func() bool {
		return func() bool {
			for _, m := range c.messages() {
				if m == line {
					return true
				}
			}
			return false
		}
	}
	eventually(t, "the third tick", func() bool { return strings.Count(strings.Join(c.messages(), "\n"), "tick 2 line 0") == 2 })
	require.NoError(t, os.WriteFile(filepath.Join(dir, "crash"), nil, 0o600))
	eventually(t, "the restart", func() bool { return plugins[0].Plugin.Status().Restarts == 1 })
	next := 3
	eventually(t, "ticks after the restart", func() bool {
		all := strings.Join(c.messages(), "\n")
		for next = 3; strings.Contains(all, fmt.Sprintf("tick %d line 0", next)); next++ {
			if strings.Count(all, fmt.Sprintf("tick %d line 0", next)) == 2 {
				return true
			}
		}
		return false
	})
	// Blitz can ask a process that is gone before it knows that. Such a tick has failed, as
	// the one of the crash, and no other is left out.
	assert.EqualValues(t, next-2, o.counter(t, "blitz.plugin.ticks", "crashes", "failed"))

	eventually(t, "the end of the other plugin", func() bool { return plugins[1].Plugin.Status().State == pluginhost.StateFailed })
	eventually(t, "a word about it", func() bool { return o.logs.FilterMessageSnippet("no more records").Len() == 1 })
	after := len(c.messages())
	eventually(t, "more records", func() bool { return len(c.messages()) > after+20 })
	assert.True(t, has("tick 0 line 4")())
}

// TestStopDuringAnEndlessTick stops while a plugin sends more than the consumer
// takes, and the plugin has to survive it.
func TestStopDuringAnEndlessTick(t *testing.T) {
	o := observe()
	c := &collector{fail: func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }}
	plugins := launch(t, o, "", "endless")
	m := startModule(t, Options{Plugins: plugins, Native: Native{Logs: c}, Telemetry: o.TelemetrySettings})
	eventually(t, "records", func() bool { return o.counter(t, "blitz.routing.records", "endless") > 0 })
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	require.NoError(t, m.Stop(ctx))
	assert.Equal(t, pluginhost.StateRunning, plugins[0].Plugin.Status().State)
}

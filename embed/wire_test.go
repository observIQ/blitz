package embed_test

import (
	"context"
	"errors"
	"maps"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/resource"
	"github.com/observiq/blitz/telemetry"
)

// received is a consumer of all four signals. It keeps the resource of each record.
type received struct {
	err error

	mu        sync.Mutex
	ctx       context.Context
	resources []map[string]any
	names     []string
}

func (r *received) add(ctx context.Context, name string, resource map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ctx = ctx
	r.names = append(r.names, name)
	r.resources = append(r.resources, resource)
}

func (r *received) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.resources)
}

func (r *received) ConsumeLogs(ctx context.Context, records []embed.LogRecord) error {
	for _, rec := range records {
		r.add(ctx, rec.Message, rec.Metadata.Resource)
	}
	return r.err
}

func (r *received) ConsumeMetrics(ctx context.Context, points []embed.MetricPoint) error {
	for _, p := range points {
		r.add(ctx, p.Name, p.Metadata.Resource)
	}
	return r.err
}

func (r *received) ConsumeTraces(ctx context.Context, spans []embed.Span) error {
	for _, s := range spans {
		r.add(ctx, s.Name, s.Metadata.Resource)
	}
	return r.err
}

func (r *received) ConsumeFlows(ctx context.Context, records []embed.FlowRecord) error {
	for _, rec := range records {
		r.add(ctx, rec.SrcIP.String(), rec.Metadata.Resource)
	}
	return r.err
}

// wireSignal hides which of the four signals a test is about.
type wireSignal struct {
	signal  telemetry.Type
	connect func(*embed.Host, *received)
	// send sends one batch with a record for each resource. It returns the resources
	// that the batch has afterwards.
	send func(context.Context, embed.Host, ...map[string]any) ([]map[string]any, error)
}

var wireSignals = []wireSignal{
	{
		telemetry.Logs,
		func(h *embed.Host, r *received) { h.Logs = r },
		func(ctx context.Context, h embed.Host, resources ...map[string]any) ([]map[string]any, error) {
			batch := make([]embed.LogRecord, len(resources))
			for i, r := range resources {
				batch[i] = embed.LogRecord{Message: "a name", Metadata: embed.LogRecordMetadata{Resource: r}}
			}
			err := h.Logs.ConsumeLogs(ctx, batch)
			after := make([]map[string]any, len(batch))
			for i := range batch {
				after[i] = batch[i].Metadata.Resource
			}
			return after, err
		},
	},
	{
		telemetry.Metrics,
		func(h *embed.Host, r *received) { h.Metrics = r },
		func(ctx context.Context, h embed.Host, resources ...map[string]any) ([]map[string]any, error) {
			batch := make([]embed.MetricPoint, len(resources))
			for i, r := range resources {
				batch[i] = embed.MetricPoint{Name: "a name", Metadata: embed.MetricPointMetadata{Resource: r}}
			}
			err := h.Metrics.ConsumeMetrics(ctx, batch)
			after := make([]map[string]any, len(batch))
			for i := range batch {
				after[i] = batch[i].Metadata.Resource
			}
			return after, err
		},
	},
	{
		telemetry.Traces,
		func(h *embed.Host, r *received) { h.Traces = r },
		func(ctx context.Context, h embed.Host, resources ...map[string]any) ([]map[string]any, error) {
			batch := make([]embed.Span, len(resources))
			for i, r := range resources {
				batch[i] = embed.Span{Name: "a name", Metadata: embed.SpanMetadata{Resource: r}}
			}
			err := h.Traces.ConsumeTraces(ctx, batch)
			after := make([]map[string]any, len(batch))
			for i := range batch {
				after[i] = batch[i].Metadata.Resource
			}
			return after, err
		},
	},
	{
		telemetry.Flows,
		func(h *embed.Host, r *received) { h.Flows = r },
		func(ctx context.Context, h embed.Host, resources ...map[string]any) ([]map[string]any, error) {
			batch := make([]embed.FlowRecord, len(resources))
			for i, r := range resources {
				batch[i] = embed.FlowRecord{SrcIP: []byte("a name"), Metadata: embed.FlowRecordMetadata{Resource: r}}
			}
			err := h.Flows.ConsumeFlows(ctx, batch)
			after := make([]map[string]any, len(batch))
			for i := range batch {
				after[i] = batch[i].Metadata.Resource
			}
			return after, err
		},
	},
}

func forEachSignal(t *testing.T, test func(t *testing.T, s wireSignal)) {
	for _, s := range wireSignals {
		t.Run(string(s.signal), func(t *testing.T) { test(t, s) })
	}
}

// yields is a module that does nothing but name its signals.
type yields struct {
	embed.ProducerMarker
	signals []telemetry.Type
	started int
	err     error
}

func (*yields) Name() string { return "idle" }
func (y *yields) Start(context.Context) error {
	y.started++
	return y.err
}
func (*yields) Stop(context.Context) error             { return nil }
func (y *yields) SupportedTelemetry() []telemetry.Type { return y.signals }

func runnerOf(t *testing.T, signals ...telemetry.Type) (embed.Runner, *yields) {
	t.Helper()
	module := &yields{signals: signals}
	runner, err := embed.New(embed.Config{Modules: []embed.ProducerModule{module}})
	require.NoError(t, err)
	return runner, module
}

func startAndStop(t *testing.T, host embed.Host, signals ...telemetry.Type) error {
	t.Helper()
	runner, module := runnerOf(t, signals...)
	err := runner.Start(context.Background(), host)
	if err != nil {
		require.Zero(t, module.started, "no module may run after an error")
		return err
	}
	return runner.Stop(context.Background())
}

func TestWireAddsTheResource(t *testing.T) {
	forEachSignal(t, func(t *testing.T, s wireSignal) {
		got := &received{}
		host := embed.Host{Resource: map[string]any{"deployment.id": "d-1", "host.name": "host"}}
		s.connect(&host, got)
		require.NoError(t, embed.Config{}.Wire(&host))

		// The generators share such maps.
		shared := resource.NewStaticResources(map[string]any{"host.name": "generator", "os.type": "linux"}).Record()
		own := map[string]any{"deployment.id": nil}
		sent := []map[string]any{shared, shared, nil, own, {}}
		_, err := s.send(context.Background(), host, sent...)
		require.NoError(t, err)

		merged := map[string]any{"deployment.id": "d-1", "host.name": "generator", "os.type": "linux"}
		all := map[string]any{"deployment.id": "d-1", "host.name": "host"}
		require.Equal(t, []map[string]any{
			merged, merged, all,
			{"deployment.id": nil, "host.name": "host"}, // the key counts, not the value
			all,
		}, got.resources)
		require.NotContains(t, got.names, "")
	})
}

func TestWireLeavesWhatTheModuleSent(t *testing.T) {
	forEachSignal(t, func(t *testing.T, s wireSignal) {
		refused := errors.New("refused")
		got := &received{err: refused}
		host := embed.Host{Resource: map[string]any{"deployment.id": "d-1"}}
		s.connect(&host, got)
		require.NoError(t, embed.Config{}.Wire(&host))

		type key struct{}
		ctx := context.WithValue(context.Background(), key{}, "permit")
		sent := map[string]any{"host.name": "generator"}
		after, err := s.send(ctx, host, sent, nil)

		require.True(t, err == refused, "the error of the consumer comes back as it is") //nolint:errorlint
		require.True(t, got.ctx == ctx, "the consumer gets the context of the module")
		require.Equal(t, []map[string]any{{"deployment.id": "d-1", "host.name": "generator"}, {"deployment.id": "d-1"}}, got.resources)
		require.Equal(t, map[string]any{"host.name": "generator"}, sent)
		require.Equal(t, []map[string]any{sent, nil}, after, "the slice of the module")
	})
}

// A consumer may write to the resource of a record whose map no other record has.
func TestWireSharesOnlyWhatTheModuleShared(t *testing.T) {
	got := &received{}
	host := embed.Host{Logs: got, Resource: map[string]any{"deployment.id": "d-1"}}
	require.NoError(t, embed.Config{}.Wire(&host))
	for range 2 {
		_, err := wireSignals[0].send(context.Background(), host, nil, nil, map[string]any{}, map[string]any{})
		require.NoError(t, err)
	}
	for i, r := range got.resources {
		require.Equal(t, map[string]any{"deployment.id": "d-1"}, r, "record %d", i)
		r["seen"] = i
		r["deployment.id"] = "other"
	}
	require.Equal(t, "d-1", host.Resource["deployment.id"])
}

func TestWireCopiesTheResource(t *testing.T) {
	forEachSignal(t, func(t *testing.T, s wireSignal) {
		build := func() map[string]any {
			return map[string]any{
				"deployment.id": "d-1",
				"zones":         []string{"a", "b"},
				"mixed":         []any{1, []string{"x"}, nil},
				"labels":        map[string]any{"team": "red", "tags": []int{1}},
				"no list":       []string(nil),
				"no map":        map[string]string(nil),
				"nothing":       nil,
			}
		}
		mine := build()
		got := &received{}
		host := embed.Host{Resource: mine}
		s.connect(&host, got)
		require.NoError(t, embed.Config{}.Wire(&host))

		mine["zones"].([]string)[0] = "changed"
		mine["mixed"].([]any)[1].([]string)[0] = "changed"
		mine["labels"].(map[string]any)["team"] = "changed"
		mine["labels"].(map[string]any)["tags"].([]int)[0] = 2
		mine["deployment.id"] = "changed"
		mine["new"] = "changed"
		_, err := s.send(context.Background(), host, nil)
		require.NoError(t, err)
		require.Equal(t, []map[string]any{build()}, got.resources)

		// The program's change has not reached the Host either, so Start accepts it.
		require.Equal(t, build(), host.Resource)
		require.NoError(t, startAndStop(t, host, s.signal))

		// A change to the map of the Host does not reach records, but Start sees it.
		host.Resource["zones"].([]string)[0] = "changed"
		_, err = s.send(context.Background(), host, nil)
		require.NoError(t, err)
		require.Equal(t, build(), got.resources[1])
		require.ErrorContains(t, startAndStop(t, host, s.signal), "Config.Wire")
	})
}

func TestWireWithoutResourceAddsNothing(t *testing.T) {
	for name, attrs := range map[string]map[string]any{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			got := &received{}
			host := embed.Host{Logs: got, Metrics: got, Traces: got, Flows: got, Resource: attrs}
			require.NoError(t, startAndStop(t, host, telemetry.Logs))
			require.NoError(t, embed.Config{}.Wire(&host))
			require.Equal(t, attrs, host.Resource)
			own := map[string]any{"host.name": "generator"}
			for _, s := range wireSignals {
				_, err := s.send(context.Background(), host, nil, own)
				require.NoError(t, err)
			}
			require.Len(t, got.resources, 2*len(wireSignals))
			for i := 0; i < len(got.resources); i += 2 {
				require.Nil(t, got.resources[i])
				require.Equal(t, own, got.resources[i+1])
			}
			require.NoError(t, startAndStop(t, host, telemetry.Logs))
			require.NoError(t, startAndStop(t, embed.Host{Resource: attrs}, telemetry.Logs))

			// The consumers do not get attributes that come later.
			host.Resource = map[string]any{"deployment.id": "d-1"}
			require.ErrorContains(t, embed.Config{}.Wire(&host), "original consumer")
			require.ErrorContains(t, startAndStop(t, host, telemetry.Logs), "Config.Wire")
		})
	}
}

// TestWireAddsTheResourceWithBackpressure pins that the attributes do not depend on the
// setting, and that an error about them does not use up the consumers.
func TestWireAddsTheResourceWithBackpressure(t *testing.T) {
	for name, setting := range map[string]embed.ConsumerBackpressure{"drop": drop, "buffer": buffer(2)} {
		t.Run(name, func(t *testing.T) {
			forEachSignal(t, func(t *testing.T, s wireSignal) {
				got := &received{}
				host := embed.Host{Resource: map[string]any{"deployment.id": "d-1", "host.name": "host"}}
				s.connect(&host, got)
				cfg := embed.Config{Modules: []embed.ProducerModule{&yields{signals: []telemetry.Type{s.signal}}}}
				for _, other := range signals {
					if other.telemetry == s.signal {
						other.set(&cfg, setting)
					}
				}
				require.NoError(t, cfg.Wire(&host))
				runner, err := embed.New(cfg)
				require.NoError(t, err)

				changed := host
				changed.Resource = map[string]any{"deployment.id": "d-2"}
				require.ErrorContains(t, runner.Start(context.Background(), changed), "Config.Wire")
				require.NoError(t, runner.Start(context.Background(), host))

				own := map[string]any{"host.name": "generator"}
				after, err := s.send(context.Background(), host, nil, own)
				require.NoError(t, err)
				require.NoError(t, runner.Stop(context.Background()))
				require.Equal(t, []map[string]any{nil, own}, after, "the batch of the module stays")
				require.Equal(t, []map[string]any{
					{"deployment.id": "d-1", "host.name": "host"},
					{"deployment.id": "d-1", "host.name": "generator"},
				}, got.resources)
			})
		})
	}
}

func TestWireWithSomeConsumers(t *testing.T) {
	forEachSignal(t, func(t *testing.T, s wireSignal) {
		host := embed.Host{Resource: map[string]any{"deployment.id": "d-1"}}
		s.connect(&host, &received{})
		require.NoError(t, embed.Config{}.Wire(&host))
		present := 0
		for _, has := range []bool{host.Logs != nil, host.Metrics != nil, host.Traces != nil, host.Flows != nil} {
			if has {
				present++
			}
		}
		require.Equal(t, 1, present, "Wire adds no consumer")
		require.NoError(t, startAndStop(t, host, s.signal))

		// The module can only have a consumer that is not from the Host.
		for _, other := range wireSignals {
			if other.signal != s.signal {
				err := startAndStop(t, host, s.signal, other.signal)
				require.ErrorContains(t, err, "idle")
				require.ErrorContains(t, err, string(other.signal))
			}
		}
	})
}

func TestAResourceWithoutConsumersIsAnError(t *testing.T) {
	host := embed.Host{Resource: map[string]any{"deployment.id": "d-1"}}
	require.ErrorContains(t, embed.Config{}.Wire(&host), "no consumer")
	// Also for a module that does not say what it yields.
	require.ErrorContains(t, startAndStop(t, host), "no consumer")
}

func TestAResourceWithoutWireIsAnError(t *testing.T) {
	forEachSignal(t, func(t *testing.T, s wireSignal) {
		c := &received{}
		host := embed.Host{Resource: map[string]any{"deployment.id": "d-1"}}
		s.connect(&host, c)
		runner, module := runnerOf(t, s.signal)
		err := runner.Start(context.Background(), host)
		require.ErrorContains(t, err, "Config.Wire")
		require.ErrorContains(t, err, string(s.signal))
		require.Zero(t, module.started)

		require.NoError(t, embed.Config{}.Wire(&host))
		require.NoError(t, runner.Start(context.Background(), host), "the runner is still usable")
		require.NoError(t, runner.Stop(context.Background()))

		// One consumer that did not come from Wire is enough.
		s.connect(&host, c)
		require.ErrorContains(t, startAndStop(t, host, s.signal), string(s.signal))
	})
}

func TestWireTwice(t *testing.T) {
	forEachSignal(t, func(t *testing.T, s wireSignal) {
		got := &received{}
		host := embed.Host{Resource: map[string]any{"deployment.id": "d-1", "zones": []string{"a"}}}
		s.connect(&host, got)
		require.NoError(t, embed.Config{}.Wire(&host))
		first := host
		require.NoError(t, embed.Config{}.Wire(&host))
		require.True(t, first.Logs == host.Logs && first.Metrics == host.Metrics &&
			first.Traces == host.Traces && first.Flows == host.Flows, "the consumers stay")

		// A consumer that came later is wired, and the others stay.
		late := &received{}
		for _, other := range wireSignals {
			if other.signal != s.signal {
				other.connect(&host, late)
			}
		}
		require.NoError(t, embed.Config{}.Wire(&host))
		for _, other := range wireSignals {
			_, err := other.send(context.Background(), host, nil)
			require.NoError(t, err)
			require.NoError(t, startAndStop(t, host, other.signal))
		}
		require.Len(t, got.resources, 1)
		require.Len(t, late.resources, 3)

		// Other attributes would mix with those that are there.
		host.Resource = map[string]any{"deployment.id": "d-2"}
		before := host
		require.ErrorContains(t, embed.Config{}.Wire(&host), "original consumer")
		require.Equal(t, before, host, "an error leaves the Host as it is")
		require.ErrorContains(t, startAndStop(t, host, s.signal), "Config.Wire")
	})
}

func TestAWiredHostServesSeveralRunners(t *testing.T) {
	got := &received{}
	host := embed.Host{Logs: got, Resource: map[string]any{"deployment.id": "d-1"}}
	require.NoError(t, embed.Config{}.Wire(&host))
	first, _ := runnerOf(t, telemetry.Logs)
	second, _ := runnerOf(t, telemetry.Logs)
	require.NoError(t, first.Start(context.Background(), host))
	require.NoError(t, second.Start(context.Background(), host))
	require.NoError(t, first.Stop(context.Background()))
	_, err := wireSignals[0].send(context.Background(), host, nil)
	require.NoError(t, err)
	require.NoError(t, second.Stop(context.Background()))
	require.Equal(t, []map[string]any{{"deployment.id": "d-1"}}, got.resources)

	// The consumers add the attributes also when the Host does not name them again.
	require.NoError(t, startAndStop(t, embed.Host{Logs: host.Logs}, telemetry.Logs))
}

func TestWireRefusesAValueItCannotCompare(t *testing.T) {
	for name, value := range map[string]any{"NaN": math.NaN(), "function": func() {}} {
		t.Run(name, func(t *testing.T) {
			c := &received{}
			host := embed.Host{Logs: c, Resource: map[string]any{"fine": 1, "load": value}}
			err := embed.Config{}.Wire(&host)
			require.ErrorContains(t, err, `"load"`)
			require.True(t, host.Logs == embed.LogConsumer(c))
		})
	}
}

func TestStopWarnsWhenNothingWentThroughWire(t *testing.T) {
	const warning = "No records went through"
	for name, test := range map[string]struct {
		attrs map[string]any
		send  bool
		want  int
	}{
		"nothing sent":     {map[string]any{"deployment.id": "d-1"}, false, 1},
		"records sent":     {map[string]any{"deployment.id": "d-1"}, true, 0},
		"without Resource": {nil, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			core, logs := observer.New(zapcore.WarnLevel)
			c := &received{}
			host := embed.Host{
				Logs: c, Metrics: c, Resource: test.attrs,
				Telemetry: embed.TelemetrySettings{Logger: zap.New(core)},
			}
			require.NoError(t, embed.Config{}.Wire(&host))
			runner, _ := runnerOf(t, telemetry.Logs) // nobody yields metrics
			require.NoError(t, runner.Start(context.Background(), host))
			if test.send {
				_, err := wireSignals[0].send(context.Background(), host, nil)
				require.NoError(t, err)
			}
			require.NoError(t, runner.Stop(context.Background()))
			found := logs.FilterMessageSnippet(warning).All()
			require.Len(t, found, test.want)
			if test.want > 0 {
				require.Equal(t, map[string]any{"module": "idle", "telemetry_type": "logs"}, found[0].ContextMap())
			}
		})
	}
}

// Several workers of a generator send the same map while the program writes to its own.
func TestWorkersShareAResource(t *testing.T) {
	const workers, batches = 8, 200
	mine := map[string]any{"deployment.id": "d-1", "zones": []string{"a"}}
	got := &received{}
	host := embed.Host{Resource: mine}
	for _, s := range wireSignals {
		s.connect(&host, got)
	}
	require.NoError(t, embed.Config{}.Wire(&host))

	static := resource.NewStaticResources(map[string]any{"host.name": "generator"})
	var wg sync.WaitGroup
	for _, s := range wireSignals {
		for range workers {
			wg.Go(func() {
				for range batches {
					_, _ = s.send(context.Background(), host, static.Record(), static.Record())
				}
			})
		}
	}
	for i := range batches {
		mine["deployment.id"] = i
		mine["zones"].([]string)[0] = "changed"
	}
	wg.Wait()

	want := map[string]any{"deployment.id": "d-1", "zones": []string{"a"}, "host.name": "generator"}
	require.Len(t, got.resources, len(wireSignals)*workers*batches*2)
	for _, r := range got.resources {
		require.Equal(t, want, r)
	}
}

type discard struct{}

func (discard) ConsumeLogs(context.Context, []embed.LogRecord) error { return nil }

func BenchmarkWire(b *testing.B) {
	static := map[string]any{
		"host.name": "web-01", "telemetry.source": "apache", "apache.format": "common", "host.id": "x", "host.arch": "amd64",
		"os.type": "linux", "os.name": "Rocky Linux", "os.version": "9.4", "deployment.environment.name": "production",
	}
	attrs := map[string]any{"deployment.id": "d-1", "k8s.cluster.name": "east", "zones": []string{"a", "b"}}
	for _, records := range []int{1, 512} {
		for _, wired := range []bool{false, true} {
			for _, shared := range []bool{true, false} {
				name := "records=" + map[int]string{1: "1", 512: "512"}[records] + "/resource=" + map[bool]string{false: "none", true: "3"}[wired] +
					"/map=" + map[bool]string{false: "own", true: "shared"}[shared]
				b.Run(name, func(b *testing.B) {
					host := embed.Host{Logs: discard{}}
					if wired {
						host.Resource = attrs
					}
					require.NoError(b, embed.Config{}.Wire(&host))
					batch := make([]embed.LogRecord, records)
					for i := range batch {
						r := static
						if !shared {
							r = maps.Clone(static)
						}
						batch[i] = embed.LogRecord{Message: "m", Metadata: embed.LogRecordMetadata{Timestamp: time.Now(), Resource: r}}
					}
					b.ReportAllocs()
					for b.Loop() {
						_ = host.Logs.ConsumeLogs(context.Background(), batch)
					}
				})
			}
		}
	}
}

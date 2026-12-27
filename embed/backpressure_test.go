package embed_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/telemetry"
)

// consumeFunc is a consumer of any signal, which gets the IDs of the records.
type consumeFunc func(ctx context.Context, ids []int) error

// signal hides which of the four signals a test is about.
type signal struct {
	telemetry telemetry.Type
	set       func(*embed.Config, embed.ConsumerBackpressure)
	connect   func(*embed.Host, consumeFunc)
	send      func(context.Context, *embed.Host, ...int) error
}

type logFunc consumeFunc

func (f logFunc) ConsumeLogs(ctx context.Context, records []embed.LogRecord) error {
	var ids []int
	for _, r := range records {
		ids = append(ids, len(r.Message))
	}
	return f(ctx, ids)
}

type metricFunc consumeFunc

func (f metricFunc) ConsumeMetrics(ctx context.Context, points []embed.MetricPoint) error {
	var ids []int
	for _, p := range points {
		ids = append(ids, len(p.Name))
	}
	return f(ctx, ids)
}

type traceFunc consumeFunc

func (f traceFunc) ConsumeTraces(ctx context.Context, spans []embed.Span) error {
	var ids []int
	for _, s := range spans {
		ids = append(ids, len(s.Name))
	}
	return f(ctx, ids)
}

type flowFunc consumeFunc

func (f flowFunc) ConsumeFlows(ctx context.Context, records []embed.FlowRecord) error {
	var ids []int
	for _, r := range records {
		ids = append(ids, int(r.Protocol))
	}
	return f(ctx, ids)
}

func name(id int) string { return string(make([]byte, id)) }

var signals = []signal{
	{
		telemetry: telemetry.Logs,
		set:       func(c *embed.Config, b embed.ConsumerBackpressure) { c.Logs = b },
		connect:   func(h *embed.Host, f consumeFunc) { h.Logs = logFunc(f) },
		send: func(ctx context.Context, h *embed.Host, ids ...int) error {
			var batch []embed.LogRecord
			for _, id := range ids {
				batch = append(batch, embed.LogRecord{Message: name(id)})
			}
			err := h.Logs.ConsumeLogs(ctx, batch)
			clear(batch) // A module may use the memory again.
			return err
		},
	},
	{
		telemetry: telemetry.Metrics,
		set:       func(c *embed.Config, b embed.ConsumerBackpressure) { c.Metrics = b },
		connect:   func(h *embed.Host, f consumeFunc) { h.Metrics = metricFunc(f) },
		send: func(ctx context.Context, h *embed.Host, ids ...int) error {
			var batch []embed.MetricPoint
			for _, id := range ids {
				batch = append(batch, embed.MetricPoint{Name: name(id)})
			}
			err := h.Metrics.ConsumeMetrics(ctx, batch)
			clear(batch)
			return err
		},
	},
	{
		telemetry: telemetry.Traces,
		set:       func(c *embed.Config, b embed.ConsumerBackpressure) { c.Traces = b },
		connect:   func(h *embed.Host, f consumeFunc) { h.Traces = traceFunc(f) },
		send: func(ctx context.Context, h *embed.Host, ids ...int) error {
			var batch []embed.Span
			for _, id := range ids {
				batch = append(batch, embed.Span{Name: name(id)})
			}
			err := h.Traces.ConsumeTraces(ctx, batch)
			clear(batch)
			return err
		},
	},
	{
		telemetry: telemetry.Flows,
		set:       func(c *embed.Config, b embed.ConsumerBackpressure) { c.Flows = b },
		connect:   func(h *embed.Host, f consumeFunc) { h.Flows = flowFunc(f) },
		send: func(ctx context.Context, h *embed.Host, ids ...int) error {
			var batch []embed.FlowRecord
			for _, id := range ids {
				batch = append(batch, embed.FlowRecord{SrcIP: net.IPv4zero, Protocol: uint8(id)}) // #nosec G115 -- small
			}
			err := h.Flows.ConsumeFlows(ctx, batch)
			clear(batch)
			return err
		},
	},
}

// slowConsumer takes a batch each time the test lets it go on.
type slowConsumer struct {
	next chan error // what the call returns

	mu  sync.Mutex
	got []int
}

func (c *slowConsumer) consume(ctx context.Context, ids []int) error {
	select {
	case err := <-c.next:
		if err != nil {
			return err
		}
	case <-ctx.Done():
		return ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, ids...)
	return nil
}

func (c *slowConsumer) ids() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int{}, c.got...)
}

// module is a producer whose sends the test makes itself.
type module struct {
	embed.ProducerMarker
	yields telemetry.Type
	start  func() error
	stop   func(context.Context) error
}

func (*module) Name() string { return "test" }

func (m *module) Start(context.Context) error {
	if m.start != nil {
		return m.start()
	}
	return nil
}

func (m *module) Stop(ctx context.Context) error {
	if m.stop != nil {
		return m.stop(ctx)
	}
	return nil
}

func (m *module) SupportedTelemetry() []telemetry.Type { return []telemetry.Type{m.yields} }

// fixture is a runner with one module and one consumer.
type fixture struct {
	signal
	cfg      embed.Config
	host     embed.Host
	module   *module
	consumer *slowConsumer
	reader   *sdkmetric.ManualReader
	logs     *observer.ObservedLogs
}

func newFixture(t *testing.T, s signal, b embed.ConsumerBackpressure) *fixture {
	t.Helper()
	core, logs := observer.New(zapcore.DebugLevel)
	f := &fixture{
		signal: s, module: &module{yields: s.telemetry}, logs: logs,
		consumer: &slowConsumer{next: make(chan error)}, reader: sdkmetric.NewManualReader(),
	}
	f.cfg.Modules = []embed.ProducerModule{f.module}
	s.set(&f.cfg, b)
	f.host.Telemetry = embed.TelemetrySettings{
		Logger:        zap.New(core),
		MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(f.reader)),
	}
	s.connect(&f.host, f.consumer.consume)
	require.NoError(t, f.cfg.Wire(&f.host))
	return f
}

func (f *fixture) start(t *testing.T) embed.Runner {
	t.Helper()
	r, err := embed.New(f.cfg)
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context(), f.host))
	return r
}

// background sends a batch from a goroutine of its own, and returns where its result goes.
func (f *fixture) background(ctx context.Context, ids ...int) <-chan error {
	done := make(chan error, 1)
	go func() { done <- f.send(ctx, &f.host, ids...) }()
	return done
}

// counter returns the value of a counter for the signal of the fixture.
func (f *fixture) counter(t *testing.T, name string) int64 {
	t.Helper()
	return counterOf(t, f.reader, name, f.telemetry)
}

func counterOf(t *testing.T, reader sdkmetric.Reader, name string, signal telemetry.Type) int64 {
	t.Helper()
	var all metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &all))
	for _, scope := range all.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != name {
				continue
			}
			for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
				if p.Attributes.Equals(ptr(attribute.NewSet(attribute.String("telemetry_type", string(signal))))) {
					return p.Value
				}
			}
		}
	}
	return 0
}

func ptr[T any](v T) *T { return &v }

func requirePending(t *testing.T, done <-chan error) {
	t.Helper()
	synctest.Wait()
	select {
	case err := <-done:
		require.FailNow(t, "the send did not wait", "it returned %v", err)
	default:
	}
}

func requireDone(t *testing.T, done <-chan error) error {
	t.Helper()
	synctest.Wait()
	select {
	case err := <-done:
		return err
	default:
		require.FailNow(t, "the call still waits")
		return nil
	}
}

// eachSignal runs test in a bubble, whose clock moves on once everything in it waits, and
// which fails when a goroutine is left at the end.
func eachSignal(t *testing.T, test func(*testing.T, signal)) {
	for _, s := range signals {
		t.Run(string(s.telemetry), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { test(t, s) })
		})
	}
}

var (
	block  = embed.ConsumerBackpressure{}
	drop   = embed.ConsumerBackpressure{Mode: embed.BackpressureDrop}
	buffer = func(size int) embed.ConsumerBackpressure {
		return embed.ConsumerBackpressure{Mode: embed.BackpressureBuffer, BufferSize: size}
	}
)

const (
	droppedMetric = "blitz.embed.records_dropped"
	errorsMetric  = "blitz.embed.consumer_errors"
)

func TestBlockWaitsForTheConsumer(t *testing.T) {
	eachSignal(t, func(t *testing.T, s signal) {
		f := newFixture(t, s, block)
		r := f.start(t)
		done := f.background(t.Context(), 1, 2)
		requirePending(t, done)
		f.consumer.next <- nil
		require.NoError(t, requireDone(t, done))
		require.Equal(t, []int{1, 2}, f.consumer.ids())
		require.NoError(t, r.Stop(t.Context()))
		require.Zero(t, f.counter(t, droppedMetric))
	})
}

func TestDropDiscardsWhileTheConsumerIsBusy(t *testing.T) {
	eachSignal(t, func(t *testing.T, s signal) {
		f := newFixture(t, s, drop)
		r := f.start(t)
		require.NoError(t, requireDone(t, f.background(t.Context(), 1)))
		require.NoError(t, requireDone(t, f.background(t.Context(), 2, 3)))
		require.EqualValues(t, 2, f.counter(t, droppedMetric))
		f.consumer.next <- nil
		synctest.Wait()

		require.NoError(t, requireDone(t, f.background(t.Context(), 4, 5)))
		f.consumer.next <- nil
		require.NoError(t, r.Stop(t.Context()))
		require.Equal(t, []int{1, 4, 5}, f.consumer.ids())
		require.EqualValues(t, 2, f.counter(t, droppedMetric))
		require.Zero(t, f.counter(t, errorsMetric))
	})
}

func TestBufferHoldsItsSizeAndThenBlocks(t *testing.T) {
	eachSignal(t, func(t *testing.T, s signal) {
		f := newFixture(t, s, buffer(2))
		r := f.start(t)
		// The consumer has the first, and the buffer has room for two batches of any size.
		for _, ids := range [][]int{{1}, {2, 3}, {4}} {
			require.NoError(t, requireDone(t, f.background(t.Context(), ids...)))
		}
		done := f.background(t.Context(), 5)
		requirePending(t, done)
		f.consumer.next <- nil
		require.NoError(t, requireDone(t, done))
		for range 3 {
			f.consumer.next <- nil
		}
		require.NoError(t, r.Stop(t.Context()))
		require.Equal(t, []int{1, 2, 3, 4, 5}, f.consumer.ids())
		require.Zero(t, f.counter(t, droppedMetric))
	})
}

func TestAFullBufferWaitsNoLongerThanTheModule(t *testing.T) {
	eachSignal(t, func(t *testing.T, s signal) {
		f := newFixture(t, s, buffer(1))
		r := f.start(t)
		require.NoError(t, requireDone(t, f.background(t.Context(), 1)))
		require.NoError(t, requireDone(t, f.background(t.Context(), 2)))
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.ErrorIs(t, f.send(ctx, &f.host, 3), context.DeadlineExceeded)
		f.consumer.next <- nil
		f.consumer.next <- nil
		require.NoError(t, r.Stop(t.Context()))
		require.Equal(t, []int{1, 2}, f.consumer.ids())
	})
}

func TestStopDeliversTheBuffer(t *testing.T) {
	eachSignal(t, func(t *testing.T, s signal) {
		f := newFixture(t, s, buffer(10))
		r := f.start(t)
		// A module can send a last batch while it stops.
		f.module.stop = func(ctx context.Context) error { return f.send(ctx, &f.host, 9) }
		for id := 1; id < 9; id++ {
			require.NoError(t, requireDone(t, f.background(t.Context(), id)))
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		stopped := make(chan error, 1)
		go func() { stopped <- r.Stop(ctx) }()
		for range 9 {
			requirePending(t, stopped)
			f.consumer.next <- nil
		}
		require.NoError(t, requireDone(t, stopped))
		require.Equal(t, []int{1, 2, 3, 4, 5, 6, 7, 8, 9}, f.consumer.ids())
		require.Zero(t, f.counter(t, droppedMetric))
	})
}

func TestStopEndsAtItsDeadline(t *testing.T) {
	eachSignal(t, func(t *testing.T, s signal) {
		f := newFixture(t, s, buffer(2))
		r := f.start(t)
		tracker := count.NewTracker(10)
		for id := 1; id < 4; id++ {
			permit, _, _ := tracker.Acquire()
			require.NoError(t, requireDone(t, f.background(count.WithPermit(t.Context(), permit), id, id)))
			permit.Commit()
		}
		blocked := f.background(t.Context(), 4)
		requirePending(t, blocked)

		begin := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		err := r.Stop(ctx)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, string(s.telemetry))
		require.Equal(t, 3*time.Second, time.Since(begin))
		require.Error(t, requireDone(t, blocked), "a send that waited for room has to end")
		require.Error(t, f.send(t.Context(), &f.host, 5), "nobody would deliver this one")

		// The context of the call that hung is over, so the consumer returned.
		require.Empty(t, f.consumer.ids())
		require.EqualValues(t, 4, f.counter(t, droppedMetric))
		require.EqualValues(t, 1, f.counter(t, errorsMetric))
		require.Zero(t, tracker.Emitted())
		require.True(t, closed(tracker.Drain()), "a permit is still out")
		require.NoError(t, r.Stop(t.Context()), "the second Stop has nothing to do")
	})
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// TestAFiniteCountHasOnlyWhatArrived runs workers as those of a generator, against a consumer
// that takes its time and refuses every third batch.
func TestAFiniteCountHasOnlyWhatArrived(t *testing.T) {
	for mode, b := range map[string]embed.ConsumerBackpressure{"block": block, "drop": drop, "buffer": buffer(3)} {
		t.Run(mode, func(t *testing.T) {
			eachSignal(t, func(t *testing.T, s signal) {
				const total = 50
				f := newFixture(t, s, b)
				var calls, took atomic.Int64
				s.connect(&f.host, func(context.Context, []int) error {
					time.Sleep(10 * time.Millisecond) // on the clock of the bubble
					if calls.Add(1)%3 == 0 {
						return errors.New("refused")
					}
					took.Add(1)
					return nil
				})
				require.NoError(t, f.cfg.Wire(&f.host))
				r := f.start(t)

				tracker := count.NewTracker(total)
				stop := make(chan struct{})
				var workers sync.WaitGroup
				for range 5 {
					workers.Go(func() {
						for {
							permit, wait, ok := tracker.Acquire()
							if !ok {
								select {
								case <-stop:
									return
								case <-wait:
									continue
								}
							}
							if s.send(count.WithPermit(t.Context(), permit), &f.host, 1) != nil {
								permit.Release()
							} else {
								permit.Commit()
							}
							time.Sleep(7 * time.Millisecond)
						}
					})
				}
				<-tracker.Done()
				require.EqualValues(t, total, took.Load(), "at the moment the count is reached")
				close(stop)
				workers.Wait()
				require.NoError(t, r.Stop(t.Context()))
				require.EqualValues(t, total, took.Load())
				require.EqualValues(t, total, tracker.Emitted())
				require.True(t, closed(tracker.Drain()), "a permit is still out")
				require.EqualValues(t, calls.Load()/3, f.counter(t, errorsMetric))
				require.Equal(t, mode == "drop", f.counter(t, droppedMetric) > 0)
			})
		})
	}
}

func TestAConsumerErrorIsCountedAndLogged(t *testing.T) {
	for mode, b := range map[string]embed.ConsumerBackpressure{"block": block, "drop": drop, "buffer": buffer(3)} {
		t.Run(mode, func(t *testing.T) {
			eachSignal(t, func(t *testing.T, s signal) {
				refused := errors.New("refused")
				f := newFixture(t, s, b)
				r := f.start(t)
				done := f.background(t.Context(), 1)
				f.consumer.next <- refused
				if err := requireDone(t, done); mode == "block" {
					require.ErrorIs(t, err, refused) // The module logs it.
				} else {
					require.NoError(t, err)
					require.Len(t, f.logs.FilterField(zap.Error(refused)).All(), 1)
				}
				require.EqualValues(t, 1, f.counter(t, errorsMetric))

				done = f.background(t.Context(), 2)
				f.consumer.next <- nil
				require.NoError(t, requireDone(t, done))
				require.NoError(t, r.Stop(t.Context()))
				require.Equal(t, []int{2}, f.consumer.ids())
				require.EqualValues(t, 1, f.counter(t, errorsMetric))
				require.Zero(t, f.counter(t, droppedMetric))
			})
		})
	}
}

// TestACallHasTheTimeThatTheModuleGives: modules bound a call by their context. The same
// time has to be left for a batch however long it was in the buffer, and what else the
// context carries has to arrive too.
func TestACallHasTheTimeThatTheModuleGives(t *testing.T) {
	type key struct{}
	eachSignal(t, func(t *testing.T, s signal) {
		f := newFixture(t, s, buffer(2))
		var took []time.Duration
		var mu sync.Mutex
		s.connect(&f.host, func(ctx context.Context, _ []int) error {
			begin := time.Now()
			<-ctx.Done()
			mu.Lock()
			defer mu.Unlock()
			took = append(took, time.Since(begin))
			if ctx.Value(key{}) != "value" {
				return errors.New("the value is gone")
			}
			return nil
		})
		require.NoError(t, f.cfg.Wire(&f.host))
		r := f.start(t)
		for range 3 {
			ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), key{}, "value"), 5*time.Second)
			require.NoError(t, f.send(ctx, &f.host, 1))
			cancel()
		}
		require.NoError(t, r.Stop(t.Context()))
		require.Equal(t, []time.Duration{5 * time.Second, 5 * time.Second, 5 * time.Second}, took)
		require.Zero(t, f.counter(t, errorsMetric))
	})
}

func TestAFailedStartLeavesNoBatchBehind(t *testing.T) {
	eachSignal(t, func(t *testing.T, s signal) {
		f := newFixture(t, s, buffer(3))
		f.cfg.Modules = append(f.cfg.Modules, &module{start: func() error { return errors.New("no start") }})
		f.module.start = func() error {
			return errors.Join(f.send(t.Context(), &f.host, 1), f.send(t.Context(), &f.host, 2))
		}
		r, err := embed.New(f.cfg)
		require.NoError(t, err)
		started := make(chan error, 1)
		go func() { started <- r.Start(t.Context(), f.host) }()
		f.consumer.next <- nil
		requirePending(t, started)
		f.consumer.next <- nil
		require.ErrorContains(t, requireDone(t, started), "no start")
		require.Equal(t, []int{1, 2}, f.consumer.ids())
	})
}

// TestStopNamesEverySignalThatLostRecords: each has its own consumer, and one that is stuck
// must not hide another.
func TestStopNamesEverySignalThatLostRecords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := embed.Config{
			Modules: []embed.ProducerModule{&module{}},
			Logs:    buffer(1), Metrics: buffer(1), Traces: drop, Flows: drop,
		}
		var host embed.Host
		stuck := &slowConsumer{next: make(chan error)}
		for _, s := range signals {
			s.connect(&host, stuck.consume)
		}
		require.NoError(t, cfg.Wire(&host))
		r, err := embed.New(cfg)
		require.NoError(t, err)
		require.NoError(t, r.Start(t.Context(), host))
		for _, s := range signals {
			require.NoError(t, s.send(t.Context(), &host, 1))
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		err = r.Stop(ctx)
		for _, s := range signals {
			require.ErrorContains(t, err, string(s.telemetry))
		}
	})
}

// TestTheErrorOfAModuleComesFirst: with both, the host gets the error of the module, and the
// log has the other one.
func TestTheErrorOfAModuleComesFirst(t *testing.T) {
	broken := errors.New("broken module")
	inLog := func(f *fixture) int {
		return f.logs.FilterLevelExact(zapcore.WarnLevel).FilterMessageSnippet("did not take everything").Len()
	}
	eachSignal(t, func(t *testing.T, s signal) {
		f := newFixture(t, s, drop)
		r := f.start(t)
		f.module.stop = func(context.Context) error { return broken }
		require.NoError(t, f.send(t.Context(), &f.host, 1))
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		require.ErrorIs(t, r.Stop(ctx), broken)
		require.Equal(t, 1, inLog(f))
		require.Error(t, f.send(t.Context(), &f.host, 2), "nobody would deliver this one")

		f = newFixture(t, s, drop)
		f.module.start = func() error { return errors.Join(f.send(t.Context(), &f.host, 1), broken) }
		r, err := embed.New(f.cfg)
		require.NoError(t, err)
		ctx, cancel = context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		require.ErrorIs(t, r.Start(ctx, f.host), broken)
		require.Equal(t, 1, inLog(f))
	})
}

// brokenMeters is a MeterProvider that makes no counters.
type brokenMeters struct{ noop.MeterProvider }

func (brokenMeters) Meter(string, ...metric.MeterOption) metric.Meter { return brokenMeter{} }

type brokenMeter struct{ noop.Meter }

func (brokenMeter) Int64Counter(string, ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return noop.Int64Counter{}, errors.New("no counter")
}

func TestWireNeedsItsMetrics(t *testing.T) {
	host := embed.Host{Telemetry: embed.TelemetrySettings{MeterProvider: brokenMeters{}}}
	require.ErrorContains(t, embed.Config{}.Wire(&host), "no counter")
}

func TestASettingThatCannotWorkIsAnError(t *testing.T) {
	bad := map[string]embed.ConsumerBackpressure{
		"no buffer size":       {Mode: embed.BackpressureBuffer},
		"negative buffer size": {Mode: embed.BackpressureBuffer, BufferSize: -1},
		"size with drop":       {Mode: embed.BackpressureDrop, BufferSize: 1},
		"size with block":      {BufferSize: 1},
		"unknown mode":         {Mode: 3},
		"negative mode":        {Mode: -1},
	}
	for _, s := range signals {
		for name, b := range bad {
			t.Run(fmt.Sprintf("%s/%s", s.telemetry, name), func(t *testing.T) {
				cfg := embed.Config{Modules: []embed.ProducerModule{&module{}}}
				s.set(&cfg, b)
				_, err := embed.New(cfg)
				require.ErrorContains(t, err, string(s.telemetry))
				var host embed.Host
				s.connect(&host, func(context.Context, []int) error { return nil })
				require.ErrorContains(t, cfg.Wire(&host), string(s.telemetry))
			})
		}
	}
}

func TestASettingWithoutWireIsAnError(t *testing.T) {
	start := func(cfg embed.Config, host embed.Host) error {
		r, err := embed.New(cfg)
		require.NoError(t, err)
		err = r.Start(t.Context(), host)
		require.NoError(t, r.Stop(t.Context()))
		return err
	}
	eachSignal(t, func(t *testing.T, s signal) {
		// Never wired.
		cfg := embed.Config{Modules: []embed.ProducerModule{&module{}}}
		s.set(&cfg, drop)
		var host embed.Host
		require.ErrorContains(t, start(cfg, host), "Wire")
		s.connect(&host, func(context.Context, []int) error { return nil })
		require.ErrorContains(t, start(cfg, host), "Wire")

		// Changed after Wire, in either direction.
		f := newFixture(t, s, drop)
		s.set(&f.cfg, buffer(3))
		require.ErrorContains(t, start(f.cfg, f.host), "Wire")
		s.set(&f.cfg, block)
		require.ErrorContains(t, start(f.cfg, f.host), "Wire")
		f = newFixture(t, s, block)
		s.set(&f.cfg, drop)
		require.ErrorContains(t, start(f.cfg, f.host), "Wire")

		// The host of Start is not the one that was wired.
		f = newFixture(t, s, drop)
		s.connect(&f.host, f.consumer.consume)
		require.ErrorContains(t, start(f.cfg, f.host), "Wire")

		// Wired, and used by a runner before.
		f = newFixture(t, s, drop)
		require.NoError(t, start(f.cfg, f.host))
		require.ErrorContains(t, start(f.cfg, f.host), "Wire")
	})
}

func TestWireRefusesWhatItCannotConnect(t *testing.T) {
	eachSignal(t, func(t *testing.T, s signal) {
		var cfg embed.Config
		var host embed.Host
		require.NoError(t, cfg.Wire(&host))
		require.Equal(t, embed.Host{}, host, "a signal without a consumer stays without one")
		s.set(&cfg, drop)
		require.ErrorContains(t, cfg.Wire(&host), string(s.telemetry))

		f := newFixture(t, s, drop)
		before := f.host
		require.ErrorContains(t, f.cfg.Wire(&f.host), "already")
		require.Equal(t, before, f.host)
		// Blocking adds nothing to what is there.
		require.NoError(t, embed.Config{}.Wire(&f.host))
		require.Equal(t, before, f.host)
	})
}

// TestStopWarnsOfAModuleThatWentAround: nothing tells the runner which consumer a module
// was built with.
func TestStopWarnsOfAModuleThatWentAround(t *testing.T) {
	eachSignal(t, func(t *testing.T, s signal) {
		warnings := func(f *fixture) int {
			return f.logs.FilterLevelExact(zapcore.WarnLevel).FilterField(zap.String("telemetry_type", string(s.telemetry))).Len()
		}
		f := newFixture(t, s, drop)
		require.NoError(t, f.start(t).Stop(t.Context()))
		require.Equal(t, 1, warnings(f))

		f = newFixture(t, s, drop)
		r := f.start(t)
		require.NoError(t, f.send(t.Context(), &f.host, 1))
		f.consumer.next <- nil
		require.NoError(t, r.Stop(t.Context()))
		require.Zero(t, warnings(f))

		// Nothing in this configuration yields the signal, so nothing is wrong.
		f = newFixture(t, s, drop)
		f.module.yields = "other"
		require.NoError(t, f.start(t).Stop(t.Context()))
		require.Zero(t, warnings(f))
	})
}

// TestManyWorkersWithABusyConsumer is for the race detector, on the real clock.
func TestManyWorkersWithABusyConsumer(t *testing.T) {
	for mode, b := range map[string]embed.ConsumerBackpressure{"block": block, "drop": drop, "buffer": buffer(4)} {
		for _, s := range signals {
			t.Run(fmt.Sprintf("%s/%s", mode, s.telemetry), func(t *testing.T) {
				const workers, each = 16, 500
				f := newFixture(t, s, b)
				var took atomic.Int64
				s.connect(&f.host, func(_ context.Context, ids []int) error {
					took.Add(int64(len(ids)))
					return nil
				})
				require.NoError(t, f.cfg.Wire(&f.host))
				r := f.start(t)
				var wg sync.WaitGroup
				var failed atomic.Int64
				for range workers {
					wg.Go(func() {
						for range each {
							if s.send(t.Context(), &f.host, 1, 2) != nil {
								failed.Add(1)
							}
						}
					})
				}
				wg.Wait()
				require.NoError(t, r.Stop(t.Context()))
				require.Zero(t, failed.Load())
				require.EqualValues(t, workers*each*2, took.Load()+f.counter(t, droppedMetric))
				if mode != "drop" {
					require.Zero(t, f.counter(t, droppedMetric))
				}
			})
		}
	}
}

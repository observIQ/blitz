package routing

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/pluginhost"
	"github.com/observiq/blitz/output"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type receiver = func([]*pluginv1.Record) error

// fakePlugin answers Generate without a process.
type fakePlugin struct {
	generate  func(ctx context.Context, tick *pluginv1.Tick, receive receiver) error
	translate func(ctx context.Context, pair *pluginv1.Translation, receive receiver) error // instead of generate

	mu    sync.Mutex
	state pluginhost.State
	ticks []*pluginv1.Tick
	done  chan struct{}
}

func (p *fakePlugin) Done() <-chan struct{} { return p.done }

func (p *fakePlugin) Name() string { return "ward" }

func (p *fakePlugin) Status() pluginhost.Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	status := pluginhost.Status{State: p.state}
	if p.state == pluginhost.StateFailed {
		status.Err = errDown
	}
	return status
}

func (p *fakePlugin) become(state pluginhost.State) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state = state
	if state == pluginhost.StateFailed || state == pluginhost.StateStopped {
		close(p.done)
	}
}

func (p *fakePlugin) Generate(ctx context.Context, req *pluginv1.GenerateRequest, receive func([]*pluginv1.Record) error) error {
	p.mu.Lock()
	state := p.state
	if state == pluginhost.StateRunning {
		p.ticks = append(p.ticks, req.GetTick())
	}
	p.mu.Unlock()
	if state != pluginhost.StateRunning {
		return fmt.Errorf("%w: it is %s", pluginhost.ErrNotRunning, state)
	}
	if p.translate != nil {
		return p.translate(ctx, req.GetTranslation(), receive)
	}
	return p.generate(ctx, req.GetTick(), receive)
}

func (p *fakePlugin) seen() []*pluginv1.Tick {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.ticks)
}

func (p *fakePlugin) indexes() []uint64 {
	var out []uint64
	for _, tick := range p.seen() {
		out = append(out, tick.GetIndex())
	}
	return out
}

// rig runs one producer against a fake plugin.
type rig struct {
	*observed
	t       *testing.T
	plugin  *fakePlugin
	sink    *sink
	clock   *clockwork.FakeClock // nil for the real one
	modules *Producers
	p       *producer
}

// newRig makes a producer that declares pumpURL and alarmURL, of which the sink
// takes the first.
func newRig(t *testing.T, clock clockwork.Clock, rate time.Duration, tracker *count.Tracker,
	generate func(ctx context.Context, tick *pluginv1.Tick, receive receiver) error) *rig {
	t.Helper()
	r := &rig{
		observed: observe(), t: t, sink: &sink{urls: []string{pumpURL}},
		plugin: &fakePlugin{generate: generate, state: pluginhost.StateRunning, done: make(chan struct{})},
	}
	r.clock, _ = clock.(*clockwork.FakeClock)
	source := newRouter(t, r.observed, r.sink).Source("ward", []string{pumpURL, alarmURL}, r.Logger)
	r.p = newProducer(r.plugin, source, rate, clock)
	r.modules = newModule([]*producer{r.p}, r.Logger)
	r.modules.SetCountTracker(tracker)
	return r
}

// problems returns the log without what every start says: rigs declare a type that
// nobody takes.
func (r *rig) problems() []observer.LoggedEntry {
	return r.logs.Filter(func(e observer.LoggedEntry) bool {
		return e.Level > zapcore.InfoLevel && !strings.HasPrefix(e.Message, "no output takes")
	}).All()
}

func (r *rig) start() *rig {
	r.t.Helper()
	require.NoError(r.t, r.modules.Start(context.Background()))
	r.t.Cleanup(func() { assert.NoError(r.t, r.modules.Stop(context.Background())) })
	return r
}

// advance moves the clock once the producer waits for it.
func (r *rig) advance(d time.Duration) {
	r.t.Helper()
	r.idle()
	r.clock.Advance(d)
}

func (r *rig) idle() {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	require.NoError(r.t, r.clock.BlockUntilContext(ctx, 1), "the producer does not wait")
}

// send returns a generate function that sends the same number of records each
// tick, one to a message.
func send(n int) func(context.Context, *pluginv1.Tick, receiver) error {
	return func(_ context.Context, tick *pluginv1.Tick, receive receiver) error {
		for i := range n {
			if err := receive([]*pluginv1.Record{record(pumpURL, fmt.Sprintf("%d/%d", tick.GetIndex(), i))}); err != nil {
				return err
			}
		}
		return nil
	}
}

func upTo(n uint64) []uint64 {
	var out []uint64
	for i := range n {
		out = append(out, i)
	}
	return out
}

func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	require.Eventually(t, condition, patience, moment, what)
}

func TestTicks(t *testing.T) {
	clock := clockwork.NewFakeClock()
	begin := clock.Now()
	r := newRig(t, clock, 10*time.Second, nil, send(2)).start()
	r.idle()
	assert.Empty(t, r.plugin.seen(), "the first tick comes after one interval, as with a generator")
	for range 3 {
		r.advance(10 * time.Second)
	}
	r.idle()
	assert.Equal(t, upTo(3), r.plugin.indexes())
	for i, tick := range r.plugin.seen() {
		assert.True(t, begin.Add(time.Duration(i+1)*10*time.Second).Equal(tick.GetTime().AsTime()), "tick %d is at %s", i, tick.GetTime().AsTime())
	}
	assert.Equal(t, []string{"0/0", "0/1", "1/0", "1/1", "2/0", "2/1"}, payloads(r.sink.records()))
	assert.EqualValues(t, 3, r.counter(t, "blitz.plugin.ticks", "ward", "completed"))
	assert.Zero(t, r.counter(t, "blitz.plugin.ticks", "failed"))
	assert.Zero(t, r.counter(t, "blitz.plugin.tick_overruns"))
}

// TestOverrun pins that a late plugin is asked again at once, that missed ticks
// are not made up for, and that the index has no gaps.
func TestOverrun(t *testing.T) {
	clock := clockwork.NewFakeClock()
	begin := clock.Now()
	takes := []time.Duration{0, 1200 * time.Millisecond, 0, 5 * time.Second, 0, 0, 0}
	r := newRig(t, clock, time.Second, nil, func(_ context.Context, tick *pluginv1.Tick, _ receiver) error {
		clock.Advance(takes[tick.GetIndex()])
		return nil
	}).start()
	wait := func(ticks int) {
		eventually(t, "ticks", func() bool { return len(r.plugin.seen()) == ticks })
	}
	r.advance(time.Second) // tick 0
	r.advance(time.Second) // tick 1 takes 1.2 intervals, and tick 2 follows at once
	wait(3)
	r.advance(800 * time.Millisecond) // tick 3 is on the old schedule, takes 5, and tick 4 follows at once
	wait(5)
	r.advance(time.Second)
	wait(6)
	var at []time.Duration
	for _, tick := range r.plugin.seen() {
		at = append(at, tick.GetTime().AsTime().Sub(begin))
	}
	assert.Equal(t, []time.Duration{
		1 * time.Second, 2 * time.Second, 3200 * time.Millisecond, 4 * time.Second, 9 * time.Second, 10 * time.Second,
	}, at)
	assert.Equal(t, upTo(6), r.plugin.indexes())
	assert.EqualValues(t, 2, r.counter(t, "blitz.plugin.tick_overruns", "ward"))
}

// TestFailedTick pins that the records before an error count, that the tick is
// not repeated, and that a plugin which keeps failing is asked less and less.
func TestFailedTick(t *testing.T) {
	clock := clockwork.NewFakeClock()
	r := newRig(t, clock, time.Second, nil, func(ctx context.Context, tick *pluginv1.Tick, receive receiver) error {
		if err := send(1)(ctx, tick, receive); err != nil {
			return err
		}
		if tick.GetIndex() < 8 {
			return status.Error(codes.Unavailable, "broker is down")
		}
		return nil
	}).start()
	r.advance(time.Second)
	began := clock.Now()
	for i := range 8 {
		for len(r.plugin.seen()) < i+2 {
			r.advance(100 * time.Millisecond)
			r.idle()
		}
	}
	assert.Greater(t, clock.Since(began), 16*time.Second, "eight ticks in a row")
	assert.Equal(t, upTo(9), r.plugin.indexes())
	assert.Len(t, r.sink.records(), 9)
	assert.EqualValues(t, 8, r.counter(t, "blitz.plugin.ticks", "ward", "failed"))
	require.Equal(t, 1, len(r.problems()), "one line a minute is enough")
	assert.Contains(t, r.problems()[0].ContextMap()["error"], "broker is down")

	r.advance(time.Second)
	r.idle()
	assert.Len(t, r.plugin.seen(), 10, "it is back at its rate")
}

// TestRestart pins that no tick is lost while the plugin is away, and that a slow
// rate does not delay its return.
func TestRestart(t *testing.T) {
	clock := clockwork.NewFakeClock()
	r := newRig(t, clock, time.Hour, count.NewTracker(100), send(1))
	r.start()
	r.advance(time.Hour)
	r.idle()
	r.plugin.become(pluginhost.StateRestarting)
	r.advance(time.Hour)
	for range 10 {
		r.advance(time.Second)
	}
	r.idle()
	r.plugin.become(pluginhost.StateRunning)
	r.advance(time.Second)
	r.idle()
	assert.Equal(t, []string{"0/0", "1/0"}, payloads(r.sink.records()))
	assert.Zero(t, r.counter(t, "blitz.plugin.ticks", "failed"))
	assert.Zero(t, len(r.problems()), "the host reports restarts")
}

func TestAPluginThatIsGone(t *testing.T) {
	for state, lines := range map[pluginhost.State]int{pluginhost.StateFailed: 1, pluginhost.StateStopped: 0} {
		t.Run(string(state), func(t *testing.T) {
			tracker := count.NewTracker(1)
			r := newRig(t, clockwork.NewRealClock(), moment, tracker, send(1))
			r.plugin.become(state)
			r.start()
			eventually(t, "the producer ends", func() bool {
				select {
				case <-r.p.ended:
					return true
				default:
					return false
				}
			})
			assert.Equal(t, lines, len(r.problems()))
			_, _, ok := tracker.Acquire()
			assert.True(t, ok, "it leaves its permit to others")
		})
	}
}

// TestJoinCount pins that a count is given up when the last plugin that could reach
// it has failed for good, at once and not at its next tick.
func TestJoinCount(t *testing.T) {
	tracker := count.NewTracker(100)
	clock := clockwork.NewFakeClock()
	rigs := make([]*rig, 3)
	producers := make([]*producer, 3)
	for i := range rigs {
		rigs[i] = newRig(t, clock, time.Hour, tracker, send(1))
		producers[i] = rigs[i].p
	}
	useless := rigs[2]
	useless.p.source = newRouter(t, useless.observed).Source("ward", []string{pumpURL}, useless.Logger)
	m := newModule(producers, useless.Logger)
	require.NoError(t, m.Start(context.Background()))
	t.Cleanup(func() { assert.NoError(t, m.Stop(context.Background())) })
	var sources count.Sources
	m.JoinCount(&sources)

	rigs[0].plugin.become(pluginhost.StateFailed)
	require.Never(t, func() bool { return sources.Stuck() != nil }, 30*moment, moment, "another plugin goes on")
	rigs[1].plugin.become(pluginhost.StateFailed)
	eventually(t, "the end", func() bool { return sources.Stuck() != nil })
	assert.ErrorContains(t, sources.Stuck(), `plugin "ward" failed for good: `+errDown.Error())
}

// TestAPluginIsGoneWhileTheCountIsTaken has the plugin fail while others hold every
// permit.
func TestAPluginIsGoneWhileTheCountIsTaken(t *testing.T) {
	tracker := count.NewTracker(1)
	_, _, _ = tracker.Acquire()
	r := newRig(t, clockwork.NewRealClock(), moment, tracker, send(1)).start()
	var sources count.Sources
	r.modules.JoinCount(&sources)
	require.Never(t, func() bool { return sources.Stuck() != nil }, 30*moment, moment)
	r.plugin.become(pluginhost.StateFailed)
	eventually(t, "the end", func() bool { return sources.Stuck() != nil })
}

// TestJoinCountWhenTheRunStops pins that a stop is no failure.
func TestJoinCountWhenTheRunStops(t *testing.T) {
	r := newRig(t, clockwork.NewFakeClock(), time.Hour, count.NewTracker(1), send(1)).start()
	var sources count.Sources
	r.modules.JoinCount(&sources)
	require.NoError(t, r.modules.Stop(context.Background()))
	require.NoError(t, sources.Stuck())

	r = newRig(t, clockwork.NewFakeClock(), time.Hour, nil, send(1)).start()
	r.modules.JoinCount(&sources)
	r.plugin.become(pluginhost.StateFailed)
	require.Never(t, func() bool { return sources.Stuck() != nil }, 30*moment, moment, "there is no count")
}

// TestBackpressure pins that a plugin has to wait while a consumer is busy, and
// that a stop does not.
func TestBackpressure(t *testing.T) {
	busy, received := make(chan struct{}), make(chan int, 1000)
	r := newRig(t, clockwork.NewRealClock(), moment, nil, func(_ context.Context, _ *pluginv1.Tick, receive receiver) error {
		for i := range 1000 {
			received <- i
			if err := receive([]*pluginv1.Record{record(pumpURL, "")}); err != nil {
				return err
			}
		}
		return nil
	})
	r.sink.take = func(ctx context.Context, _ []*pluginv1.Record) []Failure {
		select {
		case <-busy:
			return nil
		case <-ctx.Done():
			return []Failure{{0, ctx.Err()}}
		}
	}
	r.start()
	busy <- struct{}{}
	busy <- struct{}{}
	eventually(t, "the third record", func() bool { return len(received) == 3 })
	require.Never(t, func() bool { return len(received) > 3 }, 50*moment, moment)
	assert.Len(t, r.plugin.seen(), 1)
	require.NoError(t, r.modules.Stop(context.Background()))
	assert.Zero(t, len(r.problems()), "a stop is no failure")
}

// TestStopWithAStuckConsumer is about a consumer that ignores its context.
func TestStopWithAStuckConsumer(t *testing.T) {
	stuck := make(chan struct{})
	setUp := func(t *testing.T) *rig {
		r := newRig(t, clockwork.NewRealClock(), moment, nil, send(1))
		r.sink.take = func(context.Context, []*pluginv1.Record) []Failure { <-stuck; return nil }
		require.NoError(t, r.modules.Start(context.Background()))
		eventually(t, "a record", func() bool { return len(r.sink.records()) == 1 })
		return r
	}
	first, second := setUp(t), setUp(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*moment)
	defer cancel()
	assert.ErrorIs(t, first.modules.Stop(ctx), context.DeadlineExceeded)
	second.modules.stopTimeout = 5 * moment
	assert.ErrorContains(t, second.modules.Stop(context.Background()), "ward", "without a deadline as well")

	close(stuck)
	require.NoError(t, first.modules.Stop(context.Background()), "it can be tried again")
	require.NoError(t, second.modules.Stop(context.Background()))
	assert.Len(t, first.sink.records(), 1, "nothing is written after the stop")
}

func TestStartAndStop(t *testing.T) {
	r := newRig(t, clockwork.NewRealClock(), time.Hour, nil, send(1))
	require.NoError(t, r.modules.Start(context.Background()))
	assert.Error(t, r.modules.Start(context.Background()), "a second time")
	require.NoError(t, r.modules.Stop(context.Background()))
	require.NoError(t, r.modules.Stop(context.Background()))
	assert.Error(t, r.modules.Start(context.Background()), "after the stop")

	r = newRig(t, clockwork.NewRealClock(), time.Hour, nil, send(1))
	require.NoError(t, r.modules.Stop(context.Background()), "without a start")
	assert.Error(t, r.modules.Start(context.Background()), "after a stop without a start")
}

// TestFailedWritesSlowTheProducerDown is about a consumer that refuses at once,
// such as a fan-out with full queues. Without a pause, a large tick would lose all
// of its records in no time.
func TestFailedWritesSlowTheProducerDown(t *testing.T) {
	clock := clockwork.NewFakeClock()
	r := newRig(t, clock, time.Second, nil, send(12))
	var down sync.Mutex
	failing := true
	r.sink.take = func(context.Context, []*pluginv1.Record) []Failure {
		down.Lock()
		defer down.Unlock()
		if failing {
			return []Failure{{0, output.ErrQueueFull}}
		}
		return nil
	}
	r.start()
	r.advance(time.Second)
	r.idle()
	assert.Len(t, r.sink.records(), 1)
	began := clock.Now()
	for len(r.sink.records()) < 11 {
		r.advance(10 * time.Millisecond)
		r.idle()
	}
	assert.Greater(t, clock.Since(began), 2*time.Second, "the pauses grow")
	assert.Equal(t, 1, len(r.problems()), "one line a minute is enough")
	assert.EqualValues(t, 11, r.counter(t, "blitz.routing.records_dropped", "ward", "failed"))
	set := func(v bool) {
		down.Lock()
		defer down.Unlock()
		failing = v
	}
	set(false)
	r.advance(5 * time.Second)
	r.idle() // The next tick was late and has begun, so its records are through too.
	assert.Len(t, r.sink.records(), 24)
	set(true)
	r.advance(time.Second)
	r.idle()
	assert.Len(t, r.sink.records(), 25)
	r.advance(10 * time.Millisecond)
	r.idle()
	assert.Len(t, r.sink.records(), 26, "the pauses are short again")
}

// TestDroppedRecordsDoNotSlowTheProducerDown is the other side: the consumers are
// fine.
func TestDroppedRecordsDoNotSlowTheProducerDown(t *testing.T) {
	clock := clockwork.NewFakeClock()
	r := newRig(t, clock, time.Second, count.NewTracker(1), func(_ context.Context, _ *pluginv1.Tick, receive receiver) error {
		return receive([]*pluginv1.Record{record(alarmURL, ""), record("undeclared", ""), record(pumpURL, "a")})
	}).start()
	r.advance(time.Second)
	eventually(t, "the last record", func() bool { return len(r.sink.records()) == 1 })
	eventually(t, "the count", func() bool { return r.p.tracker.Emitted() == 1 })
}

func finished(t *testing.T, tracker *count.Tracker) {
	t.Helper()
	select {
	case <-tracker.Done():
	case <-time.After(patience):
		t.Fatal("the count was never reached")
	}
}

// TestCountEndsATick pins that the count is exact although it ends in the middle
// of a message, and that a reset starts another round.
func TestCountEndsATick(t *testing.T) {
	tracker := count.NewTracker(25)
	var mu sync.Mutex
	var ends []error
	r := newRig(t, clockwork.NewRealClock(), moment, tracker, func(_ context.Context, tick *pluginv1.Tick, receive receiver) error {
		var err error
		for i := 0; i < 5 && err == nil; i++ {
			var part []*pluginv1.Record
			for j := range 4 {
				part = append(part, record(pumpURL, fmt.Sprint(tick.GetIndex(), i, j)))
			}
			err = receive(part)
		}
		mu.Lock()
		defer mu.Unlock()
		ends = append(ends, err)
		return err
	}).start()
	finished(t, tracker)
	require.Never(t, func() bool { return len(r.sink.records()) != 25 }, 30*moment, moment)
	assert.Equal(t, upTo(2), r.plugin.indexes(), "nobody asks for records without a permit")
	mu.Lock()
	assert.NoError(t, ends[0])
	assert.Error(t, ends[1], "the plugin is told to stop")
	mu.Unlock()
	assert.EqualValues(t, 2, r.counter(t, "blitz.plugin.ticks", "completed"), "that is no failure")

	tracker.Reset()
	finished(t, tracker)
	assert.Len(t, r.sink.records(), 50)
	assert.Equal(t, upTo(4), r.plugin.indexes())
	assert.Zero(t, len(r.problems()))
}

// TestCountWithProblems has everything go wrong that can: records dropped,
// refused, and lost after they were taken, ticks without records and ticks that
// fail, from two plugins and with one tracker.
func TestCountWithProblems(t *testing.T) {
	const want = 500
	tracker := count.NewTracker(want)
	var mu sync.Mutex
	var sends sync.WaitGroup
	calls, arrived := 0, 0
	take := func(ctx context.Context, records []*pluginv1.Record) []Failure {
		mu.Lock()
		defer mu.Unlock()
		calls++
		n := calls
		if n%97 == 0 {
			return []Failure{{0, errDown}}
		}
		sent := count.Hold(ctx)
		sends.Go(func() { // The send happens later, as in most outputs.
			if n%7 == 0 {
				sent(errDown)
				return
			}
			mu.Lock()
			arrived++
			mu.Unlock()
			sent(nil)
		})
		assert.Len(t, records, 1)
		return nil
	}
	generate := func(ctx context.Context, tick *pluginv1.Tick, receive receiver) error {
		switch tick.GetIndex() % 4 {
		case 0:
			return nil
		case 1:
			if err := receive([]*pluginv1.Record{record(alarmURL, ""), record(pumpURL, ""), record("undeclared", ""), {}}); err != nil {
				return err
			}
			return status.Error(codes.Internal, "bug")
		}
		return send(5)(ctx, tick, receive)
	}
	for range 2 {
		r := newRig(t, clockwork.NewRealClock(), moment, tracker, generate)
		r.sink.take = take
		r.start()
	}
	finished(t, tracker)
	assert.EqualValues(t, want, tracker.Emitted())
	sends.Wait()
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, want, arrived)
}

// TestStopReturnsPermits pins that no permit is lost with a stop, so what is
// counted is what was delivered.
func TestStopReturnsPermits(t *testing.T) {
	tracker := count.NewTracker(3)
	r := newRig(t, clockwork.NewRealClock(), moment, tracker, send(10))
	r.sink.take = func(ctx context.Context, _ []*pluginv1.Record) []Failure {
		if len(r.sink.records()) == 1 {
			return nil
		}
		<-ctx.Done()
		return []Failure{{0, ctx.Err()}}
	}
	r.start()
	eventually(t, "the second record", func() bool { return len(r.sink.records()) == 2 })
	require.NoError(t, r.modules.Stop(context.Background()))
	assert.EqualValues(t, 1, tracker.Emitted())
	for i := range 2 {
		_, _, ok := tracker.Acquire()
		assert.True(t, ok, "permit %s", strconv.Itoa(i))
	}
}

func TestStopWhileTheCountIsReached(t *testing.T) {
	tracker := count.NewTracker(1)
	r := newRig(t, clockwork.NewRealClock(), moment, tracker, send(1)).start()
	finished(t, tracker)
	require.Never(t, func() bool { return len(r.sink.records()) > 1 }, 20*moment, moment)
	require.NoError(t, r.modules.Stop(context.Background()))
}

func TestNewProducers(t *testing.T) {
	_, err := NewProducers(Options{Telemetry: embed.TelemetrySettings{MeterProvider: badProvider{}}})
	require.ErrorIs(t, err, errDown)
	_, err = NewProducers(Options{Plugins: []PluginProducer{{Plugin: &pluginhost.Plugin{}, Rate: -1}}})
	require.Error(t, err)
	assert.False(t, errors.Is(err, errDown))

	none, err := NewProducers(Options{})
	require.NoError(t, err)
	assert.Equal(t, "plugins", none.Name())
	require.NoError(t, none.Start(context.Background()))
	require.NoError(t, none.Stop(context.Background()))
}

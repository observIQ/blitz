package condition

import (
	"math/rand"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/scaletest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

var start = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

const web = "system/web-01"

func at(d time.Duration) time.Time { return start.Add(d) }

func machine(id string) datagen.Endpoint { return datagen.Endpoint{MachineID: id} }

func program(id, software string) datagen.Endpoint {
	return datagen.Endpoint{MachineID: id, Software: software}
}

func TestNothingConfiguredIsNormal(t *testing.T) {
	var none *Set
	h := none.Hook(machine(web))
	require.Nil(t, h)
	require.Nil(t, h.Program("nginx"))
	require.Equal(t, h.Now(), h.At(time.Now().Add(time.Hour)))
	require.Equal(t, &State{Rate: 1, Latency: 1}, h.Now())
	require.False(t, h.DownForGood())
	require.Nil(t, NewSet(zap.NewNop(), clockwork.NewFakeClock(), nil))
	none.Replace(nil)
}

func TestStateFollowsTheClock(t *testing.T) {
	clock := clockwork.NewFakeClockAt(start)
	set := NewSet(zap.NewNop(), clock, []Effect{
		{Target: machine(web), From: at(10 * time.Second), Until: at(20 * time.Second), Absent: true},
		{Target: machine(web), From: at(20 * time.Second), Attributes: map[string]string{"os.version": "2"}},
		{Target: machine(web), From: at(30 * time.Second), Until: at(40 * time.Second), Rate: 0.5, ErrorShare: 0.25, Latency: 3},
	})
	h := set.Hook(machine(web))
	require.Equal(t, &State{Rate: 1, Latency: 1}, h.Now())
	clock.Advance(10*time.Second - 1)
	require.False(t, h.Now().Absent, "not before its time")
	clock.Advance(1)
	require.True(t, h.Now().Absent)
	clock.Advance(10 * time.Second)
	patched := &State{Rate: 1, Latency: 1, StartedAt: at(20 * time.Second), Attributes: map[string]any{"os.version": "2"}}
	require.Equal(t, patched, h.Now())
	clock.Advance(10 * time.Second)
	require.Equal(t, &State{Rate: 0.5, ErrorShare: 0.25, Latency: 3, StartedAt: at(20 * time.Second), Attributes: patched.Attributes}, h.Now())
	clock.Advance(10 * time.Second)
	require.Equal(t, patched, h.Now(), "over, and the new version stays")
}

func TestEffectsThatOverlapCombine(t *testing.T) {
	clock := clockwork.NewFakeClockAt(start)
	h := NewSet(zap.NewNop(), clock, []Effect{
		{Target: machine(web), From: at(1), Rate: 0.5, Latency: 2, ErrorShare: 0.1, Attributes: map[string]string{"v": "new", "b": "1"}},
		{Target: machine(web), From: at(0), Rate: 3, Latency: 2, ErrorShare: 0.4, Attributes: map[string]string{"v": "old", "a": "1"}},
	}).Hook(machine(web))
	clock.Advance(time.Second)
	require.Equal(t, &State{Rate: 1.5, Latency: 4, ErrorShare: 0.4, Attributes: map[string]any{"v": "new", "a": "1", "b": "1"}}, h.Now())
}

func TestFactorsOfManyEffectsAreBounded(t *testing.T) {
	var effects []Effect
	for range 200 { // the product is more than a float64 holds
		effects = append(effects, Effect{Target: machine(web), From: at(0), Rate: datagen.MaxFactor, Latency: datagen.MaxFactor})
	}
	h := NewSet(zap.NewNop(), clockwork.NewFakeClockAt(start), effects).Hook(machine(web))
	require.Equal(t, &State{Rate: datagen.MaxFactor, Latency: datagen.MaxFactor}, h.Now())
}

func TestAnEffectReachesWhatItNames(t *testing.T) {
	clock := clockwork.NewFakeClockAt(start)
	set := NewSet(zap.NewNop(), clock, []Effect{
		{Target: program(web, "nginx"), From: at(0), Until: at(time.Minute), Absent: true},
		{Target: machine("system/db-01"), From: at(0), Until: at(time.Minute), Absent: true},
	})
	h := set.Hook(machine(web))
	assert.False(t, h.Now().Absent, "a program that is down leaves its machine up")
	assert.True(t, h.Program("nginx").Now().Absent)
	assert.False(t, h.Program("PostgreSQL").Now().Absent)
	assert.True(t, set.Hook(program("system/db-01", "PostgreSQL")).Now().Absent, "a machine takes its programs down")
	assert.Same(t, h.Program("nginx"), set.Hook(program(web, "nginx")))
	clock.Advance(time.Minute)
	assert.Equal(t, at(time.Minute), h.Program("nginx").Now().StartedAt)
	assert.Zero(t, h.Now().StartedAt, "restarting a program is no reboot")
}

func TestReplaceChangesEveryHook(t *testing.T) {
	clock := clockwork.NewFakeClockAt(start)
	set := NewSet(zap.NewNop(), clock, []Effect{{Target: machine("system/other"), From: at(0), Absent: true}})
	h := set.Hook(machine(web))
	require.False(t, h.DownForGood())
	set.Replace([]Effect{{Target: machine(web), From: at(time.Second), Absent: true}})
	require.False(t, h.Now().Absent)
	require.False(t, h.DownForGood(), "not yet")
	clock.Advance(time.Second)
	require.True(t, h.Now().Absent)
	require.True(t, h.DownForGood())
	set.Replace(nil)
	require.False(t, h.Now().Absent)
}

func TestTheEffectListIsTheCallers(t *testing.T) {
	attrs := map[string]string{"v": "1"}
	h := NewSet(zap.NewNop(), clockwork.NewFakeClockAt(start), []Effect{{Target: machine(web), Attributes: attrs}}).Hook(machine(web))
	attrs["v"] = "2"
	require.Equal(t, "1", h.Now().Attributes["v"])
	require.Equal(t, "1", h.Program("late").Now().Attributes["v"])
}

func TestTransitionsAreLoggedOnce(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	clock := clockwork.NewFakeClockAt(start)
	h := NewSet(zap.New(core), clock, []Effect{
		{Target: program(web, "nginx"), From: at(time.Second), Until: at(2 * time.Second), Absent: true},
		{Target: program(web, "nginx"), From: at(3 * time.Second), Absent: true},
	}).Hook(program(web, "nginx"))
	for range 4 {
		h.Now()
		h.Now()
		clock.Advance(time.Second)
	}
	var got []string
	for _, e := range logs.All() {
		got = append(got, e.Message)
	}
	require.Equal(t, []string{"simulated outage began", "simulated outage ended", "simulated outage began, with no end"}, got)
	require.Equal(t, web, logs.All()[0].ContextMap()["machine"])
	require.Equal(t, "nginx", logs.All()[0].ContextMap()["software"])
}

func TestFailsAndStretch(t *testing.T) {
	r, untouched := rand.New(rand.NewSource(1)), rand.New(rand.NewSource(1))
	normal := (*Hook)(nil).Now()
	require.False(t, normal.Fails(r))
	require.Equal(t, time.Second, normal.Stretch(time.Second))
	require.Equal(t, untouched.Int63(), r.Int63(), "a normal state draws nothing")

	bad := &State{Rate: 1, Latency: 2.5, ErrorShare: 0.3}
	require.Equal(t, 2500*time.Millisecond, bad.Stretch(time.Second))
	failed := 0
	for range 10000 {
		if bad.Fails(r) {
			failed++
		}
	}
	require.InDelta(t, 3000, failed, 200)
}

func TestDrawPrefersFailures(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	isBad := func(n int) bool { return n == 7 }
	draws := 0
	draw := func() int { draws++; return r.Intn(10) }
	Draw(&State{Rate: 1, Latency: 1}, r, draw, isBad)
	require.Equal(t, 1, draws)
	require.Equal(t, 7, Draw(&State{ErrorShare: 1}, r, draw, isBad))
	Draw(&State{ErrorShare: 1}, r, draw, func(int) bool { return false }) // gives up
}

func TestPeersUseTheOneThatWorks(t *testing.T) {
	clock := clockwork.NewFakeClockAt(start)
	set := NewSet(zap.NewNop(), clock, []Effect{
		{Target: machine("a"), From: at(time.Second), Absent: true},
		{Target: machine("b"), From: at(2 * time.Second), Absent: true},
		{Target: machine("b"), From: at(time.Second), Latency: 2},
	})
	p := Peers{Servers: []*Hook{set.Hook(machine("a")), set.Hook(machine("b"))}}
	require.Equal(t, 1.0, p.StateAt(clock.Now()).Latency)
	require.Equal(t, 2.0, p.StateAt(clock.Now().Add(time.Second)).Latency)
	require.True(t, p.StateAt(clock.Now().Add(time.Hour)).Absent)
	clock.Advance(time.Second)
	require.Equal(t, 2.0, p.StateAt(clock.Now()).Latency)
	clock.Advance(time.Second)
	require.True(t, p.StateAt(clock.Now()).Absent)
	require.False(t, Peers{}.StateAt(clock.Now()).Absent)
}

// The standby is up from the start, but nobody has turned to it yet.
func TestPeersBehindALinkThatIsDown(t *testing.T) {
	link := Link(program("web", "node"), "database")
	require.NotEqual(t, link, Link(program("web", "node"), "cache"))
	set := NewSet(zap.NewNop(), clockwork.NewFakeClockAt(start), []Effect{
		{Target: link, From: at(time.Second), Until: at(2 * time.Second), Absent: true},
		{Target: machine("a"), From: at(time.Second), Absent: true},
	})
	p := Peers{Servers: []*Hook{set.Hook(machine("a")), set.Hook(machine("b"))}, Link: set.Hook(link)}
	require.Nil(t, set.Hook(program("web", "node")).Changes(), "the program itself goes on")
	require.False(t, p.StateAt(start).Absent)
	require.True(t, p.StateAt(at(time.Second)).Absent)
	require.False(t, p.StateAt(at(2*time.Second)).Absent)
	for second, want := range []int{0, 0, 1} {
		i, state := p.At(at(time.Duration(second) * time.Second))
		require.Equal(t, want, i, "at %d s", second)
		require.Equal(t, second == 1, state.Absent, "at %d s", second)
	}
}

func TestAStateInThePast(t *testing.T) {
	clock := clockwork.NewFakeClockAt(start)
	h := NewSet(zap.NewNop(), clock, []Effect{{Target: machine(web), From: at(time.Second), Until: at(2 * time.Second), Rate: 3}}).Hook(machine(web))
	clock.Advance(time.Hour)
	require.Equal(t, 1.0, h.At(start).Rate)
	require.Equal(t, 3.0, h.At(at(time.Second)).Rate)
	require.Equal(t, 1.0, h.At(at(2*time.Second)).Rate)
	require.Equal(t, 1.0, (*Hook)(nil).At(start).Rate)
}

func TestHooksAreSafeForConcurrentUse(_ *testing.T) {
	clock := clockwork.NewFakeClockAt(start)
	effects := []Effect{{Target: machine(web), From: at(time.Second), Until: at(2 * time.Second), Absent: true}}
	set := NewSet(zap.NewNop(), clock, effects)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 500 {
				set.Hook(program(web, "nginx")).Now()
				set.Hook(machine(web)).DownForGood()
			}
		})
	}
	for range 100 {
		set.Replace(effects)
		clock.Advance(20 * time.Millisecond)
	}
	wg.Wait()
}

// The cost of a generator that has no hook, of one whose machine nothing
// happens to, and of one in the middle of a long timeline.
func BenchmarkNow(b *testing.B) {
	var many []Effect
	for i := range 200 {
		many = append(many, Effect{Target: machine(web), From: at(time.Duration(i) * time.Second), Until: at(time.Duration(i)*time.Second + 1), Rate: 2})
	}
	set := NewSet(zap.NewNop(), clockwork.NewRealClock(), many)
	for name, h := range map[string]*Hook{"none": nil, "quiet": set.Hook(machine("x")), "timeline": set.Hook(machine(web))} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if h.Now().Absent {
					b.Fatal("absent")
				}
			}
		})
	}
}

// Only what stopped has started again. What was cut off comes back as it was.
func TestIsolationIsNoRestart(t *testing.T) {
	clock := clockwork.NewFakeClockAt(start)
	h := NewSet(zap.NewNop(), clock, []Effect{
		{Target: machine(web), From: at(10 * time.Second), Until: at(20 * time.Second), Absent: true, Isolated: true},
		// The machine stops while it is cut off, and is up again before it is
		// back on the network.
		{Target: machine(web), From: at(30 * time.Second), Until: at(60 * time.Second), Absent: true, Isolated: true},
		{Target: machine(web), From: at(40 * time.Second), Until: at(50 * time.Second), Absent: true},
	}).Hook(machine(web))
	for _, want := range []struct {
		at              time.Duration
		absent, stopped bool
		started         time.Time
	}{
		{10 * time.Second, true, false, time.Time{}},
		{20 * time.Second, false, false, time.Time{}},
		{30 * time.Second, true, false, time.Time{}},
		{40 * time.Second, true, true, time.Time{}},
		{50 * time.Second, true, false, at(50 * time.Second)},
		{60 * time.Second, false, false, at(50 * time.Second)},
	} {
		clock.Advance(at(want.at).Sub(clock.Now()))
		s := h.Now()
		require.Equal(t, want.absent, s.Absent, "absent at %s", want.at)
		require.Equal(t, want.stopped, s.Stopped, "stopped at %s", want.at)
		require.Equal(t, want.started, s.StartedAt, "started at %s", want.at)
	}
}

func TestTimeIsThatOfTheClock(t *testing.T) {
	require.Equal(t, start, NewSet(zap.NewNop(), clockwork.NewFakeClockAt(start), []Effect{{}}).Hook(machine(web)).Time())
	var none *Hook
	require.WithinDuration(t, time.Now(), none.Time(), time.Minute)
}

func TestStatesOfAnyTime(t *testing.T) {
	set := NewSet(zap.NewNop(), clockwork.NewFakeClockAt(start), []Effect{
		{Target: machine("a"), From: at(10 * time.Second), Until: at(20 * time.Second), Absent: true},
	})
	a, b := set.Hook(machine("a")), set.Hook(machine("b"))
	for d, absent := range map[time.Duration]bool{-time.Hour: false, 10*time.Second - 1: false, 10 * time.Second: true, 20*time.Second - 1: true, 20 * time.Second: false} {
		require.Equal(t, absent, a.At(at(d)).Absent, d)
		i, state := Peers{Servers: []*Hook{a, b}}.At(at(d))
		require.Equal(t, map[bool]int{false: 0, true: 1}[absent], i)
		require.False(t, state.Absent)
		i, state = Peers{Servers: []*Hook{b, a}}.At(at(d))
		require.Zero(t, i)
		require.False(t, state.Absent)
	}
	i, state := Peers{Servers: []*Hook{a, a}}.At(at(10 * time.Second))
	require.Equal(t, 1, i, "the last one, when all are down")
	require.True(t, state.Absent)

	require.Equal(t, []time.Time{at(10 * time.Second), at(20 * time.Second)}, a.Changes())
	require.Empty(t, b.Changes())
	revision := a.Revision()
	require.Equal(t, revision, b.Revision())
	set.Replace(nil)
	require.NotEqual(t, revision, a.Revision())
	require.Empty(t, a.Changes())

	var none *Hook
	require.False(t, a.At(at(15*time.Second)).Absent)
	require.Equal(t, none.Now(), none.At(start))
	require.Nil(t, none.Changes())
	require.Zero(t, none.Revision())
}

func TestBooted(t *testing.T) {
	launched := start
	on := machine(web)
	h := NewSet(zap.NewNop(), clockwork.NewFakeClockAt(launched), []Effect{
		{Target: on, From: at(time.Hour), Until: at(2 * time.Hour), Absent: true},
		{Target: on, From: at(3 * time.Hour), Until: at(4 * time.Hour), Absent: true, Isolated: true},
	}).Hook(on)
	require.Equal(t, launched, h.Booted(at(time.Minute), launched))
	require.Equal(t, at(2*time.Hour), h.Booted(at(150*time.Minute), launched))
	require.Equal(t, at(2*time.Hour), h.Booted(at(5*time.Hour), launched), "it ran on while it was cut off")
	require.Equal(t, at(2*time.Hour), h.Booted(at(5*time.Hour), at(4*time.Hour)), "a reboot before this instance was launched")
	require.Equal(t, at(-time.Minute), h.Booted(at(-time.Minute), launched), "a clock that is behind")
	var none *Hook
	require.Equal(t, launched, none.Booted(at(time.Minute), launched))
}

// Every machine has a hook, and there can be an effect on each.
func TestHooksGrowWithTheFleet(t *testing.T) {
	scaletest.RequireLinear(t, 1000, func(machines int) func() {
		var effects []Effect
		for i := range machines {
			effects = append(effects, Effect{Target: machine(strconv.Itoa(i)), From: start, Until: at(time.Hour), Absent: true})
		}
		return func() {
			set := NewSet(zap.NewNop(), clockwork.NewFakeClockAt(start), effects)
			for i := range machines {
				set.Hook(machine(strconv.Itoa(i)))
			}
		}
	})
}

func TestAHookTakesLinearTimeForEffectsInTurn(t *testing.T) {
	scaletest.RequireLinear(t, 2000, func(effects int) func() {
		var all []Effect
		for i := range effects {
			all = append(all, Effect{Target: machine(web), From: at(time.Duration(i) * time.Minute), Until: at(time.Duration(i)*time.Minute + time.Second), Absent: true})
		}
		set := NewSet(zap.NewNop(), clockwork.NewFakeClockAt(start), all)
		return func() { set.Hook(machine(web)) }
	})
}

// The effects that hold count in the order in which they began, whatever began or ended
// in between.
func TestTheStateIsThatOfTheEffectsThatHold(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for range 200 {
		var all []Effect
		for i := range 12 {
			e := Effect{Target: machine(web), From: at(time.Duration(r.Intn(20))), Rate: 1 + r.Float64(), Attributes: map[string]string{"v": strconv.Itoa(i)}}
			if r.Intn(4) > 0 {
				e.Until = e.From.Add(time.Duration(r.Intn(8)))
			}
			all = append(all, e)
		}
		h := NewSet(zap.NewNop(), clockwork.NewFakeClockAt(start), all).Hook(machine(web))
		sorted := slices.Clone(all)
		slices.SortStableFunc(sorted, func(a, b Effect) int { return a.From.Compare(b.From) })
		for i := range 30 {
			now := at(time.Duration(i))
			want := &State{Rate: 1, Latency: 1}
			for _, e := range sorted {
				if !e.From.After(now) && (e.Until.IsZero() || e.Until.After(now)) {
					want.Rate *= e.Rate
					want.Attributes = map[string]any{"v": e.Attributes["v"]}
				}
			}
			require.Equal(t, want, h.At(now))
		}
	}
}

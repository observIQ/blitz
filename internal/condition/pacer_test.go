package condition

import (
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// nextAt runs p on clock until it is ready, and returns when that was.
func nextAt(t *testing.T, clock *clockwork.FakeClock, p *Pacer, wait time.Duration) time.Duration {
	t.Helper()
	for range 10000 {
		require.Positive(t, wait)
		require.LessOrEqual(t, wait, time.Second, "it looks again at least every second, for a changed schedule")
		clock.Advance(wait)
		var ok bool
		if wait, ok = p.Ready(); ok {
			return clock.Now().Sub(start)
		}
	}
	t.Fatal("never ready")
	return 0
}

func TestPacerWithoutAHook(t *testing.T) {
	p := NewPacer(Source{})
	require.Equal(t, time.Hour, p.Start(time.Hour))
	_, ok := p.Ready()
	require.True(t, ok)
	require.Equal(t, time.Hour, p.Again(time.Hour))
}

// Segments that begin and end while a generator waits for its next record.
func TestPacerNoticesWhatHappensWhileItWaits(t *testing.T) {
	const m, s = time.Minute, time.Second
	for name, tc := range map[string]struct {
		effects []Effect
		steady  bool
		want    time.Duration
	}{
		"nothing":              {nil, false, 10 * m},
		"slower from halfway":  {[]Effect{{From: at(5 * m), Rate: 0.5}}, false, 15 * m},
		"faster from halfway":  {[]Effect{{From: at(5 * m), Rate: 5}}, false, 6 * m},
		"a short outage":       {[]Effect{{From: at(2 * m), Until: at(2*m + 15*s), Absent: true}}, false, 10*m + 15*s},
		"an outage at the end": {[]Effect{{From: at(9 * m), Until: at(30 * m), Absent: true}}, false, 31 * m},
		"a slow while":         {[]Effect{{From: at(2 * m), Until: at(4 * m), Rate: 0.25}}, false, 11*m + 30*s},
		"a steady interval":    {[]Effect{{From: at(0), Rate: 4}, {From: at(m), Until: at(2 * m), Absent: true}}, true, 11 * m},
	} {
		t.Run(name, func(t *testing.T) {
			clock := clockwork.NewFakeClockAt(start)
			for i := range tc.effects {
				tc.effects[i].Target = machine(web)
			}
			set := NewSet(zap.NewNop(), clock, append(tc.effects, Effect{Target: machine("x"), Absent: true}))
			p := NewPacer(Source{Hook: set.Hook(machine(web)), Share: 1, Steady: tc.steady})
			require.InDelta(t, tc.want, nextAt(t, clock, p, p.Start(10*m)), float64(time.Millisecond))
		})
	}
}

func TestPacerKeepsItsCadence(t *testing.T) {
	clock := clockwork.NewFakeClockAt(start)
	h := NewSet(zap.NewNop(), clock, []Effect{{Target: machine(web), From: at(0), Rate: 2}}).Hook(machine(web))
	p := NewPacer(Source{Hook: h, Share: 1})
	p.Start(time.Second)
	clock.Advance(600 * time.Millisecond) // 100 ms late
	_, ok := p.Ready()
	require.True(t, ok)
	require.InDelta(t, 400*time.Millisecond, p.Again(time.Second), float64(time.Microsecond))
}

func TestPacerFollowsAReplacedSchedule(t *testing.T) {
	clock := clockwork.NewFakeClockAt(start)
	set := NewSet(zap.NewNop(), clock, []Effect{{Target: machine(web), From: at(0), Absent: true}})
	p := NewPacer(Source{Hook: set.Hook(machine(web)), Share: 1})
	wait := p.Start(100 * time.Millisecond)
	for range 5 {
		clock.Advance(wait)
		var ok bool
		wait, ok = p.Ready()
		require.False(t, ok)
	}
	set.Replace(nil)
	clock.Advance(wait)
	_, ok := p.Ready()
	require.True(t, ok)
}

// A generator that speaks for two machines slows down by the share of the one
// that is down.
func TestPacerOfTwoMachines(t *testing.T) {
	clock := clockwork.NewFakeClockAt(start)
	set := NewSet(zap.NewNop(), clock, []Effect{{Target: machine("a"), From: at(0), Until: at(time.Hour), Absent: true}})
	p := NewPacer(Source{Hook: set.Hook(machine("a")), Share: 0.75}, Source{Hook: set.Hook(machine("b")), Share: 0.25})
	require.InDelta(t, 400*time.Millisecond, nextAt(t, clock, p, p.Start(100*time.Millisecond)), float64(time.Microsecond))

	// Nothing can happen to the second one.
	p = NewPacer(Source{Hook: set.Hook(machine("a")), Share: 0.75}, Source{Share: 0.25})
	require.InDelta(t, 400*time.Millisecond, p.Start(100*time.Millisecond), float64(time.Microsecond))
}

// An outage that begins at the very moment a record is due stops that record.
func TestPacerAtTheEdgeOfAnOutage(t *testing.T) {
	clock := clockwork.NewFakeClockAt(start)
	h := NewSet(zap.NewNop(), clock, []Effect{{Target: machine(web), From: at(time.Second), Until: at(3 * time.Second), Absent: true}}).Hook(machine(web))
	p := NewPacer(Source{Hook: h, Share: 1})
	require.Equal(t, 3*time.Second, nextAt(t, clock, p, p.Start(time.Second)))
}

// Several short segments within one look ahead.
func TestPacerWalksThroughShortSegments(t *testing.T) {
	clock := clockwork.NewFakeClockAt(start)
	const ms = time.Millisecond
	h := NewSet(zap.NewNop(), clock, []Effect{
		{Target: machine(web), From: at(100 * ms), Until: at(200 * ms), Absent: true},
		{Target: machine(web), From: at(300 * ms), Until: at(500 * ms), Absent: true},
		{Target: machine(web), From: at(300 * ms), Until: at(300 * ms), Rate: 9}, // no time at all
	}).Hook(machine(web))
	p := NewPacer(Source{Hook: h, Share: 1})
	require.InDelta(t, 600*ms, p.Start(300*ms), float64(time.Microsecond))
	require.Equal(t, time.Second, p.Start(800*ms), "no longer than the next look")
}

// A generator that waits asks for nothing, so its pacer has to notice.
func TestAPacerLogsTheOutageItWaitsFor(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	clock := clockwork.NewFakeClockAt(start)
	h := NewSet(zap.New(core), clock, []Effect{{Target: machine(web), From: at(time.Second), Until: at(3 * time.Second), Absent: true}}).Hook(machine(web))
	p := NewPacer(Source{Hook: h, Share: 1})
	nextAt(t, clock, p, p.Start(2*time.Second))
	require.Equal(t, 1, logs.FilterMessage("simulated outage began").Len())
	require.Equal(t, 1, logs.FilterMessage("simulated outage ended").Len())
}

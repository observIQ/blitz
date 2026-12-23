package condition

import (
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func hookWith(effects ...Effect) (*Hook, *clockwork.FakeClock) {
	clock := clockwork.NewFakeClockAt(start)
	for i := range effects {
		effects[i].Target.MachineID = web
	}
	return NewSet(zap.NewNop(), clock, effects).Hook(machine(web)), clock
}

func TestAComponentFailsWithoutTheMachine(t *testing.T) {
	h, clock := hookWith(
		Effect{From: at(time.Minute), Until: at(3 * time.Minute), Component: "fan-1", Health: HealthDegraded, Absent: true, Rate: 9},
		Effect{From: at(2 * time.Minute), Until: at(4 * time.Minute), Component: "fan-1", Health: HealthFailed},
		Effect{From: at(2 * time.Minute), Until: at(4 * time.Minute), Component: "disk-1", Health: HealthPredictedFailure},
		Effect{From: at(2*time.Minute + 1), Until: at(4 * time.Minute), Component: "disk-1", Health: HealthDegraded},
		Effect{From: at(4 * time.Minute), Until: at(5 * time.Minute), Feed: "a", PowerLost: true},
	)
	require.Empty(t, h.Now().Components)
	require.False(t, h.Now().ComponentFailed("fan-1"))
	clock.Advance(time.Minute)
	require.Equal(t, &State{Rate: 1, Latency: 1, Components: map[string]Health{"fan-1": HealthDegraded}}, h.Now(), "the machine itself goes on")
	require.False(t, h.Now().ComponentFailed("fan-1"), "degraded is not failed")
	clock.Advance(time.Minute + 1)
	require.Equal(t, map[string]Health{"fan-1": HealthFailed, "disk-1": HealthPredictedFailure}, h.Now().Components, "the worst counts")
	require.True(t, h.Now().ComponentFailed("fan-1"))
	require.False(t, h.Now().FeedFailed("a"))
	clock.Advance(2 * time.Minute)
	require.Equal(t, &State{Rate: 1, Latency: 1, Feeds: map[string]bool{"a": true}}, h.Now())
	require.True(t, h.Now().FeedFailed("a"))
	require.False(t, h.Now().FeedFailed("b"))
	clock.Advance(time.Minute)
	require.Equal(t, &State{Rate: 1, Latency: 1}, h.Now())
}

func TestLosingPowerStopsTheMachine(t *testing.T) {
	h, clock := hookWith(
		Effect{From: at(time.Minute), Until: at(2 * time.Minute), PowerLost: true},
		Effect{From: at(3 * time.Minute), Until: at(4 * time.Minute), Absent: true},
		Effect{From: at(3 * time.Minute), Until: at(5 * time.Minute), Absent: true, Isolated: true},
	)
	clock.Advance(time.Minute)
	require.Equal(t, &State{Absent: true, Stopped: true, PowerLost: true, Rate: 1, Latency: 1}, h.Now())
	clock.Advance(time.Minute)
	require.Equal(t, at(2*time.Minute), h.Now().StartedAt, "it starts when the power is back")
	clock.Advance(time.Minute)
	require.True(t, h.Now().Stopped && h.Now().Isolated)
	clock.Advance(time.Minute)
	require.True(t, h.Now().Absent && h.Now().Isolated && !h.Now().Stopped)
}

func TestHistory(t *testing.T) {
	type stretch struct {
		from, to time.Time
		absent   bool
	}
	past := func(h *Hook) (out []stretch) {
		h.History(func(from, to time.Time, s *State) { out = append(out, stretch{from, to, s.Absent}) })
		return out
	}
	h, clock := hookWith(Effect{From: at(time.Minute), Until: at(2 * time.Minute), Absent: true})
	require.Equal(t, []stretch{{time.Time{}, start, false}}, past(h))
	clock.Advance(90 * time.Second)
	require.Equal(t, []stretch{{time.Time{}, at(time.Minute), false}, {at(time.Minute), at(90 * time.Second), true}}, past(h))
	clock.Advance(time.Hour)
	require.Len(t, past(h), 3)
	require.Equal(t, stretch{at(2 * time.Minute), clock.Now(), false}, past(h)[2])

	h, _ = hookWith(Effect{Until: at(time.Minute), Absent: true})
	require.Equal(t, []stretch{{time.Time{}, start, true}}, past(h), "an effect without a beginning has always been")

	before := time.Now()
	none := past(nil)
	require.Len(t, none, 1)
	require.False(t, none[0].to.Before(before))
}

// A management controller goes on while the machine is stopped.
func TestPacerOutOfBand(t *testing.T) {
	const m = time.Minute
	for name, tc := range map[string]struct {
		effect        Effect
		band, outBand time.Duration
	}{
		"a crash":                {Effect{Absent: true}, 12 * m, 10 * m},
		"the network":            {Effect{Absent: true, Isolated: true}, 12 * m, 12 * m},
		"the power":              {Effect{PowerLost: true}, 12 * m, 12 * m},
		"a component of it only": {Effect{Component: "psu-1", Health: HealthFailed}, 10 * m, 10 * m},
	} {
		t.Run(name, func(t *testing.T) {
			tc.effect.From, tc.effect.Until = at(m), at(3*m)
			for outOfBand, want := range map[bool]time.Duration{false: tc.band, true: tc.outBand} {
				h, clock := hookWith(tc.effect)
				p := NewPacer(Source{Hook: h, Share: 1, Steady: true, OutOfBand: outOfBand})
				require.InDelta(t, want, nextAt(t, clock, p, p.Start(10*m)), float64(time.Millisecond), "out of band: %t", outOfBand)
			}
		})
	}
}

func TestSourceDownForGood(t *testing.T) {
	require.False(t, Source{}.DownForGood())
	stopped, _ := hookWith(Effect{Absent: true})
	require.True(t, Source{Hook: stopped}.DownForGood())
	require.False(t, Source{Hook: stopped, OutOfBand: true}.DownForGood())
	dark, _ := hookWith(Effect{PowerLost: true})
	require.True(t, Source{Hook: dark, OutOfBand: true}.DownForGood())
	back, _ := hookWith(Effect{PowerLost: true, Until: at(time.Minute)})
	require.False(t, Source{Hook: back, OutOfBand: true}.DownForGood())
}

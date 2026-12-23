package pacing

import (
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestNewWriteBackoffStartsAtTheRate pins that the first interval is the rate
// (within the library's 50% jitter), not its 500ms default, and that a rate
// above 5s still paces the worker at the rate.
func TestNewWriteBackoffStartsAtTheRate(t *testing.T) {
	for _, rate := range []time.Duration{time.Millisecond, 10 * time.Second} {
		bo := NewWriteBackoff(rate, nil)
		first := bo.NextBackOff()
		require.GreaterOrEqual(t, first, rate/2, "rate %s", rate)
		require.LessOrEqual(t, first, rate*3/2, "rate %s", rate)
		require.Equal(t, max(5*time.Second, rate), bo.MaxInterval)
		require.Zero(t, bo.MaxElapsedTime, "never gives up")
	}
}

// TestAwaitWakeRestartsAtTheRate pins that a wake rearms the timer at the
// rate, not at a backoff grown by earlier wakes: a parked worker did not fail.
func TestAwaitWakeRestartsAtTheRate(t *testing.T) {
	bo := NewWriteBackoff(time.Millisecond, nil)
	for range 30 {
		bo.NextBackOff() // grown to the 5s cap
	}
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	wait := make(chan struct{})
	close(wait)

	require.True(t, AwaitWake(make(chan struct{}), wait, bo, timer))
	select {
	case <-timer.C:
	case <-time.After(time.Second):
		t.Fatal("timer rearmed at the grown backoff, not the rate")
	}
}

// TestAwaitWakeStops pins that a closed stop channel ends the wait.
func TestAwaitWakeStops(t *testing.T) {
	stop := make(chan struct{})
	close(stop)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	require.False(t, AwaitWake(stop, make(chan struct{}), NewWriteBackoff(time.Millisecond, nil), timer))
}

// outage is a hook on a machine that is down for the given time from now on.
func outage(clock clockwork.Clock, d time.Duration) *condition.Hook {
	on := datagen.Endpoint{MachineID: "system/web-01"}
	now := clock.Now()
	return condition.NewSet(zap.NewNop(), clock, []condition.Effect{{Target: on, From: now, Until: now.Add(d), Absent: true}}).Hook(on)
}

// TestBackoffHoldsWhileTheMachineIsDown pins that a worker whose timer fires
// during an outage is told to go on waiting, with the timer armed again.
func TestBackoffHoldsWhileTheMachineIsDown(t *testing.T) {
	clock := clockwork.NewFakeClock()
	bo := NewWriteBackoff(time.Millisecond, outage(clock, 20*time.Millisecond))
	require.Greater(t, bo.NextBackOff(), 20*time.Millisecond)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	require.True(t, bo.Hold(timer))
	select {
	case <-timer.C:
	case <-time.After(5 * time.Second):
		t.Fatal("the timer was not armed")
	}
	clock.Advance(25 * time.Millisecond)
	require.False(t, bo.Hold(timer))
}

func TestBackoffWithoutAHookNeverHolds(t *testing.T) {
	bo := NewWriteBackoff(time.Millisecond, nil)
	bo.NextBackOff()
	require.False(t, bo.Hold(nil))
}

func TestTickerWithoutAHook(t *testing.T) {
	ticker := NewTicker(time.Millisecond, condition.Source{})
	defer ticker.Stop()
	for range 3 {
		<-ticker.C
		require.False(t, ticker.Hold())
	}
}

func TestTickerPausesDuringAnOutage(t *testing.T) {
	clock := clockwork.NewFakeClock()
	ticker := NewTicker(time.Millisecond, condition.Source{Hook: outage(clock, 20*time.Millisecond), Share: 1})
	defer ticker.Stop()
	<-ticker.C
	require.True(t, ticker.Hold())
	<-ticker.C
	require.True(t, ticker.Hold())
	clock.Advance(25 * time.Millisecond)
	<-ticker.C
	require.False(t, ticker.Hold())
	clock.Advance(time.Millisecond)
	<-ticker.C
	require.False(t, ticker.Hold(), "and goes on at its rate")
}

// The cost of pacing one record: as it was before machines had a state, without
// a hook, and with one.
func BenchmarkPacing(b *testing.B) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	plain := NewWriteBackoff(time.Hour, nil)
	b.Run("backoff alone", func(b *testing.B) {
		for b.Loop() {
			plain.ExponentialBackOff.NextBackOff()
		}
	})
	quiet := outage(clockwork.NewRealClock(), 0)
	for name, bo := range map[string]*Backoff{"no hook": plain, "hook": NewWriteBackoff(time.Hour, quiet)} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				bo.NextBackOff()
				bo.Hold(timer)
			}
		})
	}
}

package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/generator/count"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
	"go.uber.org/zap/zaptest/observer"
)

// captureSignal returns a waiting hook that reports each channel capture,
// so a test can land a reset strictly after the wait took the old channels.
func captureSignal() (<-chan struct{}, func()) {
	captured := make(chan struct{}, 8)
	return captured, func() { captured <- struct{}{} }
}

func awaitCapture(t *testing.T, captured <-chan struct{}) {
	t.Helper()
	select {
	case <-captured:
	case <-time.After(5 * time.Second):
		t.Fatal("waitForFinish never took the tracker's channels")
	}
}

// deliver takes and commits n permits.
func deliver(t *testing.T, tracker *count.Tracker, n int) {
	t.Helper()
	for range n {
		p, _, ok := tracker.Acquire()
		require.True(t, ok)
		p.Commit()
	}
}

// TestWaitForFinishExitSurvivesMidRunReset pins that a reset (SIGUSR1) before
// the count is reached does not strand the exit-mode wait on the channel the
// reset replaced: the run still ends when the refilled count is reached.
func TestWaitForFinishExitSurvivesMidRunReset(t *testing.T) {
	t.Parallel()
	captured, waiting := captureSignal()
	tracker := count.NewTracker(2)
	done := make(chan struct{})
	go func() {
		assert.NoError(t, waitForFinish(context.Background(), zaptest.NewLogger(t), clockwork.NewRealClock(), tracker, &count.Sources{}, "exit", waiting))
		close(done)
	}()

	awaitCapture(t, captured)
	deliver(t, tracker, 1)
	tracker.Reset()
	deliver(t, tracker, 2)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("exit-mode wait never returned after the refilled count was reached")
	}
}

// TestWaitForFinishIdleSurvivesMidRunReset pins the idle-mode counterpart:
// after a mid-run reset, reaching the refilled count still moves the run to
// idle, and cancelling the context ends the wait.
func TestWaitForFinishIdleSurvivesMidRunReset(t *testing.T) {
	t.Parallel()
	captured, waiting := captureSignal()
	core, logs := observer.New(zap.InfoLevel)
	tracker := count.NewTracker(2)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		assert.NoError(t, waitForFinish(ctx, zap.New(core), clockwork.NewRealClock(), tracker, &count.Sources{}, "idle", waiting))
		close(done)
	}()

	awaitCapture(t, captured)
	deliver(t, tracker, 1)
	tracker.Reset()
	deliver(t, tracker, 2)
	require.Eventually(t, func() bool {
		return logs.FilterMessageSnippet("idling").Len() == 1
	}, 5*time.Second, 5*time.Millisecond, "delivering the refilled count moves the run to idle")

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("idle-mode wait never returned after cancel")
	}
}

// TestWaitForFinishReturnsOnCancel pins that cancelling the context ends the
// wait before the count is reached and while idling after it.
func TestWaitForFinishReturnsOnCancel(t *testing.T) {
	t.Parallel()
	for name, reach := range map[string]bool{"before the count": false, "while idling": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			core, logs := observer.New(zap.InfoLevel)
			tracker := count.NewTracker(1)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				assert.NoError(t, waitForFinish(ctx, zap.New(core), clockwork.NewRealClock(), tracker, &count.Sources{}, "idle", nil))
				close(done)
			}()
			if reach {
				deliver(t, tracker, 1)
				require.Eventually(t, func() bool { return logs.FilterMessageSnippet("idling").Len() == 1 },
					5*time.Second, 5*time.Millisecond)
			}
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("wait never returned after cancel")
			}
		})
	}
}

// TestWaitForFinishIdleRestartsAndIdlesAgain pins the idle cycle: the count
// is reached and the run idles, a reset (SIGUSR1) restarts it, and reaching
// the refilled count idles it again.
func TestWaitForFinishIdleRestartsAndIdlesAgain(t *testing.T) {
	t.Parallel()
	core, logs := observer.New(zap.InfoLevel)
	tracker := count.NewTracker(1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		assert.NoError(t, waitForFinish(ctx, zap.New(core), clockwork.NewRealClock(), tracker, &count.Sources{}, "idle", nil))
		close(done)
	}()
	logged := func(snippet string, n int) func() bool {
		return func() bool { return logs.FilterMessageSnippet(snippet).Len() == n }
	}

	deliver(t, tracker, 1)
	require.Eventually(t, logged("idling", 1), 5*time.Second, 5*time.Millisecond)
	tracker.Reset()
	require.Eventually(t, logged("Generation restarted", 1), 5*time.Second, 5*time.Millisecond)
	deliver(t, tracker, 1)
	require.Eventually(t, logged("idling", 2), 5*time.Second, 5*time.Millisecond,
		"the refilled count idles the run again")

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("idle-mode wait never returned after cancel")
	}
}

// lostRun waits on a count of 2, of which 1 is delivered, whose only source can
// go on no longer once lost is set.
func lostRun(t *testing.T, onFinish string) (clock *clockwork.FakeClock, tracker *count.Tracker, lost *atomic.Bool, logs *observer.ObservedLogs, done chan error, cancel func()) {
	clock, tracker, lost = clockwork.NewFakeClock(), count.NewTracker(2), &atomic.Bool{}
	core, logs := observer.New(zap.InfoLevel)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sources := &count.Sources{}
	sources.Join("every machine is down for good", func() bool { return !lost.Load() })
	deliver(t, tracker, 1)
	done = make(chan error, 1)
	go func() { done <- waitForFinish(ctx, zap.New(core), clock, tracker, sources, onFinish, nil) }()
	return clock, tracker, lost, logs, done, cancel
}

const lostMessage = "1 of 2 records delivered, every machine is down for good"

// TestWaitForFinishEndsALostRun pins that a count which can never be reached
// ends the run with an error instead of hanging.
func TestWaitForFinishEndsALostRun(t *testing.T) {
	t.Parallel()
	clock, _, lost, _, done, _ := lostRun(t, "exit")
	require.Never(t, func() bool { clock.Advance(time.Second); return len(done) > 0 }, 50*time.Millisecond, 5*time.Millisecond)
	lost.Store(true)
	require.Eventually(t, func() bool { clock.Advance(time.Second); return len(done) > 0 }, 5*time.Second, 5*time.Millisecond)
	require.EqualError(t, <-done, lostMessage)
}

// TestWaitForFinishIdlesOnALostRun pins that idle mode reports the lost run once
// and stays up, and that a restart starts over.
func TestWaitForFinishIdlesOnALostRun(t *testing.T) {
	t.Parallel()
	clock, tracker, lost, logs, done, cancel := lostRun(t, "idle")
	lost.Store(true)
	reported := func(n int) func() bool {
		return func() bool {
			clock.Advance(time.Second)
			return logs.FilterMessageSnippet("can never be reached").Len() >= n
		}
	}
	require.Eventually(t, reported(1), 5*time.Second, 5*time.Millisecond)
	require.Equal(t, lostMessage, logs.FilterMessageSnippet("can never be reached").All()[0].ContextMap()["error"])
	require.Never(t, reported(2), 50*time.Millisecond, 5*time.Millisecond)

	lost.Store(false)
	tracker.Reset()
	deliver(t, tracker, 2)
	require.Eventually(t, func() bool { return logs.FilterMessageSnippet("idling (SIGUSR1").Len() == 1 }, 5*time.Second, 5*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
}

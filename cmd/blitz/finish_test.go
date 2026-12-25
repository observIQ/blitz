package main

import (
	"context"
	"errors"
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

// counting returns the counts of a run that has one.
func counting(tracker *count.Tracker, sources *count.Sources) *finiteCounts {
	return &finiteCounts{all: []*finiteCount{{tracker: tracker, sources: sources, drawn: true}}}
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
		assert.NoError(t, waitForFinish(context.Background(), zaptest.NewLogger(t), clockwork.NewRealClock(), counting(tracker, &count.Sources{}), "exit", waiting))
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
		assert.NoError(t, waitForFinish(ctx, zap.New(core), clockwork.NewRealClock(), counting(tracker, &count.Sources{}), "idle", waiting))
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
				assert.NoError(t, waitForFinish(ctx, zap.New(core), clockwork.NewRealClock(), counting(tracker, &count.Sources{}), "idle", nil))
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
		assert.NoError(t, waitForFinish(ctx, zap.New(core), clockwork.NewRealClock(), counting(tracker, &count.Sources{}), "idle", nil))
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
	go func() { done <- waitForFinish(ctx, zap.New(core), clock, counting(tracker, sources), onFinish, nil) }()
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

// TestWaitForFinishWhenTheCountIsOutOfReach pins what a run does once nothing makes
// records for its count anymore: it waits for those on their way, and if they are not
// enough, it fails or, in idle mode, says so and idles.
func TestWaitForFinishWhenTheCountIsOutOfReach(t *testing.T) {
	t.Parallel()
	errLost := errors.New("the plugin is gone")
	for _, onFinish := range []string{"exit", "idle"} {
		for name, arrive := range map[string]bool{"fails": false, "arrives": true} {
			t.Run(onFinish+"/"+name, func(t *testing.T) {
				t.Parallel()
				tracker := count.NewTracker(2)
				deliver(t, tracker, 1)
				last, _, _ := tracker.Acquire()
				clock := clockwork.NewFakeClock()
				sources := &count.Sources{}
				sources.Add(func() error { return errLost })
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				core, logs := observer.New(zap.InfoLevel)
				ended := make(chan error, 1)
				go func() { ended <- waitForFinish(ctx, zap.New(core), clock, counting(tracker, sources), onFinish, nil) }()
				later := func(done func() bool) func() bool {
					return func() bool { clock.Advance(time.Second); return done() }
				}
				ends := func() bool { return len(ended) > 0 }
				end := func() error {
					require.Eventually(t, later(ends), 5*time.Second, time.Millisecond, "the wait never ends")
					return <-ended
				}
				require.Never(t, later(ends), 30*time.Millisecond, time.Millisecond, "a record is on its way")
				_, _, more := tracker.Acquire()
				require.False(t, more, "no record can start anymore")
				idles := func(message, records string) {
					t.Helper()
					require.Eventually(t, later(func() bool { return logs.FilterMessageSnippet(message).Len() == 1 }), 5*time.Second, time.Millisecond)
					entry := logs.FilterMessageSnippet(message).All()[0]
					if records != "" {
						require.Equal(t, zap.ErrorLevel, entry.Level)
						require.Contains(t, entry.ContextMap()["error"], records)
						require.Contains(t, entry.ContextMap()["error"], errLost.Error())
					}
					require.Never(t, later(ends), 20*time.Millisecond, time.Millisecond)
				}
				if !arrive && onFinish == "idle" {
					last.Release()
					idles("can never be reached, idling", "1 of 2 records")
					cancel()
					require.NoError(t, end(), "a stop is no failure")
					return
				}
				if !arrive {
					last.Release()
					err := end()
					require.ErrorIs(t, err, errLost)
					require.ErrorContains(t, err, "1 of 2 records")
					return
				}
				last.Commit()
				if onFinish == "exit" {
					require.NoError(t, end())
					return
				}
				idles("count reached, idling", "")
				tracker.Reset() // Nobody can deliver another round.
				idles("can never be reached, idling", "0 of 2 records")
				cancel()
				require.NoError(t, end())
			})
		}
	}
}

// TestWaitForFinishPrefersTheCount has the count reached and out of reach at the
// same time, often enough for select to pick each order.
func TestWaitForFinishPrefersTheCount(t *testing.T) {
	t.Parallel()
	for range 100 {
		clock := clockwork.NewFakeClock()
		tracker := count.NewTracker(1)
		last, _, _ := tracker.Acquire()
		var asked atomic.Bool
		sources := &count.Sources{}
		sources.Add(func() error { asked.Store(true); return errors.New("the plugin is gone") })
		ended := make(chan error, 1)
		go func() {
			ended <- waitForFinish(context.Background(), zap.NewNop(), clock, counting(tracker, sources), "exit", nil)
		}()
		require.Eventually(t, func() bool { clock.Advance(time.Second); return asked.Load() }, 5*time.Second, 100*time.Microsecond)
		last.Commit() // Closes Done and, right after it, the channel of Drain.
		require.NoError(t, <-ended)
	}
}

// entryCounts returns counts of 2 for three entries, each with a source that ends
// once lost is set.
func entryCounts() (counts *finiteCounts, lost []*atomic.Bool) {
	counts = &finiteCounts{}
	for _, name := range []string{"a", "b", "c"} {
		gone := &atomic.Bool{}
		lost = append(lost, gone)
		counts.forEntry(name, 2).sources.Join("the machine of "+name+" is gone", func() bool { return !gone.Load() })
	}
	return counts, lost
}

// startWait starts a wait for counts, and returns a function that moves its clock until a
// condition is met.
func startWait(t *testing.T, counts *finiteCounts, onFinish string) (ended chan error, logs *observer.ObservedLogs, eventually func(func() bool), never func(func() bool)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	clock := clockwork.NewFakeClock()
	core, logs := observer.New(zap.InfoLevel)
	ended = make(chan error, 1)
	go func() { ended <- waitForFinish(ctx, zap.New(core), clock, counts, onFinish, nil) }()
	later := func(done func() bool) func() bool {
		return func() bool { clock.Advance(time.Second); return done() }
	}
	eventually = func(done func() bool) {
		t.Helper()
		require.Eventually(t, later(done), 5*time.Second, time.Millisecond)
	}
	never = func(done func() bool) {
		t.Helper()
		require.Never(t, later(done), 30*time.Millisecond, time.Millisecond)
	}
	return ended, logs, eventually, never
}

// TestWaitForFinishWaitsForEveryCount pins that the order in which the entries finish
// does not matter.
func TestWaitForFinishWaitsForEveryCount(t *testing.T) {
	t.Parallel()
	for _, order := range [][]int{{0, 1, 2}, {2, 1, 0}, {1, 2, 0}} {
		counts, _ := entryCounts()
		ended, _, eventually, never := startWait(t, counts, "exit")
		isOver := func() bool { return len(ended) > 0 }
		for _, i := range order {
			never(isOver)
			deliver(t, counts.all[i].tracker, 2)
		}
		eventually(isOver)
		require.NoError(t, <-ended)
		require.EqualValues(t, 6, counts.delivered())
	}
}

// TestWaitForFinishNamesEveryLostCount pins that a lost count starts no record while
// others go on, that those still reach theirs, and that the error names all lost ones.
func TestWaitForFinishNamesEveryLostCount(t *testing.T) {
	t.Parallel()
	counts, lost := entryCounts()
	deliver(t, counts.all[2].tracker, 1)
	ended, _, eventually, never := startWait(t, counts, "exit")
	last, _, _ := counts.all[2].tracker.Acquire()
	lost[0].Store(true)
	lost[2].Store(true)
	eventually(func() bool {
		p, _, ok := counts.all[0].tracker.Acquire()
		p.Release()
		return !ok
	})
	deliver(t, counts.all[1].tracker, 2)
	never(func() bool { return len(ended) > 0 }) // A record of c is on its way.
	last.Release()
	eventually(func() bool { return len(ended) > 0 })
	require.EqualError(t, <-ended, "a: 0 of 2 records delivered, the machine of a is gone; c: 1 of 2 records delivered, the machine of c is gone")
}

// TestWaitForFinishRestartsEveryCount pins that a reset is one for all counts, whether
// they were reached, lost or neither.
func TestWaitForFinishRestartsEveryCount(t *testing.T) {
	t.Parallel()
	counts, lost := entryCounts()
	_, logs, eventually, never := startWait(t, counts, "idle")
	logged := func(message string, n int) func() bool {
		return func() bool { return logs.FilterMessageSnippet(message).Len() == n }
	}
	deliver(t, counts.all[0].tracker, 2)
	deliver(t, counts.all[1].tracker, 1)
	counts.reset() // while the wait is at the second one
	require.Zero(t, counts.delivered())
	deliver(t, counts.all[1].tracker, 2)
	deliver(t, counts.all[2].tracker, 2)
	never(logged("idling", 1))
	deliver(t, counts.all[0].tracker, 2)
	eventually(logged("count reached, idling", 1))

	counts.reset()
	eventually(logged("Generation restarted", 1))
	deliver(t, counts.all[0].tracker, 2)
	deliver(t, counts.all[1].tracker, 2)
	lost[2].Store(true)
	eventually(logged("can never be reached, idling", 1))

	lost[2].Store(false) // Only a test can do that.
	counts.reset()
	eventually(logged("Generation restarted", 2))
	for _, c := range counts.all {
		deliver(t, c.tracker, 2)
	}
	eventually(logged("count reached, idling", 2))
}

// TestWaitForFinishWhenAResetEndsADrain pins that a reset in the moment in which a lost
// count waits for its last record starts over, and does not end the run.
func TestWaitForFinishWhenAResetEndsADrain(t *testing.T) {
	t.Parallel()
	for range 100 {
		counts, lost := entryCounts()
		deliver(t, counts.all[1].tracker, 2)
		deliver(t, counts.all[2].tracker, 2)
		_, _, ok := counts.all[0].tracker.Acquire() // It stays on its way.
		require.True(t, ok)
		lost[0].Store(true)
		ended, _, eventually, _ := startWait(t, counts, "exit")
		eventually(func() bool {
			p, _, ok := counts.all[0].tracker.Acquire()
			p.Release()
			return !ok
		})
		lost[0].Store(false)
		counts.reset()
		for _, c := range counts.all {
			deliver(t, c.tracker, 2)
		}
		eventually(func() bool { return len(ended) > 0 })
		require.NoError(t, <-ended)
	}
}

// TestAnEndedRoundStartsNoDrain pins that a look at the sources that comes too late
// does not stop the round after it.
func TestAnEndedRoundStartsNoDrain(t *testing.T) {
	counts, lost := entryCounts()
	round := counts.round()
	lost[0].Store(true)
	counts.reset()
	round.findStuck()
	ok, _ := round.result()
	require.False(t, ok)
	deliver(t, counts.all[0].tracker, 2)
}

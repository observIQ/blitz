package pacing

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/condition"
	"github.com/stretchr/testify/require"
)

// crew is a generator that only counts what its workers do.
type crew struct {
	*Load
	stop    chan struct{}
	wg      sync.WaitGroup
	records [8]atomic.Int64
	starts  atomic.Int64
	workers atomic.Int64 // as reported
}

func newCrew(t *testing.T, workers int, rate time.Duration, work func(c *crew, id int)) *crew {
	t.Helper()
	c := &crew{Load: NewLoad(workers, rate), stop: make(chan struct{})}
	c.Start(func(id int) {
		c.starts.Add(1)
		c.wg.Go(func() { work(c, id) })
	}, func(n int) { c.workers.Store(int64(n)) })
	t.Cleanup(func() {
		c.Stop()
		close(c.stop)
		c.wg.Wait()
	})
	return c
}

func withBackoff(c *crew, id int) {
	bo := c.Backoff(id, nil)
	timer := time.NewTimer(bo.NextBackOff())
	defer timer.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-bo.Changed():
			if !bo.Adapt(c.stop, timer) {
				return
			}
		case <-timer.C:
			c.records[id].Add(1)
			bo.Reset()
			timer.Reset(bo.NextBackOff())
		}
	}
}

func withTicker(hook *condition.Hook) func(c *crew, id int) {
	return func(c *crew, id int) {
		ticker := c.Ticker(id, condition.Source{Hook: hook, Share: 1})
		defer ticker.Stop()
		for {
			select {
			case <-c.stop:
				return
			case <-ticker.Changed():
				if !ticker.Adapt(c.stop) {
					return
				}
			case <-ticker.C:
				if !ticker.Hold() {
					c.records[id].Add(1)
				}
			}
		}
	}
}

// works tells which workers make records within a while.
func (c *crew) works() (busy []int) {
	var before [8]int64
	for id := range c.records {
		before[id] = c.records[id].Load()
	}
	window := time.After(40 * time.Millisecond)
	<-window
	for id := range c.records {
		if c.records[id].Load() > before[id]+1 { // one can still be on its way
			busy = append(busy, id)
		}
	}
	return busy
}

func TestLoadChanges(t *testing.T) {
	for name, work := range map[string]func(*crew, int){
		"backoff": withBackoff, "ticker": withTicker(nil), "ticker of a machine": withTicker(outage(clockwork.NewRealClock(), 0)),
	} {
		t.Run(name, func(t *testing.T) {
			c := newCrew(t, 2, time.Hour, work)
			require.EqualValues(t, 2, c.workers.Load())
			busy := func(want ...int) {
				t.Helper()
				require.Eventually(t, func() bool {
					got := c.works()
					if len(got) != len(want) {
						return false
					}
					for i := range want {
						if got[i] != want[i] {
							return false
						}
					}
					return true
				}, 10*time.Second, time.Millisecond)
				require.EqualValues(t, len(want), c.workers.Load())
			}
			require.NoError(t, c.Set(2, time.Millisecond))
			busy(0, 1) // although each was in a wait of an hour
			require.NoError(t, c.Set(4, time.Millisecond))
			busy(0, 1, 2, 3)
			require.NoError(t, c.Set(1, time.Millisecond))
			busy(0)
			require.NoError(t, c.Set(3, time.Millisecond))
			busy(0, 1, 2)
			require.EqualValues(t, 4, c.starts.Load(), "a paused worker comes back, it is not replaced")
			workers, rate := c.Get()
			require.Equal(t, 3, workers)
			require.Equal(t, time.Millisecond, rate)
			require.NoError(t, c.Set(3, time.Hour))
			require.Eventually(t, func() bool { return c.works() == nil }, 10*time.Second, time.Millisecond)
		})
	}
}

// TestLoadSameRateKeepsTheWait pins that a change of the workers alone does not start
// the waits of the others again, or changes in quick succession would silence them.
func TestLoadSameRateKeepsTheWait(t *testing.T) {
	c := newCrew(t, 1, 50*time.Millisecond, withBackoff)
	for i := 0; c.records[0].Load() < 3; i++ {
		require.NoError(t, c.Set(1+i%3, 50*time.Millisecond))
		require.Less(t, i, 5000, "each change starts the wait again")
		<-time.After(time.Millisecond)
	}
}

// TestLoadPausesALateWorker pins that a worker that starts after a change took its
// place away does not make a record.
func TestLoadPausesALateWorker(t *testing.T) {
	l := NewLoad(2, time.Millisecond)
	l.Start(func(int) {}, func(int) {})
	require.NoError(t, l.Set(1, time.Millisecond))
	bo := l.Backoff(1, nil)
	select {
	case <-bo.Changed():
	default:
		require.Fail(t, "the worker does not know that it has to pause")
	}
	stop := make(chan struct{})
	close(stop)
	require.False(t, bo.Adapt(stop, time.NewTimer(time.Hour)))
}

// TestLoadKeepsTheIntervalOfFailures pins that the longest wait after failures follows
// the rate.
func TestLoadKeepsTheIntervalOfFailures(t *testing.T) {
	l := NewLoad(1, time.Millisecond)
	l.Start(func(int) {}, func(int) {})
	bo := l.Backoff(0, nil)
	require.NoError(t, l.Set(1, 30*time.Second))
	require.True(t, bo.Adapt(nil, time.NewTimer(time.Hour)))
	require.Equal(t, 30*time.Second, bo.MaxInterval)
	require.Equal(t, 30*time.Second, bo.InitialInterval)
	require.Equal(t, 30*time.Second, bo.Rate())
}

func TestLoadBeforeTheStart(t *testing.T) {
	l := NewLoad(1, time.Second)
	require.NoError(t, l.Set(3, time.Millisecond))
	started := 0
	l.Start(func(int) { started++ }, func(int) {})
	require.Equal(t, 3, started)
}

func TestLoadRefuses(t *testing.T) {
	l := NewLoad(1, time.Second)
	l.Start(func(int) {}, func(int) {})
	require.EqualError(t, l.Set(0, time.Second), "workers must be 1 or greater, got 0")
	require.EqualError(t, l.Set(1, 0), "rate must be positive, got 0s")
	require.EqualError(t, l.Check(1, -1), "rate must be positive, got -1ns")
	l.FixWorkers("there is only one")
	require.EqualError(t, l.Set(2, time.Minute), "the number of workers cannot change, because there is only one")
	workers, rate := l.Get()
	require.Equal(t, 1, workers)
	require.Equal(t, time.Second, rate, "a refused change changes nothing")
	require.NoError(t, l.Set(1, time.Minute))
	l.Stop()
	require.EqualError(t, l.Set(1, time.Second), "the generator has stopped")
}

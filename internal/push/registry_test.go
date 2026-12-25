package push

import (
	"fmt"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// transition is one call of the hook.
type transition struct {
	id       string
	from, to State
}

// recorder keeps the transitions that a registry reports.
type recorder struct {
	mu  sync.Mutex
	all []transition
}

func (r *recorder) hooks() Hooks {
	return Hooks{OnTransition: func(c *Conn, from, to State) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.all = append(r.all, transition{c.ID(), from, to})
	}}
}

func (r *recorder) of(id string) []transition {
	r.mu.Lock()
	defer r.mu.Unlock()
	var own []transition
	for _, t := range r.all {
		if t.id == id {
			own = append(own, t)
		}
	}
	return own
}

func register(t *testing.T, r *Registry, id string) *Conn {
	t.Helper()
	c, err := r.Register(id)
	require.NoError(t, err)
	return c
}

func active(t *testing.T, r *Registry, id string) *Conn {
	t.Helper()
	c := register(t, r, id)
	require.True(t, c.Activate())
	return c
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestRegisteredConnectionIsFoundUntilRemoved(t *testing.T) {
	r := NewRegistry(Hooks{})
	c := register(t, r, "a")
	require.Equal(t, "a", c.ID())
	require.Equal(t, StateOpen, c.State())
	require.Equal(t, 1, r.Len())
	got, ok := r.Get("a")
	require.True(t, ok)
	require.Same(t, c, got)
	require.Empty(t, r.Active(), "the handshake is not over")

	require.True(t, r.Remove("a"))
	require.Equal(t, StateClosed, c.State(), "a removed connection is closed")
	require.True(t, closed(c.Done()))
	_, ok = r.Get("a")
	require.False(t, ok)
	require.Zero(t, r.Len())
	require.False(t, r.Remove("a"), "it is gone already")
}

func TestRegisterRefusesAnIDInUse(t *testing.T) {
	r := NewRegistry(Hooks{})
	_, err := r.Register("")
	require.ErrorIs(t, err, ErrNoID)
	first := register(t, r, "a")
	_, err = r.Register("a")
	require.ErrorIs(t, err, ErrDuplicateID)
	got, _ := r.Get("a")
	require.Same(t, first, got)

	first.Close()
	second := register(t, r, "a")
	require.False(t, first.Close(), "it is closed already")
	got, ok := r.Get("a")
	require.True(t, ok, "closing the old connection again leaves the new one alone")
	require.Same(t, second, got)
}

func TestActiveConnectionsKeepTheOrderOfActivation(t *testing.T) {
	r := NewRegistry(Hooks{})
	a, b, c := register(t, r, "a"), register(t, r, "b"), register(t, r, "c")
	require.True(t, c.Activate())
	require.True(t, a.Activate())
	require.True(t, b.Activate())
	require.Equal(t, []*Conn{c, a, b}, r.Active())

	require.True(t, a.Drain())
	require.Equal(t, []*Conn{c, b}, r.Active(), "a draining connection gets no new records")
	require.Equal(t, 3, r.Len(), "it is still connected")
	require.True(t, c.Close())
	require.Equal(t, []*Conn{b}, r.Active())
	require.Equal(t, 2, r.Len())
}

// TestStatesOnlyMoveForward goes through every change from every state.
func TestStatesOnlyMoveForward(t *testing.T) {
	reach := map[State]func(*Conn){
		StateOpen:     func(*Conn) {},
		StateActive:   func(c *Conn) { c.Activate() },
		StateDraining: func(c *Conn) { c.Activate(); c.Drain() },
		StateClosed:   func(c *Conn) { c.Close() },
	}
	changes := map[string]func(*Conn) bool{"activate": (*Conn).Activate, "drain": (*Conn).Drain, "close": (*Conn).Close}
	for _, tc := range []struct {
		from   State
		change string
		to     State
		ok     bool
	}{
		{StateOpen, "activate", StateActive, true},
		{StateOpen, "drain", StateClosed, true}, // Nothing was promised to it.
		{StateOpen, "close", StateClosed, true},
		{StateActive, "activate", StateActive, false},
		{StateActive, "drain", StateDraining, true},
		{StateActive, "close", StateClosed, true},
		{StateDraining, "activate", StateDraining, false},
		{StateDraining, "drain", StateDraining, false},
		{StateDraining, "close", StateClosed, true},
		{StateClosed, "activate", StateClosed, false},
		{StateClosed, "drain", StateClosed, false},
		{StateClosed, "close", StateClosed, false},
	} {
		t.Run(fmt.Sprintf("%s from %s", tc.change, tc.from), func(t *testing.T) {
			var rec recorder
			r := NewRegistry(rec.hooks())
			c := register(t, r, "a")
			reach[tc.from](c)
			require.Equal(t, tc.from, c.State())
			before := len(rec.of("a"))

			require.Equal(t, tc.ok, changes[tc.change](c))
			require.Equal(t, tc.to, c.State())
			require.Equal(t, tc.to >= StateDraining, closed(c.Draining()))
			require.Equal(t, tc.to == StateClosed, closed(c.Done()))
			_, found := r.Get("a")
			require.Equal(t, tc.to != StateClosed, found)
			require.Equal(t, tc.to == StateActive, len(r.Active()) == 1)
			if tc.ok {
				require.Equal(t, transition{"a", tc.from, tc.to}, rec.of("a")[before])
			} else {
				require.Len(t, rec.of("a"), before, "nothing changed, so no hook runs")
			}
		})
	}
}

func TestHooksSeeEachTransitionOnceAndInOrder(t *testing.T) {
	var rec recorder
	r := NewRegistry(rec.hooks())
	c := register(t, r, "a")
	require.Equal(t, []transition{{"a", StateNone, StateOpen}}, rec.of("a"), "Register returns after the hook has run")
	c.Activate()
	c.Drain()
	c.Close()
	c.Close()
	require.Equal(t, []transition{
		{"a", StateNone, StateOpen}, {"a", StateOpen, StateActive}, {"a", StateActive, StateDraining}, {"a", StateDraining, StateClosed},
	}, rec.of("a"))
}

// TestHookSeesTheSetAfterTheChange pins that the snapshot is swapped before the hook
// runs, so that a selector can keep an index with it.
func TestHookSeesTheSetAfterTheChange(t *testing.T) {
	var r *Registry
	var seen []string
	r = NewRegistry(Hooks{OnTransition: func(c *Conn, _, to State) {
		_, found := r.Get(c.ID())
		seen = append(seen, fmt.Sprintf("%s found=%t active=%d", to, found, len(r.Active())))
	}})
	c := register(t, r, "a")
	c.Activate()
	c.Drain()
	c.Close()
	require.Equal(t, []string{
		"open found=true active=0", "active found=true active=1", "draining found=true active=0", "closed found=false active=0",
	}, seen)
}

// TestHookMayChangeTheConnection pins that a hook runs without a lock, and that a
// change it makes is reported after the one it was called for.
func TestHookMayChangeTheConnection(t *testing.T) {
	var rec recorder
	record := rec.hooks().OnTransition
	r := NewRegistry(Hooks{OnTransition: func(c *Conn, from, to State) {
		if to == StateActive {
			c.Close()
		}
		record(c, from, to)
	}})
	c := register(t, r, "a")
	require.True(t, c.Activate())
	require.Equal(t, StateClosed, c.State())
	require.Equal(t, []transition{
		{"a", StateNone, StateOpen}, {"a", StateOpen, StateActive}, {"a", StateActive, StateClosed},
	}, rec.of("a"))
}

func TestCloseEndsEveryConnection(t *testing.T) {
	var rec recorder
	r := NewRegistry(rec.hooks())
	opened, running, draining := register(t, r, "opened"), active(t, r, "running"), active(t, r, "draining")
	draining.Drain()

	r.Close()
	r.Close()
	for _, c := range []*Conn{opened, running, draining} {
		require.Equal(t, StateClosed, c.State())
		require.True(t, closed(c.Done()))
		all := rec.of(c.ID())
		require.Equal(t, StateClosed, all[len(all)-1].to)
	}
	require.Len(t, rec.all, 3+2+1+3)
	require.Zero(t, r.Len())
	require.Empty(t, r.Active())
	_, err := r.Register("late")
	require.ErrorIs(t, err, ErrRegistryClosed)
}

// TestReadersTakeNoLock holds the write lock and reads everything the fan-out needs.
func TestReadersTakeNoLock(t *testing.T) {
	r := NewRegistry(Hooks{})
	c := active(t, r, "a")
	r.mu.Lock()
	defer r.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.Get("a")
		_ = r.Active()
		_ = r.Len()
		_ = c.State()
	}()
	require.Eventually(t, func() bool { return closed(done) }, 5*time.Second, time.Millisecond, "a reader waits for the write lock")
}

// TestSnapshotDoesNotChange pins that a fan-out in progress keeps the set it started
// with.
func TestSnapshotDoesNotChange(t *testing.T) {
	r := NewRegistry(Hooks{})
	a, b, c := active(t, r, "a"), active(t, r, "b"), active(t, r, "c")
	before, set := r.Active(), r.snapshot()
	b.Close()
	d := active(t, r, "d")
	require.Equal(t, []*Conn{a, b, c}, before)
	require.Equal(t, map[string]*Conn{"a": a, "b": b, "c": c}, set.byID)
	require.Equal(t, []*Conn{a, c, d}, r.Active())
}

// TestChangedWakesOnTheNextSwap pins what a publisher without connections waits on.
func TestChangedWakesOnTheNextSwap(t *testing.T) {
	r := NewRegistry(Hooks{})
	before := r.snapshot()
	require.False(t, closed(before.changed))
	register(t, r, "a")
	require.True(t, closed(before.changed))
	require.False(t, closed(r.snapshot().changed))
}

// TestStateAndSetNeverDisagree pins the order within a change: a connection is active
// before it is found as such, and gone before anyone can learn of its end.
func TestStateAndSetNeverDisagree(t *testing.T) {
	r := NewRegistry(Hooks{})
	for i := range 2000 {
		c := register(t, r, "a")
		var watchers sync.WaitGroup
		watchers.Go(func() {
			for !closed(c.Draining()) {
				if found := r.Active(); len(found) > 0 {
					if found[0].State() == StateOpen {
						t.Errorf("round %d: found as active while it is open", i)
					}
					return
				}
			}
		})
		watchers.Go(func() {
			for !closed(c.Draining()) {
				runtime.Gosched()
			}
			if len(r.Active()) != 0 {
				t.Errorf("round %d: a draining connection is still active", i)
			}
		})
		watchers.Go(func() {
			for !closed(c.Done()) {
				runtime.Gosched()
			}
			if _, found := r.Get("a"); found {
				t.Errorf("round %d: a closed connection is still registered", i)
			}
		})
		c.Activate()
		c.Drain()
		c.Close()
		watchers.Wait()
		if t.Failed() {
			return
		}
	}
}

// TestConcurrentChangesKeepTheSetRight has many connections come and go while others
// read, and checks that hooks still tell each story in order.
func TestConcurrentChangesKeepTheSetRight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const workers, rounds = 16, 25
		var rec recorder
		r := NewRegistry(rec.hooks())
		stop := make(chan struct{})
		var readers, writers sync.WaitGroup
		for range 4 {
			readers.Go(func() {
				for !closed(stop) {
					seen := map[*Conn]bool{}
					for _, c := range r.Active() {
						if seen[c] || c.State() == StateOpen {
							t.Errorf("connection %s twice, or before it was active", c.ID())
						}
						seen[c] = true
					}
				}
			})
		}
		for w := range workers {
			writers.Go(func() {
				for i := range rounds {
					id := fmt.Sprintf("%d-%d", w, i)
					c, err := r.Register(id)
					if err != nil {
						t.Error(err)
						return
					}
					var ends sync.WaitGroup
					ends.Go(func() { c.Activate() })
					ends.Go(func() { c.Drain() })
					if i%5 != 0 {
						ends.Go(func() { c.Close() })
						ends.Go(func() { r.Remove(id) })
					}
					ends.Wait()
				}
			})
		}
		writers.Wait()
		close(stop)
		readers.Wait()
		for w := range workers {
			for i := range rounds {
				id := fmt.Sprintf("%d-%d", w, i)
				from := StateNone
				for _, step := range rec.of(id) {
					require.Equal(t, from, step.from, "hooks of %s out of order", id)
					require.Greater(t, step.to, step.from)
					from = step.to
				}
				_, found := r.Get(id)
				require.Equal(t, from != StateClosed, found)
			}
		}
		r.Close()
		require.Zero(t, r.Len())
	})
}

func TestStateNames(t *testing.T) {
	for state, name := range map[State]string{
		StateNone: "none", StateOpen: "open", StateActive: "active", StateDraining: "draining", StateClosed: "closed", State(9): "State(9)",
	} {
		require.Equal(t, name, state.String())
	}
}

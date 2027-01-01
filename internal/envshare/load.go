package envshare

import (
	"runtime"
	"sync"
	"time"
	"weak"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/coordination"
)

// Load is one load of a configuration that takes part in the simulation of a
// node. An embedding host can load modules more than once with the same node. What
// runs in the background for a load begins when the load takes over, and ends when
// a later one does. So a load that fails changes nothing.
type Load struct {
	// Clock tells when the load takes over. It has to be the one that everything else in
	// the run follows, and is the real one unless a test sets another.
	Clock clockwork.Clock

	node  *coordination.Node
	loads *loads
	term  *term
	// prepare runs while the load takes over, and work afterwards.
	prepare []func() error
	work    []func()
}

// term is the time in which a load is the latest one of its node.
type term struct {
	done         chan struct{} // closed when a later load has taken over
	began, ended time.Time     // ended is set before that
}

// loads is what all loads for one node have in common. It must not refer to the
// node, which could never be freed then.
type loads struct {
	building sync.Mutex // held while the provider looks for the environment and builds it

	mu      sync.Mutex // guards current, and is held while a load takes over
	current *term      // of the latest one
}

// byNode holds the *loads of each node that is still in use, by its weak pointer.
var byNode sync.Map

// NewLoad returns a load for node, or nil without a node. A nil Load has no work.
func NewLoad(node *coordination.Node) *Load {
	if node == nil {
		return nil
	}
	key := weak.Make(node)
	common, found := byNode.LoadOrStore(key, &loads{})
	if !found {
		runtime.AddCleanup(node, func(key weak.Pointer[coordination.Node]) { byNode.Delete(key) }, key)
	}
	return &Load{Clock: clockwork.NewRealClock(), node: node, loads: common.(*loads), term: &term{done: make(chan struct{})}}
}

// Node returns the node that the load is for.
func (l *Load) Node() *coordination.Node { return l.node }

// Prepare has f run while the load takes over, before the work of the one before it
// ends. When f fails, that one goes on, so f must not have changed anything then.
func (l *Load) Prepare(f func() error) { l.prepare = append(l.prepare, f) }

// Go has f run on a goroutine of its own once the load has taken over. f has to
// return when Done is closed or the node stops.
func (l *Load) Go(f func()) { l.work = append(l.work, f) }

// Done returns a channel that is closed when a later load has taken over.
func (l *Load) Done() <-chan struct{} { return l.term.done }

// Began returns when the load took over. It is for its work.
func (l *Load) Began() time.Time { return l.term.began }

// Ended returns when the next load took over, which is also when that one Began. Call
// it only once Done is closed.
func (l *Load) Ended() time.Time { return l.term.ended }

// IfCurrent runs f and returns true, but only while the load is the latest one that
// has taken over. No other one does so meanwhile.
func (l *Load) IfCurrent(f func()) bool {
	l.loads.mu.Lock()
	defer l.loads.mu.Unlock()
	if l.loads.current != l.term {
		return false
	}
	f()
	return true
}

// TakeOver ends the work of the load before this one and begins that of this one.
// An error is one of Prepare. Call it once, when nothing else can fail any more.
func (l *Load) TakeOver() error {
	if l == nil {
		return nil
	}
	l.loads.mu.Lock()
	defer l.loads.mu.Unlock()
	for _, f := range l.prepare {
		if err := f(); err != nil {
			return err
		}
	}
	l.term.began = l.Clock.Now()
	if earlier := l.loads.current; earlier != nil {
		earlier.ended = l.term.began
		close(earlier.done)
	}
	l.loads.current = l.term
	for _, f := range l.work {
		go f()
	}
	return nil
}

package push

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
)

var (
	// ErrNoID is returned for a connection without an ID.
	ErrNoID = errors.New("a push connection needs an ID")
	// ErrDuplicateID is returned for an ID that a connection already has.
	ErrDuplicateID = errors.New("the ID is in use by another push connection")
	// ErrRegistryClosed is returned once Close has been called.
	ErrRegistryClosed = errors.New("the push registry is closed")
)

// Hooks tell an adapter or a selector what becomes of the connections. A nil hook is
// not called.
type Hooks struct {
	// OnTransition is called after each change of a connection's state, and once with
	// from as StateNone when it is registered. The registry already shows the change.
	//
	// The calls for one connection come one at a time, in order, each once. Those for
	// different connections can overlap. The hook runs on a goroutine that is changing
	// the connection and holds no lock, so it may use the registry. When several
	// goroutines change one connection at the same time, one of them makes the calls
	// for all, and the others return before that.
	OnTransition func(c *Conn, from, to State)
}

// Registry is the set of connections that are there now. It is safe for concurrent use.
//
// It is read for every record and changed only when a client comes or goes, so readers
// load an immutable snapshot and take no lock. A change replaces the snapshot, which
// costs a copy of the set.
type Registry struct {
	hooks   Hooks
	current atomic.Pointer[snapshot]

	// mu makes changes one at a time, and guards closed and the pending hook calls of
	// every connection. It is never held during a hook or a delivery.
	mu     sync.Mutex
	closed bool
}

// snapshot is never changed once it is current.
type snapshot struct {
	byID   map[string]*Conn
	active []*Conn // in the order of activation
	// changed closes when the next snapshot is current.
	changed chan struct{}
}

// NewRegistry returns an empty registry.
func NewRegistry(hooks Hooks) *Registry {
	r := &Registry{hooks: hooks}
	r.current.Store(&snapshot{changed: make(chan struct{})})
	return r
}

// Register adds an open connection. The ID has to be unique among the connections that
// are there. It is free again once its connection is closed.
func (r *Registry) Register(id string) (*Conn, error) { return r.register(id, nil) }

func (r *Registry) register(id string, opts []ConnOption) (*Conn, error) {
	if id == "" {
		return nil, ErrNoID
	}
	c := &Conn{
		id: id, registry: r, draining: make(chan struct{}), done: make(chan struct{}),
		inbox: inbox{wake: make(chan struct{}, 1)}, semantics: FireAndForget{},
	}
	for _, opt := range opts {
		opt(c)
	}
	if err := c.inbox.policy.validate(); err != nil {
		return nil, err
	}
	r.mu.Lock()
	old := r.snapshot()
	_, taken := old.byID[id]
	if r.closed || taken {
		defer r.mu.Unlock()
		if r.closed {
			return nil, ErrRegistryClosed
		}
		return nil, fmt.Errorf("%w: %q", ErrDuplicateID, id)
	}
	byID := make(map[string]*Conn, len(old.byID)+1)
	maps.Copy(byID, old.byID)
	byID[id] = c
	r.setState(c, StateOpen)
	r.swap(byID, old.active)
	r.mu.Unlock()
	r.callHooks(c)
	return c, nil
}

// Get returns the connection with an ID. It takes no lock.
func (r *Registry) Get(id string) (*Conn, bool) {
	c, ok := r.snapshot().byID[id]
	return c, ok
}

// Active returns the connections that get records, in the order in which they became
// active. It takes no lock. The slice is shared and must not be changed. It stays as
// it is while connections come and go.
func (r *Registry) Active() []*Conn { return r.snapshot().active }

// Len returns the number of connections in any state. It takes no lock.
func (r *Registry) Len() int { return len(r.snapshot().byID) }

// Remove closes the connection with an ID and reports whether there was one.
func (r *Registry) Remove(id string) bool {
	c, ok := r.Get(id)
	return ok && c.Close()
}

// Close closes every connection and refuses new ones.
func (r *Registry) Close() {
	r.mu.Lock()
	r.closed = true
	all := r.snapshot().byID
	r.swap(nil, nil)
	for _, c := range all {
		r.setState(c, StateClosed)
	}
	r.mu.Unlock()
	for _, c := range all {
		c.abandon()
		r.callHooks(c)
	}
}

func (r *Registry) snapshot() *snapshot { return r.current.Load() }

// swap makes a new snapshot current. The caller holds mu and gives up both arguments.
func (r *Registry) swap(byID map[string]*Conn, active []*Conn) {
	old := r.current.Swap(&snapshot{byID: byID, active: active, changed: make(chan struct{})})
	close(old.changed)
}

// advance moves a connection forward to a state, and reports whether that was a change.
func (r *Registry) advance(c *Conn, to State) bool {
	r.mu.Lock()
	from := c.State()
	if from == StateOpen && to == StateDraining {
		to = StateClosed // It has been handed nothing that could still be written.
	}
	if to <= from {
		r.mu.Unlock()
		return false
	}
	old := r.snapshot()
	if to == StateActive {
		// First the state, so that nobody finds an open connection among the active.
		r.setState(c, to)
		r.swap(old.byID, append(slices.Clone(old.active), c))
	} else {
		// First the set, so that who sees the end of a connection cannot find it there.
		byID := old.byID
		if to == StateClosed {
			byID = maps.Clone(byID)
			delete(byID, c.id)
		}
		r.swap(byID, slices.DeleteFunc(slices.Clone(old.active), func(other *Conn) bool { return other == c }))
		r.setState(c, to)
	}
	r.mu.Unlock()
	if to == StateClosed {
		c.abandon()
	}
	r.callHooks(c)
	return true
}

// setState changes the state alone. The caller holds mu, and calls the hooks later.
func (r *Registry) setState(c *Conn, to State) {
	from := c.State()
	c.state.Store(int32(to))
	if r.hooks.OnTransition != nil {
		c.pending = append(c.pending, transitionCall{from, to})
	}
	// First done, so that who wakes up from draining knows which of the two it is.
	if to == StateClosed {
		close(c.done)
	}
	if from < StateDraining && to >= StateDraining {
		close(c.draining)
	}
}

// callHooks reports the changes that nobody has reported yet, unless another goroutine
// is at it. That one then goes on with them.
func (r *Registry) callHooks(c *Conn) {
	r.mu.Lock()
	if c.reporting {
		r.mu.Unlock()
		return
	}
	c.reporting = true
	for len(c.pending) > 0 {
		next := c.pending[0]
		c.pending = c.pending[1:]
		r.mu.Unlock()
		r.hooks.OnTransition(c, next.from, next.to)
		r.mu.Lock()
	}
	c.reporting = false
	r.mu.Unlock()
}

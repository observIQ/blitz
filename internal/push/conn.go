package push

import (
	"fmt"
	"sync/atomic"
)

// State is where a connection is in its life. It only moves forward.
type State int32

const (
	// StateNone is the state before a connection is registered. Only hooks see it.
	StateNone State = iota
	// StateOpen is a connection whose handshake is not over. It gets no records.
	StateOpen
	// StateActive is a connection that gets records.
	StateActive
	// StateDraining is a connection that gets no new records. Those it has been handed
	// are still written.
	StateDraining
	// StateClosed is a connection that is over. It is no longer in the registry.
	StateClosed
)

// String returns the name of the state.
func (s State) String() string {
	switch s {
	case StateNone:
		return "none"
	case StateOpen:
		return "open"
	case StateActive:
		return "active"
	case StateDraining:
		return "draining"
	case StateClosed:
		return "closed"
	}
	return fmt.Sprintf("State(%d)", int32(s))
}

// Conn is the handle of one client's connection. The socket itself stays with the
// adapter. It is safe for concurrent use.
type Conn struct {
	id       string
	registry *Registry
	state    atomic.Int32 // written under registry.mu
	draining chan struct{}
	done     chan struct{}

	inbox     inbox
	served    atomic.Bool
	stuck     atomic.Bool // set before the connection is closed for that
	semantics Semantics
	onLoss    func(*Conn, *Message, dropReasonValue) // or nil

	// These are guarded by registry.mu.
	pending   []transitionCall
	reporting bool // a goroutine is calling the hooks for this connection
}

// transitionCall is a call of the hook that is still to be made.
type transitionCall struct{ from, to State }

// ID returns the ID it was registered with.
func (c *Conn) ID() string { return c.id }

// State returns the present state.
func (c *Conn) State() State { return State(c.state.Load()) }

// Activate lets the connection get records, once its handshake is over. Like Drain and
// Close, it reports whether that changed the state.
func (c *Conn) Activate() bool { return c.registry.advance(c, StateActive) }

// Drain ends the connection in order: it gets no new records, and is closed once those
// it has are written. A connection that is still open is closed at once.
func (c *Conn) Drain() bool { return c.registry.advance(c, StateDraining) }

// Close ends the connection and takes it out of the registry.
func (c *Conn) Close() bool { return c.registry.advance(c, StateClosed) }

// giveUp closes the connection of a client that does not read.
func (c *Conn) giveUp() {
	c.stuck.Store(true)
	c.Close()
}

// over returns why the connection is closed, for the metrics and as an error.
func (c *Conn) over() (dropReasonValue, error) {
	if c.stuck.Load() {
		return dropReasonTimeout, ErrStuck
	}
	return dropReasonClosed, ErrConnClosed
}

// Draining returns a channel that closes when the connection gets no more records,
// which is also the case when it is closed.
func (c *Conn) Draining() <-chan struct{} { return c.draining }

// Done returns a channel that closes when the connection is closed.
func (c *Conn) Done() <-chan struct{} { return c.done }

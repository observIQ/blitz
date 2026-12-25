package push

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/observiq/blitz/embed"
)

var (
	// ErrConnClosed is what becomes of a record whose connection ended first, and what
	// Serve returns when somebody else closed the connection.
	ErrConnClosed = errors.New("the push connection is closed")
	// ErrStuck is ErrConnClosed for a connection that was closed because a write took
	// longer than its policy allows.
	ErrStuck = fmt.Errorf("the client of the push connection is stuck: %w", context.DeadlineExceeded)
	// ErrServed is returned by a second call of Serve.
	ErrServed = errors.New("the push connection is served already")

	errFull         = errors.New("the queue of the push connection is full")
	errEvicted      = errors.New("newer records took the place of this one")
	errWriteAborted = errors.New("the write to the push connection did not return")
)

// inbox has the deliveries that wait for the goroutine of a connection. A publisher
// first puts a delivery into every inbox, and only then waits where the policy says so.
// So connections get a record at the same time, however slow one of them is.
//
// It is no channel, because a publisher that gives up has to take its delivery back.
type inbox struct {
	policy Policy
	wake   chan struct{} // has one place: there may be something in the queue

	mu sync.Mutex
	// queue has up to policy.limit deliveries that are accepted. Behind them are those
	// that publishers wait for.
	queue []*Delivery
}

// put hands d over, which is then the connection's to settle. If the connection takes
// no more, it returns an error and d stays with the caller. A record that is lost to the
// policy is no error, since it was published as it should be.
func (c *Conn) put(d *Delivery) error {
	in := &c.inbox
	in.mu.Lock()
	// Under the lock, so that Serve and abandon find whatever gets past this.
	if isClosed(c.draining) {
		in.mu.Unlock()
		return ErrConnClosed
	}
	var lost *Delivery
	var reason dropReasonValue
	var why error
	if full := len(in.queue) >= in.policy.limit; full && in.policy.mode == embed.BackpressureDrop {
		lost, reason, why = d, dropReasonFull, errFull
	} else {
		if full && in.policy.evict {
			lost, reason, why = in.pop(), dropReasonEvicted, errEvicted
			full = false
		}
		in.queue = append(in.queue, d)
		if full {
			d.accepted = make(chan struct{})
		}
	}
	in.mu.Unlock()
	if lost != nil {
		c.lose(lost, reason, why)
	}
	select {
	case in.wake <- struct{}{}:
	default:
	}
	return nil
}

// pop removes the first delivery. The caller holds mu.
func (in *inbox) pop() *Delivery {
	d := in.queue[0]
	in.queue[0] = nil // The array lives on.
	in.queue = in.queue[1:]
	return d
}

// await waits until the connection has accepted d, or is closed. When ctx ends first, it
// takes d back, which is then no longer the connection's to settle.
func (c *Conn) await(ctx context.Context, d *Delivery) (theirs bool, err error) {
	if d.accepted == nil {
		return true, nil
	}
	select {
	case <-d.accepted:
		return true, d.lost
	case <-ctx.Done():
	}
	c.inbox.mu.Lock()
	defer c.inbox.mu.Unlock()
	if isClosed(d.accepted) {
		return true, d.lost
	}
	at := slices.Index(c.inbox.queue, d)
	c.inbox.queue = slices.Delete(c.inbox.queue, at, at+1)
	return false, fmt.Errorf("push connection %q is slow: %w", c.id, ctx.Err())
}

// take returns the next delivery, or nil. That lets one publisher go on.
func (c *Conn) take() *Delivery {
	in := &c.inbox
	in.mu.Lock()
	defer in.mu.Unlock()
	if len(in.queue) == 0 {
		return nil
	}
	d := in.pop()
	next := d // Without a queue, d itself is accepted now.
	if in.policy.limit > 0 {
		if len(in.queue) < in.policy.limit {
			return d
		}
		next = in.queue[in.policy.limit-1]
	}
	close(next.accepted)
	return d
}

// abandon settles what is left once the connection is closed.
func (c *Conn) abandon() {
	reason, why := c.over()
	c.inbox.mu.Lock()
	rest := c.inbox.queue
	c.inbox.queue = nil
	for _, d := range rest {
		if d.accepted != nil && !isClosed(d.accepted) {
			d.lost = why
			close(d.accepted)
		}
	}
	c.inbox.mu.Unlock()
	for _, d := range rest {
		c.lose(d, reason, why)
	}
}

// lose settles a delivery that will not be written, and reports it.
func (c *Conn) lose(d *Delivery, reason dropReasonValue, why error) {
	d.Settle(why)
	if c.onLoss != nil {
		c.onLoss(c, d.Message, reason)
	}
}

// Serve writes what the connection is handed, one delivery at a time, until it ends.
// The adapter calls it once, after the handshake, on the goroutine of the connection.
// From then on the connection gets records.
//
// It returns nil when the connection was drained, the error of ctx or of write, or
// ErrConnClosed or ErrStuck. The connection is closed then. write has to return soon after
// Conn.Done closes, and it must not change the message.
func (c *Conn) Serve(ctx context.Context, write func(*Delivery) error) error {
	if !c.served.CompareAndSwap(false, true) {
		return ErrServed
	}
	defer c.Close()
	c.Activate()
	for {
		if isClosed(c.done) {
			_, why := c.over()
			return why
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		last := isClosed(c.draining) // Before the look into the inbox, which then gets nothing more.
		if d := c.take(); d != nil {
			if err := c.deliver(d, write); err != nil {
				return err
			}
			continue
		}
		if last {
			return nil
		}
		select {
		case <-c.inbox.wake:
		case <-c.draining:
		case <-ctx.Done():
		}
	}
}

// deliver writes d and tells the semantics, also if write panics, which is how an HTTP
// handler is aborted. If the policy limits the time for that, the connection is closed when
// it is over, which frees the write.
func (c *Conn) deliver(d *Delivery, write func(*Delivery) error) error {
	err := errWriteAborted
	defer func() { c.semantics.Written(d, err) }()
	if limit := c.inbox.policy.writeTime; limit > 0 {
		defer time.AfterFunc(limit, c.giveUp).Stop()
	}
	if err = write(d); err != nil && c.stuck.Load() {
		err = fmt.Errorf("%w: %w", ErrStuck, err)
	}
	return err
}

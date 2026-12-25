package push

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
)

var (
	// ErrConnClosed is what becomes of a record whose connection ended first, and what
	// Serve returns when somebody else closed the connection.
	ErrConnClosed = errors.New("the push connection is closed")
	// ErrServed is returned by a second call of Serve.
	ErrServed = errors.New("the push connection is served already")

	errWriteAborted = errors.New("the write to the push connection did not return")
)

// inbox has the deliveries that wait for the goroutine of a connection. A publisher
// first puts a delivery into every inbox, and only then waits for each to be taken. So
// connections get a record at the same time, however slow one of them is.
//
// It is no channel, because a publisher that gives up has to take its delivery back.
type inbox struct {
	wake chan struct{} // has one place: there may be something in the queue

	mu    sync.Mutex
	queue []*Delivery
}

// put hands d over, which is then the connection's to settle. If the connection takes
// no more, it returns an error and d stays with the caller.
func (c *Conn) put(d *Delivery) error {
	c.inbox.mu.Lock()
	defer c.inbox.mu.Unlock()
	// Under the lock, so that Serve and abandon find whatever gets past this.
	if isClosed(c.draining) {
		return ErrConnClosed
	}
	c.inbox.queue = append(c.inbox.queue, d)
	select {
	case c.inbox.wake <- struct{}{}:
	default:
	}
	return nil
}

// await waits until the connection has taken d, or is closed. When ctx ends first, it
// takes d back, which is then no longer the connection's to settle.
func (c *Conn) await(ctx context.Context, d *Delivery) (theirs bool, err error) {
	select {
	case <-d.taken:
		return true, d.lost
	case <-ctx.Done():
	}
	c.inbox.mu.Lock()
	defer c.inbox.mu.Unlock()
	at := slices.Index(c.inbox.queue, d)
	if at < 0 {
		return true, d.lost // It was taken in the meantime.
	}
	c.inbox.queue = slices.Delete(c.inbox.queue, at, at+1)
	return false, fmt.Errorf("push connection %q is slow: %w", c.id, ctx.Err())
}

// take returns the next delivery, or nil.
func (c *Conn) take() *Delivery {
	c.inbox.mu.Lock()
	defer c.inbox.mu.Unlock()
	if len(c.inbox.queue) == 0 {
		return nil
	}
	d := c.inbox.queue[0]
	c.inbox.queue[0] = nil // The array lives on.
	c.inbox.queue = c.inbox.queue[1:]
	close(d.taken)
	return d
}

// abandon settles what is left once the connection is closed.
func (c *Conn) abandon() {
	c.inbox.mu.Lock()
	rest := c.inbox.queue
	c.inbox.queue = nil
	for _, d := range rest {
		d.lost = ErrConnClosed
		close(d.taken)
	}
	c.inbox.mu.Unlock()
	for _, d := range rest {
		d.Settle(ErrConnClosed)
	}
}

// Serve writes what the connection is handed, one delivery at a time, until it ends.
// The adapter calls it once, after the handshake, on the goroutine of the connection.
// From then on the connection gets records.
//
// It returns nil when the connection was drained, the error of ctx or of write, or
// ErrConnClosed. The connection is closed then. write has to return soon after
// Conn.Done closes, and it must not change the message.
func (c *Conn) Serve(ctx context.Context, write func(*Delivery) error) error {
	if !c.served.CompareAndSwap(false, true) {
		return ErrServed
	}
	defer c.Close()
	c.Activate()
	for {
		if isClosed(c.done) {
			return ErrConnClosed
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
// handler is aborted.
func (c *Conn) deliver(d *Delivery, write func(*Delivery) error) error {
	err := errWriteAborted
	defer func() { c.semantics.Written(d, err) }()
	err = write(d)
	return err
}

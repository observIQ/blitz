package push

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
)

// stopTimeout is how long Stop lets clients finish when its context has no deadline.
const stopTimeout = 10 * time.Second

// ErrHubStopped is returned once Stop has been called.
var ErrHubStopped = errors.New("the push hub is stopped")

// HubOptions configures a Hub.
type HubOptions struct {
	// Hooks tell of the connections that come and go.
	Hooks Hooks
	// Selector decides who gets a record. Nil is Broadcast.
	Selector Selector
}

// Hub publishes telemetry to the active connections that its Selector picks. Generators
// see it as a consumer of all four signals. It is safe for concurrent use.
//
// The hub has no goroutines. It hands a record over on the goroutine of the generator,
// and each connection is written on the goroutine that serves it.
//
// Without a connection to go to, a record goes nowhere, as with a real server that
// nobody listens to. Only a record that counts towards a finite run waits for one.
// Such a record counts once it is delivered to every connection it was meant for, and
// not at all when it is lost for one of them.
type Hub struct {
	registry *Registry
	selector Selector
	stopping chan struct{}
	stopOnce sync.Once
}

// NewHub returns a hub without connections.
func NewHub(opts HubOptions) *Hub {
	if opts.Selector == nil {
		opts.Selector = Broadcast{}
	}
	return &Hub{registry: NewRegistry(opts.Hooks), selector: opts.Selector, stopping: make(chan struct{})}
}

// ConnOption changes what is special about one connection.
type ConnOption func(*Conn)

// WithSemantics sets when a record is delivered. Semantics that keep something need a
// value for each connection. The default is FireAndForget.
func WithSemantics(s Semantics) ConnOption { return func(c *Conn) { c.semantics = s } }

// Connect registers a connection, which gets records once it is served. Use Close if
// the handshake fails.
func (h *Hub) Connect(id string, opts ...ConnOption) (*Conn, error) {
	if h.stopped() {
		return nil, ErrHubStopped
	}
	// Stop closes the registry last, which ends a connection that comes in between.
	c, err := h.registry.register(id, opts)
	if errors.Is(err, ErrRegistryClosed) {
		return nil, ErrHubStopped // Only Stop closes it.
	}
	return c, err
}

// ConsumeLogs implements embed.LogConsumer.
func (h *Hub) ConsumeLogs(ctx context.Context, records []embed.LogRecord) error {
	return publish(ctx, h, records, func(r *embed.LogRecord) *Message { return &Message{Log: r} })
}

// ConsumeMetrics implements embed.MetricConsumer.
func (h *Hub) ConsumeMetrics(ctx context.Context, points []embed.MetricPoint) error {
	return publish(ctx, h, points, func(p *embed.MetricPoint) *Message { return &Message{Metric: p} })
}

// ConsumeTraces implements embed.TraceConsumer.
func (h *Hub) ConsumeTraces(ctx context.Context, spans []embed.Span) error {
	return publish(ctx, h, spans, func(s *embed.Span) *Message { return &Message{Span: s} })
}

// ConsumeFlows implements embed.FlowConsumer.
func (h *Hub) ConsumeFlows(ctx context.Context, records []embed.FlowRecord) error {
	return publish(ctx, h, records, func(r *embed.FlowRecord) *Message { return &Message{Flow: r} })
}

// publish hands over the records of a batch one by one, so each connection gets them in
// order. The error is about the first record that reached no connection. When only
// some connections missed a record, the count permit in ctx comes back all the same.
func publish[T any](ctx context.Context, h *Hub, batch []T, message func(*T) *Message) error {
	batch = slices.Clone(batch) // The caller may use its slice again.
	var first error
	for i := range batch {
		if err := h.fanOut(ctx, message(&batch[i])); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// fanOut hands a message to every selected connection, and waits until each has taken it.
func (h *Hub) fanOut(ctx context.Context, m *Message) error {
	conns, err := h.audience(ctx, m)
	if err != nil {
		return err
	}
	var failed error
	reached := false
	deliveries := make([]*Delivery, len(conns))
	for i, c := range conns {
		d := &Delivery{Message: m, sent: count.Hold(ctx), taken: make(chan struct{})}
		if err := c.put(d); err != nil {
			failed = err
			d.Settle(err)
			continue
		}
		deliveries[i] = d
	}
	for i, d := range deliveries {
		if d == nil {
			continue
		}
		theirs, err := conns[i].await(ctx, d)
		if !theirs {
			d.Settle(err)
		}
		if err != nil {
			failed = err
		} else {
			reached = true
		}
	}
	if reached {
		return nil
	}
	return failed
}

// audience returns the connections that m is for. If there are none, a counted record
// waits until connections have come or gone, and looks again.
func (h *Hub) audience(ctx context.Context, m *Message) ([]*Conn, error) {
	for {
		if h.stopped() {
			return nil, ErrHubStopped
		}
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("publish to push connections: %w", err)
		}
		now := h.registry.snapshot()
		var chosen []*Conn
		if len(now.active) > 0 {
			chosen = h.selector.Select(m, now.active)
		}
		if len(chosen) > 0 || !count.Counted(ctx) {
			return chosen, nil
		}
		select {
		case <-now.changed:
		case <-ctx.Done():
		case <-h.stopping:
		}
	}
}

func (h *Hub) stopped() bool { return isClosed(h.stopping) }

// Stop takes no more records or connections, and drains the ones there are. It gives
// them half of the time that ctx has, or ten seconds, and then closes the rest. It
// does not wait for Serve to return: that is up to the adapter, whose writes have to
// end once a connection is closed.
func (h *Hub) Stop(ctx context.Context) error {
	h.stopOnce.Do(func() { close(h.stopping) })
	defer h.registry.Close()

	patience := stopTimeout
	if deadline, ok := ctx.Deadline(); ok {
		patience = time.Until(deadline) / 2
	}
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	conns := h.registry.snapshot().byID
	for _, c := range conns {
		c.Drain()
	}
	stuck := 0
	for _, c := range conns {
		select {
		case <-c.Done():
		case <-ctx.Done():
			if !isClosed(c.Done()) {
				stuck++
			}
		}
	}
	if stuck > 0 {
		return fmt.Errorf("%d push connections did not take their last records in time", stuck)
	}
	return nil
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

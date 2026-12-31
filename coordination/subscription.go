package coordination

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"
	"go.uber.org/zap"
)

// eventQueueSize bounds the events waiting for one subscription's handler.
const eventQueueSize = 1024

// Subscription is a handler's registration for one topic.
type Subscription struct {
	node    *Node
	topic   string
	handler func(context.Context, Event)
	queue   chan envelope
	stop    context.CancelFunc
	once    sync.Once
}

// topicSubscriptions are the subscriptions that share one NATS subscription.
type topicSubscriptions struct {
	nats *nats.Subscription // nil until the node is connected
	subs []*Subscription
}

// Subscribe calls handler for every event other instances publish on topic. It
// may be called before Start, which is the way to miss nothing: afterwards,
// events published before the NATS server has seen the subscription are lost.
//
// handler runs on a goroutine of its own, one event at a time. The context it
// gets ends when the subscription is cancelled or the Node stops. If the
// publisher traced the event, it also carries a span for handling it, a child of
// the publisher's, so pass it on to whatever the handler does. If handler falls
// more than a queue's worth of events behind, newer events are dropped and
// counted in Event.Missed.
//
// The topic is matched exactly.
func (n *Node) Subscribe(topic string, handler func(context.Context, Event)) (*Subscription, error) {
	if err := validateName("topic", topic); err != nil {
		return nil, err
	}
	if handler == nil {
		return nil, errors.New("handler is required")
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ctx.Err() != nil {
		return nil, ErrNotRunning
	}
	ts := n.topics[topic]
	if ts == nil {
		ts = &topicSubscriptions{}
		if n.running {
			var err error
			if ts.nats, err = n.nc.ChanSubscribe(n.eventSubject(topic), n.inbound); err != nil {
				// Safety net: it fails only when the connection is closed.
				return nil, err
			}
		}
		n.topics[topic] = ts
	}
	ctx, cancel := context.WithCancel(n.ctx)
	s := &Subscription{node: n, topic: topic, handler: handler, queue: make(chan envelope, eventQueueSize), stop: cancel}
	ts.subs = append(ts.subs, s)
	n.handlers.Go(func() { s.run(ctx) })
	return s, nil
}

// Cancel ends the subscription. It does not wait for a call to the handler
// that is already running, so the handler may call it.
func (s *Subscription) Cancel() {
	s.once.Do(func() {
		s.stop()
		n := s.node
		n.mu.Lock()
		defer n.mu.Unlock()
		ts := n.topics[s.topic]
		ts.subs = slices.DeleteFunc(ts.subs, func(other *Subscription) bool { return other == s })
		if len(ts.subs) > 0 {
			return
		}
		delete(n.topics, s.topic)
		if ts.nats != nil {
			// Fails only when the connection is already closed.
			_ = ts.nats.Unsubscribe()
		}
	})
}

func (s *Subscription) run(ctx context.Context) {
	type position struct{ incarnation, sequence uint64 }
	last := map[string]position{}
	for {
		var e envelope
		select {
		case <-ctx.Done():
			return
		case e = <-s.queue:
		}
		// Both may have been ready.
		if ctx.Err() != nil {
			return
		}
		var missed uint64
		if p, ok := last[e.instance]; ok && p.incarnation == e.incarnation && e.sequence > p.sequence {
			missed = e.sequence - p.sequence - 1
		}
		last[e.instance] = position{e.incarnation, e.sequence}
		if missed > 0 {
			s.node.metrics.BlitzCoordinationEventsMissedCounter.Add(ctx, clampInt64(missed))
		}
		handlerCtx, span := s.node.startProcess(ctx, e)
		if missed > 0 {
			span.SetAttributes(attrEventMissed.Int64(clampInt64(missed)))
		}
		s.handler(handlerCtx, Event{
			Topic: s.topic, Instance: e.instance, Tick: e.tick, Sequence: e.sequence, Missed: missed,
			// Subscriptions to one topic share the received bytes.
			Payload: e.payload.clone(),
		})
		span.End()
	}
}

// dispatch hands an event to its subscriptions without ever waiting for one.
func (n *Node) dispatch(e envelope) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	ts := n.topics[e.name]
	if ts == nil {
		return
	}
	for _, s := range ts.subs {
		select {
		case s.queue <- e:
		default:
			n.warn.Warn("event dropped: the subscriber's queue is full", zap.String("topic", e.name))
		}
	}
}

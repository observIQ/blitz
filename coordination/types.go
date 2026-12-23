package coordination

import (
	"cmp"
	"errors"
	"strings"

	"go.opentelemetry.io/otel/trace"
)

var (
	// ErrNotRunning is returned by a call that needs a started Node.
	ErrNotRunning = errors.New("coordination node is not running")
	// ErrNotConnected is returned by Publish and Fetch while the NATS server is
	// unreachable. Publish has not sent the event then.
	ErrNotConnected = errors.New("not connected to a NATS server")
	// ErrDuplicateInstance means another live instance uses the same name.
	ErrDuplicateInstance = errors.New("another instance is using the same instance name")
	// ErrPayloadTooLarge means the message exceeds the NATS server's
	// max_payload setting, or a document exceeds the 64 MiB that Offer takes.
	ErrPayloadTooLarge = errors.New("payload is too large")
	// ErrNotOffered means that no instance offers the document right now.
	ErrNotOffered = errors.New("no instance offers this document")
)

// Payload is the opaque content of a state, an event or a document.
type Payload struct {
	// Type names the content's format, such as a protobuf message name.
	Type string
	// Version is the version of that format. The Node carries it unchecked.
	Version uint32
	// Data is the encoded content.
	Data []byte
}

func (p Payload) clone() Payload {
	p.Data = append([]byte(nil), p.Data...)
	return p
}

// State is a named value one instance shares with the others.
type State struct {
	Name    string
	Payload Payload
	// SpanContext is the span the owner set the state in. It is not valid when
	// the owner was not tracing.
	SpanContext trace.SpanContext
}

// Member is one live instance of the simulation.
type Member struct {
	// Instance is the configured instance name.
	Instance string
	// Incarnation tells one run of an instance from the next. It is derived
	// from the clock, so it differs between runs.
	Incarnation uint64
	// Self marks the Node's own entry.
	Self bool
	// Synced reports that States holds everything the member has announced.
	Synced bool
	// States are the member's states, sorted by name.
	States []State
}

// Event is something that happened on one instance.
type Event struct {
	Topic string
	// Instance is the publisher.
	Instance string
	// Tick is the publisher's logical time.
	Tick uint64
	// Sequence counts the publisher's events on the topic, from 1.
	Sequence uint64
	// Missed is how many of the publisher's events on the topic were lost
	// between the previous one delivered and this one. A loss before the first
	// delivered event cannot be seen.
	Missed  uint64
	Payload Payload
}

// CompareEvents orders events the same way on every instance, whatever order
// they arrived in: by tick, then topic, then publisher, then sequence.
func CompareEvents(a, b Event) int {
	return cmp.Or(
		cmp.Compare(a.Tick, b.Tick),
		strings.Compare(a.Topic, b.Topic),
		strings.Compare(a.Instance, b.Instance),
		cmp.Compare(a.Sequence, b.Sequence),
	)
}

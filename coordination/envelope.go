package coordination

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/nats-io/nats.go"
	coordinationv1 "github.com/observiq/blitz/proto/blitz/coordination/v1"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"
)

// protocolVersion covers the subjects, the messages and their meaning. Any
// change an older instance would misread needs a new version. Payload formats
// have versions of their own.
const protocolVersion = 1

// subjectRoot has no protocol version in it, so that instances of different
// versions see, and report, each other.
const subjectRoot = "blitz."

// kind says what a message is. The schema explains each one. The values are
// used in logs and metrics.
type kind string

const (
	kindJoin        kind = "join"
	kindHeartbeat   kind = "heartbeat"
	kindLeave       kind = "leave"
	kindClaim       kind = "claim"
	kindClaimed     kind = "claimed"
	kindState       kind = "state"
	kindSyncRequest kind = "sync_request"
	kindSyncState   kind = "sync_state"
	kindSyncEnd     kind = "sync_end"
	kindEvent       kind = "event"
	kindFetch       kind = "fetch_request"
	kindChunk       kind = "chunk"
)

// envelope is a decoded coordination message. Which fields apply depends on
// the kind.
type envelope struct {
	kind        kind
	instance    string
	incarnation uint64
	// revision counts an instance's state changes, from 1.
	revision uint64
	// revisionSum adds up those of all the states of an instance.
	revisionSum uint64
	// name is the state's or document's name, or the event's topic.
	name     string
	sequence uint64
	tick     uint64
	// offset, size and digest place a chunk in its document.
	offset  uint64
	size    uint64
	digest  []byte
	payload Payload
	span    trace.SpanContext
}

// versionError reports a message of another protocol version.
type versionError struct {
	version  uint32
	instance string
}

func (e *versionError) Error() string {
	return fmt.Sprintf("protocol version %d, want %d", e.version, protocolVersion)
}

// propagator is fixed to W3C Trace Context, since the wire format is. The
// process-global one may be anything, and does nothing unless a host sets it.
// Baggage is neither sent nor read: a host may keep private data in it.
var propagator propagation.TextMapPropagator = propagation.TraceContext{}

// headerCarrier keeps the propagator's lower-case names, which
// propagation.HeaderCarrier would capitalize.
type headerCarrier nats.Header

// Get leaves out a tracestate over the limit, before anything parses it.
func (c headerCarrier) Get(key string) string {
	if v := nats.Header(c).Get(key); fits(key, v) {
		return v
	}
	return ""
}

func (c headerCarrier) Set(key, value string) {
	if fits(key, value) {
		nats.Header(c).Set(key, value)
	}
}

func fits(key, value string) bool {
	return key != "tracestate" || len(value) <= MaxTraceStateLength
}

func (c headerCarrier) Keys() []string {
	return slices.Collect(maps.Keys(c))
}

// encode builds the NATS message for e.
func (e envelope) encode(subject string) (*nats.Msg, error) {
	pb := &coordinationv1.Envelope{ProtocolVersion: protocolVersion, Instance: e.instance, Incarnation: e.incarnation}
	payload := &coordinationv1.Payload{Type: e.payload.Type, Version: e.payload.Version, Data: e.payload.Data}
	state := &coordinationv1.State{Name: e.name, Revision: e.revision, Payload: payload}
	switch e.kind {
	case kindJoin:
		pb.Body = &coordinationv1.Envelope_Join{Join: &coordinationv1.Join{Revision: e.revision}}
	case kindHeartbeat:
		pb.Body = &coordinationv1.Envelope_Heartbeat{Heartbeat: &coordinationv1.Heartbeat{Revision: e.revision}}
	case kindLeave:
		pb.Body = &coordinationv1.Envelope_Leave{Leave: &coordinationv1.Leave{}}
	case kindClaim:
		pb.Body = &coordinationv1.Envelope_Claim{Claim: &coordinationv1.Claim{}}
	case kindClaimed:
		pb.Body = &coordinationv1.Envelope_Claimed{Claimed: &coordinationv1.Claimed{}}
	case kindState:
		pb.Body = &coordinationv1.Envelope_State{State: state}
	case kindSyncRequest:
		pb.Body = &coordinationv1.Envelope_SyncRequest{SyncRequest: &coordinationv1.SyncRequest{}}
	case kindSyncState:
		pb.Body = &coordinationv1.Envelope_SyncState{SyncState: &coordinationv1.SyncState{State: state}}
	case kindSyncEnd:
		pb.Body = &coordinationv1.Envelope_SyncEnd{SyncEnd: &coordinationv1.SyncEnd{Revision: e.revision, RevisionSum: e.revisionSum}}
	case kindEvent:
		pb.Body = &coordinationv1.Envelope_Event{Event: &coordinationv1.Event{
			Topic: e.name, Sequence: e.sequence, Tick: e.tick, Payload: payload,
		}}
	case kindFetch:
		pb.Body = &coordinationv1.Envelope_FetchRequest{FetchRequest: &coordinationv1.FetchRequest{Name: e.name, Offset: e.offset}}
	case kindChunk:
		pb.Body = &coordinationv1.Envelope_Chunk{Chunk: &coordinationv1.Chunk{
			Name: e.name, Offset: e.offset, Size: e.size, Sha256: e.digest, Payload: payload,
		}}
	default:
		return nil, fmt.Errorf("unknown message kind %q", e.kind)
	}
	m := nats.NewMsg(subject)
	var err error
	if m.Data, err = proto.Marshal(pb); err != nil {
		return nil, fmt.Errorf("encode %s message: %w", e.kind, err)
	}
	propagator.Inject(trace.ContextWithSpanContext(context.Background(), e.span), headerCarrier(m.Header))
	return m, nil
}

// decode reads a message, checking everything the rest of the package relies
// on. A trace context it cannot read is ignored, as the W3C specification asks.
func decode(m *nats.Msg) (envelope, error) {
	pb := &coordinationv1.Envelope{}
	if err := proto.Unmarshal(m.Data, pb); err != nil {
		return envelope{}, err
	}
	switch pb.ProtocolVersion {
	case protocolVersion:
	case 0:
		return envelope{}, errors.New("no protocol version")
	default:
		// Another version may have changed everything else.
		return envelope{}, &versionError{version: pb.ProtocolVersion, instance: pb.Instance}
	}

	e := envelope{instance: pb.Instance, incarnation: pb.Incarnation}
	errs := []error{validateToken("instance", e.instance)}
	check := func(ok bool, problem string) {
		if !ok {
			errs = append(errs, errors.New(problem))
		}
	}
	name := func(v string) {
		e.name = v
		errs = append(errs, validateName("name", v))
	}
	payload := func(p *coordinationv1.Payload) {
		e.payload = Payload{Type: p.GetType(), Version: p.GetVersion(), Data: p.GetData()}
		errs = append(errs, validateName("payload type", e.payload.Type))
	}
	state := func(s *coordinationv1.State) {
		e.revision = s.GetRevision()
		check(e.revision > 0, "a state's revision starts at 1")
		name(s.GetName())
		payload(s.GetPayload())
	}
	check(e.incarnation > 0, "no incarnation")

	switch b := pb.Body.(type) {
	case *coordinationv1.Envelope_Join:
		e.kind, e.revision = kindJoin, b.Join.GetRevision()
	case *coordinationv1.Envelope_Heartbeat:
		e.kind, e.revision = kindHeartbeat, b.Heartbeat.GetRevision()
	case *coordinationv1.Envelope_Leave:
		e.kind = kindLeave
	case *coordinationv1.Envelope_Claim:
		e.kind = kindClaim
	case *coordinationv1.Envelope_Claimed:
		e.kind = kindClaimed
	case *coordinationv1.Envelope_State:
		e.kind = kindState
		state(b.State)
	case *coordinationv1.Envelope_SyncRequest:
		e.kind = kindSyncRequest
	case *coordinationv1.Envelope_SyncState:
		e.kind = kindSyncState
		state(b.SyncState.GetState())
	case *coordinationv1.Envelope_SyncEnd:
		e.kind, e.revision, e.revisionSum = kindSyncEnd, b.SyncEnd.GetRevision(), b.SyncEnd.GetRevisionSum()
	case *coordinationv1.Envelope_Event:
		e.kind, e.sequence, e.tick = kindEvent, b.Event.GetSequence(), b.Event.GetTick()
		check(e.sequence > 0, "an event's sequence starts at 1")
		name(b.Event.GetTopic())
		payload(b.Event.GetPayload())
	case *coordinationv1.Envelope_FetchRequest:
		e.kind, e.offset = kindFetch, b.FetchRequest.GetOffset()
		name(b.FetchRequest.GetName())
	case *coordinationv1.Envelope_Chunk:
		c := b.Chunk
		e.kind, e.offset, e.size, e.digest = kindChunk, c.GetOffset(), c.GetSize(), c.GetSha256()
		check(len(e.digest) == sha256.Size, "a chunk's digest must be a SHA-256 digest")
		name(c.GetName())
		payload(c.GetPayload())
	default:
		check(false, "unknown kind of message")
	}
	if err := errors.Join(errs...); err != nil {
		return envelope{}, err
	}
	ctx := propagator.Extract(context.Background(), headerCarrier(m.Header))
	e.span = trace.SpanContextFromContext(ctx)
	return e, nil
}

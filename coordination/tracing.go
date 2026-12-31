package coordination

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

// These are Blitz's own spans, about the work of its instances. They have
// nothing to do with the telemetry that Blitz generates.

// MaxTraceStateLength is the longest W3C tracestate, in bytes, that is sent or
// accepted. A longer one is dropped and the rest of the trace context kept. It
// is the length that the W3C specification asks everyone to pass on.
const MaxTraceStateLength = 512

const (
	tracerScope = "github.com/observiq/blitz/coordination"

	attrInstance      = attribute.Key("blitz.coordination.instance")
	attrSimulation    = attribute.Key("blitz.coordination.simulation")
	attrPeer          = attribute.Key("blitz.coordination.peer")
	attrMessageKind   = attribute.Key("blitz.coordination.message.kind")
	attrStateName     = attribute.Key("blitz.coordination.state.name")
	attrEventTick     = attribute.Key("blitz.coordination.event.tick")
	attrEventSequence = attribute.Key("blitz.coordination.event.sequence")
	attrEventMissed   = attribute.Key("blitz.coordination.event.missed")
	attrDocumentName  = attribute.Key("blitz.coordination.document.name")
	attrDocumentSize  = attribute.Key("blitz.coordination.document.size")
	attrRefusalReason = attribute.Key("blitz.coordination.refusal.reason")

	// templateRoot begins the name of a subject in the names of spans.
	templateRoot = subjectRoot + "{simulation}."

	// maxStatusLength bounds the error text in a span, since a part of it can
	// come from another instance.
	maxStatusLength = 256
)

// messagingSystem is a custom value: the semantic conventions list none for
// NATS, and allow one in that case.
var messagingSystem = semconv.MessagingSystemNameKey.String("nats")

// newTracer returns the tracer for tp, or for the process-global provider.
func newTracer(tp trace.TracerProvider) trace.Tracer {
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	return tp.Tracer(tracerScope, trace.WithSchemaURL(semconv.SchemaURL))
}

// StartSpan starts a span of Blitz's own work that names this instance and its
// simulation. It is a child of the span in ctx, if any. End it with EndSpan.
//
// Publish, SetState and received messages have spans without it.
func (n *Node) StartSpan(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	return n.tracer.Start(ctx, name, append(opts[:len(opts):len(opts)], n.identity)...)
}

// StartOperation is StartSpan for the origin of something that spreads to other
// instances, such as a failure. It starts a trace of its own and links the span
// in ctx. That one may be open for as long as Blitz runs, as a generator's is,
// and everything that ever happened would end up in its trace.
//
// Whatever is published with the returned context, here or by a handler that
// passes on the context it got, belongs to the new trace.
func (n *Node) StartOperation(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	return n.StartSpan(ctx, name, append(detached(trace.SpanContextFromContext(ctx)), opts...)...)
}

// detached makes a span start a trace that links to another span.
func detached(from trace.SpanContext) []trace.SpanStartOption {
	opts := []trace.SpanStartOption{trace.WithNewRoot()}
	if from.IsValid() {
		opts = append(opts, trace.WithLinks(trace.Link{SpanContext: from}))
	}
	return opts
}

// EndSpan ends a span. A non-nil err marks it as failed.
func EndSpan(span trace.Span, err error) {
	if err != nil && span.IsRecording() {
		text := err.Error()
		if len(text) > maxStatusLength {
			text = text[:maxStatusLength]
		}
		span.SetStatus(codes.Error, strings.ToValidUTF8(text, ""))
		span.SetAttributes(semconv.ErrorTypeKey.String(errorType(err)))
	}
	span.End()
}

type typedError struct {
	error
	kind string
}

func (e *typedError) Unwrap() error { return e.error }

// WithErrorType returns err with a name for its kind, which EndSpan records as
// error.type. Use a constant. A nil err stays nil.
func WithErrorType(err error, kind string) error {
	if err == nil {
		return nil
	}
	return &typedError{err, kind}
}

func errorType(err error) string {
	var typed *typedError
	switch {
	case errors.As(err, &typed):
		return typed.kind
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	return "_OTHER"
}

type untracedKey struct{}

// Untraced returns a context in which Publish and SetState create no span and
// send no trace context, so that the receivers create none either. Use it for
// frequent traffic, which would bury everything else. The mark is not part of the
// message: a handler that answers such an event uses Untraced as well.
func Untraced(ctx context.Context) context.Context {
	return context.WithValue(ctx, untracedKey{}, true)
}

// noSpan does nothing.
var noSpan = trace.SpanFromContext(context.Background())

// startPublish starts the span for sending a message. destination is the
// subject after "blitz.<simulation>.". The simulation's name stays out of the
// span's name, where only few different values are welcome.
func (n *Node) startPublish(ctx context.Context, k kind, destination string) (context.Context, trace.Span) {
	if ctx.Value(untracedKey{}) != nil {
		return trace.ContextWithSpan(ctx, noSpan), noSpan
	}
	ctx, span := n.tracer.Start(ctx, "publish "+templateRoot+destination, n.producer...)
	if span.IsRecording() {
		n.describeMessage(span, k, destination, templateRoot+destination)
		span.SetAttributes(semconv.MessagingOperationName("publish"), semconv.MessagingOperationTypeSend)
	}
	return ctx, span
}

// startProcess starts the span for handling a received message, and puts it in
// ctx. There is none when the sender did not trace the message.
//
// It is a child of the sender's span, as each message is handled by itself. The
// exception is a state that was sent again to an instance that did not have it.
// The operation that set it can be long over, so it is only linked. A sampler does not
// look at links, so whether that one was sampled is checked here.
func (n *Node) startProcess(ctx context.Context, e envelope, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	if !e.span.IsValid() || e.kind == kindSyncState && !e.span.IsSampled() {
		return ctx, noSpan
	}
	destination := "member"
	template := destination
	switch e.kind {
	case kindState:
		destination, template = "state", "state"
	case kindSyncState:
		destination, template = "direct."+n.cfg.Instance, "direct.{instance}"
		opts = append(opts, detached(e.span)...)
	case kindEvent:
		destination, template = "event."+e.name, "event."+e.name
	}
	template = templateRoot + template
	opts = append(opts, trace.WithSpanKind(trace.SpanKindConsumer))
	ctx, span := n.StartSpan(trace.ContextWithRemoteSpanContext(ctx, e.span), "process "+template, opts...)
	if !span.IsRecording() {
		return ctx, span
	}
	n.describeMessage(span, e.kind, destination, template)
	span.SetAttributes(semconv.MessagingOperationName("process"), semconv.MessagingOperationTypeProcess, attrPeer.String(e.instance))
	switch e.kind {
	case kindState, kindSyncState:
		span.SetAttributes(attrStateName.String(e.name))
	case kindEvent:
		describeEvent(span, e)
	}
	n.mu.RLock()
	nc := n.nc
	n.mu.RUnlock()
	setServer(span, nc)
	return ctx, span
}

// describeMessage sets what a sent and a received message have in common. It is
// called only for a span that records, which keeps the others cheap. Samplers
// have the span's name and kind to go by.
func (n *Node) describeMessage(span trace.Span, k kind, destination, template string) {
	span.SetAttributes(
		messagingSystem,
		semconv.MessagingDestinationName(subjectRoot+n.cfg.Simulation+"."+destination),
		semconv.MessagingDestinationTemplate(template),
		attrMessageKind.String(string(k)),
	)
}

func describeEvent(span trace.Span, e envelope) {
	if span.IsRecording() {
		span.SetAttributes(attrEventTick.Int64(clampInt64(e.tick)), attrEventSequence.Int64(clampInt64(e.sequence)))
	}
}

// setServer names the NATS server that nc is connected to.
func setServer(span trace.Span, nc *nats.Conn) {
	if !span.IsRecording() {
		return
	}
	// It is empty while disconnected.
	u, err := url.Parse(nc.ConnectedUrlRedacted())
	if err != nil || u.Hostname() == "" {
		return
	}
	span.SetAttributes(semconv.ServerAddress(u.Hostname()))
	if port, err := strconv.Atoi(u.Port()); err == nil {
		span.SetAttributes(semconv.ServerPort(port))
	}
}

// startLeave starts the span for leaving the simulation. Blitz may have joined
// long ago, so it links that instead of continuing its trace.
func (n *Node) startLeave(ctx context.Context) (context.Context, trace.Span) {
	var opts []trace.SpanStartOption
	if n.joined.IsValid() {
		opts = append(opts, trace.WithLinks(trace.Link{SpanContext: n.joined}))
	}
	return n.StartSpan(ctx, "blitz.coordination.leave", opts...)
}

// startRefusal starts the span for refusing the name that e claims.
func (n *Node) startRefusal(e envelope) trace.Span {
	if !e.span.IsValid() {
		return noSpan
	}
	_, span := n.StartSpan(trace.ContextWithRemoteSpanContext(context.Background(), e.span), "blitz.coordination.refuse",
		trace.WithAttributes(attrRefusalReason.String(errorType(ErrDuplicateInstance)), attrPeer.String(e.instance)))
	return span
}

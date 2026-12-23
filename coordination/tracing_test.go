package coordination

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	coordinationv1 "github.com/observiq/blitz/proto/blitz/coordination/v1"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func newExporter() (*tracetest.InMemoryExporter, trace.TracerProvider) {
	exporter := tracetest.NewInMemoryExporter()
	return exporter, sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
}

// tracedNode starts a node with an exporter of its own, as a process has.
func tracedNode(t *testing.T, url, instance string) (*Node, *tracetest.InMemoryExporter) {
	t.Helper()
	exporter, provider := newExporter()
	return startNode(t, testConfig(url, instance), Options{TracerProvider: provider}), exporter
}

func spansNamed(exporter *tracetest.InMemoryExporter, name string) []tracetest.SpanStub {
	var out []tracetest.SpanStub
	for _, s := range exporter.GetSpans() {
		if s.Name == name {
			out = append(out, s)
		}
	}
	return out
}

// spanNamed waits for the one span of that name.
func spanNamed(t *testing.T, exporter *tracetest.InMemoryExporter, name string) tracetest.SpanStub {
	t.Helper()
	require.Eventually(t, func() bool { return len(spansNamed(exporter, name)) > 0 }, waitFor, tick, "a span named %q", name)
	spans := spansNamed(exporter, name)
	require.Len(t, spans, 1, name)
	return spans[0]
}

func attr(s tracetest.SpanStub, key string) any {
	for _, kv := range s.Attributes {
		if string(kv.Key) == key {
			return kv.Value.AsInterface()
		}
	}
	return nil
}

func serverPort(srv *server.Server) int { return srv.Addr().(*net.TCPAddr).Port }

func requireChild(t *testing.T, child, parent tracetest.SpanStub, remote bool) {
	t.Helper()
	require.Equal(t, parent.SpanContext.TraceID(), child.SpanContext.TraceID(), "%s is in the trace of %s", child.Name, parent.Name)
	require.Equal(t, parent.SpanContext.SpanID(), child.Parent.SpanID(), "%s is a child of %s", child.Name, parent.Name)
	require.Equal(t, remote, child.Parent.IsRemote())
}

func requireRoot(t *testing.T, s tracetest.SpanStub) {
	t.Helper()
	require.False(t, s.Parent.IsValid(), "%s starts a trace", s.Name)
}

func requireLink(t *testing.T, s tracetest.SpanStub, to trace.SpanContext) {
	t.Helper()
	require.Len(t, s.Links, 1, s.Name)
	require.Equal(t, to.TraceID(), s.Links[0].SpanContext.TraceID())
	require.Equal(t, to.SpanID(), s.Links[0].SpanContext.SpanID())
}

const (
	publishMember = "publish blitz.{simulation}.member"
	processMember = "process blitz.{simulation}.member"
	publishState  = "publish blitz.{simulation}.state"
	processState  = "process blitz.{simulation}.state"
	processSync   = "process blitz.{simulation}.direct.{instance}"
	publishEvent  = "publish blitz.{simulation}.event.failure"
	processEvent  = "process blitz.{simulation}.event.failure"
)

func TestJoinAndLeaveSpans(t *testing.T) {
	srv := startServer(t, nil)
	b, spansB := tracedNode(t, srv.ClientURL(), "b")
	joinB := spanNamed(t, spansB, "blitz.coordination.join")
	requireRoot(t, joinB)
	require.Equal(t, trace.SpanKindInternal, joinB.SpanKind)
	require.Equal(t, "sim", attr(joinB, "blitz.coordination.simulation"))
	require.Equal(t, "b", attr(joinB, "blitz.coordination.instance"))
	require.Equal(t, "127.0.0.1", attr(joinB, "server.address"))
	require.Equal(t, int64(serverPort(srv)), attr(joinB, "server.port"))
	spansB.Reset()

	a, spansA := tracedNode(t, srv.ClientURL(), "a")
	requireInstances(t, b, "a", "b")
	join := spanNamed(t, spansA, "blitz.coordination.join")
	sent := spanNamed(t, spansA, publishMember)
	seen := spanNamed(t, spansB, processMember)
	requireChild(t, sent, join, false)
	requireChild(t, seen, sent, true)
	require.Equal(t, trace.SpanKindProducer, sent.SpanKind)
	require.Equal(t, trace.SpanKindConsumer, seen.SpanKind)
	require.Equal(t, "a", attr(seen, "blitz.coordination.peer"))
	require.Equal(t, "b", attr(seen, "blitz.coordination.instance"))
	require.Equal(t, "join", attr(seen, "blitz.coordination.message.kind"))
	spansA.Reset()
	spansB.Reset()

	stopNode(t, a)
	requireInstances(t, b, "b")
	leave := spanNamed(t, spansA, "blitz.coordination.leave")
	requireRoot(t, leave)
	requireLink(t, leave, join.SpanContext)
	sent = spanNamed(t, spansA, publishMember)
	requireChild(t, sent, leave, false)
	seen = spanNamed(t, spansB, processMember)
	requireChild(t, seen, sent, true)
	require.Equal(t, "leave", attr(seen, "blitz.coordination.message.kind"))

	stopNode(t, a)
	require.Len(t, spansNamed(spansA, "blitz.coordination.leave"), 1, "it leaves once")
}

func TestJoinAndLeaveContinueTheCallersTrace(t *testing.T) {
	srv := startServer(t, nil)
	exporter, provider := newExporter()
	n, err := New(testConfig(srv.ClientURL(), "a"), Options{TracerProvider: provider})
	require.NoError(t, err)
	sc := spanContext(t)
	ctx := trace.ContextWithSpanContext(context.Background(), sc)
	require.NoError(t, n.Start(ctx))
	require.NoError(t, n.Stop(ctx))
	for _, name := range []string{"blitz.coordination.join", "blitz.coordination.leave"} {
		s := spanNamed(t, exporter, name)
		require.Equal(t, sc.TraceID(), s.SpanContext.TraceID())
		require.Equal(t, sc.SpanID(), s.Parent.SpanID())
	}
}

func TestMessagingAttributes(t *testing.T) {
	srv := startServer(t, nil)
	a, spansA := tracedNode(t, srv.ClientURL(), "a")
	b, spansB := tracedNode(t, srv.ClientURL(), "b")
	got := make(chan trace.SpanContext, 1)
	_, err := b.Subscribe("failure", func(ctx context.Context, _ Event) { got <- trace.SpanContextFromContext(ctx) })
	require.NoError(t, err)
	require.NoError(t, b.nc.Flush())
	require.NoError(t, a.Publish(context.Background(), "failure", 42, text("do not show the payload")))

	sent, seen := spanNamed(t, spansA, publishEvent), spanNamed(t, spansB, processEvent)
	requireRoot(t, sent)
	requireChild(t, seen, sent, true)
	require.Empty(t, seen.Links, "the parent says it already")
	require.Equal(t, seen.SpanContext.SpanID(), (<-got).SpanID(), "the handler works inside the span")
	require.Equal(t, "https://opentelemetry.io/schemas/1.45.0", sent.InstrumentationScope.SchemaURL)
	common := map[string]any{
		"messaging.system.name":           "nats",
		"messaging.destination.name":      "blitz.sim.event.failure",
		"messaging.destination.template":  "blitz.{simulation}.event.failure",
		"server.address":                  "127.0.0.1",
		"server.port":                     int64(serverPort(srv)),
		"blitz.coordination.simulation":   "sim",
		"blitz.coordination.message.kind": "event",
		"blitz.coordination.event.tick":   int64(42),
	}
	for _, s := range []tracetest.SpanStub{sent, seen} {
		for key, want := range common {
			require.Equal(t, want, attr(s, key), "%s of %s", key, s.Name)
		}
		require.Equal(t, int64(1), attr(s, "blitz.coordination.event.sequence"))
		require.Equal(t, codes.Unset, s.Status.Code)
	}
	require.Equal(t, "publish", attr(sent, "messaging.operation.name"))
	require.Equal(t, "send", attr(sent, "messaging.operation.type"))
	require.Equal(t, "process", attr(seen, "messaging.operation.name"))
	require.Equal(t, "process", attr(seen, "messaging.operation.type"))
	require.Equal(t, "a", attr(seen, "blitz.coordination.peer"))
}

// TestACascadeIsOneTrace covers an event that leads to another one on the
// instance that received it.
func TestACascadeIsOneTrace(t *testing.T) {
	srv := startServer(t, nil)
	a, spansA := tracedNode(t, srv.ClientURL(), "a")
	b, spansB := tracedNode(t, srv.ClientURL(), "b")
	done := make(chan struct{})
	_, err := b.Subscribe("failure", func(ctx context.Context, _ Event) {
		if err := b.Publish(ctx, "consequence", 1, text("x")); err != nil {
			t.Error(err)
		}
	})
	require.NoError(t, err)
	_, err = a.Subscribe("consequence", func(context.Context, Event) { close(done) })
	require.NoError(t, err)
	require.NoError(t, a.nc.Flush())
	require.NoError(t, b.nc.Flush())

	// What generators run in is open for as long as Blitz runs.
	session, sessionSpan := a.StartSpan(context.Background(), "session")
	ctx, span := a.StartOperation(session, "blitz.failure", trace.WithAttributes(attribute.String("k", "v")))
	require.NoError(t, a.Publish(ctx, "failure", 1, text("x")))
	EndSpan(span, nil)
	sessionSpan.End()
	<-done

	origin := spanNamed(t, spansA, "blitz.failure")
	requireRoot(t, origin)
	requireLink(t, origin, sessionSpan.SpanContext())
	require.Equal(t, "v", attr(origin, "k"))
	require.Equal(t, "a", attr(origin, "blitz.coordination.instance"))
	sent := spanNamed(t, spansA, publishEvent)
	requireChild(t, sent, origin, false)
	seen := spanNamed(t, spansB, processEvent)
	requireChild(t, seen, sent, true)
	next := spanNamed(t, spansB, "publish blitz.{simulation}.event.consequence")
	requireChild(t, next, seen, false)
	requireChild(t, spanNamed(t, spansA, "process blitz.{simulation}.event.consequence"), next, true)
}

func TestStartOperationWithoutASpan(t *testing.T) {
	exporter, provider := newExporter()
	n, err := New(testConfig("nats://x", "a"), Options{TracerProvider: provider})
	require.NoError(t, err)
	_, span := n.StartOperation(context.Background(), "op")
	span.End()
	require.Empty(t, spanNamed(t, exporter, "op").Links)
}

func TestMissedEventsShowInTheSpan(t *testing.T) {
	srv := startServer(t, nil)
	a, spans := tracedNode(t, srv.ClientURL(), "a")
	_, err := a.Subscribe("failure", func(context.Context, Event) {})
	require.NoError(t, err)
	require.NoError(t, a.nc.Flush())
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)
	for _, sequence := range []uint64{1, 4} {
		m, err := envelope{kind: kindEvent, instance: "b", incarnation: 1, name: "failure", sequence: sequence,
			payload: text("x"), span: spanContext(t)}.encode("blitz.sim.event.failure")
		require.NoError(t, err)
		require.NoError(t, peer.nc.PublishMsg(m))
	}
	require.Eventually(t, func() bool { return len(spansNamed(spans, processEvent)) == 2 }, waitFor, tick)
	got := spansNamed(spans, processEvent)
	require.Nil(t, attr(got[0], "blitz.coordination.event.missed"))
	require.Equal(t, int64(2), attr(got[1], "blitz.coordination.event.missed"))
}

func TestUnreachableServerIsAFailedJoin(t *testing.T) {
	exporter, provider := newExporter()
	cfg := testConfig("nats://127.0.0.1:1", "a")
	cfg.StartTimeout = tick
	n, err := New(cfg, Options{TracerProvider: provider})
	require.NoError(t, err)
	require.Error(t, n.Start(context.Background()))
	require.Equal(t, "unreachable", attr(spanNamed(t, exporter, "blitz.coordination.join"), "error.type"))
}

func TestStateSpans(t *testing.T) {
	srv := startServer(t, nil)
	a, spansA := tracedNode(t, srv.ClientURL(), "a")
	b, spansB := tracedNode(t, srv.ClientURL(), "b")
	requireInstances(t, a, "a", "b")
	requireInstances(t, b, "a", "b")
	require.NoError(t, a.SetState(context.Background(), "load", text("high")))
	requireState(t, b, "a", map[string]string{"load": "high"})
	sent, seen := spanNamed(t, spansA, publishState), spanNamed(t, spansB, processState)
	requireChild(t, seen, sent, true)
	require.Equal(t, "load", attr(sent, "blitz.coordination.state.name"))
	require.Equal(t, "load", attr(seen, "blitz.coordination.state.name"))
	require.Equal(t, sent.SpanContext.SpanID(), member(b, "a").States[0].SpanContext.SpanID())

	// The operation that set the state may have ended long before.
	c, spansC := tracedNode(t, srv.ClientURL(), "c")
	requireState(t, c, "a", map[string]string{"load": "high"})
	late := spanNamed(t, spansC, processSync)
	requireRoot(t, late)
	requireLink(t, late, sent.SpanContext)
	require.Equal(t, "load", attr(late, "blitz.coordination.state.name"))
	require.Equal(t, "sync_state", attr(late, "blitz.coordination.message.kind"))
}

func TestStateSetDuringAnOutage(t *testing.T) {
	srv := startServer(t, nil)
	a, spans := tracedNode(t, srv.ClientURL(), "a")
	stopServer(srv)
	require.Eventually(t, func() bool { return !a.nc.IsConnected() }, waitFor, tick)
	require.NoError(t, a.SetState(context.Background(), "load", text("high")))
	s := spanNamed(t, spans, publishState)
	require.Equal(t, codes.Unset, s.Status.Code, "the others get it later")
	require.Len(t, s.Events, 1)
	require.Equal(t, "blitz.coordination.state.deferred", s.Events[0].Name)
	require.ErrorIs(t, a.Publish(context.Background(), "failure", 1, text("x")), ErrNotConnected)
	failed := spanNamed(t, spans, publishEvent)
	require.Equal(t, codes.Error, failed.Status.Code)
	require.Equal(t, "not_connected", attr(failed, "error.type"))
	require.Nil(t, attr(failed, "server.address"))
}

func TestFetchIsServedInsideTheReadersTrace(t *testing.T) {
	srv := startServer(t, func(o *server.Options) { o.MaxPayload = 1024 })
	a, spansA := tracedNode(t, srv.ClientURL(), "a")
	b, spansB := tracedNode(t, srv.ClientURL(), "b")
	require.NoError(t, a.Offer(context.Background(), "doc", Payload{Type: "t", Data: make([]byte, 4096)}))
	ctx, span := b.StartSpan(context.Background(), "reader")
	_, err := b.Fetch(ctx, "doc")
	require.NoError(t, err)
	span.End()
	served := spanNamed(t, spansA, "blitz.coordination.serve")
	requireChild(t, served, spanNamed(t, spansB, "reader"), true)
	require.Equal(t, trace.SpanKindServer, served.SpanKind)
	require.Equal(t, "doc", attr(served, "blitz.coordination.document.name"))
	require.Equal(t, int64(4096), attr(served, "blitz.coordination.document.size"))
	require.Equal(t, "b", attr(served, "blitz.coordination.peer"))

	spansA.Reset()
	_, err = b.Fetch(context.Background(), "doc")
	require.NoError(t, err)
	// The answers are sent, so a span would have started.
	stopNode(t, a)
	require.Empty(t, spansNamed(spansA, "blitz.coordination.serve"), "the reader was not tracing")
}

func TestDuplicateNameIsOneTrace(t *testing.T) {
	srv := startServer(t, nil)
	_, holder := tracedNode(t, srv.ClientURL(), "a")
	exporter, provider := newExporter()
	second, err := New(testConfig(srv.ClientURL(), "a"), Options{TracerProvider: provider})
	require.NoError(t, err)
	require.ErrorIs(t, second.Start(context.Background()), ErrDuplicateInstance)
	join := spanNamed(t, exporter, "blitz.coordination.join")
	require.Equal(t, codes.Error, join.Status.Code)
	require.Equal(t, "duplicate_instance", attr(join, "error.type"))
	refused := spanNamed(t, holder, "blitz.coordination.refuse")
	requireChild(t, refused, join, true)
	require.Equal(t, "duplicate_instance", attr(refused, "blitz.coordination.refusal.reason"))
	stopNode(t, second)
	require.Empty(t, spansNamed(exporter, "blitz.coordination.leave"), "it never joined")
}

func TestClaimRefusedWhileStarting(t *testing.T) {
	srv := startServer(t, nil)
	exporter, provider := newExporter()
	n, err := New(testConfig(srv.ClientURL(), "a"), Options{TracerProvider: provider})
	require.NoError(t, err)
	nc, err := nats.Connect(srv.ClientURL())
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	inbox := nc.NewInbox()
	answers, err := nc.SubscribeSync(inbox)
	require.NoError(t, err)
	require.NoError(t, nc.Flush())
	sc := spanContext(t)
	claim, err := envelope{kind: kindClaim, instance: "a", incarnation: n.incarnation + 1, span: sc}.encode("x")
	require.NoError(t, err)
	claim.Reply = inbox
	require.False(t, n.losesClaim(nc, claim))
	_, err = answers.NextMsg(waitFor)
	require.NoError(t, err)
	refused := spanNamed(t, exporter, "blitz.coordination.refuse")
	require.Equal(t, sc.SpanID(), refused.Parent.SpanID())
}

// TestSteppingAsideIsTraced covers two running processes of one name that meet
// after a network split.
func TestSteppingAsideIsTraced(t *testing.T) {
	srv := startServer(t, nil)
	_, spansB := tracedNode(t, srv.ClientURL(), "b")
	a, spansA := tracedNode(t, srv.ClientURL(), "a")
	spanNamed(t, spansB, processMember) // of a joining
	spansB.Reset()
	newRawPeer(t, srv.ClientURL(), "a", 1).send("blitz.sim.direct.a", &coordinationv1.Envelope{
		Body: &coordinationv1.Envelope_Claimed{Claimed: &coordinationv1.Claimed{}}})
	<-a.Done()
	stopNode(t, a)
	leave := spanNamed(t, spansA, "blitz.coordination.leave")
	require.Equal(t, "duplicate_instance", attr(leave, "error.type"))
	requireLink(t, leave, spanNamed(t, spansA, "blitz.coordination.join").SpanContext)
	require.Equal(t, leave.SpanContext.TraceID(), spanNamed(t, spansB, processMember).SpanContext.TraceID())
}

// TestPeriodicTrafficHasNoSpans lets an idle pair exchange heartbeats on a fake
// clock, and then sends what the caller marked as frequent.
func TestPeriodicTrafficHasNoSpans(t *testing.T) {
	srv := startServer(t, nil)
	clock := fakeClock()
	exporter, provider := newExporter()
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{TracerProvider: provider, Clock: clock})
	spansB, providerB := newExporter()
	b := startNode(t, testConfig(srv.ClientURL(), "b"), Options{TracerProvider: providerB, Clock: clock})
	requireInstances(t, a, "a", "b")
	requireInstances(t, b, "a", "b")
	require.Eventually(t, func() bool { return len(spansNamed(exporter, processMember)) == 1 }, waitFor, tick)
	exporter.Reset()
	spansB.Reset()

	probe, err := nats.Connect(srv.ClientURL())
	require.NoError(t, err)
	t.Cleanup(probe.Close)
	sub, err := probe.SubscribeSync("blitz.sim.member")
	require.NoError(t, err)
	require.NoError(t, probe.Flush())
	for range 20 {
		clock.Advance(testConfig("", "").HeartbeatInterval)
		for range 2 {
			m, err := sub.NextMsg(waitFor)
			require.NoError(t, err)
			require.NotNil(t, wire(t, m).GetHeartbeat())
			require.Empty(t, m.Header, "a heartbeat has no trace context")
		}
	}
	require.NoError(t, b.Publish(Untraced(context.Background()), "noise", 1, text("x")))
	require.NoError(t, b.SetState(Untraced(context.Background()), "load", text("x")))
	requireState(t, a, "b", map[string]string{"load": "x"})
	require.Empty(t, exporter.GetSpans())
	require.Empty(t, spansB.GetSpans())
}

func TestUntracedDropsTheCallersSpan(t *testing.T) {
	srv := startServer(t, nil)
	a, spans := tracedNode(t, srv.ClientURL(), "a")
	spans.Reset()
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)
	sub, err := peer.nc.SubscribeSync("blitz.sim.event.t")
	require.NoError(t, err)
	require.NoError(t, peer.nc.Flush())
	require.NoError(t, a.Publish(Untraced(trace.ContextWithSpanContext(context.Background(), spanContext(t))), "t", 1, text("x")))
	m, err := sub.NextMsg(waitFor)
	require.NoError(t, err)
	require.Empty(t, m.Header)
	require.Empty(t, spans.GetSpans())
}

// TestHostileTraceContext sends headers no Blitz would. Every message must
// still count, and no more than a bounded trace context may stick.
func TestHostileTraceContext(t *testing.T) {
	const valid = "00-01020300000000000000000000000000-0405060000000000-01"
	long := make([]string, 32)
	for i := range long {
		long[i] = fmt.Sprintf("k%d=%s", i, strings.Repeat("v", 200))
	}
	for name, tc := range map[string]struct {
		parent, state string
		traced        bool
		keeps         string
	}{
		"good":              {valid, "vendor=value", true, "vendor=value"},
		"no parent":         {"", "vendor=value", false, ""},
		"junk":              {"\xff\x00junk", "vendor=value", false, ""},
		"zero trace":        {"00-00000000000000000000000000000000-0405060000000000-01", "", false, ""},
		"zero span":         {"00-01020300000000000000000000000000-0000000000000000-01", "", false, ""},
		"forbidden version": {"ff-01020300000000000000000000000000-0405060000000000-01", "", false, ""},
		"huge parent":       {valid + strings.Repeat("-00", 100_000), "", false, ""},
		"malformed state":   {valid, "=;=,,\x01", true, ""},
		"long but valid":    {valid, strings.Join(long, ","), true, ""},
		"huge state":        {valid, "k=" + strings.Repeat("v", 500_000), true, ""},
		"longest that fits": {valid, "a=" + strings.Repeat("v", 200) + ",b=" + strings.Repeat("v", 200) + ",c=" + strings.Repeat("v", 104), true, "a=" + strings.Repeat("v", 200) + ",b=" + strings.Repeat("v", 200) + ",c=" + strings.Repeat("v", 104)},
		"one byte too long": {valid, "a=" + strings.Repeat("v", 200) + ",b=" + strings.Repeat("v", 200) + ",c=" + strings.Repeat("v", 105), true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			srv := startServer(t, nil)
			a, spans := tracedNode(t, srv.ClientURL(), "a")
			spans.Reset()
			type delivery struct {
				span    trace.SpanContext
				baggage int
			}
			got := make(chan delivery, 1)
			_, err := a.Subscribe("failure", func(ctx context.Context, _ Event) {
				got <- delivery{trace.SpanContextFromContext(ctx), baggage.FromContext(ctx).Len()}
			})
			require.NoError(t, err)
			require.NoError(t, a.nc.Flush())
			peer := newRawPeer(t, srv.ClientURL(), "b", 1)
			m := nats.NewMsg("blitz.sim.event.failure")
			m.Header = nats.Header{"traceparent": {tc.parent}, "tracestate": {tc.state}, "baggage": {"user=mallory"}}
			m.Data = peer.encode(&coordinationv1.Envelope{Body: &coordinationv1.Envelope_Event{
				Event: &coordinationv1.Event{Topic: "failure", Sequence: 1, Payload: wireText("x")}}})
			require.NoError(t, peer.nc.PublishMsg(m))
			d := <-got
			require.Zero(t, d.baggage, "a peer's baggage is not read")
			require.Equal(t, tc.keeps, d.span.TraceState().String())
			require.Equal(t, tc.traced, d.span.IsValid())
			if tc.traced {
				require.Equal(t, "0405060000000000", spanNamed(t, spans, processEvent).Parent.SpanID().String())
			}
		})
	}
}

// TestUnsampledTraceStaysUnsampled pins that a sender's decision not to record
// a trace holds on the instances it reaches.
func TestUnsampledTraceStaysUnsampled(t *testing.T) {
	srv := startServer(t, nil)
	b, spans := tracedNode(t, srv.ClientURL(), "b")
	got := make(chan trace.SpanContext, 1)
	_, err := b.Subscribe("failure", func(ctx context.Context, _ Event) { got <- trace.SpanContextFromContext(ctx) })
	require.NoError(t, err)
	require.NoError(t, b.nc.Flush())
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{TracerProvider: sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))})
	spans.Reset()
	require.NoError(t, a.Publish(context.Background(), "failure", 1, text("x")))
	sc := <-got
	require.True(t, sc.IsValid())
	require.False(t, sc.IsSampled())
	require.Empty(t, spansNamed(spans, processEvent))

	// The same goes for an instance that gets a state late, in a trace of its own.
	require.NoError(t, a.SetState(context.Background(), "load", text("high")))
	c, late := tracedNode(t, srv.ClientURL(), "c")
	requireState(t, c, "a", map[string]string{"load": "high"})
	stopNode(t, c)
	require.Empty(t, spansNamed(late, processSync))
}

// A step whose message could not be sent has failed.
func TestAnAnswerThatIsNotSentIsAFailedSpan(t *testing.T) {
	srv := startServer(t, nil)
	a, spans := tracedNode(t, srv.ClientURL(), "a")
	require.NoError(t, a.Offer(context.Background(), "doc", text("x")))
	encoded := func(e envelope) *nats.Msg {
		m, err := e.encode("x")
		require.NoError(t, err)
		m.Reply = "nobody"
		return m
	}
	sc := spanContext(t)
	fetch := encoded(envelope{kind: kindFetch, instance: "b", incarnation: 1, name: "doc", span: sc})
	claim := envelope{kind: kindClaim, instance: "a", incarnation: a.incarnation + 1, span: sc}
	a.nc.Close()

	a.serve(fetch)
	require.Equal(t, codes.Error, spanNamed(t, spans, "blitz.coordination.serve").Status.Code)
	require.False(t, a.losesClaim(a.nc, encoded(claim)))
	require.Equal(t, codes.Error, spanNamed(t, spans, "blitz.coordination.refuse").Status.Code)
	spans.Reset()
	a.receiveOwnName(encoded(claim), claim)
	require.Equal(t, codes.Error, spanNamed(t, spans, "blitz.coordination.refuse").Status.Code)
}

// A stopping instance leaves the name to the next one.
func TestAStoppingInstanceRefusesNoClaim(t *testing.T) {
	srv := startServer(t, nil)
	a, spans := tracedNode(t, srv.ClientURL(), "a")
	inbox := a.nc.NewInbox()
	other := newRawPeer(t, srv.ClientURL(), "a", math.MaxUint64)
	answers, err := other.nc.SubscribeSync(inbox)
	require.NoError(t, err)
	require.NoError(t, other.nc.Flush())
	claim := envelope{kind: kindClaim, instance: "a", incarnation: a.incarnation + 1, span: spanContext(t)}
	a.cancel()
	a.receiveOwnName(&nats.Msg{Reply: inbox}, claim)
	require.NoError(t, a.nc.Flush())
	require.NoError(t, other.nc.Flush())
	pending, _, err := answers.Pending()
	require.NoError(t, err)
	require.Zero(t, pending)
	require.Empty(t, spansNamed(spans, "blitz.coordination.refuse"))
}

// TestOutgoingTraceContextIsLimited covers what a host's own context may hold.
func TestOutgoingTraceContextIsLimited(t *testing.T) {
	member, err := baggage.NewMember("password", "hunter2")
	require.NoError(t, err)
	bag, err := baggage.New(member)
	require.NoError(t, err)
	state, err := trace.ParseTraceState("a=" + strings.Repeat("v", 250) + ",b=" + strings.Repeat("v", 250) + ",c=" + strings.Repeat("v", 250))
	require.NoError(t, err)
	srv := startServer(t, nil)
	a, _ := tracedNode(t, srv.ClientURL(), "a")
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)
	sub, err := peer.nc.SubscribeSync("blitz.sim.event.t")
	require.NoError(t, err)
	require.NoError(t, peer.nc.Flush())
	ctx := baggage.ContextWithBaggage(trace.ContextWithSpanContext(context.Background(), spanContext(t).WithTraceState(state)), bag)
	require.NoError(t, a.Publish(ctx, "t", 1, text("x")))
	m, err := sub.NextMsg(waitFor)
	require.NoError(t, err)
	require.Len(t, m.Header, 1)
	require.Contains(t, m.Header.Get("traceparent"), "01020300000000000000000000000000")
}

// TestSpansHoldNoSecrets renders every span of some busy and some failing
// instances.
func TestSpansHoldNoSecrets(t *testing.T) {
	const password, payload = "hunter2-password", "secret-payload"
	srv := startServer(t, func(o *server.Options) { o.Username, o.Password = "secret-user", password })
	exporter, provider := newExporter()
	cfg := func(instance string) Config {
		c := testConfig(srv.ClientURL(), instance)
		c.Username, c.Password = "secret-user", password
		return c
	}
	a := startNode(t, cfg("a"), Options{TracerProvider: provider})
	b := startNode(t, cfg("b"), Options{TracerProvider: provider})
	requireInstances(t, a, "a", "b")
	require.NoError(t, a.SetState(context.Background(), "s", text(payload)))
	require.NoError(t, a.Publish(context.Background(), "t", 1, text(payload)))
	require.NoError(t, a.Offer(context.Background(), "d", text(payload)))
	ctx, span := b.StartSpan(context.Background(), "reader")
	_, err := b.Fetch(ctx, "d")
	require.NoError(t, err)
	EndSpan(span, nil)

	bad := cfg("c")
	bad.Password += "-wrong"
	c, err := New(bad, Options{TracerProvider: provider})
	require.NoError(t, err)
	require.Error(t, c.Start(context.Background()))
	require.True(t, slices.ContainsFunc(exporter.GetSpans(), func(s tracetest.SpanStub) bool { return attr(s, "error.type") == "unauthorized" }))
	stopNode(t, a)
	stopNode(t, b)

	spans := exporter.GetSpans()
	require.Greater(t, len(spans), 8)
	require.True(t, slices.ContainsFunc(spans, func(s tracetest.SpanStub) bool { return s.Status.Code == codes.Error }))
	rendered := fmt.Sprintf("%+v", spans)
	for _, s := range spans {
		rendered += s.Status.Description
		for _, kv := range s.Attributes {
			rendered += " " + kv.Value.Emit()
		}
	}
	for _, secret := range []string{"hunter2", "secret-user", payload, "nats://"} {
		require.NotContains(t, rendered, secret)
	}
}

func TestEndSpan(t *testing.T) {
	end := func(err error) tracetest.SpanStub {
		exporter, provider := newExporter()
		_, span := provider.Tracer("x").Start(context.Background(), "op")
		EndSpan(span, err)
		return spanNamed(t, exporter, "op")
	}
	require.Equal(t, codes.Unset, end(nil).Status.Code)
	for want, err := range map[string]error{
		"_OTHER":             errors.New("x"),
		"canceled":           fmt.Errorf("x: %w", context.Canceled),
		"timeout":            context.DeadlineExceeded,
		"duplicate_instance": errors.Join(context.Canceled, ErrDuplicateInstance),
		"not_offered":        fmt.Errorf("x: %w", ErrNotOffered),
		"custom":             fmt.Errorf("x: %w", WithErrorType(errors.New("y"), "custom")),
	} {
		s := end(err)
		require.Equal(t, codes.Error, s.Status.Code)
		require.Equal(t, err.Error(), s.Status.Description)
		require.Equal(t, want, attr(s, "error.type"))
	}
	// The limit is in the middle of a character, which goes too.
	long := end(errors.New(strings.Repeat("€", 1000))).Status.Description
	require.Equal(t, strings.Repeat("€", maxStatusLength/3), long)
	require.ErrorIs(t, WithErrorType(ErrNotOffered, "x"), ErrNotOffered)
	require.NoError(t, WithErrorType(nil, "x"))
}

func TestSpansGoToTheGivenProviderOnly(t *testing.T) {
	srv := startServer(t, nil)
	_, spans := tracedNode(t, srv.ClientURL(), "a")
	require.NotEmpty(t, spans.GetSpans())
	// A Node without a provider must work, and pass on a context it is given.
	n := startNode(t, testConfig(srv.ClientURL(), "b"), Options{})
	sc := spanContext(t)
	ctx, span := n.StartSpan(trace.ContextWithSpanContext(context.Background(), sc), "op")
	require.False(t, span.IsRecording())
	require.Equal(t, sc.SpanID(), trace.SpanContextFromContext(ctx).SpanID())
}

// BenchmarkPublish shows what tracing adds to an event sent to a real server.
func BenchmarkPublish(b *testing.B) {
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true})
	require.NoError(b, err)
	srv.Start()
	defer stopServer(srv)
	require.True(b, srv.ReadyForConnections(waitFor))
	for name, tc := range map[string]struct {
		provider trace.TracerProvider
		ctx      context.Context
	}{
		"untraced":    {nil, Untraced(context.Background())},
		"no provider": {nil, context.Background()},
		"recording":   {sdktrace.NewTracerProvider(), context.Background()},
	} {
		b.Run(name, func(b *testing.B) {
			n, err := New(testConfig(srv.ClientURL(), "a"), Options{TracerProvider: tc.provider})
			require.NoError(b, err)
			require.NoError(b, n.Start(context.Background()))
			defer func() { _ = n.Stop(context.Background()) }()
			b.ReportAllocs()
			for b.Loop() {
				_ = n.Publish(tc.ctx, "t", 1, text("x"))
			}
		})
	}
}

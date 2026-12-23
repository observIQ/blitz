package coordination

import (
	"context"
	"encoding/hex"
	"math"
	"slices"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	coordinationv1 "github.com/observiq/blitz/proto/blitz/coordination/v1"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
)

// TestEnvelopeWireFormat pins the bytes and headers of one message. Changing
// them breaks every running older instance, so it takes a new protocol version.
func TestEnvelopeWireFormat(t *testing.T) {
	e := envelope{
		kind: kindEvent, instance: "a", incarnation: 7, name: "t", sequence: 3, tick: 300,
		payload: Payload{Type: "x", Version: 2, Data: []byte{0xff}}, span: spanContext(t),
	}
	m, err := e.encode("subject")
	require.NoError(t, err)
	require.Equal(t, nats.Header{
		"traceparent": {"00-01020300000000000000000000000000-0405060000000000-01"},
		"tracestate":  {"vendor=value"},
	}, m.Header)
	require.Equal(t, "0801"+"120161"+"1807"+"9a0112"+"0a0174"+"1003"+"18ac02"+"2208"+"0a0178"+"1002"+"1a01ff", hex.EncodeToString(m.Data))
}

func TestEnvelopeRoundTrip(t *testing.T) {
	payload := Payload{Type: "x.Y", Version: math.MaxUint32, Data: []byte{0xff}}
	envelopes := []envelope{
		{kind: kindJoin, revision: 1},
		{kind: kindHeartbeat, revision: 2},
		{kind: kindLeave},
		{kind: kindClaim},
		{kind: kindClaimed},
		{kind: kindState, revision: 3, name: "s", payload: payload},
		{kind: kindSyncRequest},
		{kind: kindSyncState, revision: 4, name: "s", payload: payload},
		{kind: kindSyncEnd, revision: 5, revisionSum: 6},
		{kind: kindEvent, name: "a.b", sequence: math.MaxUint64, tick: math.MaxUint64, payload: payload},
		{kind: kindFetch, name: "d", offset: 6},
		{kind: kindChunk, name: "d", offset: 7, size: 8, digest: make([]byte, 32), payload: payload},
	}
	seen := map[kind]bool{}
	for _, e := range envelopes {
		seen[e.kind] = true
		e.instance, e.incarnation = "a", math.MaxUint64
		m, err := e.encode("subject")
		require.NoError(t, err)
		got, err := decode(m)
		require.NoError(t, err)
		require.Equal(t, e, got)
	}
	bodies := (&coordinationv1.Envelope{}).ProtoReflect().Descriptor().Oneofs().ByName("body").Fields()
	require.Len(t, seen, bodies.Len(), "every kind in the schema is covered")

	_, err := envelope{kind: "dance"}.encode("subject")
	require.ErrorContains(t, err, "dance")
	_, err = envelope{kind: kindLeave, instance: "\xff"}.encode("subject")
	require.ErrorContains(t, err, "leave")
}

func TestTraceContextHeaders(t *testing.T) {
	e := envelope{kind: kindLeave, instance: "a", incarnation: 1, span: spanContext(t)}
	m, err := e.encode("subject")
	require.NoError(t, err)
	got, err := decode(m)
	require.NoError(t, err)
	require.True(t, got.span.Equal(e.span.WithRemote(true)))

	// A trace context nobody can read does not cost the message.
	m.Header.Set("traceparent", "junk")
	got, err = decode(m)
	require.NoError(t, err)
	require.Equal(t, trace.SpanContext{}, got.span)

	keys := headerCarrier(nats.Header{"b": nil, "a": nil}).Keys()
	slices.Sort(keys)
	require.Equal(t, []string{"a", "b"}, keys)
}

func TestEventUnderAnotherNameIsNotDelivered(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	got := make(chan Event, 10)
	_, err := a.Subscribe("t", func(_ context.Context, e Event) { got <- e })
	require.NoError(t, err)
	require.NoError(t, a.nc.Flush())
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)
	peer.send("blitz.sim.event.t", &coordinationv1.Envelope{Body: &coordinationv1.Envelope_Event{
		Event: &coordinationv1.Event{Topic: "other", Sequence: 1, Payload: wireText("wrong")}}})
	peer.event("t", 1, "right")
	require.Equal(t, "right", string((<-got).Payload.Data))
	require.Empty(t, got)
}

// TestOutageLongerThanTheTimeout pins what an instance sees while it is cut
// off: the others time out, and heartbeats it cannot send do no harm.
func TestOutageLongerThanTheTimeout(t *testing.T) {
	g := startGate(t)
	srv := g.open(t, nil)
	clock := fakeClock()
	logger, logs := observedLogger()
	a := startNode(t, testConfig(g.url, "a"), Options{Clock: clock, Logger: logger})
	startNode(t, testConfig(g.url, "b"), Options{})
	requireInstances(t, a, "a", "b")

	g.stop(srv)
	require.Eventually(t, func() bool { return !a.nc.IsConnected() }, waitFor, tick)
	require.Eventually(t, func() bool {
		clock.Advance(testConfig("", "").HeartbeatInterval)
		return len(instances(a)) == 1
	}, waitFor, tick, "b times out")
	require.NotZero(t, logs.FilterMessageSnippet("message not sent").Len())

	g.open(t, nil)
	requireInstances(t, a, "a", "b")
}

// TestServerWithASmallerLimit covers a state that fitted when it was set and
// no longer does after the server changed. The reader must not call it synced.
func TestServerWithASmallerLimit(t *testing.T) {
	g := startGate(t)
	srv := g.open(t, nil)
	logger, logs := observedLogger()
	a := startNode(t, testConfig(g.url, "a"), Options{Logger: logger})
	require.NoError(t, a.SetState(context.Background(), "big", Payload{Type: "t", Data: make([]byte, 4096)}))
	require.NoError(t, a.SetState(context.Background(), "small", text("x")))
	g.stop(srv)
	g.open(t, func(o *server.Options) { o.MaxPayload = 1024 })
	require.Eventually(t, a.nc.IsConnected, waitFor, tick)

	b := startNode(t, testConfig(g.url, "b"), Options{})
	require.Eventually(t, func() bool { return logs.FilterMessageSnippet("could not send a state").Len() == 1 }, waitFor, tick)
	require.Eventually(t, func() bool { return stateValues(member(b, "a"))["small"] == "x" }, waitFor, tick, "the others still arrive")
	require.False(t, member(b, "a").Synced)
}

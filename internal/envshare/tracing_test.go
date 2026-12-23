package envshare

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envwire"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func tracedNode(t *testing.T, url, instance string) (*coordination.Node, *tracetest.InMemoryExporter) {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	n, err := coordination.New(coordination.Config{
		Servers: []string{url}, Simulation: "sim", Instance: instance,
		HeartbeatInterval: time.Second, MemberTimeout: 5 * time.Second, StartTimeout: waitFor,
	}, coordination.Options{TracerProvider: sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))})
	require.NoError(t, err)
	require.NoError(t, n.Start(context.Background()))
	t.Cleanup(func() { stopNode(t, n) })
	return n, exporter
}

func spanNamed(t *testing.T, exporter *tracetest.InMemoryExporter, name string) tracetest.SpanStub {
	t.Helper()
	find := func() (out []tracetest.SpanStub) {
		for _, s := range exporter.GetSpans() {
			if s.Name == name {
				out = append(out, s)
			}
		}
		return out
	}
	require.Eventually(t, func() bool { return len(find()) > 0 }, waitFor, tick, "a span named %q", name)
	require.Len(t, find(), 1, name)
	return find()[0]
}

func attr(s tracetest.SpanStub, key string) any {
	for _, kv := range s.Attributes {
		if string(kv.Key) == key {
			return kv.Value.AsInterface()
		}
	}
	return nil
}

func requireParent(t *testing.T, s tracetest.SpanStub, parent trace.SpanContext) {
	t.Helper()
	require.Equal(t, parent.TraceID(), s.SpanContext.TraceID(), s.Name)
	require.Equal(t, parent.SpanID(), s.Parent.SpanID(), s.Name)
}

func TestSharingIsOneTraceForEachInstance(t *testing.T) {
	url := startServer(t)
	a, spansA := tracedNode(t, url, "a")
	b, spansB := tracedNode(t, url, "b")
	shareIn := func(n *coordination.Node, instance string, build func() (*datagen.Environment, error)) trace.SpanContext {
		ctx, span := n.StartSpan(context.Background(), "share")
		defer span.End()
		_, err := Share(ctx, NewLoad(n), Options{Instance: instance, Provider: "a", Timeout: waitFor, Build: build})
		require.NoError(t, err)
		return span.SpanContext()
	}
	rootA := shareIn(a, "a", build(t, 2, 2))
	built := spanNamed(t, spansA, "blitz.environment.build")
	for _, name := range []string{"fetch", "build", "decode", "offer"} {
		requireParent(t, spanNamed(t, spansA, "blitz.environment."+name), rootA)
	}
	fetch := spanNamed(t, spansA, "blitz.environment.fetch")
	require.Equal(t, false, attr(fetch, "blitz.environment.found"))
	require.Equal(t, codes.Unset, fetch.Status.Code, "nobody had it yet, which is no failure")

	rootB := shareIn(b, "b", mustNotBuild(t))
	fetch = spanNamed(t, spansB, "blitz.environment.fetch")
	requireParent(t, fetch, rootB)
	require.Equal(t, trace.SpanKindClient, fetch.SpanKind)
	require.Equal(t, true, attr(fetch, "blitz.environment.found"))
	require.Equal(t, int64(1), attr(fetch, "blitz.environment.fetch.attempts"))
	require.Greater(t, attr(fetch, "blitz.environment.size"), int64(100))
	requireParent(t, spanNamed(t, spansA, "blitz.coordination.serve"), fetch.SpanContext)
	requireParent(t, spanNamed(t, spansB, "blitz.environment.offer"), rootB)
	decode := spanNamed(t, spansB, "blitz.environment.decode")
	requireParent(t, decode, rootB)
	require.Len(t, decode.Links, 1)
	require.Equal(t, built.SpanContext.SpanID(), decode.Links[0].SpanContext.SpanID(), "where the snapshot comes from")
	requireParent(t, spanNamed(t, spansB, "publish blitz.{simulation}.state"), rootB)

	doc, err := b.Fetch(context.Background(), "environment")
	require.NoError(t, err)
	pb, err := envwire.Unmarshal(doc.Payload.Data)
	require.NoError(t, err)
	require.Contains(t, pb.GetTraceContext().GetTraceparent(), built.SpanContext.SpanID().String())
	require.Equal(t, built.SpanContext.SpanID(), doc.SpanContext.SpanID())
}

// TestWaitingIsOneSpan pins that asking again and again for an environment that
// nobody has yet does not fill the trace.
func TestWaitingIsOneSpan(t *testing.T) {
	n, spans := tracedNode(t, startServer(t), "b")
	require.Error(t, shareInVain(t, n, nil))
	fetch := spanNamed(t, spans, "blitz.environment.fetch")
	require.Equal(t, codes.Error, fetch.Status.Code)
	require.Equal(t, "not_offered", attr(fetch, "error.type"))
	require.EqualValues(t, 4, attr(fetch, "blitz.environment.fetch.attempts"))
}

func TestFailuresAreOnTheirSpan(t *testing.T) {
	url := startServer(t)
	n, spans := tracedNode(t, url, "a")
	_, err := Share(context.Background(), NewLoad(n), Options{Instance: "a", Provider: "a", Timeout: waitFor,
		Build: func() (*datagen.Environment, error) { return nil, errors.New("no luck") }})
	require.Error(t, err)
	require.Equal(t, codes.Error, spanNamed(t, spans, "blitz.environment.build").Status.Code)

	require.NoError(t, startNode(t, url, "b").Offer(context.Background(), "environment", coordination.Payload{Type: payloadType, Data: unknownAdmin(t)}))
	c, spans := tracedNode(t, url, "c")
	_, err = Share(context.Background(), NewLoad(c), Options{Instance: "c", Provider: "a", Timeout: waitFor, Build: mustNotBuild(t)})
	require.ErrorIs(t, err, errUnusable)
	decode := spanNamed(t, spans, "blitz.environment.decode")
	require.Equal(t, "unusable_environment", attr(decode, "error.type"))
	require.Empty(t, decode.Links, "it was not offered in a trace")
}

// TestLongTraceStateStaysConsistent pins that the header and the field still
// agree when a host's tracestate is over the limit.
func TestLongTraceStateStaysConsistent(t *testing.T) {
	long := make([]byte, 250)
	for i := range long {
		long[i] = 'v'
	}
	state, err := trace.ParseTraceState("a=" + string(long) + ",b=" + string(long) + ",c=" + string(long))
	require.NoError(t, err)
	url := startServer(t)
	a, b := startNode(t, url, "a"), startNode(t, url, "b")
	ctx := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceState: state}))
	_, err = Share(ctx, NewLoad(a), Options{Instance: "a", Provider: "a", Timeout: waitFor, Build: build(t, 2, 2)})
	require.NoError(t, err)
	doc, err := b.Fetch(context.Background(), "environment")
	require.NoError(t, err)
	pb, err := envwire.Unmarshal(doc.Payload.Data)
	require.NoError(t, err)
	require.True(t, doc.SpanContext.IsValid())
	require.Empty(t, doc.SpanContext.TraceState().String())
	require.NotEmpty(t, pb.GetTraceContext().GetTraceparent())
	require.Empty(t, pb.GetTraceContext().GetTracestate())
}

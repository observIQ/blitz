package config_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/observiq/blitz/config"
	"github.com/observiq/blitz/embed"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const traceWait = 20 * time.Second

// session is one embedded Blitz with the TracerProvider of its host.
type session struct {
	spans *tracetest.InMemoryExporter
	yaml  []byte
	opts  config.EmbedOpts
	logs  *hostConsumer
}

func startSession(t *testing.T, url, instance, partitions string) *session {
	t.Helper()
	s := &session{spans: tracetest.NewInMemoryExporter(), logs: &hostConsumer{host: make(chan string, 1)}}
	s.yaml = fmt.Appendf(nil, `
generator: {type: json, json: {rate: 1ms}}
output: {type: nop}
coordination:
  servers: [%q]
  instance: %s
  environmentProvider: a
  startTimeout: 20s
  partitions: %s
`, url, instance, partitions)
	s.opts = config.EmbedOpts{LogConsumer: s.logs, Telemetry: embed.TelemetrySettings{
		TracerProvider: sdktrace.NewTracerProvider(sdktrace.WithSyncer(s.spans)),
	}}
	var err error
	s.opts.Coordination, err = config.NewCoordination(s.yaml, s.opts)
	require.NoError(t, err)
	require.NoError(t, s.opts.Coordination.Start(context.Background()))
	t.Cleanup(func() { s.leave(t) })
	return s
}

func (s *session) leave(t *testing.T) {
	t.Helper()
	require.NoError(t, s.opts.Coordination.Stop(context.Background()))
}

// span waits for the one span of that name.
func (s *session) span(t *testing.T, name string) tracetest.SpanStub {
	t.Helper()
	find := func() (out []tracetest.SpanStub) {
		for _, sp := range s.spans.GetSpans() {
			if sp.Name == name {
				out = append(out, sp)
			}
		}
		return out
	}
	require.Eventually(t, func() bool { return len(find()) > 0 }, traceWait, 5*time.Millisecond, "a span named %q", name)
	require.Len(t, find(), 1, name)
	return find()[0]
}

func requireChildOf(t *testing.T, child, parent tracetest.SpanStub) {
	t.Helper()
	require.Equal(t, parent.SpanContext.TraceID(), child.SpanContext.TraceID(), "%s and %s", child.Name, parent.Name)
	require.Equal(t, parent.SpanContext.SpanID(), child.Parent.SpanID(), "%s under %s", child.Name, parent.Name)
}

func startNATS(t *testing.T) string {
	t.Helper()
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true})
	require.NoError(t, err)
	srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	require.True(t, srv.ReadyForConnections(10*time.Second))
	return srv.ClientURL()
}

// TestOperationsAcrossInstancesAreTraces is the whole feature through the
// public API: three instances, each with an exporter of its own, of which the
// last joins when the one that built the environment has gone.
func TestOperationsAcrossInstancesAreTraces(t *testing.T) {
	global := tracetest.NewInMemoryExporter()
	before := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(global)))
	t.Cleanup(func() { otel.SetTracerProvider(before) })

	url := startNATS(t)
	a := startSession(t, url, "a", "[]")
	_, err := config.LoadModules(a.yaml, a.opts)
	require.NoError(t, err)
	built := a.span(t, "blitz.environment.build")
	a.spans.Reset()

	b := startSession(t, url, "b", "[]")
	joined := a.span(t, "process blitz.{simulation}.member")
	sent := b.span(t, "publish blitz.{simulation}.member")
	requireChildOf(t, joined, sent)
	requireChildOf(t, sent, b.span(t, "blitz.coordination.join"))
	b.spans.Reset()

	modules, err := config.LoadModules(b.yaml, b.opts)
	require.NoError(t, err)
	share := b.span(t, "blitz.environment.share")
	require.False(t, share.Parent.IsValid())
	require.Equal(t, codes.Unset, share.Status.Code)
	for _, step := range []string{"fetch", "decode", "offer", "bind"} {
		requireChildOf(t, b.span(t, "blitz.environment."+step), share)
	}
	requireChildOf(t, a.span(t, "blitz.coordination.serve"), b.span(t, "blitz.environment.fetch"))
	requireChildOf(t, a.span(t, "process blitz.{simulation}.state"), b.span(t, "publish blitz.{simulation}.state"))
	links := b.span(t, "blitz.environment.decode").Links
	require.Len(t, links, 1)
	require.Equal(t, built.SpanContext.SpanID(), links[0].SpanContext.SpanID())
	require.NotEqual(t, built.SpanContext.TraceID(), share.SpanContext.TraceID())

	// Generating adds only the session's own spans, and hands none of Blitz's
	// spans to the consumers.
	traces := &traceConsumer{}
	runner, err := embed.New(embed.Config{Modules: modules})
	require.NoError(t, err)
	b.spans.Reset()
	require.NoError(t, runner.Start(context.Background(), embed.Host{Logs: b.logs, Traces: traces, Telemetry: b.opts.Telemetry}))
	<-b.logs.host
	require.NoError(t, runner.Stop(context.Background()))
	require.Len(t, b.spans.GetSpans(), 2, "blitz.session and blitz.generator.run")
	require.Zero(t, traces.calls)

	a.leave(t)
	b.spans.Reset()
	c := startSession(t, url, "c", "[]")
	_, err = config.LoadModules(c.yaml, c.opts)
	require.NoError(t, err)
	requireChildOf(t, b.span(t, "blitz.coordination.serve"), c.span(t, "blitz.environment.fetch"))
	links = c.span(t, "blitz.environment.decode").Links
	require.Len(t, links, 1)
	require.Equal(t, built.SpanContext.SpanID(), links[0].SpanContext.SpanID(), "b passes on where the environment came from")
	require.Empty(t, global.GetSpans(), "a host's provider is the only one used")
}

type traceConsumer struct{ calls int }

func (c *traceConsumer) ConsumeTraces(context.Context, []embed.Span) error {
	c.calls++
	return nil
}

func TestRefusedPartitionsAreAFailedSpan(t *testing.T) {
	url := startNATS(t)
	a := startSession(t, url, "a", "[a]")
	_, err := config.LoadModules(a.yaml, a.opts)
	require.NoError(t, err)
	b := startSession(t, url, "b", "[a, b]")
	_, err = config.LoadModules(b.yaml, b.opts)
	require.ErrorContains(t, err, "coordination.partitions")
	share := b.span(t, "blitz.environment.share")
	require.Equal(t, codes.Error, share.Status.Code)
	for _, kv := range share.Attributes {
		if kv.Key == "error.type" {
			require.Equal(t, "partitions_differ", kv.Value.AsString())
			return
		}
	}
	t.Fatal("no error.type")
}

// TestCallersTraceContinues pins that a host can put the join into a trace of
// its own.
func TestCallersTraceContinues(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans))
	opts := config.EmbedOpts{Telemetry: embed.TelemetrySettings{TracerProvider: provider}}
	node, err := config.NewCoordination(fmt.Appendf(nil,
		"generator: {type: json}\noutput: {type: nop}\ncoordination: {servers: [%q], instance: a, environmentProvider: a}\n", startNATS(t)), opts)
	require.NoError(t, err)
	ctx, span := provider.Tracer("host").Start(context.Background(), "host")
	require.NoError(t, node.Start(ctx))
	span.End()
	require.NoError(t, node.Stop(context.Background()))
	for _, s := range spans.GetSpans() {
		if s.Name == "blitz.coordination.join" {
			require.Equal(t, trace.SpanContextFromContext(ctx).SpanID(), s.Parent.SpanID())
			return
		}
	}
	t.Fatal("no join span")
}

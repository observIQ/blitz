//go:build !windows

package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc"
)

// traceBackend receives the spans that blitz processes export.
type traceBackend struct {
	collectortrace.UnimplementedTraceServiceServer
	mu    sync.Mutex
	spans []*tracepb.Span
}

func startTraceBackend(t *testing.T) (*traceBackend, string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	b, srv := &traceBackend{}, grpc.NewServer()
	collectortrace.RegisterTraceServiceServer(srv, b)
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(srv.Stop)
	return b, l.Addr().String()
}

func (b *traceBackend) Export(_ context.Context, r *collectortrace.ExportTraceServiceRequest) (*collectortrace.ExportTraceServiceResponse, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, rs := range r.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			b.spans = append(b.spans, ss.Spans...)
		}
	}
	return &collectortrace.ExportTraceServiceResponse{}, nil
}

// find returns the span of that name from that instance, or nil.
func (b *traceBackend) find(instance, name string) *tracepb.Span {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.spans {
		if s.Name != name {
			continue
		}
		for _, kv := range s.Attributes {
			if kv.Key == "blitz.coordination.instance" && kv.Value.GetStringValue() == instance {
				return s
			}
		}
	}
	return nil
}

// TestProcessesExportOneTrace runs two blitz processes that export their own
// traces, through the settings a user has for it.
func TestProcessesExportOneTrace(t *testing.T) {
	srv := startNATS(t)
	backend, endpoint := startTraceBackend(t)
	dir := t.TempDir()
	outA, outB := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	export := []string{"--telemetry-traces-otlpendpoint", endpoint, "--telemetry-traces-insecure"}
	a := startBlitz(t, coordinatedConfig(t, srv.ClientURL(), "a", "30s", jsonTwice, outA), export...)
	if !assert.Eventually(t, func() bool { return len(hostsIn(t, outA)) == 2 }, coordinationWait, 20*time.Millisecond) {
		t.Fatal(a.output(t))
	}
	b := startBlitz(t, coordinatedConfig(t, srv.ClientURL(), "b", "30s", fewJSONRecords, outB), export...)
	select {
	case err := <-b.exited:
		require.NoError(t, err, b.output(t))
	case <-time.After(coordinationWait):
		t.Fatal("blitz did not exit:\n" + b.output(t))
	}
	a.stop(t)

	// Both flushed their spans before they exited.
	for _, step := range []struct{ parentOf, parent, childOf, child string }{
		{"b", "blitz.coordination.join", "b", "publish blitz.{simulation}.member"},
		{"b", "blitz.environment.share", "b", "blitz.environment.fetch"},
		{"b", "blitz.environment.share", "b", "blitz.environment.bind"},
		{"b", "blitz.environment.fetch", "a", "blitz.coordination.serve"},
		{"b", "publish blitz.{simulation}.state", "a", "process blitz.{simulation}.state"},
	} {
		parent, child := backend.find(step.parentOf, step.parent), backend.find(step.childOf, step.child)
		require.NotNil(t, parent, step.parent)
		require.NotNil(t, child, step.child)
		require.Equal(t, parent.TraceId, child.TraceId, "%s and %s", step.parent, step.child)
		require.Equal(t, parent.SpanId, child.ParentSpanId, "%s and %s", step.parent, step.child)
	}
	leave := backend.find("a", "blitz.coordination.leave")
	require.NotNil(t, leave, "leaving is exported too")
	require.Len(t, leave.Links, 1)
	require.Equal(t, backend.find("a", "blitz.coordination.join").SpanId, leave.Links[0].SpanId)

	// None of it is generated data, and none of it counts.
	records, err := os.ReadFile(outB) // #nosec G304 -- test temp file
	require.NoError(t, err)
	require.Equal(t, 5, bytes.Count(records, []byte("\n")), "generator.count is 5")
	require.NotContains(t, string(records), "blitz.")
	backend.mu.Lock()
	defer backend.mu.Unlock()
	for _, s := range backend.spans {
		require.False(t, strings.Contains(s.String(), coordinationToken), "no credentials in %s", s.Name)
	}
}

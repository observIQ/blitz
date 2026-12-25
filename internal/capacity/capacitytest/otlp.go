package capacitytest

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// queue is how far ahead of its limit a target takes requests before it refuses one, if
// each takes base. That is enough for those of all workers at once. More would lift a short
// step.
func queue(base time.Duration) time.Duration { return base * 3 / 2 }

// OTLP is an OTLP endpoint that takes only so many records in a second.
type OTLP struct {
	collectorlogs.UnimplementedLogsServiceServer
	Schedule
	Base    time.Duration
	Refuse  codes.Code // the answer over the limit, instead of waiting
	Partial bool       // reject one record over the limit, instead of waiting

	Taken   atomic.Int64
	Refused atomic.Int64
}

type otlpMetrics struct {
	collectormetrics.UnimplementedMetricsServiceServer
	*OTLP
}

type otlpTraces struct {
	collectortrace.UnimplementedTraceServiceServer
	*OTLP
}

// handle returns the number of rejected records.
func (s *OTLP) handle(ctx context.Context, n int) (int64, error) {
	wait := s.Take(n)
	if over := wait > queue(s.Base); over && (s.Refuse != codes.OK || s.Partial) {
		s.Refused.Add(1)
		if s.Partial {
			return 1, nil
		}
		return 0, status.Error(s.Refuse, "too much")
	} else if s.Refuse != codes.OK || s.Partial {
		wait = 0
	}
	select {
	case <-time.After(max(0, wait) + s.Base):
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	s.Taken.Add(int64(n))
	return 0, nil
}

// Export takes logs.
func (s *OTLP) Export(ctx context.Context, req *collectorlogs.ExportLogsServiceRequest) (*collectorlogs.ExportLogsServiceResponse, error) {
	records := 0
	for _, r := range req.GetResourceLogs() {
		for _, scope := range r.GetScopeLogs() {
			records += len(scope.GetLogRecords())
		}
	}
	rejected, err := s.handle(ctx, records)
	return &collectorlogs.ExportLogsServiceResponse{PartialSuccess: &collectorlogs.ExportLogsPartialSuccess{RejectedLogRecords: rejected, ErrorMessage: "too many"}}, err
}

// Export takes metrics.
func (s otlpMetrics) Export(ctx context.Context, req *collectormetrics.ExportMetricsServiceRequest) (*collectormetrics.ExportMetricsServiceResponse, error) {
	records := 0
	for _, r := range req.GetResourceMetrics() {
		for _, scope := range r.GetScopeMetrics() {
			records += len(scope.GetMetrics())
		}
	}
	rejected, err := s.handle(ctx, records)
	return &collectormetrics.ExportMetricsServiceResponse{PartialSuccess: &collectormetrics.ExportMetricsPartialSuccess{RejectedDataPoints: rejected}}, err
}

// Export takes traces.
func (s otlpTraces) Export(ctx context.Context, req *collectortrace.ExportTraceServiceRequest) (*collectortrace.ExportTraceServiceResponse, error) {
	records := 0
	for _, r := range req.GetResourceSpans() {
		for _, scope := range r.GetScopeSpans() {
			records += len(scope.GetSpans())
		}
	}
	rejected, err := s.handle(ctx, records)
	return &collectortrace.ExportTraceServiceResponse{PartialSuccess: &collectortrace.ExportTracePartialSuccess{RejectedSpans: rejected}}, err
}

// Serve returns the port.
func (s *OTLP) Serve(t *testing.T) (port int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s.ServeOn(t, ln)
	return ln.Addr().(*net.TCPAddr).Port
}

// ServeOn answers the clients of ln.
func (s *OTLP) ServeOn(t *testing.T, ln net.Listener) {
	t.Helper()
	server := grpc.NewServer()
	collectorlogs.RegisterLogsServiceServer(server, s)
	collectormetrics.RegisterMetricsServiceServer(server, otlpMetrics{OTLP: s})
	collectortrace.RegisterTraceServiceServer(server, otlpTraces{OTLP: s})
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(server.Stop)
}

package otlpgrpc

import (
	"context"
	"testing"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/stoptest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"go.uber.org/zap"
)

// The services of a collector that answers nothing until the channel closes.
type (
	stuckLogs struct {
		okLogsServer
		answer chan struct{}
	}
	stuckMetrics struct {
		okMetricsServer
		answer chan struct{}
	}
	stuckTraces struct {
		okTraceServer
		answer chan struct{}
	}
)

func (s stuckLogs) Export(ctx context.Context, r *collectorlogs.ExportLogsServiceRequest) (*collectorlogs.ExportLogsServiceResponse, error) {
	<-s.answer
	return s.okLogsServer.Export(ctx, r)
}

func (s stuckMetrics) Export(ctx context.Context, r *collectormetrics.ExportMetricsServiceRequest) (*collectormetrics.ExportMetricsServiceResponse, error) {
	<-s.answer
	return s.okMetricsServer.Export(ctx, r)
}

func (s stuckTraces) Export(ctx context.Context, r *collectortrace.ExportTraceServiceRequest) (*collectortrace.ExportTraceServiceResponse, error) {
	<-s.answer
	return s.okTraceServer.Export(ctx, r)
}

func eachSignal(t *testing.T, check func(t *testing.T, o stoptest.Output, release func())) {
	for signal, write := range map[string]func(context.Context, *OTLPGrpc) error{
		"logs": func(ctx context.Context, o *OTLPGrpc) error { return o.WriteLog(ctx, output.LogRecord{Message: "x"}) },
		"metrics": func(ctx context.Context, o *OTLPGrpc) error {
			return o.WriteMetric(ctx, output.MetricRecord{Name: "m"})
		},
		"traces": func(ctx context.Context, o *OTLPGrpc) error { return o.WriteTrace(ctx, output.TraceRecord{Name: "s"}) },
		"flows":  func(ctx context.Context, o *OTLPGrpc) error { return o.ConsumeFlows(ctx, []embed.FlowRecord{{}}) },
	} {
		t.Run(signal, func(t *testing.T) {
			answer := make(chan struct{})
			port := startServer(t, stuckLogs{answer: answer}, stuckMetrics{answer: answer}, stuckTraces{answer: answer})
			o, err := New(zap.NewNop(), WithHost("127.0.0.1"), WithPort(port), WithWorkers(1), WithMaxExportBatchSize(1))
			require.NoError(t, err)
			check(t, stoptest.Output{Stop: o.Stop, Write: func(ctx context.Context) error { return write(ctx, o) }}, func() { close(answer) })
		})
	}
}

func TestStopWhileOthersWrite(t *testing.T) {
	eachSignal(t, func(t *testing.T, o stoptest.Output, release func()) {
		release()
		stoptest.Busy(t, o)
	})
}

func TestStopWithAFullQueue(t *testing.T) {
	eachSignal(t, func(t *testing.T, o stoptest.Output, release func()) {
		stoptest.Full(t, o, DefaultOTLPGrpcChannelSize+1, release) // the worker has one
	})
}

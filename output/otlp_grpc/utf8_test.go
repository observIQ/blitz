package otlpgrpc

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"go.uber.org/zap/zaptest"
)

// received is what a collector got.
type received struct {
	mu      sync.Mutex
	logs    []*logspb.LogRecord
	metrics []*metricspb.Metric
	spans   []*tracepb.Span
}

type receivedLogs struct {
	collectorlogs.UnimplementedLogsServiceServer
	*received
}

func (r receivedLogs) Export(_ context.Context, req *collectorlogs.ExportLogsServiceRequest) (*collectorlogs.ExportLogsServiceResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, req.ResourceLogs[0].ScopeLogs[0].LogRecords...)
	return &collectorlogs.ExportLogsServiceResponse{}, nil
}

type receivedMetrics struct {
	collectormetrics.UnimplementedMetricsServiceServer
	*received
}

func (r receivedMetrics) Export(_ context.Context, req *collectormetrics.ExportMetricsServiceRequest) (*collectormetrics.ExportMetricsServiceResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.metrics = append(r.metrics, req.ResourceMetrics[0].ScopeMetrics[0].Metrics...)
	return &collectormetrics.ExportMetricsServiceResponse{}, nil
}

type receivedTraces struct {
	collectortrace.UnimplementedTraceServiceServer
	*received
}

func (r receivedTraces) Export(_ context.Context, req *collectortrace.ExportTraceServiceRequest) (*collectortrace.ExportTraceServiceResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spans = append(r.spans, req.ResourceSpans[0].ScopeSpans[0].Spans...)
	return &collectortrace.ExportTraceServiceResponse{}, nil
}

func byKey(kvs []*commonpb.KeyValue) map[string]*commonpb.AnyValue {
	m := map[string]*commonpb.AnyValue{}
	for _, kv := range kvs {
		m[kv.GetKey()] = kv.GetValue()
	}
	return m
}

const (
	latin1   = "caf\xe9"
	replaced = "caf\uFFFD"
)

// TestTextThatIsNotUTF8 sends a good record and one with such text in every field
// in one batch. A value keeps its bytes, and a field for text alone gets U+FFFD.
func TestTextThatIsNotUTF8(t *testing.T) {
	var got received
	port := startServer(t, receivedLogs{received: &got}, receivedMetrics{received: &got}, receivedTraces{received: &got})
	o, err := New(zaptest.NewLogger(t), WithHost("127.0.0.1"), WithPort(port), WithInsecure(true),
		WithWorkers(1), WithBatchTimeout(time.Hour), WithMaxExportBatchSize(100))
	require.NoError(t, err)

	fields := map[string]any{latin1: latin1, "list": []string{"ok", latin1}, "bytes": []byte(latin1), "error": textError(latin1)}
	parsed := map[string]any{latin1: latin1, "list": []string{"ok", latin1}, "mixed": []any{1, latin1}, "bytes": []byte(latin1), "map": map[string]any{"in": latin1}}
	var permits []count.Permit
	for _, write := range []func(context.Context) error{
		func(ctx context.Context) error { return o.WriteLog(ctx, output.LogRecord{Message: "good"}) },
		func(ctx context.Context) error {
			return o.WriteLog(ctx, output.LogRecord{Message: latin1, Metadata: output.LogRecordMetadata{Severity: latin1}})
		},
		func(ctx context.Context) error {
			return o.WriteLog(ctx, output.LogRecord{ParseFunc: func(string) (map[string]any, error) { return parsed, nil }})
		},
		func(ctx context.Context) error {
			return o.WriteLog(ctx, output.LogRecord{Message: latin1, ParseFunc: func(string) (map[string]any, error) { return nil, net.ErrClosed }})
		},
		func(ctx context.Context) error {
			return o.ConsumeFlows(ctx, []embed.FlowRecord{{Metadata: embed.FlowRecordMetadata{Attributes: fields}}})
		},
		func(ctx context.Context) error {
			return o.WriteMetric(ctx, output.MetricRecord{Name: "good", Type: output.MetricTypeGauge})
		},
		func(ctx context.Context) error {
			return o.WriteMetric(ctx, output.MetricRecord{
				Name: latin1, Description: latin1, Unit: latin1, Type: output.MetricTypeGauge,
				Metadata: output.MetricPointMetadata{Attributes: map[string]string{latin1: latin1}},
			})
		},
		func(ctx context.Context) error { return o.WriteTrace(ctx, output.TraceRecord{Name: "good"}) },
		func(ctx context.Context) error {
			return o.WriteTrace(ctx, output.TraceRecord{Name: latin1, StatusMessage: latin1, Metadata: output.SpanMetadata{Attributes: fields}})
		},
	} {
		ctx, p := counttest.Held(t)
		require.NoError(t, write(ctx))
		p.Commit()
		permits = append(permits, p)
	}
	require.Eventually(t, func() bool {
		return len(o.dataChan)+len(o.metricChan)+len(o.traceChan) == 0
	}, 30*time.Second, time.Millisecond, "the worker batched every record")
	require.NoError(t, o.Stop(context.Background()))

	require.Len(t, got.logs, 5)
	require.Len(t, got.metrics, 2)
	require.Len(t, got.spans, 2)
	for _, p := range permits {
		requireSettled(t, p, true)
	}

	require.Equal(t, "good", got.logs[0].GetBody().GetStringValue())
	require.Equal(t, []byte(latin1), got.logs[1].GetBody().GetBytesValue())
	require.Equal(t, replaced, got.logs[1].GetSeverityText())
	body := byKey(got.logs[2].GetBody().GetKvlistValue().GetValues())
	require.Equal(t, []byte(latin1), body[replaced].GetBytesValue())
	require.Equal(t, "ok", body["list"].GetArrayValue().GetValues()[0].GetStringValue())
	require.Equal(t, []byte(latin1), body["list"].GetArrayValue().GetValues()[1].GetBytesValue())
	require.Equal(t, []byte(latin1), body["mixed"].GetArrayValue().GetValues()[1].GetBytesValue())
	require.Equal(t, []byte(latin1), body["bytes"].GetBytesValue())
	require.Equal(t, []byte(latin1), body["map"].GetKvlistValue().GetValues()[0].GetValue().GetBytesValue())
	require.Equal(t, []byte(latin1), got.logs[3].GetBody().GetBytesValue())

	flow := byKey(got.logs[4].GetAttributes())
	require.Equal(t, []byte(latin1), flow[replaced].GetBytesValue())
	require.Equal(t, []byte(latin1), flow["bytes"].GetBytesValue())
	require.Equal(t, []byte(latin1), flow["error"].GetBytesValue())

	metric := got.metrics[1]
	require.Equal(t, []string{replaced, replaced, replaced}, []string{metric.GetName(), metric.GetDescription(), metric.GetUnit()})
	require.Equal(t, []byte(latin1), byKey(metric.GetGauge().GetDataPoints()[0].GetAttributes())[replaced].GetBytesValue())

	span := got.spans[1]
	require.Equal(t, []string{replaced, replaced}, []string{span.GetName(), span.GetStatus().GetMessage()})
	attributes := byKey(span.GetAttributes())
	require.Equal(t, []byte(latin1), attributes[replaced].GetBytesValue())
	require.Equal(t, []byte(latin1), attributes["list"].GetArrayValue().GetValues()[1].GetBytesValue())
	require.Equal(t, []byte(latin1), attributes["bytes"].GetBytesValue())
	require.Equal(t, []byte(latin1), attributes["error"].GetBytesValue())
}

type textError string

func (e textError) Error() string { return string(e) }

func BenchmarkConvert(b *testing.B) {
	value := 1.5
	attributes := map[string]any{"http.route": "/api/v1/items", "peer": "10.0.0.1", "hosts": []string{"a", "b"}}
	span := output.TraceRecord{Name: "GET /api", Metadata: output.SpanMetadata{Attributes: attributes}}
	metric := output.MetricRecord{Name: "requests", Unit: "1", Type: output.MetricTypeGauge, DoubleValue: &value,
		Metadata: output.MetricPointMetadata{Attributes: map[string]string{"host": "a", "zone": "b"}}}
	log := output.LogRecord{Message: `10.0.0.1 - - [10/Oct/2000:13:55:36 -0700] "GET /apache_pb.gif HTTP/1.0" 200 2326`}
	o := &OTLPGrpc{ctx: context.Background(), dataChan: make(chan queued[*logspb.LogRecord], 1)}
	o.metrics, _ = output.NewMetrics(embed.NopTelemetry().MeterProvider)
	b.Run("log", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = o.WriteLog(context.Background(), log)
			<-o.dataChan
		}
	})
	b.Run("metric", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			convertMetricRecord(metric)
		}
	})
	b.Run("span", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			convertTraceRecord(span)
		}
	})
}

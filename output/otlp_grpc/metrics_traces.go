package otlpgrpc

import (
	"context"
	"fmt"
	"time"

	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/output"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// WriteMetric sends a metric record to the OTLP gRPC output for processing by workers.
func (o *OTLPGrpc) WriteMetric(ctx context.Context, data output.MetricRecord) error {
	item := hold(ctx, convertMetricRecord(data), o.resources.of(data.Metadata.Resource))

	select {
	case o.metricChan <- item:
		o.metrics.BlitzOutputEntriesReceivedCounter.Add(ctx, 1, outputType, "metrics")
		return nil
	case <-ctx.Done():
		return item.fail(fmt.Errorf("context cancelled while waiting to write metric: %w", ctx.Err()))
	case <-o.ctx.Done():
		return item.fail(fmt.Errorf("OTLP gRPC output is shutting down"))
	}
}

// WriteTrace sends a trace record to the OTLP gRPC output for processing by workers.
func (o *OTLPGrpc) WriteTrace(ctx context.Context, data output.TraceRecord) error {
	item := hold(ctx, convertTraceRecord(data), o.resources.of(data.Metadata.Resource))

	select {
	case o.traceChan <- item:
		o.metrics.BlitzOutputEntriesReceivedCounter.Add(ctx, 1, outputType, "traces")
		return nil
	case <-ctx.Done():
		return item.fail(fmt.Errorf("context cancelled while waiting to write trace: %w", ctx.Err()))
	case <-o.ctx.Done():
		return item.fail(fmt.Errorf("OTLP gRPC output is shutting down"))
	}
}

// convertMetricRecord converts an output.MetricRecord to an OTLP metric protobuf.
func convertMetricRecord(rec output.MetricRecord) *metricspb.Metric {
	ts := uint64(rec.Metadata.Timestamp.UnixNano()) // #nosec G115 -- Unix nanoseconds are always non-negative for current epoch

	m := &metricspb.Metric{
		Name:        rec.Name,
		Description: rec.Description,
		Unit:        rec.Unit,
	}

	attrs := stringMapToKeyValues(rec.Metadata.Attributes)

	switch rec.Type {
	case output.MetricTypeGauge:
		dp := &metricspb.NumberDataPoint{
			TimeUnixNano: ts,
			Attributes:   attrs,
		}
		setNumberDataPointValue(dp, rec)
		m.Data = &metricspb.Metric_Gauge{
			Gauge: &metricspb.Gauge{
				DataPoints: []*metricspb.NumberDataPoint{dp},
			},
		}

	case output.MetricTypeSum, output.MetricTypeCounter:
		dp := &metricspb.NumberDataPoint{
			TimeUnixNano: ts,
			Attributes:   attrs,
		}
		if start := rec.Metadata.StartTime; !start.IsZero() {
			dp.StartTimeUnixNano = uint64(start.UnixNano()) // #nosec G115 -- a start of counting is after 1970
		}
		setNumberDataPointValue(dp, rec)
		isMonotonic := rec.Type == output.MetricTypeCounter
		m.Data = &metricspb.Metric_Sum{
			Sum: &metricspb.Sum{
				DataPoints:             []*metricspb.NumberDataPoint{dp},
				AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
				IsMonotonic:            isMonotonic,
			},
		}

	case output.MetricTypeHistogram:
		dp := &metricspb.HistogramDataPoint{
			TimeUnixNano:   ts,
			Attributes:     attrs,
			Count:          rec.HistogramCount,
			Sum:            &rec.HistogramSum,
			Min:            &rec.HistogramMin,
			Max:            &rec.HistogramMax,
			ExplicitBounds: rec.HistogramBucketBounds,
			BucketCounts:   rec.HistogramBucketCounts,
		}
		m.Data = &metricspb.Metric_Histogram{
			Histogram: &metricspb.Histogram{
				DataPoints:             []*metricspb.HistogramDataPoint{dp},
				AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
			},
		}
	}

	return m
}

func setNumberDataPointValue(dp *metricspb.NumberDataPoint, rec output.MetricRecord) {
	if rec.IntValue != nil {
		dp.Value = &metricspb.NumberDataPoint_AsInt{AsInt: *rec.IntValue}
	} else if rec.DoubleValue != nil {
		dp.Value = &metricspb.NumberDataPoint_AsDouble{AsDouble: *rec.DoubleValue}
	}
}

// convertTraceRecord converts an output.TraceRecord to an OTLP span protobuf.
func convertTraceRecord(rec output.TraceRecord) *tracepb.Span {
	span := &tracepb.Span{
		TraceId:           hexToBytes(rec.TraceID, 16),
		SpanId:            hexToBytes(rec.SpanID, 8),
		Name:              rec.Name,
		Kind:              convertSpanKind(rec.Kind),
		StartTimeUnixNano: uint64(rec.StartTime.UnixNano()), // #nosec G115 -- Unix nanoseconds are always non-negative for current epoch
		EndTimeUnixNano:   uint64(rec.EndTime.UnixNano()),   // #nosec G115 -- Unix nanoseconds are always non-negative for current epoch
		Status: &tracepb.Status{
			Code:    tracepb.Status_StatusCode(rec.StatusCode), // #nosec G115 -- StatusCode values are bounded enum constants (0/1/2)
			Message: rec.StatusMessage,
		},
	}

	if rec.ParentSpanID != "" {
		span.ParentSpanId = hexToBytes(rec.ParentSpanID, 8)
	}

	if len(rec.Metadata.Attributes) > 0 {
		span.Attributes = anyMapToKeyValues(rec.Metadata.Attributes)
	}

	return span
}

func convertSpanKind(kind output.SpanKind) tracepb.Span_SpanKind {
	switch kind {
	case output.SpanKindInternal:
		return tracepb.Span_SPAN_KIND_INTERNAL
	case output.SpanKindServer:
		return tracepb.Span_SPAN_KIND_SERVER
	case output.SpanKindClient:
		return tracepb.Span_SPAN_KIND_CLIENT
	case output.SpanKindProducer:
		return tracepb.Span_SPAN_KIND_PRODUCER
	case output.SpanKindConsumer:
		return tracepb.Span_SPAN_KIND_CONSUMER
	default:
		return tracepb.Span_SPAN_KIND_UNSPECIFIED
	}
}

func stringMapToKeyValues(m map[string]string) []*commonpb.KeyValue {
	if len(m) == 0 {
		return nil
	}
	kvs := make([]*commonpb.KeyValue, 0, len(m))
	for k, v := range m {
		kvs = append(kvs, &commonpb.KeyValue{
			Key:   k,
			Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}},
		})
	}
	return kvs
}

func anyMapToKeyValues(m map[string]any) []*commonpb.KeyValue {
	if len(m) == 0 {
		return nil
	}
	kvs := make([]*commonpb.KeyValue, 0, len(m))
	for k, v := range m {
		av := toAnyValueSimple(v)
		if av != nil {
			kvs = append(kvs, &commonpb.KeyValue{Key: k, Value: av})
		}
	}
	return kvs
}

func toAnyValueSimple(v any) *commonpb.AnyValue {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: x}}
	case int:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(x)}}
	case int64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: x}}
	case float64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: x}}
	case bool:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: x}}
	case []string:
		// Homogeneous string array (e.g. host.ip / host.mac) → OTLP ArrayValue.
		values := make([]*commonpb.AnyValue, 0, len(x))
		for _, s := range x {
			values = append(values, &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}})
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: values}}}
	default:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: fmt.Sprintf("%v", x)}}
	}
}

func hexToBytes(hex string, size int) []byte {
	b := make([]byte, size)
	for i := 0; i < len(hex) && i/2 < size; i += 2 {
		if i+1 < len(hex) {
			b[i/2] = hexByte(hex[i])<<4 | hexByte(hex[i+1])
		}
	}
	return b
}

func hexByte(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10
	default:
		return 0
	}
}

// buildMetricRequest builds one OTLP ResourceMetrics for each resource from prepared
// metrics. from has the resource of each metric.
func buildMetricRequest(metrics []*metricspb.Metric, from []*resource) []*metricspb.ResourceMetrics {
	var entries []*metricspb.ResourceMetrics
	for _, g := range groupByResource(metrics, from) {
		entries = append(entries, &metricspb.ResourceMetrics{
			Resource:     g.resource.pb,
			ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: g.records}},
		})
	}
	return entries
}

// buildTraceRequest builds one OTLP ResourceSpans for each resource from prepared spans.
// from has the resource of each span.
func buildTraceRequest(spans []*tracepb.Span, from []*resource) []*tracepb.ResourceSpans {
	var entries []*tracepb.ResourceSpans
	for _, g := range groupByResource(spans, from) {
		entries = append(entries, &tracepb.ResourceSpans{
			Resource:   g.resource.pb,
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: g.records}},
		})
	}
	return entries
}

// metricBatch holds a batch of metrics to be sent
type metricBatch struct {
	metrics []*metricspb.Metric
	from    []*resource // of each metric
	sends   count.Sends
	maxSize int
	timer   *time.Timer
}

func newMetricBatch(maxSize int, timeout time.Duration) *metricBatch {
	return &metricBatch{
		metrics: make([]*metricspb.Metric, 0, maxSize),
		from:    make([]*resource, 0, maxSize),
		maxSize: maxSize,
		timer:   time.NewTimer(timeout),
	}
}

func (b *metricBatch) add(m *metricspb.Metric, res *resource, sent func(error)) {
	b.metrics = append(b.metrics, m)
	b.from = append(b.from, res)
	if sent != nil {
		b.sends = append(b.sends, sent)
	}
}
func (b *metricBatch) isFull() bool  { return len(b.metrics) >= b.maxSize }
func (b *metricBatch) isEmpty() bool { return len(b.metrics) == 0 }

func (b *metricBatch) getAndClear() ([]*metricspb.Metric, []*resource, count.Sends) {
	metrics, from, sends := b.metrics, b.from, b.sends
	b.metrics = make([]*metricspb.Metric, 0, b.maxSize)
	b.from = make([]*resource, 0, b.maxSize)
	b.sends = nil
	return metrics, from, sends
}

// fail settles every record still in the batch as unsent.
func (b *metricBatch) fail(err error) {
	_, _, sends := b.getAndClear()
	sends.Settle(err)
}

// traceBatch holds a batch of spans to be sent
type traceBatch struct {
	spans   []*tracepb.Span
	from    []*resource // of each span
	sends   count.Sends
	maxSize int
	timer   *time.Timer
}

func newTraceBatch(maxSize int, timeout time.Duration) *traceBatch {
	return &traceBatch{
		spans:   make([]*tracepb.Span, 0, maxSize),
		from:    make([]*resource, 0, maxSize),
		maxSize: maxSize,
		timer:   time.NewTimer(timeout),
	}
}

func (b *traceBatch) add(s *tracepb.Span, res *resource, sent func(error)) {
	b.spans = append(b.spans, s)
	b.from = append(b.from, res)
	if sent != nil {
		b.sends = append(b.sends, sent)
	}
}
func (b *traceBatch) isFull() bool  { return len(b.spans) >= b.maxSize }
func (b *traceBatch) isEmpty() bool { return len(b.spans) == 0 }

func (b *traceBatch) getAndClear() ([]*tracepb.Span, []*resource, count.Sends) {
	spans, from, sends := b.spans, b.from, b.sends
	b.spans = make([]*tracepb.Span, 0, b.maxSize)
	b.from = make([]*resource, 0, b.maxSize)
	b.sends = nil
	return spans, from, sends
}

// fail settles every record still in the batch as unsent.
func (b *traceBatch) fail(err error) {
	_, _, sends := b.getAndClear()
	sends.Settle(err)
}

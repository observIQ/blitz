package blitzplugin_test

import (
	"bytes"
	"math"
	"testing"
	"time"

	flowv1 "github.com/observiq/blitz/proto/blitz/flow/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

var (
	noon     = time.Date(2024, 5, 6, 12, 0, 0, 7, time.UTC)
	resource = blitzplugin.Attributes{"telemetry.source": "test", "host.name": "a"}

	noonNano     = uint64(noon.UnixNano())
	wantResource = &resourcepb.Resource{Attributes: []*commonpb.KeyValue{text("host.name", "a"), text("telemetry.source", "test")}}
)

func text(key, value string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: key, Value: textValue(value)}
}

func textValue(value string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: value}}
}

// equal compares a record with the message it should hold.
func equal(t *testing.T, want proto.Message, record *blitzplugin.Record, err error) {
	t.Helper()
	require.NoError(t, err)
	require.Equal(t, "type.googleapis.com/"+string(want.ProtoReflect().Descriptor().FullName()), record.GetPayload().GetTypeUrl())
	got, err := record.GetPayload().UnmarshalNew()
	require.NoError(t, err)
	require.Truef(t, proto.Equal(want, got), "want %v\ngot  %v", want, got)
}

func TestTypeURLs(t *testing.T) {
	for url, message := range map[string]proto.Message{
		blitzplugin.Logs:    &logspb.ResourceLogs{},
		blitzplugin.Metrics: &metricspb.ResourceMetrics{},
		blitzplugin.Traces:  &tracepb.ResourceSpans{},
		blitzplugin.Flows:   &flowv1.FlowRecord{},
	} {
		assert.Equal(t, url, blitzplugin.TypeURL(message))
	}
}

func TestRecordsOfAnyType(t *testing.T) {
	message := wrapperspb.String("pump 7")
	record, err := blitzplugin.NewRecord(message)
	equal(t, message, record, err)
	assert.Equal(t, blitzplugin.TypeURL(message), record.GetPayload().GetTypeUrl())

	got, err := blitzplugin.Unpack[*wrapperspb.StringValue](record)
	require.NoError(t, err)
	assert.Equal(t, "pump 7", got.GetValue())

	_, err = blitzplugin.Unpack[*structpb.Struct](record)
	assert.ErrorContains(t, err, `"type.googleapis.com/google.protobuf.StringValue"`)
	record.Payload.TypeUrl = "example.com/google.protobuf.StringValue"
	_, err = blitzplugin.Unpack[*wrapperspb.StringValue](record)
	assert.Error(t, err, "the whole type URL counts")
	record.Payload.TypeUrl = blitzplugin.TypeURL(message)
	record.Payload.Value = []byte{0xff}
	_, err = blitzplugin.Unpack[*wrapperspb.StringValue](record)
	assert.Error(t, err)

	_, err = blitzplugin.NewRecord(wrapperspb.String("\xff"))
	assert.Error(t, err)
	_, err = blitzplugin.NewRecord(nil)
	assert.Error(t, err)
}

func TestLogRecord(t *testing.T) {
	attributes := blitzplugin.Attributes{"b": 1, "a": "x"}
	record, err := blitzplugin.LogRecord{
		Time: noon, Body: blitzplugin.Attributes{"user": "jsmith"}, Original: "user=jsmith", SyslogFramed: true,
		SeverityText: "WARN", SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_WARN,
		Attributes: attributes, Resource: resource,
	}.Record()
	equal(t, &logspb.ResourceLogs{
		Resource: wantResource,
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			TimeUnixNano:   noonNano,
			SeverityText:   "WARN",
			SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_WARN,
			Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{
				KvlistValue: &commonpb.KeyValueList{Values: []*commonpb.KeyValue{text("user", "jsmith")}},
			}},
			Attributes: []*commonpb.KeyValue{
				text("a", "x"),
				{Key: "b", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 1}}},
				{Key: "blitz.log.syslog_framed", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}},
				text("log.record.original", "user=jsmith"),
			},
		}}}},
	}, record, err)
	assert.Equal(t, blitzplugin.Attributes{"b": 1, "a": "x"}, attributes, "the caller's map stays as it was")

	record, err = blitzplugin.LogRecord{Time: noon, Body: "a line", Resource: resource}.Record()
	equal(t, &logspb.ResourceLogs{
		Resource: wantResource,
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{
			{TimeUnixNano: noonNano, Body: textValue("a line")},
		}}},
	}, record, err)
}

func TestValues(t *testing.T) {
	type severity string
	integer := func(i int64) *commonpb.AnyValue {
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: i}}
	}
	list := func(values ...*commonpb.AnyValue) *commonpb.AnyValue {
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: values}}}
	}
	for _, test := range []struct {
		value any
		want  *commonpb.AnyValue
	}{
		{"a", textValue("a")},
		{severity("low"), textValue("low")},
		{true, &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}},
		{int64(math.MinInt64), integer(math.MinInt64)},
		{uint16(7), integer(7)},
		{uint64(math.MaxInt64), integer(math.MaxInt64)},
		{0.5, &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: 0.5}}},
		{[]byte{0, 255}, &commonpb.AnyValue{Value: &commonpb.AnyValue_BytesValue{BytesValue: []byte{0, 255}}}},
		{[]string{"a", "b"}, list(textValue("a"), textValue("b"))},
		{[]any{"a", 2, []int{}}, list(textValue("a"), integer(2), list())},
		{map[string]any{"y": "2", "x": "1"}, &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{
			KvlistValue: &commonpb.KeyValueList{Values: []*commonpb.KeyValue{text("x", "1"), text("y", "2")}},
		}}},
	} {
		record, err := blitzplugin.LogRecord{Time: noon, Body: test.value, Resource: resource}.Record()
		equal(t, &logspb.ResourceLogs{
			Resource:  wantResource,
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{TimeUnixNano: noonNano, Body: test.want}}}},
		}, record, err)
	}
	for _, value := range []any{
		nil, noon, struct{}{}, uint64(math.MaxInt64 + 1), map[int]string{1: "a"}, []any{nil}, map[string]any{"a": nil},
		(*string)(nil),
	} {
		_, err := blitzplugin.LogRecord{Time: noon, Body: value, Resource: resource}.Record()
		assert.Errorf(t, err, "%T", value)
	}
}

// The two attributes that every resource needs can have a named type, like any other.
func TestResourceValuesOfANamedType(t *testing.T) {
	type name string
	record, err := blitzplugin.LogRecord{
		Time: noon, Body: "a line", Resource: blitzplugin.Attributes{"host.name": name("a"), "telemetry.source": name("test")},
	}.Record()
	equal(t, &logspb.ResourceLogs{
		Resource:  wantResource,
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{TimeUnixNano: noonNano, Body: textValue("a line")}}}},
	}, record, err)

	_, err = blitzplugin.LogRecord{Time: noon, Body: "", Resource: blitzplugin.Attributes{"host.name": name(""), "telemetry.source": 1}}.Record()
	require.ErrorContains(t, err, "the resource has no host.name and no telemetry.source")
}

func metric(m *metricspb.Metric) *metricspb.ResourceMetrics {
	return &metricspb.ResourceMetrics{
		Resource:     wantResource,
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{m}}},
	}
}

func TestMetrics(t *testing.T) {
	const cumulative = metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE
	start := noon.Add(-time.Hour)
	startNano := uint64(start.UnixNano())
	attributes := blitzplugin.Attributes{"state": "on"}

	record, err := blitzplugin.Gauge{
		Name: "battery", Value: 0.5, Time: noon, Unit: "1", Description: "charge", Attributes: attributes, Resource: resource,
	}.Record()
	equal(t, metric(&metricspb.Metric{
		Name: "battery", Unit: "1", Description: "charge",
		Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{{
			TimeUnixNano: noonNano, Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: 0.5},
			Attributes: []*commonpb.KeyValue{text("state", "on")},
		}}}},
	}), record, err)

	for _, canFall := range []bool{false, true} {
		record, err = blitzplugin.Counter{
			Name: "alarms", Value: 3, Time: noon, StartTime: start, CanFall: canFall, Unit: "{alarm}", Description: "seen",
			Attributes: attributes, Resource: resource,
		}.Record()
		equal(t, metric(&metricspb.Metric{
			Name: "alarms", Unit: "{alarm}", Description: "seen",
			Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
				AggregationTemporality: cumulative, IsMonotonic: !canFall,
				DataPoints: []*metricspb.NumberDataPoint{{
					TimeUnixNano: noonNano, StartTimeUnixNano: startNano, Value: &metricspb.NumberDataPoint_AsInt{AsInt: 3},
					Attributes: []*commonpb.KeyValue{text("state", "on")},
				}},
			}},
		}), record, err)
	}

	sum, lowest, highest := 9.5, 0.5, 4.5
	record, err = blitzplugin.Histogram{
		Name: "latency", Bounds: []float64{1, 5}, BucketCounts: []uint64{1, 2, 0}, Sum: sum, Min: &lowest, Max: &highest, Time: noon, StartTime: start,
		Unit: "s", Description: "time", Attributes: attributes, Resource: resource,
	}.Record()
	equal(t, metric(&metricspb.Metric{
		Name: "latency", Unit: "s", Description: "time",
		Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{
			AggregationTemporality: cumulative,
			DataPoints: []*metricspb.HistogramDataPoint{{
				TimeUnixNano: noonNano, StartTimeUnixNano: startNano, Count: 3, Sum: &sum, Min: &lowest, Max: &highest,
				ExplicitBounds: []float64{1, 5}, BucketCounts: []uint64{1, 2, 0},
				Attributes: []*commonpb.KeyValue{text("state", "on")},
			}},
		}},
	}), record, err)
}

func TestSpan(t *testing.T) {
	trace, id, parent := []byte("0123456789abcdef"), []byte("01234567"), []byte("89abcdef")
	span := blitzplugin.Span{
		Name: "GET /", TraceID: trace, SpanID: id, StartTime: noon, EndTime: noon.Add(time.Second), Resource: resource,
	}
	want := &tracepb.Span{
		Name: "GET /", TraceId: trace, SpanId: id, Kind: tracepb.Span_SPAN_KIND_INTERNAL, Status: &tracepb.Status{},
		StartTimeUnixNano: noonNano, EndTimeUnixNano: noonNano + 1e9,
	}
	wrapped := &tracepb.ResourceSpans{Resource: wantResource, ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{want}}}}
	record, err := span.Record()
	equal(t, wrapped, record, err)

	span.ParentSpanID, span.Kind = parent, tracepb.Span_SPAN_KIND_SERVER
	span.StatusCode, span.StatusMessage = tracepb.Status_STATUS_CODE_ERROR, "timeout"
	span.Attributes = blitzplugin.Attributes{"a": "b"}
	want.ParentSpanId, want.Kind = parent, tracepb.Span_SPAN_KIND_SERVER
	want.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: "timeout"}
	want.Attributes = []*commonpb.KeyValue{text("a", "b")}
	record, err = span.Record()
	equal(t, wrapped, record, err)
}

func flow() blitzplugin.Flow {
	return blitzplugin.Flow{
		Time: noon, StartTime: noon.Add(-2 * time.Second), EndTime: noon.Add(-time.Second),
		SrcIP: "192.0.2.1", DstIP: "2001:db8::1", NextHop: "192.0.2.2", ExporterIP: "192.0.2.3",
		SrcPort: 50000, DstPort: 443, Protocol: 6, TOS: 1, TCPFlags: 27, InputIface: 2, OutputIface: 3,
		Packets: 10, Bytes: 5000, SrcAS: 64496, DstAS: 64497, SrcMask: 24, DstMask: 128, SamplingRate: 100,
		ExporterBootTime: noon.Add(-time.Hour),
		Attributes:       blitzplugin.Attributes{"s": "a", "b": true, "i": 3, "d": 0.5, "l": []string{"x", "y"}},
		Resource:         resource,
	}
}

func TestFlow(t *testing.T) {
	want := &flowv1.FlowRecord{
		Timestamp: timestamppb.New(noon), StartTime: timestamppb.New(noon.Add(-2 * time.Second)), EndTime: timestamppb.New(noon.Add(-time.Second)),
		SrcIp: []byte{192, 0, 2, 1}, DstIp: []byte{0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1},
		NextHop: []byte{192, 0, 2, 2}, ExporterIp: []byte{192, 0, 2, 3},
		SrcPort: 50000, DstPort: 443, Protocol: 6, Tos: 1, TcpFlags: 27, InputIface: 2, OutputIface: 3,
		Packets: 10, Bytes: 5000, SrcAs: 64496, DstAs: 64497, SrcMask: 24, DstMask: 128, SamplingRate: 100,
		ExporterBootTime: timestamppb.New(noon.Add(-time.Hour)),
		Attributes: []*flowv1.Attribute{
			{Key: "b", Value: &flowv1.Attribute_BoolValue{BoolValue: true}},
			{Key: "d", Value: &flowv1.Attribute_DoubleValue{DoubleValue: 0.5}},
			{Key: "i", Value: &flowv1.Attribute_IntValue{IntValue: 3}},
			{Key: "l", Value: &flowv1.Attribute_StringList{StringList: &flowv1.StringList{Values: []string{"x", "y"}}}},
			{Key: "s", Value: &flowv1.Attribute_StringValue{StringValue: "a"}},
		},
		Resource: []*flowv1.Attribute{
			{Key: "host.name", Value: &flowv1.Attribute_StringValue{StringValue: "a"}},
			{Key: "telemetry.source", Value: &flowv1.Attribute_StringValue{StringValue: "test"}},
		},
	}
	fields := want.ProtoReflect().Descriptor().Fields()
	for i := range fields.Len() {
		require.Truef(t, want.ProtoReflect().Has(fields.Get(i)), "Flow has no field for %s", fields.Get(i).Name())
	}
	record, err := flow().Record()
	equal(t, want, record, err)

	unknown := flow()
	unknown.NextHop, unknown.ExporterBootTime = "", time.Time{}
	want.NextHop, want.ExporterBootTime = nil, nil
	record, err = unknown.Record()
	equal(t, want, record, err)
}

// Every native record has the resource and time the contract asks for.
func TestWrongRecords(t *testing.T) {
	type maker interface {
		Record() (*blitzplugin.Record, error)
	}
	changedFlow := func(change func(*blitzplugin.Flow)) maker {
		f := flow()
		change(&f)
		return f
	}
	id, trace := bytes.Repeat([]byte{1}, 8), bytes.Repeat([]byte{2}, 16)
	span := func(change func(*blitzplugin.Span)) maker {
		s := blitzplugin.Span{TraceID: trace, SpanID: id, StartTime: noon, EndTime: noon, Resource: resource}
		change(&s)
		return s
	}
	none := blitzplugin.Attributes{"a": nil}
	low, high, notANumber := 0.5, 2.5, math.NaN()
	histogram := func(change func(*blitzplugin.Histogram)) maker {
		h := blitzplugin.Histogram{Bounds: []float64{1, 2}, BucketCounts: []uint64{1, 1, 1}, Min: &low, Max: &high, Time: noon, Resource: resource}
		change(&h)
		return h
	}
	for _, test := range []struct {
		message string
		record  maker
	}{
		{"the resource has no host.name and no telemetry.source", blitzplugin.LogRecord{Time: noon, Body: ""}},
		{"no telemetry.source", blitzplugin.LogRecord{Time: noon, Body: "", Resource: blitzplugin.Attributes{"host.name": "a", "telemetry.source": ""}}},
		{"is not set", blitzplugin.LogRecord{Body: "", Resource: resource}},
		{"1970", blitzplugin.LogRecord{Time: time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC), Body: "", Resource: resource}},
		{"1970", blitzplugin.LogRecord{Time: time.Unix(-1, 0), Body: "", Resource: resource}},
		{"attribute", blitzplugin.LogRecord{Time: noon, Body: "", Attributes: none, Resource: resource}},
		{"attribute", blitzplugin.LogRecord{Time: noon, Body: "", Resource: blitzplugin.Attributes{"host.name": "a", "telemetry.source": "b", "c": nil}}},
		{"host.name", blitzplugin.Gauge{Value: 1, Time: noon}},
		{"is not set", blitzplugin.Gauge{Value: 1, Resource: resource}},
		{"attribute", blitzplugin.Gauge{Value: 1, Time: noon, Attributes: none, Resource: resource}},
		{"string", blitzplugin.Gauge{Value: "1", Time: noon, Resource: resource}},
		{"<nil>", blitzplugin.Gauge{Time: noon, Resource: resource}},
		{"is not set", blitzplugin.Counter{Value: 1, Resource: resource}},
		{"1970", blitzplugin.Counter{Value: 1, Time: noon, StartTime: time.Unix(-1, 0), Resource: resource}},
		{"2 bounds need 3 bucket counts, not 1", histogram(func(h *blitzplugin.Histogram) { h.BucketCounts = []uint64{1} })},
		{"rise", histogram(func(h *blitzplugin.Histogram) { h.Bounds = []float64{2, 2} })},
		{"rise", histogram(func(h *blitzplugin.Histogram) { h.Bounds = []float64{1, math.NaN()} })},
		{"finite", histogram(func(h *blitzplugin.Histogram) { h.Bounds = []float64{1, math.Inf(1)} })},
		{"finite", histogram(func(h *blitzplugin.Histogram) { h.Bounds = []float64{math.Inf(-1), 1} })},
		{"rise", histogram(func(h *blitzplugin.Histogram) { h.Bounds, h.BucketCounts = []float64{math.NaN()}, []uint64{1, 1} })},
		{"is not set", histogram(func(h *blitzplugin.Histogram) { h.Time = time.Time{} })},
		{"1970", histogram(func(h *blitzplugin.Histogram) { h.StartTime = time.Unix(-1, 0) })},
		{"attribute", histogram(func(h *blitzplugin.Histogram) { h.Attributes = none })},
		{"a histogram with observations needs a minimum and a maximum", histogram(func(h *blitzplugin.Histogram) { h.Min = nil })},
		{"a histogram with observations needs a minimum and a maximum", histogram(func(h *blitzplugin.Histogram) { h.Max = nil })},
		{"the minimum cannot be 2.5 when the maximum is 0.5", histogram(func(h *blitzplugin.Histogram) { h.Min, h.Max = &high, &low })},
		{"the minimum cannot be NaN", histogram(func(h *blitzplugin.Histogram) { h.Min = &notANumber })},
		{"no span kind 99", span(func(s *blitzplugin.Span) { s.Kind = 99 })},
		{"no status code 99", span(func(s *blitzplugin.Span) { s.StatusCode = 99 })},
		{"16 bytes", span(func(s *blitzplugin.Span) { s.TraceID = id })},
		{"8 bytes", span(func(s *blitzplugin.Span) { s.SpanID = nil })},
		{"8 bytes", span(func(s *blitzplugin.Span) { s.ParentSpanID = trace })},
		{"a trace ID cannot be all zero", span(func(s *blitzplugin.Span) { s.TraceID = make([]byte, 16) })},
		{"a span ID cannot be all zero", span(func(s *blitzplugin.Span) { s.SpanID = make([]byte, 8) })},
		{"a parent span ID cannot be all zero", span(func(s *blitzplugin.Span) { s.ParentSpanID = make([]byte, 8) })},
		{"is not set", span(func(s *blitzplugin.Span) { s.StartTime = time.Time{} })},
		{"is not set", span(func(s *blitzplugin.Span) { s.EndTime = time.Time{} })},
		{"attribute", span(func(s *blitzplugin.Span) { s.Attributes = none })},
		{"host.name", span(func(s *blitzplugin.Span) { s.Resource = nil })},
		{"host.name", changedFlow(func(f *blitzplugin.Flow) { f.Resource = nil })},
		{"attribute", changedFlow(func(f *blitzplugin.Flow) {
			f.Resource = blitzplugin.Attributes{"host.name": "a", "telemetry.source": "b", "c": nil}
		})},
		{"cannot be an attribute of a flow", changedFlow(func(f *blitzplugin.Flow) { f.Attributes = blitzplugin.Attributes{"a": []int{1}} })},
		{"cannot be an attribute of a flow", changedFlow(func(f *blitzplugin.Flow) { f.Attributes = blitzplugin.Attributes{"a": []byte{1}} })},
		{"is not set", changedFlow(func(f *blitzplugin.Flow) { f.Time = time.Time{} })},
		{"is not set", changedFlow(func(f *blitzplugin.Flow) { f.StartTime = time.Time{} })},
		{"is not set", changedFlow(func(f *blitzplugin.Flow) { f.EndTime = time.Time{} })},
		{"300.0.0.1", changedFlow(func(f *blitzplugin.Flow) { f.SrcIP = "300.0.0.1" })},
		{"nowhere", changedFlow(func(f *blitzplugin.Flow) { f.DstIP = "nowhere" })},
		{"nowhere", changedFlow(func(f *blitzplugin.Flow) { f.NextHop = "nowhere" })},
		{"nowhere", changedFlow(func(f *blitzplugin.Flow) { f.ExporterIP = "nowhere" })},
		{"128", changedFlow(func(f *blitzplugin.Flow) { f.SrcMask = 129 })},
	} {
		_, err := test.record.Record()
		assert.ErrorContainsf(t, err, test.message, "%+v", test.record)
	}
}

// Attribute order must not depend on Go's map order.
func TestRecordsAreReproducible(t *testing.T) {
	record := blitzplugin.LogRecord{Time: noon, Resource: resource, Body: blitzplugin.Attributes{}, Attributes: blitzplugin.Attributes{}}
	for _, key := range "abcdefghijkl" {
		record.Body.(blitzplugin.Attributes)[string(key)] = 1
		record.Attributes[string(key)] = 1
	}
	first, err := record.Record()
	require.NoError(t, err)
	for range 20 {
		again, err := record.Record()
		require.NoError(t, err)
		require.True(t, proto.Equal(first, again))
	}
	logs, err := blitzplugin.Unpack[*logspb.ResourceLogs](first)
	require.NoError(t, err)
	var keys []string
	for _, attribute := range logs.GetScopeLogs()[0].GetLogRecords()[0].GetAttributes() {
		keys = append(keys, attribute.GetKey())
	}
	assert.IsIncreasing(t, keys)
}

// structWithManyFields returns a message with a map, which Go walks in another order
// each time.
func structWithManyFields() *structpb.Struct {
	message := &structpb.Struct{Fields: map[string]*structpb.Value{}}
	for _, key := range "abcdefghijkl" {
		message.Fields[string(key)] = structpb.NewStringValue("x")
	}
	return message
}

func TestRecordsOfAMapAreReproducible(t *testing.T) {
	first, err := blitzplugin.NewRecord(structWithManyFields())
	require.NoError(t, err)
	for range 20 {
		again, err := blitzplugin.NewRecord(structWithManyFields())
		require.NoError(t, err)
		require.True(t, proto.Equal(first, again))
	}
}

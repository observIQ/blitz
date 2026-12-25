package recordwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	flowv1 "github.com/observiq/blitz/proto/blitz/flow/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// at has every digit of a nanosecond, so that a rounded time shows.
var at = time.Unix(1_770_000_000, 123_456_789)

func resource() map[string]any {
	return map[string]any{"host.name": "web-01", "host.ip": []string{"10.0.0.1", "fe80::1"}, "telemetry.source": "test"}
}

// attributes has a value of every kind that comes back as it went.
func attributes() map[string]any {
	return map[string]any{
		"text": "a", "yes": true, "no": false, "int": int64(-5), "float": 2.5, "empty": "",
		"texts": []string{"x", "y"}, "none": []string{}, "mixed": []any{"x", int64(1), nil},
		"map": map[string]any{"k": map[string]any{"deep": int64(1)}}, "nothing": nil, "bytes": []byte{0, 0xff},
	}
}

func intPtr(v int64) *int64       { return &v }
func floatPtr(v float64) *float64 { return &v }

func fullLog() embed.LogRecord {
	return embed.LogRecord{
		Message:   `{"user":"jo","n":1.5}`,
		ParseFunc: func(string) (map[string]any, error) { return map[string]any{"user": "jo", "n": 1.5}, nil },
		Metadata: embed.LogRecordMetadata{
			Timestamp: at, Severity: "WARN", Attributes: attributes(), Resource: resource(), SyslogFramed: true,
			SplunkSourceType: "acme:log",
		},
	}
}

func fullMetrics() map[string]embed.MetricPoint {
	base := embed.MetricPoint{
		Name: "http.requests", Description: "Requests", Unit: "{request}",
		Metadata: embed.MetricPointMetadata{Timestamp: at, Attributes: map[string]string{"route": "/", "none": ""}, Resource: resource()},
	}
	gauge, sum, counter, histogram := base, base, base, base
	gauge.Type, gauge.DoubleValue = embed.MetricTypeGauge, floatPtr(-0.25)
	sum.Type, sum.IntValue = embed.MetricTypeSum, intPtr(math.MinInt64)
	counter.Type, counter.IntValue = embed.MetricTypeCounter, intPtr(math.MaxInt64)
	sum.Metadata.StartTime, counter.Metadata.StartTime = at.Add(-time.Hour), at.Add(-time.Minute)
	histogram.Type, histogram.Metadata.StartTime = embed.MetricTypeHistogram, at.Add(-time.Second)
	histogram.HistogramCount, histogram.HistogramSum = 6, 21.5
	histogram.HistogramMin, histogram.HistogramMax = 0.5, 9
	histogram.HistogramBucketBounds, histogram.HistogramBucketCounts = []float64{1, 5}, []uint64{1, 2, 3}
	return map[string]embed.MetricPoint{"gauge": gauge, "sum": sum, "counter": counter, "histogram": histogram}
}

func fullSpan() embed.Span {
	return embed.Span{
		TraceID: "0102030405060708090a0b0c0d0e0f10", SpanID: "0102030405060708", ParentSpanID: "1112131415161718",
		Name: "GET /", Kind: embed.SpanKindServer, StartTime: at, EndTime: at.Add(time.Millisecond),
		StatusCode: 2, StatusMessage: "boom",
		Metadata: embed.SpanMetadata{Attributes: attributes(), Resource: resource()},
	}
}

func fullFlow() embed.FlowRecord {
	flat := map[string]any{"text": "a", "yes": true, "int": int64(-5), "float": 2.5, "texts": []string{"x", "y"}, "none": []string{}}
	return embed.FlowRecord{
		SrcIP: net.IP{10, 0, 0, 1}, DstIP: net.ParseIP("2001:db8::1"), SrcPort: 65535, DstPort: 443,
		Protocol: 255, TOS: 254, TCPFlags: 253, NextHop: net.IP{10, 0, 0, 2},
		InputIface: math.MaxUint32, OutputIface: 7, Packets: math.MaxUint64, Bytes: 9,
		StartTime: at, EndTime: at.Add(time.Second), SrcAS: 64512, DstAS: 64513, SrcMask: 24, DstMask: 128,
		ExporterIP: net.IP{10, 0, 0, 3}, ExporterBootTime: at.Add(-time.Hour), SamplingRate: 1000,
		Metadata: embed.FlowRecordMetadata{Timestamp: at.Add(time.Minute), Attributes: flat, Resource: resource()},
	}
}

func roundTrip[T any](t *testing.T, native T, encode func(T) (*pluginv1.Record, error), decode func(*pluginv1.Record) (T, error)) T {
	t.Helper()
	rec, err := encode(native)
	require.NoError(t, err)
	got, err := decode(rec)
	require.NoError(t, err)
	return got
}

// unset lists the fields that are zero in every one of values, those of a nested
// struct by their path.
func unset(values ...reflect.Value) []string {
	var names []string
	typ := values[0].Type()
	for i := range typ.NumField() {
		var fields []reflect.Value
		zero := true
		for _, v := range values {
			fields = append(fields, v.Field(i))
			zero = zero && v.Field(i).IsZero()
		}
		switch f := typ.Field(i); {
		case f.Type.Kind() == reflect.Struct && f.Type != reflect.TypeFor[time.Time]():
			for _, name := range unset(fields...) {
				names = append(names, f.Name+"."+name)
			}
		case zero:
			names = append(names, f.Name)
		}
	}
	return names
}

// TestEveryFieldSurvives fails when a native record type gains a field. The new
// field is first missing here, in the full record, and then, once it is added
// there, in the conversion. Say where it travels in docs/plugin-interface.md.
func TestEveryFieldSurvives(t *testing.T) {
	t.Run("log", func(t *testing.T) {
		want := fullLog()
		require.Empty(t, unset(reflect.ValueOf(want)), "the full record needs these fields")
		got := roundTrip(t, want, EncodeLog, DecodeLog)
		wantParsed, err := want.ParseFunc(want.Message)
		require.NoError(t, err)
		require.NotNil(t, got.ParseFunc)
		gotParsed, err := got.ParseFunc(got.Message)
		require.NoError(t, err)
		assert.Equal(t, wantParsed, gotParsed)
		want.ParseFunc, got.ParseFunc = nil, nil
		assert.Equal(t, want, got)
	})
	t.Run("metric", func(t *testing.T) {
		var all []reflect.Value
		for name, want := range fullMetrics() {
			all = append(all, reflect.ValueOf(want))
			assert.Equal(t, want, roundTrip(t, want, EncodeMetric, DecodeMetric), name)
		}
		require.Empty(t, unset(all...), "the full records need these fields")
	})
	t.Run("span", func(t *testing.T) {
		want := fullSpan()
		require.Empty(t, unset(reflect.ValueOf(want)), "the full record needs these fields")
		assert.Equal(t, want, roundTrip(t, want, EncodeSpan, DecodeSpan))
	})
	t.Run("flow", func(t *testing.T) {
		want := fullFlow()
		require.Empty(t, unset(reflect.ValueOf(want)), "the full record needs these fields")
		assert.Equal(t, want, roundTrip(t, want, EncodeFlow, DecodeFlow))
	})
}

// TestEmptyRecords pins that nothing appears that was not there, a time in 1970
// above all.
func TestEmptyRecords(t *testing.T) {
	assert.Equal(t, embed.LogRecord{}, roundTrip(t, embed.LogRecord{}, EncodeLog, DecodeLog))
	assert.Equal(t, embed.FlowRecord{}, roundTrip(t, embed.FlowRecord{}, EncodeFlow, DecodeFlow))
	span := embed.Span{TraceID: strings.Repeat("0a", 16), SpanID: strings.Repeat("0b", 8)}
	assert.Equal(t, span, roundTrip(t, span, EncodeSpan, DecodeSpan))
	one := int64(1) // a gauge or a sum has a value
	for typ, value := range map[embed.MetricType]*int64{embed.MetricTypeGauge: &one, embed.MetricTypeSum: &one, embed.MetricTypeCounter: &one, embed.MetricTypeHistogram: nil} {
		point := embed.MetricPoint{Type: typ, IntValue: value}
		assert.Equal(t, point, roundTrip(t, point, EncodeMetric, DecodeMetric), typ)
	}
}

func TestEverySpanKind(t *testing.T) {
	for _, kind := range []embed.SpanKind{"", embed.SpanKindInternal, embed.SpanKindServer, embed.SpanKindClient, embed.SpanKindProducer, embed.SpanKindConsumer} {
		span := fullSpan()
		span.Kind = kind
		assert.Equal(t, kind, roundTrip(t, span, EncodeSpan, DecodeSpan).Kind)
	}
	span := fullSpan()
	span.Kind = "sideways"
	assert.Empty(t, roundTrip(t, span, EncodeSpan, DecodeSpan).Kind)
}

// TestTypeURLs pins that each payload packs under the URL the router compares.
func TestTypeURLs(t *testing.T) {
	log, err := EncodeLog(fullLog())
	require.NoError(t, err)
	metric, err := EncodeMetric(fullMetrics()["gauge"])
	require.NoError(t, err)
	span, err := EncodeSpan(fullSpan())
	require.NoError(t, err)
	flow, err := EncodeFlow(fullFlow())
	require.NoError(t, err)
	for want, tt := range map[string]struct {
		rec     *pluginv1.Record
		payload proto.Message
	}{
		LogsURL:    {log, &logspb.ResourceLogs{}},
		MetricsURL: {metric, &metricspb.ResourceMetrics{}},
		TracesURL:  {span, &tracepb.ResourceSpans{}},
		FlowsURL:   {flow, &flowv1.FlowRecord{}},
	} {
		packed, err := anypb.New(tt.payload)
		require.NoError(t, err)
		assert.Equal(t, want, packed.GetTypeUrl())
		assert.Equal(t, want, tt.rec.GetPayload().GetTypeUrl())
		assert.NoError(t, tt.rec.GetPayload().UnmarshalTo(tt.payload), "a plugin has to be able to read it")
	}
}

// TestSameRecordSameBytes pins that the order of a map does not show.
func TestSameRecordSameBytes(t *testing.T) {
	first, err := EncodeLog(fullLog())
	require.NoError(t, err)
	for range 20 {
		again, err := EncodeLog(fullLog())
		require.NoError(t, err)
		require.Equal(t, first.GetPayload().GetValue(), again.GetPayload().GetValue())
	}
}

func text(s string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}}
}

func recordOf(t *testing.T, m proto.Message) *pluginv1.Record {
	t.Helper()
	payload, err := anypb.New(m)
	require.NoError(t, err)
	return &pluginv1.Record{Payload: payload}
}

func logOf(rec *logspb.LogRecord) *logspb.ResourceLogs {
	return &logspb.ResourceLogs{ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{rec}}}}
}

func unpackLog(t *testing.T, rec *pluginv1.Record) *logspb.LogRecord {
	t.Helper()
	var logs logspb.ResourceLogs
	require.NoError(t, rec.GetPayload().UnmarshalTo(&logs))
	require.Len(t, logs.GetScopeLogs(), 1)
	require.Len(t, logs.GetScopeLogs()[0].GetLogRecords(), 1)
	return logs.GetScopeLogs()[0].GetLogRecords()[0]
}

func keyValues(kv ...*commonpb.KeyValue) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{Values: kv}}}
}

func TestLogBodyOnTheWire(t *testing.T) {
	t.Run("a raw line", func(t *testing.T) {
		rec, err := EncodeLog(embed.LogRecord{Message: "line"})
		require.NoError(t, err)
		log := unpackLog(t, rec)
		assert.Equal(t, "line", log.GetBody().GetStringValue())
		assert.Empty(t, log.GetAttributes())
		assert.Zero(t, log.GetTimeUnixNano())
	})
	t.Run("a parsed line", func(t *testing.T) {
		rec, err := EncodeLog(fullLog())
		require.NoError(t, err)
		log := unpackLog(t, rec)
		assert.Len(t, log.GetBody().GetKvlistValue().GetValues(), 2)
		values := map[string]*commonpb.AnyValue{}
		for _, kv := range log.GetAttributes() {
			values[kv.GetKey()] = kv.GetValue()
		}
		assert.Equal(t, fullLog().Message, values["log.record.original"].GetStringValue())
		assert.True(t, values["blitz.log.syslog_framed"].GetBoolValue())
		assert.Equal(t, "acme:log", values["com.splunk.sourcetype"].GetStringValue())
	})
	t.Run("a line that does not parse", func(t *testing.T) {
		rec, err := EncodeLog(embed.LogRecord{Message: "line", ParseFunc: func(string) (map[string]any, error) {
			return nil, errors.New("no")
		}})
		require.NoError(t, err)
		assert.Equal(t, "line", unpackLog(t, rec).GetBody().GetStringValue())
	})
	t.Run("a line that is not UTF-8", func(t *testing.T) {
		for _, parse := range []func(string) (map[string]any, error){nil, fullLog().ParseFunc} {
			got := roundTrip(t, embed.LogRecord{Message: "caf\xe9", ParseFunc: parse}, EncodeLog, DecodeLog)
			assert.Equal(t, "caf\xe9", got.Message)
			assert.Empty(t, got.Metadata.Attributes)
		}
	})
}

func TestLogFromAPlugin(t *testing.T) {
	original := &commonpb.KeyValue{Key: "log.record.original", Value: text("raw line")}
	parsed := keyValues(
		&commonpb.KeyValue{Key: "b", Value: text("<&>")},
		&commonpb.KeyValue{Key: "a", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: math.NaN()}}},
		&commonpb.KeyValue{Key: "c", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{
			Values: []*commonpb.AnyValue{{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: math.Inf(-1)}}, {}, {Value: &commonpb.AnyValue_DoubleValue{DoubleValue: math.Inf(1)}}},
		}}}},
	)
	tests := map[string]struct {
		log        *logspb.LogRecord
		message    string
		parses     bool
		attributes map[string]any
	}{
		"text":                    {&logspb.LogRecord{Body: text("line")}, "line", false, nil},
		"nothing":                 {&logspb.LogRecord{}, "", false, nil},
		"only the original":       {&logspb.LogRecord{Attributes: []*commonpb.KeyValue{original}}, "raw line", false, nil},
		"parsed with original":    {&logspb.LogRecord{Body: parsed, Attributes: []*commonpb.KeyValue{original}}, "raw line", true, nil},
		"parsed without original": {&logspb.LogRecord{Body: parsed}, `{"a":"NaN","b":"<&>","c":["-Infinity",null,"Infinity"]}`, true, nil},
		"a number":                {&logspb.LogRecord{Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 42}}}, "42", false, nil},
		"text next to an original": {&logspb.LogRecord{Body: text("line"), Attributes: []*commonpb.KeyValue{original}}, "line", false,
			map[string]any{"log.record.original": "raw line"}},
		"a framed mark of the wrong kind": {&logspb.LogRecord{Body: text("line"), Attributes: []*commonpb.KeyValue{{Key: "blitz.log.syslog_framed", Value: text("yes")}}},
			"line", false, map[string]any{"blitz.log.syslog_framed": "yes"}},
		"not framed": {&logspb.LogRecord{Body: text("line"), Attributes: []*commonpb.KeyValue{{Key: "blitz.log.syslog_framed", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{}}}}},
			"line", false, nil},
		"a sourcetype of the wrong kind": {&logspb.LogRecord{Body: text("line"), Attributes: []*commonpb.KeyValue{{Key: "com.splunk.sourcetype", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 1}}}}},
			"line", false, map[string]any{"com.splunk.sourcetype": int64(1)}},
		"an empty sourcetype": {&logspb.LogRecord{Body: text("line"), Attributes: []*commonpb.KeyValue{{Key: "com.splunk.sourcetype", Value: text("")}}},
			"line", false, nil},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := DecodeLog(recordOf(t, logOf(tt.log)))
			require.NoError(t, err)
			assert.Equal(t, tt.message, got.Message)
			assert.Equal(t, tt.parses, got.ParseFunc != nil)
			assert.Equal(t, tt.attributes, got.Metadata.Attributes)
			assert.False(t, got.Metadata.SyslogFramed)
			assert.Empty(t, got.Metadata.SplunkSourceType)
		})
	}
}

// TestParsedFormIsNotShared pins that an output which changes the parsed form
// does not change it for another one.
func TestParsedFormIsNotShared(t *testing.T) {
	got := roundTrip(t, fullLog(), EncodeLog, DecodeLog)
	first, err := got.ParseFunc(got.Message)
	require.NoError(t, err)
	delete(first, "user")
	second, err := got.ParseFunc(got.Message)
	require.NoError(t, err)
	assert.Contains(t, second, "user")
}

type level int

func (level) String() string { return "high" }

type color string

type flag bool

// mute has a text form that it does not give away.
type mute struct{ A int }

func (mute) MarshalText() ([]byte, error) { return nil, errors.New("no") }

// TestValuesOfOtherTypes says how the Go types without a wire type of their own
// travel.
func TestValuesOfOtherTypes(t *testing.T) {
	var missing *int64
	in := map[string]any{
		"int": 1, "int8": int8(-1), "uint16": uint16(2), "uint32": uint32(math.MaxUint32),
		"big": uint64(math.MaxUint64), "uint64": uint64(math.MaxInt64), "float32": float32(0.5),
		"duration": 1500 * time.Millisecond, "time": at.UTC(), "ip": net.ParseIP("10.0.0.1"), "addr": netip.MustParseAddr("::1"),
		"stringer": level(3), "named": color("red"), "pointer": intPtr(4), "nil pointer": missing,
		"ints": []int{1, 2}, "names": []color{"red"}, "maps": []map[string]any{{"k": 1}}, "strings": map[string]string{"k": "v"},
		"int keys": map[int]string{1: "v"}, "struct": struct{ A int }{1}, "bad text": "caf\xe9",
		"flag": flag(true), "mute": mute{1},
	}
	want := map[string]any{
		"int": int64(1), "int8": int64(-1), "uint16": int64(2), "uint32": int64(math.MaxUint32),
		"big": "18446744073709551615", "uint64": int64(math.MaxInt64), "float32": 0.5,
		"duration": "1.5s", "time": "2026-02-02T02:40:00.123456789Z", "ip": "10.0.0.1", "addr": "::1",
		"stringer": "high", "named": "red", "pointer": int64(4), "nil pointer": nil,
		"ints": []any{int64(1), int64(2)}, "names": []string{"red"}, "maps": []any{map[string]any{"k": int64(1)}}, "strings": map[string]any{"k": "v"},
		"int keys": "map[1:v]", "struct": "{1}", "bad text": []byte("caf\xe9"),
		"flag": true, "mute": "{1}",
	}
	span := fullSpan()
	span.Metadata.Attributes = in
	assert.Equal(t, want, roundTrip(t, span, EncodeSpan, DecodeSpan).Metadata.Attributes)

	// A flow has fewer kinds. The rest travels as text.
	flow := embed.FlowRecord{Metadata: embed.FlowRecordMetadata{Attributes: map[string]any{
		"int": 1, "big": uint64(math.MaxUint64), "ip": net.ParseIP("10.0.0.1"), "map": map[string]any{"b": 1, "a": []any{true, nil}},
		"mixed": []any{"x", 1}, "nothing": nil, "names": []color{"red"}, "bad text": "caf\xe9", "bad texts": []string{"\xe9"}, "bytes": []byte("a"),
	}}}
	assert.Equal(t, map[string]any{
		"int": int64(1), "big": "18446744073709551615", "ip": "10.0.0.1", "map": `{"a":[true,null],"b":1}`,
		"mixed": `["x",1]`, "names": []string{"red"}, "bad text": "caf\uFFFD", "bad texts": []string{"\uFFFD"}, "bytes": "YQ==", "nothing": nil,
	}, roundTrip(t, flow, EncodeFlow, DecodeFlow).Metadata.Attributes)
}

// TestTextThatIsNotUTF8 pins that no such text makes a record impossible to send.
func TestTextThatIsNotUTF8(t *testing.T) {
	const bad, good = "caf\xe9", "caf\uFFFD"
	span := fullSpan()
	span.Name, span.StatusMessage, span.Metadata.Attributes = bad, bad, map[string]any{bad: 1}
	gotSpan := roundTrip(t, span, EncodeSpan, DecodeSpan)
	assert.Equal(t, good, gotSpan.Name)
	assert.Equal(t, good, gotSpan.StatusMessage)
	assert.Contains(t, gotSpan.Metadata.Attributes, good)

	point := fullMetrics()["gauge"]
	point.Name, point.Unit, point.Description = bad, bad, bad
	point.Metadata.Attributes = map[string]string{"k": bad}
	got := roundTrip(t, point, EncodeMetric, DecodeMetric)
	assert.Equal(t, []string{good, good, good}, []string{got.Name, got.Unit, got.Description})
	assert.Equal(t, map[string]string{"k": bad}, got.Metadata.Attributes)

	log := embed.LogRecord{Metadata: embed.LogRecordMetadata{Severity: bad}}
	assert.Equal(t, good, roundTrip(t, log, EncodeLog, DecodeLog).Metadata.Severity)

	flow := embed.FlowRecord{Metadata: embed.FlowRecordMetadata{Resource: map[string]any{bad: "v"}}}
	assert.Equal(t, map[string]any{good: "v"}, roundTrip(t, flow, EncodeFlow, DecodeFlow).Metadata.Resource)
}

func TestMetricAttributesBecomeText(t *testing.T) {
	metrics := metricOf(&metricspb.Metric{Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{{
		Value: &metricspb.NumberDataPoint_AsInt{AsInt: 1},
		Attributes: []*commonpb.KeyValue{
			{Key: "status", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 200}}},
			{Key: "ok", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}},
			{Key: "nothing"},
		},
	}}}}})
	got, err := DecodeMetric(recordOf(t, metrics))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"status": "200", "ok": "true", "nothing": ""}, got.Metadata.Attributes)
}

func metricOf(m *metricspb.Metric) *metricspb.ResourceMetrics {
	return &metricspb.ResourceMetrics{ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{m}}}}
}

func histogramOf(temporality metricspb.AggregationTemporality, dp *metricspb.HistogramDataPoint) *metricspb.ResourceMetrics {
	return metricOf(&metricspb.Metric{Name: "h", Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{
		AggregationTemporality: temporality, DataPoints: []*metricspb.HistogramDataPoint{dp},
	}}})
}

func spanOf(s *tracepb.Span) *tracepb.ResourceSpans {
	return &tracepb.ResourceSpans{ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{s}}}}
}

// TestAnEmptyHistogramNeedsNoExtremes pins that a histogram without observations
// may leave out what it does not have.
func TestAnEmptyHistogramNeedsNoExtremes(t *testing.T) {
	got, err := DecodeMetric(recordOf(t, histogramOf(cumulative, &metricspb.HistogramDataPoint{
		ExplicitBounds: []float64{1}, BucketCounts: []uint64{0, 0},
	})))
	require.NoError(t, err)
	assert.Zero(t, got.HistogramCount)
	assert.Equal(t, []uint64{0, 0}, got.HistogramBucketCounts)
}

// TestAHistogramNeedsNoBuckets pins that the count stands alone without buckets, so
// there is no sum that it has to match.
func TestAHistogramNeedsNoBuckets(t *testing.T) {
	sum, low, high := 6.0, 1.0, 3.0
	got, err := DecodeMetric(recordOf(t, histogramOf(cumulative, &metricspb.HistogramDataPoint{Count: 3, Sum: &sum, Min: &low, Max: &high})))
	require.NoError(t, err)
	assert.EqualValues(t, 3, got.HistogramCount)
	assert.Empty(t, got.HistogramBucketCounts)
}

const cumulative = metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE

// TestRecordsThatNoNativeTypeCanHold pins that a bad record is refused with a
// reason. The outputs trust what they get, so nothing may slip through here.
func TestRecordsThatNoNativeTypeCanHold(t *testing.T) {
	log, metric, span, flow := discard(DecodeLog), discard(DecodeMetric), discard(DecodeSpan), discard(DecodeFlow)
	id16, id8 := bytes.Repeat([]byte{1}, 16), bytes.Repeat([]byte{2}, 8)
	sum, zero := 1.0, 0.0
	number := []*metricspb.NumberDataPoint{{}}
	const ended = uint32(metricspb.DataPointFlags_DATA_POINT_FLAGS_NO_RECORDED_VALUE_MASK)
	tests := map[string]struct {
		decode  func(*pluginv1.Record) error
		payload proto.Message
		reason  string
	}{
		"another type":        {log, &tracepb.ResourceSpans{}, "ResourceSpans"},
		"no scope":            {log, &logspb.ResourceLogs{}, "exactly one"},
		"no log":              {log, &logspb.ResourceLogs{ScopeLogs: []*logspb.ScopeLogs{{}}}, "exactly one"},
		"two logs":            {log, &logspb.ResourceLogs{ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{}, {}}}}}, "exactly one"},
		"two scopes":          {log, &logspb.ResourceLogs{ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{}}}, {}}}, "exactly one"},
		"no metric":           {metric, &metricspb.ResourceMetrics{ScopeMetrics: []*metricspb.ScopeMetrics{{}}}, "exactly one"},
		"metric without data": {metric, metricOf(&metricspb.Metric{}), "kind"},
		"summary": {metric, metricOf(&metricspb.Metric{Data: &metricspb.Metric_Summary{Summary: &metricspb.Summary{
			DataPoints: []*metricspb.SummaryDataPoint{{}}}}}), "kind"},
		"exponential histogram": {metric, metricOf(&metricspb.Metric{Data: &metricspb.Metric_ExponentialHistogram{ExponentialHistogram: &metricspb.ExponentialHistogram{
			DataPoints: []*metricspb.ExponentialHistogramDataPoint{{}}}}}), "kind"},
		"two points": {metric, metricOf(&metricspb.Metric{Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{
			DataPoints: []*metricspb.NumberDataPoint{{}, {}}}}}), "exactly one"},
		"sum without points": {metric, metricOf(&metricspb.Metric{Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
			AggregationTemporality: cumulative}}}), "exactly one"},
		"delta sum": {metric, metricOf(&metricspb.Metric{Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
			AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA, DataPoints: number}}}), "cumulative"},
		"delta histogram":           {metric, histogramOf(metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA, &metricspb.HistogramDataPoint{}), "cumulative"},
		"histogram without points":  {metric, metricOf(&metricspb.Metric{Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{AggregationTemporality: cumulative}}}), "exactly one"},
		"buckets that do not match": {metric, histogramOf(cumulative, &metricspb.HistogramDataPoint{ExplicitBounds: []float64{1}, BucketCounts: []uint64{1}}), "bucket"},
		"bounds that fall":          {metric, histogramOf(cumulative, &metricspb.HistogramDataPoint{ExplicitBounds: []float64{2, 1}, BucketCounts: []uint64{0, 0, 0}}), "rise"},
		"bounds that are equal":     {metric, histogramOf(cumulative, &metricspb.HistogramDataPoint{ExplicitBounds: []float64{1, 1}, BucketCounts: []uint64{0, 0, 0}}), "rise"},
		"a bound that is NaN":       {metric, histogramOf(cumulative, &metricspb.HistogramDataPoint{ExplicitBounds: []float64{math.NaN()}, BucketCounts: []uint64{0, 0}}), "rise"},
		"a later bound that is NaN": {metric, histogramOf(cumulative, &metricspb.HistogramDataPoint{ExplicitBounds: []float64{1, math.NaN()}, BucketCounts: []uint64{0, 0, 0}}), "rise"},
		"a last bound of +Inf":      {metric, histogramOf(cumulative, &metricspb.HistogramDataPoint{ExplicitBounds: []float64{1, math.Inf(1)}, BucketCounts: []uint64{0, 0, 0}}), "finite"},
		"a first bound of -Inf":     {metric, histogramOf(cumulative, &metricspb.HistogramDataPoint{ExplicitBounds: []float64{math.Inf(-1), 1}, BucketCounts: []uint64{0, 0, 0}}), "finite"},
		"a count below the buckets": {metric, histogramOf(cumulative, &metricspb.HistogramDataPoint{
			Count: 4, Sum: &sum, Min: &zero, Max: &sum, ExplicitBounds: []float64{1}, BucketCounts: []uint64{2, 3}}), "count of the histogram is 4, but its buckets hold 5"},
		"a count above the buckets": {metric, histogramOf(cumulative, &metricspb.HistogramDataPoint{
			Count: 6, Sum: &sum, Min: &zero, Max: &sum, ExplicitBounds: []float64{1}, BucketCounts: []uint64{2, 3}}), "count of the histogram is 6, but its buckets hold 5"},
		"observations without a count": {metric, histogramOf(cumulative, &metricspb.HistogramDataPoint{BucketCounts: []uint64{1}}), "is 0, but its buckets hold 1"},
		"buckets that overflow": {metric, histogramOf(cumulative, &metricspb.HistogramDataPoint{
			Count: 1, Sum: &sum, Min: &zero, Max: &sum, ExplicitBounds: []float64{1}, BucketCounts: []uint64{math.MaxUint64, 2}}), "is 1, but its buckets hold 18446744073709551617"},
		"histogram without extremes": {metric, histogramOf(cumulative, &metricspb.HistogramDataPoint{
			Count: 1, Sum: &sum, Min: &zero, ExplicitBounds: []float64{1}, BucketCounts: []uint64{0, 1}}), "max"},
		"gauge without a value": {metric, metricOf(&metricspb.Metric{Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: number}}}), "no value"},
		"sum without a value": {metric, metricOf(&metricspb.Metric{Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
			AggregationTemporality: cumulative, DataPoints: number}}}), "no value"},
		"end of a gauge": {metric, metricOf(&metricspb.Metric{Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{
			DataPoints: []*metricspb.NumberDataPoint{{Flags: ended}}}}}), "no recorded value"},
		"end of a gauge, with a value": {metric, metricOf(&metricspb.Metric{Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{
			DataPoints: []*metricspb.NumberDataPoint{{Flags: ended, Value: &metricspb.NumberDataPoint_AsInt{AsInt: 1}}}}}}), "no recorded value"},
		"end of a histogram": {metric, histogramOf(cumulative, &metricspb.HistogramDataPoint{Flags: ended}), "no recorded value"},
		"no span":            {span, &tracepb.ResourceSpans{ScopeSpans: []*tracepb.ScopeSpans{{}}}, "exactly one"},
		"no trace ID":        {span, spanOf(&tracepb.Span{SpanId: id8}), "trace_id"},
		"short span ID":      {span, spanOf(&tracepb.Span{TraceId: id16, SpanId: id8[1:]}), "span_id"},
		"long parent ID":     {span, spanOf(&tracepb.Span{TraceId: id16, SpanId: id8, ParentSpanId: id16}), "parent_span_id"},
		"zero trace ID":      {span, spanOf(&tracepb.Span{TraceId: make([]byte, 16), SpanId: id8}), "trace_id is all zero"},
		"zero span ID":       {span, spanOf(&tracepb.Span{TraceId: id16, SpanId: make([]byte, 8)}), "span_id is all zero"},
		"zero parent ID":     {span, spanOf(&tracepb.Span{TraceId: id16, SpanId: id8, ParentSpanId: make([]byte, 8)}), "parent_span_id is all zero"},
		"unknown status":     {span, spanOf(&tracepb.Span{TraceId: id16, SpanId: id8, Status: &tracepb.Status{Code: 3}}), "status"},
		"unknown kind":       {span, spanOf(&tracepb.Span{TraceId: id16, SpanId: id8, Kind: 6}), "kind"},
		"address":            {flow, &flowv1.FlowRecord{SrcIp: []byte{1, 2, 3}}, "src_ip"},
		"exporter address":   {flow, &flowv1.FlowRecord{ExporterIp: id8}, "exporter_ip"},
		"port":               {flow, &flowv1.FlowRecord{DstPort: 65536}, "dst_port"},
		"protocol":           {flow, &flowv1.FlowRecord{Protocol: 256}, "protocol"},
		"prefix length":      {flow, &flowv1.FlowRecord{SrcMask: 129}, "src_mask"},
		"flow time":          {flow, &flowv1.FlowRecord{EndTime: &timestamppb.Timestamp{Nanos: -1}}, "end_time"},
		"boot time":          {flow, &flowv1.FlowRecord{ExporterBootTime: &timestamppb.Timestamp{Nanos: -1}}, "exporter_boot_time"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.ErrorContains(t, tt.decode(recordOf(t, tt.payload)), tt.reason)
		})
	}
	for _, decode := range []func(*pluginv1.Record) error{log, metric, span, flow} {
		assert.ErrorContains(t, decode(recordOf(t, &commonpb.AnyValue{})), "AnyValue")
	}
	assert.ErrorContains(t, metric(recordOf(t, &metricspb.ResourceMetrics{})), "exactly one")
	assert.ErrorContains(t, span(recordOf(t, &tracepb.ResourceSpans{})), "exactly one")
	broken := &pluginv1.Record{Payload: &anypb.Any{TypeUrl: LogsURL, Value: []byte("\xff")}}
	assert.Error(t, log(broken))
	assert.Error(t, log(nil))
}

func discard[T any](decode func(*pluginv1.Record) (T, error)) func(*pluginv1.Record) error {
	return func(rec *pluginv1.Record) error { _, err := decode(rec); return err }
}

func TestNativeRecordsThatCannotTravel(t *testing.T) {
	_, err := EncodeMetric(embed.MetricPoint{Name: "m", Type: "summary"})
	assert.ErrorContains(t, err, `"summary"`)
	for field, change := range map[string]func(*embed.Span){
		"trace ID": func(s *embed.Span) { s.TraceID = "xyz" },
		"span ID":  func(s *embed.Span) { s.SpanID = "0102" },
		"parent":   func(s *embed.Span) { s.ParentSpanID = "0102" },
		"status":   func(s *embed.Span) { s.StatusCode = 3 },

		"trace ID is all zero":       func(s *embed.Span) { s.TraceID = strings.Repeat("0", 32) },
		"the span ID is all zero":    func(s *embed.Span) { s.SpanID = strings.Repeat("0", 16) },
		"parent span ID is all zero": func(s *embed.Span) { s.ParentSpanID = strings.Repeat("0", 16) },
	} {
		span := fullSpan()
		change(&span)
		_, err := EncodeSpan(span)
		assert.ErrorContains(t, err, field)
	}
	_, err = EncodeFlow(embed.FlowRecord{NextHop: net.IP{1}})
	assert.ErrorContains(t, err, "next_hop")
}

// TestIPv4TakesFourBytes pins the form of an address, whichever of its two forms
// the native record has.
func TestIPv4TakesFourBytes(t *testing.T) {
	rec, err := EncodeFlow(embed.FlowRecord{SrcIP: net.ParseIP("10.0.0.1")})
	require.NoError(t, err)
	var flow flowv1.FlowRecord
	require.NoError(t, rec.GetPayload().UnmarshalTo(&flow))
	assert.Equal(t, []byte{10, 0, 0, 1}, flow.GetSrcIp())
}

// TestParsedFormReadsLikeTheOriginal compares what an output that writes JSON
// makes of both forms.
func TestParsedFormReadsLikeTheOriginal(t *testing.T) {
	parsed := map[string]any{"n": 5, "f": 5.0, "list": []any{1, "a"}, "m": map[string]any{"x": nil}, "s": []string{"a"}}
	log := embed.LogRecord{Message: "m", ParseFunc: func(string) (map[string]any, error) { return parsed, nil }}
	got, err := roundTrip(t, log, EncodeLog, DecodeLog).ParseFunc("m")
	require.NoError(t, err)
	want, err := json.Marshal(parsed)
	require.NoError(t, err)
	gotJSON, err := json.Marshal(got)
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(gotJSON))
	assert.Equal(t, string(want), string(gotJSON))
}

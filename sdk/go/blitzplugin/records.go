package blitzplugin

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"time"

	flowv1 "github.com/observiq/blitz/proto/blitz/flow/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const typeURLPrefix = "type.googleapis.com/"

// The type URLs of the native signals.
const (
	// Logs is the type of a LogRecord.
	Logs = typeURLPrefix + "opentelemetry.proto.logs.v1.ResourceLogs"
	// Metrics is the type of a Gauge, a Counter and a Histogram.
	Metrics = typeURLPrefix + "opentelemetry.proto.metrics.v1.ResourceMetrics"
	// Traces is the type of a Span.
	Traces = typeURLPrefix + "opentelemetry.proto.trace.v1.ResourceSpans"
	// Flows is the type of a Flow.
	Flows = typeURLPrefix + "blitz.flow.v1.FlowRecord"
)

// TypeURL returns the signal type of a message, such as
// TypeURL(&acme.InfusionPump{}).
func TypeURL(message proto.Message) string {
	return typeURLPrefix + string(message.ProtoReflect().Descriptor().FullName())
}

// NewRecord returns a record that holds a message of any type.
func NewRecord(message proto.Message) (*Record, error) {
	payload, err := pack(message)
	if err != nil {
		return nil, fmt.Errorf("the message cannot be made a record: %w", err)
	}
	return &Record{Payload: payload}, nil
}

// pack puts a message into an Any. The same message always gives the same bytes, also with
// a map in it, since Blitz can only compare the bytes of a type that it does not know.
func pack(message proto.Message) (*anypb.Any, error) {
	packed := &anypb.Any{}
	return packed, anypb.MarshalFrom(packed, message, proto.MarshalOptions{Deterministic: true})
}

// Unpack returns the message in a record, such as
// Unpack[*acme.InfusionPump](record). It fails if the record has another type.
func Unpack[M proto.Message](record *Record) (M, error) {
	return open[M](record.GetPayload())
}

func open[M proto.Message](payload *anypb.Any) (M, error) {
	var none M
	if want := TypeURL(none); payload.GetTypeUrl() != want {
		return none, fmt.Errorf("the type is %q, not %q", payload.GetTypeUrl(), want)
	}
	message := none.ProtoReflect().New().Interface().(M)
	if err := proto.Unmarshal(payload.GetValue(), message); err != nil {
		return none, fmt.Errorf("a message of type %q cannot be read: %w", payload.GetTypeUrl(), err)
	}
	return message, nil
}

// Attributes are named values. A value is text, a bool, an integer, a float,
// []byte, a slice of values or a map from string to values. The attributes of a
// Flow only have the first four and slices of text.
//
// They are written in the order of their keys, so that the same attributes always
// make the same record.
type Attributes map[string]any

// LogRecord is one log record.
type LogRecord struct {
	// Time is when it happened. Required.
	Time time.Time
	// Body is the raw line as text. When there is a parsed form too, Body is that, as
	// Attributes, and Original is the raw line.
	Body any
	// Original is the raw line, if Body is the parsed form.
	Original string
	// SeverityText is the severity as the source writes it, such as "WARN".
	SeverityText string
	// SeverityNumber is the severity on the scale of OpenTelemetry.
	SeverityNumber logspb.SeverityNumber
	// Attributes describe the record.
	Attributes Attributes
	// Resource is where it comes from. It has at least host.name and
	// telemetry.source.
	Resource Attributes
	// SyslogFramed says that the line already has its syslog header, so that a
	// syslog output adds none.
	SyslogFramed bool
}

// Record returns the record.
func (l LogRecord) Record() (*Record, error) {
	at, err := unixNano("Time", l.Time)
	if err != nil {
		return nil, err
	}
	resource, err := newResource(l.Resource)
	if err != nil {
		return nil, err
	}
	body, err := newValue(l.Body)
	if err != nil {
		return nil, fmt.Errorf("the body: %w", err)
	}
	named := Attributes{}
	maps.Copy(named, l.Attributes)
	if l.Original != "" {
		named["log.record.original"] = l.Original
	}
	if l.SyslogFramed {
		named["blitz.log.syslog_framed"] = true
	}
	attributes, err := newAttributes(named)
	if err != nil {
		return nil, err
	}
	return NewRecord(&logspb.ResourceLogs{
		Resource: resource,
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			TimeUnixNano:   at,
			SeverityText:   l.SeverityText,
			SeverityNumber: l.SeverityNumber,
			Body:           body,
			Attributes:     attributes,
		}}}},
	})
}

// Gauge is one data point of a metric that can rise and fall.
type Gauge struct {
	// Name is the name of the metric.
	Name string
	// Value is an integer or a float.
	Value any
	// Time is when it was measured. Required.
	Time time.Time
	// Unit is the unit of the metric, such as "By".
	Unit string
	// Description says what the metric is.
	Description string
	// Attributes tell this data point from others of the metric.
	Attributes Attributes
	// Resource is where it comes from. It has at least host.name and
	// telemetry.source.
	Resource Attributes
}

// Record returns the record.
func (g Gauge) Record() (*Record, error) {
	point, err := newNumber(g.Value, g.Time, time.Time{}, g.Attributes)
	if err != nil {
		return nil, err
	}
	return newMetric(g.Resource, &metricspb.Metric{
		Name: g.Name, Unit: g.Unit, Description: g.Description,
		Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{point}}},
	})
}

// Counter is one data point of a sum: the total so far, not the change.
type Counter struct {
	// Name is the name of the metric.
	Name string
	// Value is the total, an integer or a float.
	Value any
	// Time is when it was measured. Required.
	Time time.Time
	// StartTime is when counting began, if known.
	StartTime time.Time
	// CanFall is for a sum that can also fall, such as a queue length.
	CanFall bool
	// Unit is the unit of the metric, such as "By".
	Unit string
	// Description says what the metric is.
	Description string
	// Attributes tell this data point from others of the metric.
	Attributes Attributes
	// Resource is where it comes from. It has at least host.name and
	// telemetry.source.
	Resource Attributes
}

// Record returns the record.
func (c Counter) Record() (*Record, error) {
	point, err := newNumber(c.Value, c.Time, c.StartTime, c.Attributes)
	if err != nil {
		return nil, err
	}
	return newMetric(c.Resource, &metricspb.Metric{
		Name: c.Name, Unit: c.Unit, Description: c.Description,
		Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
			AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
			IsMonotonic:            !c.CanFall,
			DataPoints:             []*metricspb.NumberDataPoint{point},
		}},
	})
}

// Histogram is one data point of a histogram, with totals so far.
type Histogram struct {
	// Name is the name of the metric.
	Name string
	// Bounds are the upper bounds of the buckets. They rise and are finite: the last
	// bucket goes up to +Inf without one.
	Bounds []float64
	// BucketCounts has one entry more than Bounds: the last one counts what is over
	// the highest bound.
	BucketCounts []uint64
	// Sum is the sum of all measured values.
	Sum float64
	// Min and Max are the lowest and the highest measured value so far. They may only be
	// left out while nothing has been measured.
	Min, Max *float64
	// Time is when it was measured. Required.
	Time time.Time
	// StartTime is when counting began, if known.
	StartTime time.Time
	// Unit is the unit of the metric, such as "s".
	Unit string
	// Description says what the metric is.
	Description string
	// Attributes tell this data point from others of the metric.
	Attributes Attributes
	// Resource is where it comes from. It has at least host.name and
	// telemetry.source.
	Resource Attributes
}

// Record returns the record.
func (h Histogram) Record() (*Record, error) {
	if len(h.BucketCounts) != len(h.Bounds)+1 {
		return nil, fmt.Errorf("%d bounds need %d bucket counts, not %d", len(h.Bounds), len(h.Bounds)+1, len(h.BucketCounts))
	}
	for i, bound := range h.Bounds {
		if math.IsNaN(bound) || math.IsInf(bound, 0) {
			return nil, fmt.Errorf("the bounds have to rise and be finite, but one is %v", bound)
		}
		if i > 0 && h.Bounds[i-1] >= bound {
			return nil, fmt.Errorf("the bounds have to rise, but %v comes before %v", h.Bounds[i-1], bound)
		}
	}
	at, start, err := unixNanos(h.Time, h.StartTime)
	if err != nil {
		return nil, err
	}
	attributes, err := newAttributes(h.Attributes)
	if err != nil {
		return nil, err
	}
	var count uint64
	for _, n := range h.BucketCounts {
		count += n
	}
	switch {
	case h.Min != nil && h.Max != nil:
		if !(*h.Min <= *h.Max) { // Written so that NaN fails too.
			return nil, fmt.Errorf("the minimum cannot be %v when the maximum is %v", *h.Min, *h.Max)
		}
	case count > 0: // Blitz would drop the record.
		return nil, errors.New("a histogram with observations needs a minimum and a maximum")
	}
	return newMetric(h.Resource, &metricspb.Metric{
		Name: h.Name, Unit: h.Unit, Description: h.Description,
		Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{
			AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
			DataPoints: []*metricspb.HistogramDataPoint{{
				TimeUnixNano: at, StartTimeUnixNano: start, Count: count, Sum: &h.Sum, Min: h.Min, Max: h.Max,
				ExplicitBounds: h.Bounds, BucketCounts: h.BucketCounts, Attributes: attributes,
			}},
		}},
	})
}

// Span is one span of a trace.
type Span struct {
	// Name is the name of the operation.
	Name string
	// TraceID has 16 bytes that are not all zero. Random.Bytes makes one.
	TraceID []byte
	// SpanID has 8 bytes that are not all zero.
	SpanID []byte
	// ParentSpanID is the SpanID of another span, or empty for the first one of a trace.
	ParentSpanID []byte
	// Kind is SPAN_KIND_INTERNAL if it is not set.
	Kind tracepb.Span_SpanKind
	// StartTime is when the operation began. Required.
	StartTime time.Time
	// EndTime is when it ended. Required.
	EndTime time.Time
	// StatusCode says how it ended.
	StatusCode tracepb.Status_StatusCode
	// StatusMessage explains an error.
	StatusMessage string
	// Attributes describe the span.
	Attributes Attributes
	// Resource is where it comes from. It has at least host.name and
	// telemetry.source.
	Resource Attributes
}

// allZero reports whether id is one that OTLP calls invalid.
func allZero(id []byte) bool { return bytes.Count(id, []byte{0}) == len(id) }

// Record returns the record.
func (s Span) Record() (*Record, error) {
	if len(s.TraceID) != 16 {
		return nil, fmt.Errorf("a trace ID has 16 bytes, not %d", len(s.TraceID))
	}
	if len(s.SpanID) != 8 {
		return nil, fmt.Errorf("a span ID has 8 bytes, not %d", len(s.SpanID))
	}
	if len(s.ParentSpanID) != 8 && len(s.ParentSpanID) != 0 {
		return nil, fmt.Errorf("a parent span ID has 8 bytes, not %d", len(s.ParentSpanID))
	}
	switch {
	case allZero(s.TraceID):
		return nil, errors.New("a trace ID cannot be all zero")
	case allZero(s.SpanID):
		return nil, errors.New("a span ID cannot be all zero")
	case len(s.ParentSpanID) > 0 && allZero(s.ParentSpanID):
		return nil, errors.New("a parent span ID cannot be all zero, the first span of a trace has none")
	}
	start, err := unixNano("StartTime", s.StartTime)
	if err != nil {
		return nil, err
	}
	end, err := unixNano("EndTime", s.EndTime)
	if err != nil {
		return nil, err
	}
	resource, err := newResource(s.Resource)
	if err != nil {
		return nil, err
	}
	attributes, err := newAttributes(s.Attributes)
	if err != nil {
		return nil, err
	}
	kind := s.Kind
	if kind == tracepb.Span_SPAN_KIND_UNSPECIFIED {
		kind = tracepb.Span_SPAN_KIND_INTERNAL
	}
	if tracepb.Span_SpanKind_name[int32(kind)] == "" {
		return nil, fmt.Errorf("there is no span kind %d", kind)
	}
	if tracepb.Status_StatusCode_name[int32(s.StatusCode)] == "" {
		return nil, fmt.Errorf("there is no status code %d", s.StatusCode)
	}
	return NewRecord(&tracepb.ResourceSpans{
		Resource: resource,
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			Name: s.Name, TraceId: s.TraceID, SpanId: s.SpanID, ParentSpanId: s.ParentSpanID, Kind: kind,
			StartTimeUnixNano: start, EndTimeUnixNano: end, Attributes: attributes,
			Status: &tracepb.Status{Code: s.StatusCode, Message: s.StatusMessage},
		}}}},
	})
}

// Flow is one network conversation in one direction. The comments in
// proto/blitz/flow/v1/flow.proto say more about each field.
type Flow struct {
	// Time is when the record was made. Required.
	Time time.Time
	// StartTime is the time of the first packet. Required.
	StartTime time.Time
	// EndTime is the time of the last packet. Required.
	EndTime time.Time

	// SrcIP and the other addresses are text, such as "10.0.0.1" or "2001:db8::1",
	// or empty when unknown.
	SrcIP, DstIP, NextHop, ExporterIP string
	// SrcPort and DstPort are 0 for a protocol without ports. For ICMP, DstPort is
	// type * 256 + code.
	SrcPort, DstPort uint16
	// Protocol is the IP protocol number, such as 6 for TCP.
	Protocol uint8
	// TOS is the IP type-of-service byte.
	TOS uint8
	// TCPFlags has every flag seen, combined with OR.
	TCPFlags uint8
	// InputIface and OutputIface are SNMP interface indexes.
	InputIface, OutputIface uint32
	// Packets and Bytes are totals of the flow.
	Packets, Bytes uint64
	// SrcAS and DstAS are autonomous system numbers.
	SrcAS, DstAS uint32
	// SrcMask and DstMask are prefix lengths, up to 128.
	SrcMask, DstMask uint8
	// SamplingRate says that the device samples 1 in this many packets, or 0.
	SamplingRate uint32
	// ExporterBootTime is when the device at ExporterIP last booted. NetFlow v5/v9 and
	// sFlow count their times from it. Zero means unknown, which counts from the launch
	// of Blitz.
	ExporterBootTime time.Time

	// Attributes describe the record.
	Attributes Attributes
	// Resource is where it comes from. It has at least host.name and
	// telemetry.source.
	Resource Attributes
}

// Record returns the record.
func (f Flow) Record() (*Record, error) {
	if f.SrcMask > 128 || f.DstMask > 128 {
		return nil, fmt.Errorf("a prefix length is at most 128, not %d", max(f.SrcMask, f.DstMask))
	}
	message := &flowv1.FlowRecord{
		SrcPort: uint32(f.SrcPort), DstPort: uint32(f.DstPort),
		Protocol: uint32(f.Protocol), Tos: uint32(f.TOS), TcpFlags: uint32(f.TCPFlags),
		InputIface: f.InputIface, OutputIface: f.OutputIface, Packets: f.Packets, Bytes: f.Bytes,
		SrcAs: f.SrcAS, DstAs: f.DstAS, SrcMask: uint32(f.SrcMask), DstMask: uint32(f.DstMask), SamplingRate: f.SamplingRate,
	}
	for _, field := range []struct {
		name string
		from time.Time
		to   **timestamppb.Timestamp
	}{
		{"Time", f.Time, &message.Timestamp},
		{"StartTime", f.StartTime, &message.StartTime},
		{"EndTime", f.EndTime, &message.EndTime},
		{"ExporterBootTime", f.ExporterBootTime, &message.ExporterBootTime},
	} {
		if field.name == "ExporterBootTime" && field.from.IsZero() {
			continue // the one that is optional
		}
		if _, err := unixNano(field.name, field.from); err != nil {
			return nil, err
		}
		*field.to = timestamppb.New(field.from)
	}
	for _, field := range []struct {
		name, from string
		to         *[]byte
	}{
		{"SrcIP", f.SrcIP, &message.SrcIp},
		{"DstIP", f.DstIP, &message.DstIp},
		{"NextHop", f.NextHop, &message.NextHop},
		{"ExporterIP", f.ExporterIP, &message.ExporterIp},
	} {
		if field.from == "" {
			continue
		}
		address, err := netip.ParseAddr(field.from)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", field.name, err)
		}
		*field.to = address.AsSlice()
	}
	if err := checkResource(f.Resource); err != nil {
		return nil, err
	}
	var err error
	if message.Attributes, err = newFlowAttributes(f.Attributes); err != nil {
		return nil, err
	}
	if message.Resource, err = newFlowAttributes(f.Resource); err != nil {
		return nil, err
	}
	return NewRecord(message)
}

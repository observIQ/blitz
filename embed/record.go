package embed

import (
	"net"
	"time"
)

// LogRecord represents a single log entry.
type LogRecord struct {
	// Message is the raw log message.
	Message string

	// ParseFunc is an optional function that some outputs use to parse
	// the message into a map[string]any structure.
	ParseFunc func(message string) (map[string]any, error)

	// Metadata is the metadata for a log record.
	Metadata LogRecordMetadata
}

// LogRecordMetadata is the metadata for a log record.
//
// Resource and Attributes describe the entity emitting the record and
// the per-record dimensions, following OpenTelemetry semantics:
//
//   - Resource identifies the source (host, process, module). Per-record
//     Resource entries take precedence over `embed.Host.Resource` on key
//     conflict; `embed.Host.Resource` provides host-process-wide ambient
//     values that no individual generator should hardcode (deployment
//     ID, environment name, etc.). Config.Wire adds them.
//   - Attributes are key-value pairs the generator knows about this
//     specific record. Values are `any` to accommodate strings, ints,
//     bools, slices, and other JSON-compatible types.
//
// Both maps may be nil (treated as empty by consumers). Generators
// SHOULD populate at minimum `host.name` and `telemetry.source` (the
// module identifier — `apache`, `fix`, `wel`, etc.) in Resource, plus
// any format / version / module-specific dimensions the generator
// internally knows.
type LogRecordMetadata struct {
	Timestamp  time.Time
	Severity   string
	Attributes map[string]any
	Resource   map[string]any
	// SyslogFramed marks a Message that is already a syslog line, with the
	// device's own timestamp and hostname header. A syslog output sends it
	// as written, adding only a PRI when it has none.
	SyslogFramed bool
	// SplunkSourceType is the sourcetype that Splunk deployments use for
	// Message, empty when there is no established one. Of the built-in
	// outputs, only HEC sends it.
	SplunkSourceType string
}

// MetricType represents the type of a metric data point.
type MetricType string

const (
	// MetricTypeGauge is a point-in-time value that can rise or fall.
	MetricTypeGauge MetricType = "gauge"
	// MetricTypeSum is a non-monotonic sum (OTel Sum monotonic=false; Prometheus gauge).
	MetricTypeSum MetricType = "sum"
	// MetricTypeCounter is a monotonic cumulative count (OTel Sum monotonic=true; Prometheus counter, _total).
	MetricTypeCounter MetricType = "counter"
	// MetricTypeHistogram is a bucketed distribution (Prometheus _bucket/_sum/_count).
	MetricTypeHistogram MetricType = "histogram"
)

// MetricPoint represents a single metric data point.
type MetricPoint struct {
	// Name is the metric name.
	Name string
	// Description is the metric description.
	Description string
	// Unit is the metric unit.
	Unit string
	// Type is the metric type (gauge, sum, counter, histogram).
	Type MetricType
	// IntValue is the integer value for gauge/sum/counter metrics.
	// Mutually exclusive with DoubleValue.
	IntValue *int64
	// DoubleValue is the floating-point value for gauge/sum/counter metrics.
	// Mutually exclusive with IntValue.
	DoubleValue *float64

	// HistogramCount is the total count of observations.
	HistogramCount uint64
	// HistogramSum is the sum of all observations.
	HistogramSum float64
	// HistogramMin is the minimum observed value.
	HistogramMin float64
	// HistogramMax is the maximum observed value.
	HistogramMax float64
	// HistogramBucketBounds are the explicit bucket boundaries.
	HistogramBucketBounds []float64
	// HistogramBucketCounts are the counts for each bucket: one more than there are
	// bounds, for what is above the last one. A histogram may also have neither.
	HistogramBucketCounts []uint64

	// Metadata carries timestamp, per-record Attributes, and Resource.
	// See MetricPointMetadata for the conventions.
	Metadata MetricPointMetadata
}

// MetricPointMetadata is the metadata for a metric data point. See
// LogRecordMetadata's doc comment for the Resource/Attributes semantics
// (host.name, telemetry.source, per-record dimensions, etc.) — they
// apply identically here.
//
// Attribute values are typed as map[string]string (rather than
// map[string]any used for logs and spans) to match the OpenTelemetry
// metric-attribute typing convention.
type MetricPointMetadata struct {
	Timestamp time.Time
	// StartTime is when the counting of a sum, counter or histogram began. Zero
	// means it is not known.
	StartTime  time.Time `json:",omitzero"`
	Attributes map[string]string
	Resource   map[string]any
}

// SpanKind represents the kind of a trace span.
type SpanKind string

const (
	// SpanKindInternal represents an internal span.
	SpanKindInternal SpanKind = "internal"
	// SpanKindServer represents a server span.
	SpanKindServer SpanKind = "server"
	// SpanKindClient represents a client span.
	SpanKindClient SpanKind = "client"
	// SpanKindProducer represents a producer span.
	SpanKindProducer SpanKind = "producer"
	// SpanKindConsumer represents a consumer span.
	SpanKindConsumer SpanKind = "consumer"
)

// Span represents a single trace span.
type Span struct {
	// TraceID is the trace identifier.
	TraceID string
	// SpanID is the span identifier.
	SpanID string
	// ParentSpanID is the parent span identifier (empty for root spans).
	ParentSpanID string
	// Name is the span name.
	Name string
	// Kind is the span kind.
	Kind SpanKind
	// StartTime is the start time of the span.
	StartTime time.Time
	// EndTime is the end time of the span.
	EndTime time.Time
	// StatusCode is the span status code (0=Unset, 1=Ok, 2=Error).
	StatusCode int
	// StatusMessage is the span status message.
	StatusMessage string

	// Metadata carries per-record Attributes and Resource. See
	// SpanMetadata for the conventions.
	Metadata SpanMetadata
}

// SpanMetadata is the metadata for a trace span. See LogRecordMetadata's
// doc comment for Resource/Attributes semantics (host.name,
// telemetry.source, per-record dimensions, etc.) — they apply
// identically here.
//
// Attribute values are typed as map[string]any to match the
// OpenTelemetry span-attribute typing convention (strings, ints, bools,
// arrays).
type SpanMetadata struct {
	Attributes map[string]any
	Resource   map[string]any
}

// FlowRecord represents a single network flow record — one observed
// conversation identified by the classic 5-tuple, plus the byte/packet
// counters and routing dimensions the NetFlow/IPFIX/sFlow wire encoders
// carry. It is blitz's fourth signal type, alongside LogRecord,
// MetricPoint, and Span.
//
// Addresses are net.IP so a single record serves both IPv4 and IPv6
// encoders. StartTime/EndTime are the flow's first/last packet times;
// encoders that use switch-relative timestamps (NetFlow v5/v9) derive
// them against a boot time the encoder owns.
type FlowRecord struct {
	// SrcIP, DstIP are the flow endpoints.
	SrcIP, DstIP net.IP
	// SrcPort, DstPort are the transport ports. ICMP follows the NetFlow v5
	// convention: SrcPort 0 and DstPort ICMP type*256+code, which each encoder
	// maps to its protocol's ICMP field. Other port-less protocols carry 0.
	SrcPort, DstPort uint16
	// Protocol is the IP protocol number (6 TCP, 17 UDP, 1 ICMP, ...).
	Protocol uint8
	// TOS is the IP type-of-service / DSCP byte.
	TOS uint8
	// TCPFlags is the cumulative OR of TCP flags across the flow.
	TCPFlags uint8

	// NextHop is the IP of the next-hop router (may be nil).
	NextHop net.IP
	// InputIface, OutputIface are SNMP ifIndex values.
	InputIface, OutputIface uint32

	// Packets, Bytes are the flow's packet and byte counts.
	Packets, Bytes uint64

	// StartTime, EndTime are the first and last packet timestamps.
	StartTime, EndTime time.Time

	// SrcAS, DstAS are the source/destination autonomous-system numbers.
	SrcAS, DstAS uint32
	// SrcMask, DstMask are the source/destination prefix lengths.
	SrcMask, DstMask uint8

	// ExporterIP is the address of the device that exported the flow (the
	// router or firewall a collector sees as the sampler); nil when unknown.
	ExporterIP net.IP
	// ExporterBootTime is when that device last booted. NetFlow v5/v9 and sFlow count
	// their times from it. Zero means unknown: then they count from the launch of
	// Blitz, or from when the encoder was told that the device had booted.
	ExporterBootTime time.Time

	// SamplingRate is the 1-in-N packet sampling rate every encoder reports
	// (v5 header, v9/IPFIX sampling options, sFlow per sample); 0 = unsampled.
	SamplingRate uint32

	// Metadata carries timestamp, per-record Attributes, and Resource for
	// the OTel/log representation. See LogRecordMetadata for conventions.
	Metadata FlowRecordMetadata
}

// FlowRecordMetadata is the metadata for a flow record. See
// LogRecordMetadata's doc comment for Resource/Attributes semantics.
type FlowRecordMetadata struct {
	Timestamp  time.Time
	Attributes map[string]any
	Resource   map[string]any
}

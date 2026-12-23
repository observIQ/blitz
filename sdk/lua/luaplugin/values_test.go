package luaplugin_test

import (
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/recordwire"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/observiq/blitz/sdk/lua/luaplugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	_ "google.golang.org/protobuf/types/known/wrapperspb" // for a message with a float
)

// Each record of Lua is the same as the one of the Go SDK.
func TestRecords(t *testing.T) {
	at := time.Unix(0, 1705311000000000001)
	const times = `time_unix_nano = blitz.integer("1705311000000000001"), start_time_unix_nano = blitz.integer("1705311000000000000"), `
	const common = `attributes = {n = 1}, resource = resource`
	resource := blitzplugin.Attributes{"host.name": "h", "telemetry.source": "t"}
	attributes := blitzplugin.Attributes{"n": 1}
	low, high := 0.25, 2.0
	trace, span, parent := []byte("0123456789abcdef"), []byte("\x00\xff345678"), []byte("abcdefgh")
	for source, want := range map[string]interface {
		Record() (*blitzplugin.Record, error)
	}{
		`log_record{time_unix_nano = blitz.integer("1705311000000000001"), body = {user = "x"}, original = "raw",
		  severity_text = "WARN", severity_number = 13, syslog_framed = true, ` + common + `}`: blitzplugin.LogRecord{
			Time: at, Body: map[string]any{"user": "x"}, Original: "raw", SeverityText: "WARN", SeverityNumber: 13, SyslogFramed: true,
			Attributes: attributes, Resource: resource},
		`log_record{time_unix_nano = 0, body = "", severity_number = "SEVERITY_NUMBER_INFO", resource = resource}`: blitzplugin.LogRecord{
			Time: time.Unix(0, 0), Body: "", SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_INFO, Resource: resource},
		`gauge{name = "g", value = 1.5, unit = "By", description = "d", time_unix_nano = 5, ` + common + `}`: blitzplugin.Gauge{
			Name: "g", Value: 1.5, Unit: "By", Description: "d", Time: time.Unix(0, 5), Attributes: attributes, Resource: resource},
		`gauge{name = "g", value = blitz.double(2), time_unix_nano = 5, resource = resource}`: blitzplugin.Gauge{
			Name: "g", Value: 2.0, Time: time.Unix(0, 5), Resource: resource},
		`counter{name = "c", value = 2, unit = "1", description = "d", ` + times + common + `}`: blitzplugin.Counter{
			Name: "c", Value: 2, Unit: "1", Description: "d", Time: at, StartTime: at.Add(-1), Attributes: attributes, Resource: resource},
		`counter{name = "c", value = blitz.integer("9223372036854775807"), monotonic = false, time_unix_nano = 5, resource = resource}`: blitzplugin.Counter{
			Name: "c", Value: int64(math.MaxInt64), CanFall: true, Time: time.Unix(0, 5), Resource: resource},
		`counter{name = "c", value = 2, monotonic = true, time_unix_nano = 5, resource = resource}`: blitzplugin.Counter{
			Name: "c", Value: 2, Time: time.Unix(0, 5), Resource: resource},
		`histogram{name = "h", bounds = {0.5, 1}, bucket_counts = {1, 0, blitz.integer("9007199254740993")}, total = 7.5, minimum = 0.25,
		  maximum = 2, unit = "s",
		  description = "d", ` + times + common + `}`: blitzplugin.Histogram{
			Name: "h", Bounds: []float64{0.5, 1}, BucketCounts: []uint64{1, 0, 9007199254740993}, Sum: 7.5, Min: &low, Max: &high, Unit: "s", Description: "d",
			Time: at, StartTime: at.Add(-1), Attributes: attributes, Resource: resource},
		`span{name = "s", trace_id = "0123456789abcdef", span_id = "\0\255345678", parent_span_id = "abcdefgh", kind = "SPAN_KIND_SERVER",
		  start_time_unix_nano = blitz.integer("1705311000000000000"), end_time_unix_nano = blitz.integer("1705311000000000001"),
		  status_code = 2, status_message = "bad", ` + common + `}`: blitzplugin.Span{
			Name: "s", TraceID: trace, SpanID: span, ParentSpanID: parent, Kind: tracepb.Span_SPAN_KIND_SERVER,
			StartTime: at.Add(-1), EndTime: at, StatusCode: tracepb.Status_STATUS_CODE_ERROR, StatusMessage: "bad",
			Attributes: attributes, Resource: resource},
		`flow{src_ip = "10.0.0.1", dst_ip = "2001:db8::1", next_hop = "10.0.0.2", exporter_ip = "10.0.0.3", src_port = 65535, dst_port = 443,
		  protocol = 6, tos = 1, tcp_flags = 255, input_iface = 4294967295, output_iface = 2, packets = 3,
		  bytes = blitz.integer("18446744073709551615"), src_as = 4, dst_as = 5, src_mask = 24, dst_mask = 128, sampling_rate = 6,
		  exporter_boot_time_unix_nano = 8, end_time_unix_nano = 7, ` + times + common + `}`: blitzplugin.Flow{
			SrcIP: "10.0.0.1", DstIP: "2001:db8::1", NextHop: "10.0.0.2", ExporterIP: "10.0.0.3", SrcPort: 65535, DstPort: 443,
			Protocol: 6, TOS: 1, TCPFlags: 255, InputIface: math.MaxUint32, OutputIface: 2, Packets: 3, Bytes: math.MaxUint64,
			SrcAS: 4, DstAS: 5, SrcMask: 24, DstMask: 128, SamplingRate: 6, ExporterBootTime: time.Unix(0, 8),
			Time: at, StartTime: at.Add(-1), EndTime: time.Unix(0, 7), Attributes: attributes, Resource: resource},
		`histogram{name = "h", bounds = {}, bucket_counts = {0}, total = 0, time_unix_nano = 5, resource = resource}`: blitzplugin.Histogram{
			Name: "h", BucketCounts: []uint64{0}, Time: time.Unix(0, 5), Resource: resource},
	} {
		host := start(t, producer("return blitz."+source))
		require.NoError(t, host.Initialize(nil))
		records, err := host.Produce(0)
		require.NoError(t, err, source)
		record, err := want.Record()
		require.NoError(t, err)
		assertSame(t, []*blitzplugin.Record{record}, records, source)
	}
}

// TestBlitzReadsEveryKindOfRecord sends each through the code with which Blitz itself
// reads it. Blitz drops a record that it cannot read, so a gap here shows nowhere else. Set
// every field that Blitz needs, and add new kinds.
func TestBlitzReadsEveryKindOfRecord(t *testing.T) {
	host := start(t, producer(`
  local function at(fields) fields.time_unix_nano = 5 fields.resource = resource return fields end
  local function lasts(fields) fields.start_time_unix_nano = 1 fields.end_time_unix_nano = 2 return fields end
  return {
    line("badge 7"),
    blitz.gauge(at{name = "battery", value = 0.5}),
    blitz.counter(at{name = "alarms", value = 3}),
    blitz.histogram(at{name = "latency", bounds = {1, 5}, bucket_counts = {1, 2, 1}, total = 14, minimum = 0.5, maximum = 7.5}),
    blitz.histogram(at{name = "latency", bounds = {1}, bucket_counts = {0, 0}, total = 0}),
    blitz.span(lasts{name = "open", trace_id = ("t"):rep(16), span_id = ("s"):rep(8), resource = resource}),
    blitz.flow(lasts(at{src_ip = "192.0.2.1", dst_ip = "2001:db8::1", packets = 10})),
  }`))
	require.NoError(t, host.Initialize(nil))
	records, err := host.Produce(0)
	require.NoError(t, err)
	require.Len(t, records, 7)

	log, err := recordwire.DecodeLog(records[0])
	require.NoError(t, err)
	assert.Equal(t, "badge 7", log.Message)
	var metrics []embed.MetricPoint
	for _, record := range records[1:5] {
		metric, err := recordwire.DecodeMetric(record)
		require.NoError(t, err)
		metrics = append(metrics, metric)
	}
	assert.Equal(t, 0.5, *metrics[0].DoubleValue)
	assert.EqualValues(t, 3, *metrics[1].IntValue)
	assert.Equal(t, []any{uint64(4), 14.0, 0.5, 7.5},
		[]any{metrics[2].HistogramCount, metrics[2].HistogramSum, metrics[2].HistogramMin, metrics[2].HistogramMax})
	assert.Zero(t, metrics[3].HistogramCount)
	span, err := recordwire.DecodeSpan(records[5])
	require.NoError(t, err)
	assert.Equal(t, "open", span.Name)
	flow, err := recordwire.DecodeFlow(records[6])
	require.NoError(t, err)
	assert.EqualValues(t, 10, flow.Packets)
	assert.Zero(t, flow.ExporterBootTime, "unknown")
}

func TestWrongRecords(t *testing.T) {
	for source, want := range map[string]string{
		`log_record{}`: "body: it is not set",
		`log_record{body = "a", resource = resource}`:                                                                                                 "time_unix_nano: it is not set",
		`log_record{body = "a", time_unix_nano = 1}`:                                                                                                  "resource: it is not set",
		`log_record{body = "a", time_unix_nano = 1, resource = {}}`:                                                                                   "the resource has no host.name and no telemetry.source",
		`log_record{body = "a", time_unix_nano = 1, resource = resource, host = "x"}`:                                                                 `there is no field "host"`,
		`log_record{"a", body = "a", time_unix_nano = 1, resource = resource}`:                                                                        `there is no field "1"`,
		`log_record{body = "a", time_unix_nano = -1, resource = resource}`:                                                                            "Time has to be from 1970",
		`log_record{body = "a", time_unix_nano = 1705311000000000000, resource = resource}`:                                                           "time_unix_nano: 1.705311e+18 is beyond 2^53, so it may have been rounded: use blitz.integer",
		`log_record{body = "a", time_unix_nano = blitz.integer("18446744073709551615"), resource = resource}`:                                         "too large for a signed 64-bit integer",
		`log_record{body = "\255", time_unix_nano = 1, resource = resource}`:                                                                          "invalid UTF-8",
		`log_record{body = "a", time_unix_nano = "1", resource = resource}`:                                                                           `time_unix_nano: "1" is not a whole number`,
		`log_record{body = "a", time_unix_nano = 1, resource = "x"}`:                                                                                  `resource: "x" is not a table`,
		`log_record{body = "a", time_unix_nano = 1, resource = {"x"}}`:                                                                                `resource: the key "1" is not text`,
		`log_record{body = "a", time_unix_nano = 1, resource = resource, severity_text = 1}`:                                                          "severity_text: 1 is not text",
		`log_record{body = "a", time_unix_nano = 1, resource = resource, syslog_framed = 1}`:                                                          "syslog_framed: 1 is not true or false",
		`log_record{body = "a", time_unix_nano = 1, resource = resource, severity_number = "INFO"}`:                                                   `severity_number: "INFO" is not a SeverityNumber`,
		`log_record{body = "a", time_unix_nano = 1, resource = resource, severity_number = 1e10}`:                                                     "too large for a signed 32-bit integer",
		`log_record{body = print, time_unix_nano = 1, resource = resource}`:                                                                           "body: a function cannot be a value",
		`log_record{body = {1, x = 2}, time_unix_nano = 1, resource = resource}`:                                                                      `body: the table is not a list: it has the key "x" after 1 items`,
		`log_record{body = {1, nil, 3}, time_unix_nano = 1, resource = resource}`:                                                                     `body: the table is not a list: it has the key "3" after 1 items`,
		`log_record{body = {x = 1, [true] = 2}, time_unix_nano = 1, resource = resource}`:                                                             `not `,
		`log_record{body = {a = {b = print}}, time_unix_nano = 1, resource = resource}`:                                                               `body: "a": "b": a function cannot be a value`,
		`log_record{body = 1e300, time_unix_nano = 1, resource = resource}`:                                                                           "use blitz.integer, or blitz.double",
		`log_record{body = blitz.integer("9223372036854775808"), time_unix_nano = 1, resource = resource}`:                                            "body: 9223372036854775808 is too large",
		`gauge{name = "g", value = "1", time_unix_nano = 1, resource = resource}`:                                                                     "the value of a metric has to be",
		`histogram{name = "h", bounds = {1}, bucket_counts = {1}, total = 1, time_unix_nano = 1, resource = resource}`:                                "1 bounds need 2 bucket counts, not 1",
		`histogram{name = "h", bounds = {1}, bucket_counts = {1, -1}, total = 1, time_unix_nano = 1, resource = resource}`:                            "bucket_counts: -1 is not from 0 to 2^64 - 1",
		`histogram{name = "h", bounds = {0/0}, bucket_counts = {0, 0}, total = 0, time_unix_nano = 1, resource = resource}`:                           "the bounds have to rise",
		`histogram{name = "h", bounds = {1/0}, bucket_counts = {0, 0}, total = 0, time_unix_nano = 1, resource = resource}`:                           "finite",
		`histogram{name = "h", bounds = 1, bucket_counts = {1, 1}, total = 1, time_unix_nano = 1, resource = resource}`:                               "bounds: 1 is not a table",
		`histogram{name = "h", bounds = {}, bucket_counts = {1}, total = "x", time_unix_nano = 1, resource = resource}`:                               `total: "x" is not a Lua number`,
		`histogram{name = "h", bounds = {}, bucket_counts = {1}, total = 1, time_unix_nano = 1, resource = resource}`:                                 "a histogram with observations needs a minimum and a maximum",
		`histogram{name = "h", bounds = {}, bucket_counts = {1}, total = 1, minimum = 1, time_unix_nano = 1, resource = resource}`:                    "a histogram with observations needs a minimum and a maximum",
		`histogram{name = "h", bounds = {}, bucket_counts = {1}, total = 1, minimum = "x", maximum = 1, time_unix_nano = 1, resource = resource}`:     `minimum: "x" is not a Lua number`,
		`histogram{name = "h", bounds = {}, bucket_counts = {1}, total = 1, minimum = 2, maximum = 1, time_unix_nano = 1, resource = resource}`:       "the minimum cannot be 2 when the maximum is 1",
		`flow{src_ip = "x", dst_ip = "", time_unix_nano = 1, start_time_unix_nano = 1, end_time_unix_nano = 1, resource = resource}`:                  "SrcIP:",
		`flow{src_ip = "", dst_ip = "", src_port = 65536, time_unix_nano = 1, start_time_unix_nano = 1, end_time_unix_nano = 1, resource = resource}`: "src_port: 65536 is not from 0 to 2^16 - 1",
		`span{name = "s", trace_id = "short", span_id = "12345678", start_time_unix_nano = 1, end_time_unix_nano = 1, resource = resource}`:           "a trace ID has 16 bytes, not 5",
		`span{name = "s", trace_id = ("\0"):rep(16), span_id = "12345678", start_time_unix_nano = 1, end_time_unix_nano = 1, resource = resource}`:    "a trace ID cannot be all zero",
		`record("type.googleapis.com/acme.Pump", {})`:                                                                                                 `does not know the type "type.googleapis.com/acme.Pump"`,
		`record(blitz.LOGS, 5)`:                                     "a table or text expected",
		`record(blitz.LOGS, {x = 1})`:                               `ResourceLogs has no field "x"`,
		`unpack(blitz.double(2))`:                                   "2 is not a record",
		`unpack(blitz.bytes("x"))`:                                  `bytes "x" is not a record`,
		`unpack(blitz.Claim.add("value.x"))`:                        "the claim on value.x is not a record",
		`unpack(blitz.contribution{})`:                              "a contribution is not a record",
		`unpack(("x"):rep(50))`:                                     `the text "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"... is not a record`,
		`unpack(5)`:                                                 "5 is not a record",
		`unpack(blitz.record("type.googleapis.com/acme.Pump", ""))`: "does not know the type",
		`unpack(blitz.record(blitz.LOGS, "\255"))`:                  "the record cannot be read",
		`record(blitz.LOGS, "").payload`:                            `a record has no field "payload"`,
	} {
		assert.Contains(t, failure(t, "return blitz."+source), want, source)
	}
	assert.Contains(t, failure(t, "local loop = {} loop[1] = loop; line(loop)"), "nested more than 32 deep")
	assert.Contains(t, failure(t, "local loop = {} loop.x = loop; line(loop)"), "nested more than 32 deep")
}

func TestValues(t *testing.T) {
	assert.Equal(t, []any{"t", true, int64(5), 0.5, 5.0, int64(-1 << 53), int64(1<<53 + 1), math.Inf(1)}, values(t, `
  return {line("t"), line(true), line(5), line(0.5), line(blitz.double(5)), line(-2^53), line(blitz.integer("9007199254740993")),
    line(1 / 0)}`))
	host := start(t, producer(`return line{blitz.bytes("\0\255"), {}, {a = {1, "b"}}, self.environment.networks[2]}`))
	require.NoError(t, host.Initialize(nil))
	records, err := host.Produce(0)
	require.NoError(t, err)
	want, err := blitzplugin.LogRecord{Time: time.Unix(0, 1), Resource: blitzplugin.Attributes{"host.name": "h", "telemetry.source": "t"},
		Body: []any{[]byte{0, 255}, []any{}, map[string]any{"a": []any{1, "b"}}, map[string]any{
			"id": "net-02", "name": "Workstations", "cidr": "198.51.100.0/24", "gateway": "198.51.100.1", "vlan": 20, "zone": "trust",
			"dhcp_enabled": false, "dns_servers": []any{}, "ipv6_cidr": ""}}}.Record()
	require.NoError(t, err)
	assertSame(t, []*blitzplugin.Record{want}, records)
}

// A script may fill a list from the end.
func TestListInAnyOrder(t *testing.T) {
	assert.Equal(t, []any{"a", "b", "c"}, values(t, `
  local list = {} list[3] = line("c") list[2] = line("b") list[1] = line("a")
  return list`))
}

// A message goes to a table and back without a change.
func TestMessages(t *testing.T) {
	message := &metricspb.ResourceMetrics{
		Resource: &resourcepb.Resource{DroppedAttributesCount: math.MaxUint32},
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
			{Name: "e", Data: &metricspb.Metric_ExponentialHistogram{ExponentialHistogram: &metricspb.ExponentialHistogram{
				AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
				DataPoints: []*metricspb.ExponentialHistogramDataPoint{{
					Scale: -3, Count: math.MaxUint64, ZeroThreshold: 0.25, Flags: 1,
					Positive:  &metricspb.ExponentialHistogramDataPoint_Buckets{Offset: math.MinInt32, BucketCounts: []uint64{1, math.MaxUint64}},
					Exemplars: []*metricspb.Exemplar{{SpanId: []byte{0, 255}, Value: &metricspb.Exemplar_AsInt{AsInt: math.MinInt64}}},
				}},
			}}},
			{Name: "s", Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{IsMonotonic: true, AggregationTemporality: 77}}},
		}}},
	}
	plugin, err := luaplugin.Load("test.lua", []byte(`
return {name = "x", translates = {{blitz.METRICS, blitz.LOGS}, {blitz.LOGS, blitz.METRICS}}, translate = function(self, batch)
  local metrics = blitz.unpack(batch.records[1])
  assert(metrics.scope_metrics[1].metrics[1].gauge == nil)
  for _, metric in ipairs(metrics.scope_metrics[1].metrics) do assert(metric.name ~= "") end
  return blitz.record(blitz.METRICS, metrics)
end}`), luaplugin.Options{})
	require.NoError(t, err)
	record, err := blitzplugin.NewRecord(message)
	require.NoError(t, err)
	var got []*blitzplugin.Record
	require.NoError(t, plugin.Translator.Translate(t.Context(), &blitzplugin.Batch{Records: []*blitzplugin.Record{record}},
		func(record *blitzplugin.Record, err error) error {
			got = append(got, record)
			return err
		}))
	require.Len(t, got, 1)
	back, err := blitzplugin.Unpack[*metricspb.ResourceMetrics](got[0])
	require.NoError(t, err)
	assertSame(t, []*metricspb.ResourceMetrics{message}, []*metricspb.ResourceMetrics{back})

	// Types that no message of telemetry has.
	assert.Equal(t, []any{"abcde", int64(5), 1.5}, values(t, `
  local s = blitz.unpack(blitz.record(blitz.type_url("google.protobuf.Struct"),
    {fields = {b = {number_value = 1.5}, d = {}, e = {}, a = {string_value = "x"}, c = {}}}))
  local names = {}
  for name in pairs(s.fields) do names[#names + 1] = name end
  return {line(table.concat(names)), line(#names), line(s.fields.b.number_value)}`))
	assert.Equal(t, []any{1.5, int64(2)}, values(t, `
  local function float(value)
    return line(blitz.unpack(blitz.record(blitz.type_url("google.protobuf.FloatValue"), {value = value})).value)
  end
  return {float(1.5), float(blitz.double(2))}`))
	for source, want := range map[string]string{
		`{fields = 1}`:                                       "fields: 1 is not a table",
		`{fields = {[1] = {}}}`:                              "fields: 1 does not fit, it has to be string",
		`{fields = {a = 1}}`:                                 "fields: 1 is not a table",
		`{fields = {a = {bool_value = 1}}}`:                  "fields: bool_value: 1 does not fit, it has to be bool",
		`{fields = {a = {list_value = {values = {a = 1}}}}}`: "the table is not a list",
		`(function() local m = blitz.unpack(line("a")) m[nil] = 1 end)()`: "index",
		`{[1] = 1}`: `Struct has no field "1"`,
	} {
		assert.Contains(t, failure(t, `blitz.record(blitz.type_url("google.protobuf.Struct"), `+source+`)`), want, source)
	}
	assert.Contains(t, failure(t, `
  local loop = {} loop.struct_value = {fields = {a = loop}}
  blitz.record(blitz.type_url("google.protobuf.Value"), loop)`), "nested more than 32 deep")
}

// A script can take a field out of a message, whether or not it has looked at the message.
func TestFieldsTakenOutOfAMessage(t *testing.T) {
	for name, change := range map[string]string{
		"first":        `m.packets = nil`,
		"after a read": `local _ = m.bytes m.packets = nil`,
		"twice":        `m.packets = 5 m.packets = nil`,
		"rawset":       `rawset(m, "packets", nil)`,
	} {
		assert.Equal(t, []any{"nil", "nil", "9", "nil"}, values(t, `
  local flow = blitz.flow{src_ip = "", dst_ip = "", packets = 7, bytes = 9, time_unix_nano = 1, start_time_unix_nano = 1,
    end_time_unix_nano = 1, resource = resource}
  local m = blitz.unpack(flow)
  `+change+`
  local before = m.packets
  local again = blitz.unpack(blitz.record(blitz.FLOWS, m))
  local inner = blitz.unpack(blitz.log_record{body = "a", severity_text = "WARN", time_unix_nano = 1, resource = resource})
  inner.scope_logs[1].log_records[1].severity_text = nil
  local text = blitz.unpack(blitz.record(blitz.LOGS, inner)).scope_logs[1].log_records[1].severity_text
  return {line(tostring(before)), line(again.packets == 0 and "nil" or "7"), line(tostring(again.bytes)), line(text == "" and "nil" or text)}`), name)
	}
	assert.Equal(t, []any{int64(7), int64(8)}, values(t, `
  local function flow() return blitz.unpack(blitz.flow{src_ip = "", dst_ip = "", packets = 7, time_unix_nano = 1,
    start_time_unix_nano = 1, end_time_unix_nano = 1, resource = resource}) end
  local set = flow() set.packets = 8
  return {line(rawget(flow(), "packets")), line(blitz.unpack(blitz.record(blitz.FLOWS, set)).packets)}`))
}

// What a message has no use for, such as a number as the name of a field, is the same
// before and after the first look at a field.
func TestAMessageIsNotAList(t *testing.T) {
	for access, want := range map[string]string{
		`m[1]`:                       `test.lua:N: FlowRecord has no field "1"`,
		`m[2]`:                       `test.lua:N: FlowRecord has no field "2"`,
		`#m`:                         "0",
		`select("#", unpack(m))`:     "0",
		`table.getn(m)`:              "0",
		`table.maxn(m)`:              "0",
		`table.concat(m)`:            "",
		`table.remove(m)`:            "nil",
		`table.insert(m, 1) or m[1]`: "1",
		`(function() local n = 0 for _ in ipairs(m) do n = n + 1 end return n end)()`: "0",
		`(function() table.remove(m, 1) return m.packets end)()`:                      "7",
		`(function() table.sort(m) return m.packets end)()`:                           "7",
		`getmetatable(m)`:     "false",
		`setmetatable(m, {})`: "test.lua:N: cannot change a protected metatable",
	} {
		got := values(t, `
  local function message() return blitz.unpack(blitz.flow{src_ip = "", dst_ip = "", packets = 7, time_unix_nano = 1,
    start_time_unix_nano = 1, end_time_unix_nano = 1, resource = resource}) end
  local function use(m)
    local _, result = pcall(function() return `+access+` end)
    return (tostring(result):gsub(":%d+:", ":N:"))
  end
  local read = message()
  assert(read.packets == 7)
  return {line(use(message())), line(use(read))}`)
		assert.Equal(t, []any{want, want}, got, access)
	}
}

func TestIntegers(t *testing.T) {
	assert.Equal(t, []any{
		"1705311000000000005", "1705311000000000000", int64(2), "3410622000000000000", int64(1705311000), int64(5), "-9007199254740993",
		int64(-2), int64(1), true, true, false, true, "n=9007199254740993!", "1.590071992547409932", "90071992547409939007199254740993", int64(3), 1.7053110e18, "9007199254740994",
		"18446744073709551615", "-9223372036854775808", int64(math.MinInt64),
	}, values(t, `
  local time = tick.time_unix_nano
  local big = blitz.integer("9007199254740993")
  assert(time == blitz.integer("1705311000000000000") and type(time) == "userdata")
  return {
    line(tostring(time + 5)), line(tostring(5 + time - 5)), line(time + 2 - time), line(tostring(time * 2)),
    line(time / 1000000000), line((time + 5) % 1000), line(tostring(-big)),
    line(-big / blitz.integer("9007199254740992")), line(big % 2),
    line(blitz.integer("9007199254740994") > big),
    line(big <= big), line(big < big), line(big ~= time), line("n=" .. big .. "!"), line(1.5 .. big .. 2), line(big .. big), line(blitz.integer(3)),
    line(blitz.double(tonumber(time))), line(tostring(big + 1)),
    line(tostring(blitz.integer("18446744073709551615"))), line(tostring(blitz.integer("-9223372036854775808"))),
    line(blitz.integer("-9223372036854775808")),
  }`))
	for source, want := range map[string]string{
		`tick.time_unix_nano + 0.5`:                 "0.5 is not a whole number",
		`tick.time_unix_nano + 1e18`:                "1e+18 is beyond 2^53, so it may have been rounded: use blitz.integer",
		`tick.time_unix_nano * tick.time_unix_nano`: "does not fit in 64 bits",
		`-blitz.integer("18446744073709551615")`:    "does not fit in 64 bits",
		`tick.time_unix_nano / 0`:                   "division by zero",
		`tick.time_unix_nano < 5`:                   "attempt to compare",
		`blitz.integer("1.5")`:                      `"1.5" is not a whole number`,
		`blitz.integer("18446744073709551616")`:     "does not fit in 64 bits",
		`blitz.integer(1.5)`:                        "1.5 is not a whole number",
		`blitz.integer(1/0)`:                        "+Inf is not a whole number",
		`blitz.integer({})`:                         "a table is not a whole number",
		`blitz.double("x")`:                         `"x" is not a number`,
	} {
		assert.Contains(t, failure(t, "return "+source), want, source)
	}
	assert.Equal(t, []any{9007199254740992.0}, values(t, `return line(blitz.double(blitz.integer("9007199254740993")))`))
}

// The way of the guide to compare a value that may be large with a small number. Rounding
// changes the answer only from 2^53 on.
func TestCompareWithASmallNumber(t *testing.T) {
	assert.Equal(t, []any{true, false, false, true, true, true, false}, values(t, `
  local time, big, limit = tick.time_unix_nano, blitz.integer("9007199254740993"), 2^53
  assert(type(time) == "userdata" and type(tick.index) == "number")
  return {
    line(tonumber(time) > 5), line(tonumber(time) <= 5), line(tonumber(tick.index) > 5), line(tonumber(6) > 5),
    line(tonumber(big) > limit - 1), line(tonumber(-big) < 1 - limit), line(tonumber(big) > limit),
  }`))
	assert.Contains(t, failure(t, "return line(tick.time_unix_nano - 5 > 0)"), "attempt to compare")
}

// With an operand of a wrong type, a large integer fails where a Lua number does. So a
// missing variable does not end up as text in a record.
func TestIntegersWithWrongOperands(t *testing.T) {
	assert.Equal(t, []any{"ok"}, values(t, `
  local big = blitz.integer("9007199254740993")
  local operators = {
    [".."] = function(x, y) return x .. y end, ["+"] = function(x, y) return x + y end, ["-"] = function(x, y) return x - y end,
    ["*"] = function(x, y) return x * y end, ["/"] = function(x, y) return x / y end, ["%"] = function(x, y) return x % y end,
    ["<"] = function(x, y) return x < y end, ["<="] = function(x, y) return x <= y end,
  }
  local wrong = {["nil"] = function() end, boolean = function() return true end, table = function() return {} end,
    ["function"] = function() return print end, double = function() return blitz.double(5) end, bytes = function() return blitz.bytes("a") end,
    claim = function() return blitz.Claim.add("a") end, failure = function() return blitz.ConfigError("a") end, random = function() return tick.random end}
  for operator, apply in pairs(operators) do
    for name, value in pairs(wrong) do
      for _, number in ipairs{5, big} do
        for _, pair in ipairs{{x = number, y = value()}, {x = value(), y = number}} do
          local ok, message = pcall(apply, pair.x, pair.y)
          assert(not ok, string.format("%s %s %s gives %s", tostring(pair.x), operator, tostring(pair.y), tostring(message)))
          if operator == ".." then
            local want = string.format("cannot perform concat operation between %s and %s", type(pair.x), type(pair.y))
            assert(string.find(message, want, 1, true), message)
          end
        end
      end
      assert(big ~= value() and value() ~= big, name)
    end
  end
  return {line("ok")}`))
}

// Lua would round or misread these without a word.
func TestLiterals(t *testing.T) {
	const rounded = `a Lua number cannot hold %s: use blitz.integer("9007199254740993")`
	for source, want := range map[string]string{
		"\nreturn 9007199254740993":                                  fmt.Sprintf(rounded, "9007199254740993"),
		"\nlocal t = {a = {1, 9007199254740993}}":                    fmt.Sprintf(rounded, "9007199254740993"),
		"\nif x then f(function() return -9007199254740993 end) end": fmt.Sprintf(rounded, "9007199254740993"),
		"\nfor i = 1, 0x20000000000001 do end":                       fmt.Sprintf(rounded, "0x20000000000001"),
		"\nreturn 9007199254740993.0":                                fmt.Sprintf(rounded, "9007199254740993.0"),
		"\nreturn 9.007199254740993e15":                              fmt.Sprintf(rounded, "9.007199254740993e15"),
		"\nreturn 9007199254740993E+0":                               fmt.Sprintf(rounded, "9007199254740993E+0"),
		"\nreturn 0x7fffffffffffffff":                                `a Lua number cannot hold 0x7fffffffffffffff: use blitz.integer("9223372036854775807")`,
		"\nreturn 100000000000000000000001":                          `a Lua number cannot hold 100000000000000000000001`,
		"\nreturn 0x8000000000000000":                                `the runner cannot read the number 0x8000000000000000: use blitz.integer("9223372036854775808")`,
		"\nreturn 0XFFFFFFFFFFFFFFFF":                                `the runner cannot read the number 0XFFFFFFFFFFFFFFFF: use blitz.integer("18446744073709551615")`,
		"\nreturn 0x10000000000000000":                               `the runner cannot read the number 0x10000000000000000`,
		"\nreturn 1e400":                                             `the runner cannot read the number 1e400`,
		"\nreturn 1e + 2":                                            `the runner cannot read the number 1e`,
		"\nreturn 0010":                                              `leading zeros make another number of 10: write it without them`,
	} {
		_, err := luaplugin.Load("test.lua", []byte(source), luaplugin.Options{})
		assert.EqualError(t, err, "test.lua:2: "+want, source)
	}
	// Those with a point or an exponent that are beyond 64 bits stand for the nearest double.
	assert.Equal(t, []any{"x"}, values(t, `
    local fine = {9007199254740992, 9007199254740994, 1e30, 1.7976931348623157e308, 0.1, 1e-400, 18446744073709551616, 0x4000000000000000}
    for i, value in ipairs(fine) do assert(value == value, i) end
    assert(0xff == 255 and 0XFF == 255 and 010 == 10 and 08 == 8 and 0009 == 9 and 0010.5 == 10.5 and 0010e1 == 100 and 1e3 == 1000 and .5 == 1 / 2 and 3. == 3)
    return line("x")`))
}

// Values that a double cannot hold, on their way into the script and out again.
func TestLargeNumbersArrive(t *testing.T) {
	host := start(t, producer(`
  assert(self.seed == blitz.integer("-9223372036854775807"))
  return {line(self.seed), line(tostring(tick.index)), line(tostring(tick.time_unix_nano)), line(tick.random:below(1000))}`))
	host.Seed = math.MinInt64 + 1
	require.NoError(t, host.Initialize(nil))
	index := uint64(1<<53 + 1)
	// The host counts the seconds up to the tick in nanoseconds, which overflows here.
	// What comes out is a time in 2170 that a double cannot hold.
	at := plugintest.Epoch.Add(time.Duration(index) * time.Second).UnixNano() // #nosec G115 -- the same as in the host
	require.NotEqual(t, at, int64(float64(at)))
	records, err := host.Produce(index)
	require.NoError(t, err)
	got := bodies(t, records)
	assert.Equal(t, int64(math.MinInt64+1), got[0])
	assert.Equal(t, "9007199254740993", got[1])
	assert.Equal(t, strconv.FormatInt(at, 10), got[2])
	assert.Equal(t, int64(blitzplugin.DeriveRandom(math.MinInt64+1, index).Below(1000)), got[3]) // #nosec G115 -- small
}

// The table in the contract, which the SDKs of all languages are tested with.
func TestRandomValuesInTheContract(t *testing.T) {
	contract, err := os.ReadFile("../../../docs/plugin-interface.md")
	require.NoError(t, err)
	rows := regexp.MustCompile("(?m)^\\| `(Random\\S.*?)` \\| `(.+?)` \\|$").FindAllStringSubmatch(string(contract), -1)
	require.Len(t, rows, 6)
	for _, row := range rows {
		expression := regexp.MustCompile(`-?\d{17,}`).ReplaceAllString(row[1], `blitz.integer("$0")`)
		expression = regexp.MustCompile(`\.(uint64|below|random|bytes)\(`).ReplaceAllString("blitz."+expression, ":$1(")
		want := strings.Trim(row[2], "'")
		if hexed, ok := strings.CutSuffix(expression, ".hex()"); ok {
			got := values(t, "return line(blitz.bytes("+hexed+"))")
			assert.Equal(t, want, hex.EncodeToString(got[0].(interface{ GetBytesValue() []byte }).GetBytesValue()), row[1])
			continue
		}
		format := "%s"
		if strings.Contains(want, ".") {
			format = "%.17g"
		}
		got := values(t, `return line(string.format("`+format+`", tostring(`+expression+`)))`)
		if format == "%s" {
			assert.Equal(t, want, got[0], row[1])
			continue
		}
		assert.Contains(t, got[0], strings.TrimRight(want, "0")[:16], row[1])
	}
}

func TestRandom(t *testing.T) {
	r := blitzplugin.DeriveRandom(1, 0)                                                                                    // The seed of plugintest and tick 0.
	want := []any{int64(r.Below(10)), r.Float64(), blitzplugin.Choice(r, []string{"a", "b", "c"}), int64(len(r.Bytes(3)))} // #nosec G115 -- small
	assert.Equal(t, want, values(t, `
  return {line(tick.random:below(10)), line(tick.random:random()), line(tick.random:choice{"a", "b", "c"}), line(#tick.random:bytes(3))}`))
	for source, want := range map[string]string{
		`tick.random.random()`:          "with a colon",
		`tick.random.random(line("a"))`: "a random generator expected",
		`tick.random:below(0)`:          "there is no number below 0",
		`tick.random:below(-1)`:         "-1 is not from 0 to 2^64 - 1",
		`tick.random:choice({})`:        "there is nothing to choose from",
		`tick.random:bytes(1048577)`:    "1048577 bytes are more than 1048576",
		`tick.random:bytes(-1)`:         "-1 is not from 0",
		`blitz.Random(0.5)`:             "0.5 is not a whole number",
		`blitz.Random.derive("x")`:      `"x" is not a whole number`,
		`blitz.Random.derive(1, "x")`:   `"x" is not a whole number`,
		`blitz.Random.new(1)`:           `blitz.Random has no field "new"`,
	} {
		assert.Contains(t, failure(t, "return "+source), want, source)
	}
}

func TestFormatTime(t *testing.T) {
	at := time.Date(2024, time.March, 5, 15, 4, 7, 123456789, time.UTC)
	assert.Equal(t, []any{"Tue Tuesday Mar March 05  5 123456 2024-03-05 15 03 065 03 04 PM 07 15:04:07 24 2024 % x"},
		values(t, `return line(blitz.format_time(blitz.integer("`+strconv.FormatInt(at.UnixNano(), 10)+`"), "%a %A %b %B %d %e %f %F %H %I %j %m %M %p %S %T %y %Y %% x"))`))
	assert.Contains(t, failure(t, `blitz.format_time(0, "%Q")`), `has %Q, which is not known`)
	assert.Contains(t, failure(t, `blitz.format_time(0, "x%")`), "ends with a single %")
	assert.Contains(t, failure(t, `blitz.format_time(0.5, "x")`), "0.5 is not a whole number")
}

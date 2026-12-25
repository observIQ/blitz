package pluginv1_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/observiq/blitz/embed"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	flowv1 "github.com/observiq/blitz/proto/blitz/flow/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// reaches reports whether a message of type from can hold one of type to, at
// any depth. An Any does not count, since the schema cannot say what is in it.
func reaches(from protoreflect.MessageDescriptor, to protoreflect.FullName, seen map[protoreflect.FullName]bool) bool {
	if from.FullName() == to {
		return true
	}
	if seen[from.FullName()] {
		return false
	}
	seen[from.FullName()] = true
	for i := range from.Fields().Len() {
		if m := from.Fields().Get(i).Message(); m != nil && reaches(m, to, seen) {
			return true
		}
	}
	return false
}

func TestOnlyLifecycleCallsCarryTheEnvironment(t *testing.T) {
	environment := (&environmentv1.Environment{}).ProtoReflect().Descriptor().FullName()
	carriers := map[protoreflect.Name]bool{
		"Contribute":          true,
		"Initialize":          true,
		"OnEnvironmentChange": true,
	}
	methods := pluginv1.File_blitz_plugin_v1_plugin_proto.Services().ByName("PluginService").Methods()
	require.Equal(t, 8, methods.Len())
	for i := range methods.Len() {
		m := methods.Get(i)
		assert.Equal(t, carriers[m.Name()], reaches(m.Input(), environment, map[protoreflect.FullName]bool{}), m.Name())
	}
}

// Plugin authors in other languages generate code from these files, so they
// must need nothing beyond this repository and what protobuf toolchains ship.
func TestSchemaImportsAreSelfContained(t *testing.T) {
	for _, file := range []protoreflect.FileDescriptor{
		pluginv1.File_blitz_plugin_v1_plugin_proto,
		flowv1.File_blitz_flow_v1_flow_proto,
	} {
		for i := range file.Imports().Len() {
			path := file.Imports().Get(i).Path()
			assert.True(t, strings.HasPrefix(path, "blitz/") || strings.HasPrefix(path, "google/protobuf/"), "%s imports %s", file.Path(), path)
		}
	}
}

// flowRecordFields and the tables below say where each field of a native record
// travels, relative to the payload message. docs/plugin-interface.md has the
// same mapping in prose.
var flowRecordFields = map[string]string{
	"SrcIP": "src_ip", "DstIP": "dst_ip",
	"SrcPort": "src_port", "DstPort": "dst_port",
	"Protocol": "protocol", "TOS": "tos", "TCPFlags": "tcp_flags",
	"NextHop": "next_hop", "InputIface": "input_iface", "OutputIface": "output_iface",
	"Packets": "packets", "Bytes": "bytes",
	"StartTime": "start_time", "EndTime": "end_time",
	"SrcAS": "src_as", "DstAS": "dst_as", "SrcMask": "src_mask", "DstMask": "dst_mask",
	"ExporterIP": "exporter_ip", "SamplingRate": "sampling_rate", "ExporterBootTime": "exporter_boot_time",
	"Metadata.Timestamp": "timestamp", "Metadata.Attributes": "attributes", "Metadata.Resource": "resource",
}

const (
	logRecord = "scope_logs.log_records."
	metric    = "scope_metrics.metrics."
	number    = metric + "gauge.data_points."
	histogram = metric + "histogram.data_points."
	span      = "scope_spans.spans."
)

var logRecordFields = map[string]string{
	"Message": logRecord + "body",
	// The parsed form is the body, and Message the log.record.original attribute.
	"ParseFunc":           logRecord + "body",
	"Metadata.Timestamp":  logRecord + "time_unix_nano",
	"Metadata.Severity":   logRecord + "severity_text",
	"Metadata.Attributes": logRecord + "attributes",
	"Metadata.Resource":   "resource.attributes",
	// The blitz.log.syslog_framed attribute.
	"Metadata.SyslogFramed": logRecord + "attributes",
	// The com.splunk.sourcetype attribute.
	"Metadata.SplunkSourceType": logRecord + "attributes",
}

var metricPointFields = map[string]string{
	"Name": metric + "name", "Description": metric + "description", "Unit": metric + "unit",
	// Which of gauge, sum and histogram is set, and whether a sum is monotonic.
	"Type":     metric + "sum.is_monotonic",
	"IntValue": number + "as_int", "DoubleValue": number + "as_double",
	"HistogramCount": histogram + "count", "HistogramSum": histogram + "sum",
	"HistogramMin": histogram + "min", "HistogramMax": histogram + "max",
	"HistogramBucketBounds": histogram + "explicit_bounds",
	"HistogramBucketCounts": histogram + "bucket_counts",
	"Metadata.Timestamp":    number + "time_unix_nano",
	// A gauge has none.
	"Metadata.StartTime":  metric + "sum.data_points.start_time_unix_nano",
	"Metadata.Attributes": number + "attributes",
	"Metadata.Resource":   "resource.attributes",
}

var spanFields = map[string]string{
	"TraceID": span + "trace_id", "SpanID": span + "span_id", "ParentSpanID": span + "parent_span_id",
	"Name": span + "name", "Kind": span + "kind",
	"StartTime": span + "start_time_unix_nano", "EndTime": span + "end_time_unix_nano",
	"StatusCode": span + "status.code", "StatusMessage": span + "status.message",
	"Metadata.Attributes": span + "attributes", "Metadata.Resource": "resource.attributes",
}

// TestEveryNativeFieldHasAPlace fails when a native record gains a field, until
// the contract says where that field travels.
func TestEveryNativeFieldHasAPlace(t *testing.T) {
	tests := []struct {
		native  any
		payload proto.Message
		places  map[string]string
		typeURL string
	}{
		{embed.LogRecord{}, &logspb.ResourceLogs{}, logRecordFields, logsURL},
		{embed.MetricPoint{}, &metricspb.ResourceMetrics{}, metricPointFields, metricsURL},
		{embed.Span{}, &tracepb.ResourceSpans{}, spanFields, spansURL},
		{embed.FlowRecord{}, &flowv1.FlowRecord{}, flowRecordFields, flowsURL},
	}
	for _, tt := range tests {
		goType := reflect.TypeOf(tt.native)
		t.Run(goType.Name(), func(t *testing.T) {
			var fields []string
			for i := range goType.NumField() {
				f := goType.Field(i)
				if f.Name != "Metadata" {
					fields = append(fields, f.Name)
					continue
				}
				for j := range f.Type.NumField() {
					fields = append(fields, "Metadata."+f.Type.Field(j).Name)
				}
			}
			var placed []string
			for field, path := range tt.places {
				placed = append(placed, field)
				assertPathExists(t, tt.payload.ProtoReflect().Descriptor(), path)
			}
			assert.ElementsMatch(t, fields, placed)
			assert.Equal(t, tt.typeURL, pack(t, tt.payload).GetPayload().GetTypeUrl())
		})
	}
}

func assertPathExists(t *testing.T, message protoreflect.MessageDescriptor, path string) {
	t.Helper()
	for _, name := range strings.Split(path, ".") {
		if !assert.NotNil(t, message, "%s goes through a field that is no message", path) {
			return
		}
		field := message.Fields().ByName(protoreflect.Name(name))
		if !assert.NotNil(t, field, "%s: %s has no field %s", path, message.FullName(), name) {
			return
		}
		message = field.Message()
	}
}

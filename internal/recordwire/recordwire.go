// Package recordwire converts telemetry records between the native types of
// package embed and the payloads that plugins send and receive. "Native signals"
// in docs/plugin-interface.md is the contract it keeps.
//
// Encoding takes whatever a generator can put into a record. Decoding refuses
// what the native type cannot hold, since the outputs trust the records they get.
package recordwire

import (
	"fmt"
	"math"
	"time"

	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

// The type URLs of the native signals.
const (
	// LogsURL is the type URL of a log record.
	LogsURL = "type.googleapis.com/opentelemetry.proto.logs.v1.ResourceLogs"
	// MetricsURL is the type URL of a metric data point.
	MetricsURL = "type.googleapis.com/opentelemetry.proto.metrics.v1.ResourceMetrics"
	// TracesURL is the type URL of a span.
	TracesURL = "type.googleapis.com/opentelemetry.proto.trace.v1.ResourceSpans"
	// FlowsURL is the type URL of a network flow.
	FlowsURL = "type.googleapis.com/blitz.flow.v1.FlowRecord"
)

// pack makes a record of m. It gives the same bytes for the same message.
func pack(typeURL string, m proto.Message) (*pluginv1.Record, error) {
	value, err := proto.MarshalOptions{Deterministic: true}.Marshal(m)
	if err != nil { // Safety net: only text that is not UTF-8 fails, and none gets here.
		return nil, fmt.Errorf("encode %s: %w", typeURL, err)
	}
	return &pluginv1.Record{Payload: &anypb.Any{TypeUrl: typeURL, Value: value}}, nil
}

// unpack reads the payload of rec into m.
func unpack(rec *pluginv1.Record, typeURL string, m proto.Message) error {
	if got := rec.GetPayload().GetTypeUrl(); got != typeURL {
		return fmt.Errorf("the record is of type %q, not %q", got, typeURL)
	}
	if err := proto.Unmarshal(rec.GetPayload().GetValue(), m); err != nil {
		return fmt.Errorf("the payload does not decode: %w", err)
	}
	return nil
}

// only returns the one item of a list. A record that holds another number of
// items could not be counted.
func only[T any](what string, items []T) (T, error) {
	if len(items) != 1 {
		var none T
		return none, fmt.Errorf("a record has to hold exactly one %s, and this one has %d", what, len(items))
	}
	return items[0], nil
}

// nanos returns t as OTLP has it, where 0 means that the time is not known.
func nanos(t time.Time) uint64 {
	if n := t.UnixNano(); !t.IsZero() && n > 0 {
		return uint64(n)
	}
	return 0
}

func fromNanos(n uint64) time.Time {
	if n == 0 || n > math.MaxInt64 { // No time.Time could turn the second one into nanoseconds again.
		return time.Time{}
	}
	return time.Unix(0, int64(n))
}

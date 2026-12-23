package recordwire

import (
	"bytes"
	"encoding/hex"
	"fmt"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/otlptext"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// Lengths of the IDs in bytes.
const (
	traceIDSize = 16
	spanIDSize  = 8
)

// spanKinds has the native name of each kind at its number.
var spanKinds = [...]embed.SpanKind{
	tracepb.Span_SPAN_KIND_UNSPECIFIED: "",
	tracepb.Span_SPAN_KIND_INTERNAL:    embed.SpanKindInternal,
	tracepb.Span_SPAN_KIND_SERVER:      embed.SpanKindServer,
	tracepb.Span_SPAN_KIND_CLIENT:      embed.SpanKindClient,
	tracepb.Span_SPAN_KIND_PRODUCER:    embed.SpanKindProducer,
	tracepb.Span_SPAN_KIND_CONSUMER:    embed.SpanKindConsumer,
}

// EncodeSpan converts a span. An unknown kind travels as unspecified.
func EncodeSpan(span embed.Span) (*pluginv1.Record, error) {
	traceID, err := encodeID("trace ID", span.TraceID, traceIDSize)
	if err != nil {
		return nil, err
	}
	spanID, err := encodeID("span ID", span.SpanID, spanIDSize)
	if err != nil {
		return nil, err
	}
	var parentID []byte
	if span.ParentSpanID != "" {
		if parentID, err = encodeID("parent span ID", span.ParentSpanID, spanIDSize); err != nil {
			return nil, err
		}
	}
	if err := checkStatus(span.StatusCode); err != nil {
		return nil, err
	}
	var kind tracepb.Span_SpanKind
	for number, name := range spanKinds {
		if name == span.Kind {
			kind = tracepb.Span_SpanKind(number) // #nosec G115 -- an index of the short table above
		}
	}
	return pack(TracesURL, &tracepb.ResourceSpans{
		Resource: encodeResource(span.Metadata.Resource),
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId:           traceID,
			SpanId:            spanID,
			ParentSpanId:      parentID,
			Name:              otlptext.Valid(span.Name),
			Kind:              kind,
			StartTimeUnixNano: nanos(span.StartTime),
			EndTimeUnixNano:   nanos(span.EndTime),
			Attributes:        encodeAttributes(span.Metadata.Attributes),
			Status: &tracepb.Status{
				Code:    tracepb.Status_StatusCode(span.StatusCode), // #nosec G115 -- checked above
				Message: otlptext.Valid(span.StatusMessage),
			},
		}}}},
	})
}

func encodeID(what, id string, size int) ([]byte, error) {
	b, err := hex.DecodeString(id)
	if err != nil || len(b) != size {
		return nil, fmt.Errorf("the %s %q is not %d hexadecimal digits", what, id, 2*size)
	}
	if allZero(b) {
		return nil, fmt.Errorf("the %s is all zero, which is not valid", what)
	}
	return b, nil
}

// allZero reports whether id is one that OTLP calls invalid.
func allZero(id []byte) bool { return bytes.Count(id, []byte{0}) == len(id) }

func checkStatus(code int) error {
	if _, ok := tracepb.Status_StatusCode_name[int32(code)]; !ok || code != int(int32(code)) { // #nosec G115 -- the second half checks it
		return fmt.Errorf("the span has the unknown status code %d", code)
	}
	return nil
}

// DecodeSpan converts a record of type TracesURL. It leaves out what a native
// span has no place for, such as links and events.
func DecodeSpan(rec *pluginv1.Record) (embed.Span, error) {
	var payload tracepb.ResourceSpans
	if err := unpack(rec, TracesURL, &payload); err != nil {
		return embed.Span{}, err
	}
	scope, err := only("scope", payload.GetScopeSpans())
	if err != nil {
		return embed.Span{}, err
	}
	span, err := only("span", scope.GetSpans())
	if err != nil {
		return embed.Span{}, err
	}
	for _, id := range []struct {
		field string
		value []byte
		size  int
	}{
		{"trace_id", span.GetTraceId(), traceIDSize},
		{"span_id", span.GetSpanId(), spanIDSize},
		{"parent_span_id", span.GetParentSpanId(), spanIDSize},
	} {
		if n := len(id.value); n != id.size && (n != 0 || id.field != "parent_span_id") {
			return embed.Span{}, fmt.Errorf("%s has %d bytes instead of %d", id.field, n, id.size)
		}
		if len(id.value) > 0 && allZero(id.value) {
			return embed.Span{}, fmt.Errorf("%s is all zero, which is not valid", id.field)
		}
	}
	if err := checkStatus(int(span.GetStatus().GetCode())); err != nil {
		return embed.Span{}, err
	}
	kind := int(span.GetKind())
	if kind < 0 || kind >= len(spanKinds) {
		return embed.Span{}, fmt.Errorf("the span has the unknown kind %d", kind)
	}
	return embed.Span{
		TraceID:       hex.EncodeToString(span.GetTraceId()),
		SpanID:        hex.EncodeToString(span.GetSpanId()),
		ParentSpanID:  hex.EncodeToString(span.GetParentSpanId()),
		Name:          span.GetName(),
		Kind:          spanKinds[kind],
		StartTime:     fromNanos(span.GetStartTimeUnixNano()),
		EndTime:       fromNanos(span.GetEndTimeUnixNano()),
		StatusCode:    int(span.GetStatus().GetCode()),
		StatusMessage: span.GetStatus().GetMessage(),
		Metadata: embed.SpanMetadata{
			Attributes: decodeAttributes(span.GetAttributes()),
			Resource:   decodeAttributes(payload.GetResource().GetAttributes()),
		},
	}, nil
}

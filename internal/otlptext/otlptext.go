// Package otlptext puts text into OTLP messages. Protobuf refuses a whole message
// over one string that is not UTF-8, and the text of a log can be in any encoding.
package otlptext

import (
	"strings"
	"unicode/utf8"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
)

// Value returns s as the value of a body or an attribute. Text that is not UTF-8
// becomes bytes_value, as the OpenTelemetry specification says in "Mapping
// Arbitrary Data to OTLP AnyValue".
func Value(s string) *commonpb.AnyValue {
	if !utf8.ValidString(s) {
		return Bytes([]byte(s))
	}
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}}
}

// Bytes returns b as a value.
func Bytes(b []byte) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_BytesValue{BytesValue: b}}
}

// Valid returns s for a field that holds only text, such as a name or a key. What
// is not UTF-8 in it becomes U+FFFD.
func Valid(s string) string { return strings.ToValidUTF8(s, "\uFFFD") }

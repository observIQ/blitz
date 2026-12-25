package recordwire

import (
	"maps"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/otlptext"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
)

// The attributes that carry what OTLP has no field for.
const (
	originalKey = "log.record.original"
	framedKey   = "blitz.log.syslog_framed"
	// The Splunk HEC exporter of the collector reads the sourcetype here too.
	sourceTypeKey = "com.splunk.sourcetype"
)

// EncodeLog converts a log record. It runs ParseFunc, and a line that does not
// parse travels as text.
func EncodeLog(rec embed.LogRecord) (*pluginv1.Record, error) {
	body, extra := otlptext.Value(rec.Message), map[string]any{}
	if rec.ParseFunc != nil {
		if parsed, err := rec.ParseFunc(rec.Message); err == nil {
			body = encodeValue(parsed)
			extra[originalKey] = rec.Message
		}
	}
	if rec.Metadata.SyslogFramed {
		extra[framedKey] = true
	}
	if rec.Metadata.SplunkSourceType != "" {
		extra[sourceTypeKey] = rec.Metadata.SplunkSourceType
	}
	attributes := rec.Metadata.Attributes
	if len(extra) > 0 {
		attributes = make(map[string]any, len(attributes)+len(extra)) // The other map is the generator's.
		maps.Copy(attributes, rec.Metadata.Attributes)
		maps.Copy(attributes, extra)
	}
	return pack(LogsURL, &logspb.ResourceLogs{
		Resource: encodeResource(rec.Metadata.Resource),
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			TimeUnixNano: nanos(rec.Metadata.Timestamp),
			SeverityText: otlptext.Valid(rec.Metadata.Severity),
			Body:         body,
			Attributes:   encodeAttributes(attributes),
		}}}},
	})
}

// DecodeLog converts a record of type LogsURL.
func DecodeLog(rec *pluginv1.Record) (embed.LogRecord, error) {
	var payload logspb.ResourceLogs
	if err := unpack(rec, LogsURL, &payload); err != nil {
		return embed.LogRecord{}, err
	}
	scope, err := only("scope", payload.GetScopeLogs())
	if err != nil {
		return embed.LogRecord{}, err
	}
	log, err := only("log record", scope.GetLogRecords())
	if err != nil {
		return embed.LogRecord{}, err
	}

	out := embed.LogRecord{Metadata: embed.LogRecordMetadata{
		Timestamp:  fromNanos(log.GetTimeUnixNano()),
		Severity:   log.GetSeverityText(),
		Attributes: decodeAttributes(log.GetAttributes()),
		Resource:   decodeAttributes(payload.GetResource().GetAttributes()),
	}}
	attributes := out.Metadata.Attributes
	if framed, ok := attributes[framedKey].(bool); ok {
		out.Metadata.SyslogFramed = framed
		delete(attributes, framedKey)
	}
	if sourceType, ok := attributes[sourceTypeKey].(string); ok {
		out.Metadata.SplunkSourceType = sourceType
		delete(attributes, sourceTypeKey)
	}

	body := decodeValue(log.GetBody())
	if line, ok := asLine(body); ok {
		out.Message = line
	} else {
		if parsed := log.GetBody().GetKvlistValue(); parsed != nil {
			// Converted anew each time, so that no output sees what another did to it.
			out.ParseFunc = func(string) (map[string]any, error) { return decodeMap(parsed.GetValues()), nil }
		}
		if line, ok := asLine(attributes[originalKey]); ok {
			out.Message = line
			delete(attributes, originalKey)
		} else if body != nil {
			out.Message = jsonText(body)
		}
	}
	if len(attributes) == 0 {
		out.Metadata.Attributes = nil
	}
	return out, nil
}

// asLine returns a value that is a line of text, in UTF-8 or not.
func asLine(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case []byte:
		return string(x), true
	}
	return "", false
}

func encodeResource(attributes map[string]any) *resourcepb.Resource {
	return &resourcepb.Resource{Attributes: encodeAttributes(attributes)}
}

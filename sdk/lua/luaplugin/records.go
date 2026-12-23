package luaplugin

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/observiq/blitz/sdk/go/blitzplugin"
	lua "github.com/yuin/gopher-lua"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/anypb"
)

// maxDepth is how deep tables may be nested in a record. A table that contains
// itself has no end.
const maxDepth = 32

var errTooDeep = fmt.Errorf("the tables are nested more than %d deep", maxDepth)

// double is a number that stays a float in a record, also when it is whole.
type double float64

func (d double) String() string { return lua.LNumber(d).String() }

// binary is text that becomes bytes in a record.
type binary string

func (b binary) String() string { return fmt.Sprintf("bytes %q", string(b)) }

// toAny converts a value for a record. The Go SDK takes it from there.
func (a *api) toAny(value lua.LValue, depth int) (any, error) {
	switch v := value.(type) {
	case lua.LString:
		return string(v), nil
	case lua.LBool:
		return bool(v), nil
	case lua.LNumber:
		if f := float64(v); f != math.Trunc(f) || math.IsInf(f, 0) {
			return f, nil
		}
		n, err := toInt64(v)
		if err != nil {
			err = fmt.Errorf("%w, or blitz.double", err)
		}
		return n, err
	case *lua.LUserData:
		switch v := v.Value.(type) {
		case integer:
			return toInt64Any(v)
		case double:
			return float64(v), nil
		case binary:
			return []byte(v), nil
		}
	case *lua.LTable:
		return a.tableToAny(v, depth+1)
	}
	return nil, fmt.Errorf("%s cannot be a value", describeValue(value))
}

func toInt64Any(n integer) (any, error) {
	if !n.IsInt64() {
		return nil, fmt.Errorf("%v is too large for a signed 64-bit integer", n)
	}
	return n.Int64(), nil
}

// tableToAny makes a map of a table whose keys are text, and a list of any other.
func (a *api) tableToAny(table *lua.LTable, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errTooDeep
	}
	a.fill(table)
	if key, _ := table.Next(lua.LNil); key.Type() == lua.LTString {
		return a.toAttributes(table, depth)
	}
	items, err := listItems(table)
	if err != nil {
		return nil, err
	}
	list := make([]any, len(items))
	for i, item := range items {
		if list[i], err = a.toAny(item, depth); err != nil {
			return nil, err
		}
	}
	return list, nil
}

func (a *api) toAttributes(table *lua.LTable, depth int) (blitzplugin.Attributes, error) {
	attributes := blitzplugin.Attributes{}
	err := eachField(table, func(key, value lua.LValue) error {
		name, ok := key.(lua.LString)
		if !ok {
			return fmt.Errorf("the key %q is not text", key.String())
		}
		converted, err := a.toAny(value, depth)
		if err != nil {
			return fmt.Errorf("%q: %w", string(name), err)
		}
		attributes[string(name)] = converted
		return nil
	})
	return attributes, err
}

// fields reads the named arguments of a function from a table. It keeps the first
// error, so that the caller has to look only once, with finish.
type fields struct {
	api   *api
	table *lua.LTable
	known map[string]bool
	err   error
}

func newFields(a *api, table *lua.LTable) *fields {
	a.fill(table)
	return &fields{api: a, table: table, known: map[string]bool{}}
}

func (f *fields) fail(name string, err error) {
	if err != nil && f.err == nil {
		f.err = fmt.Errorf("%s: %w", name, err)
	}
}

func (f *fields) get(name string) (value lua.LValue, isSet bool) {
	f.known[name] = true
	value = f.table.RawGetString(name)
	return value, value != lua.LNil
}

// read converts a field, or returns the zero value if it is not set.
func read[T any](f *fields, name string, convert func(lua.LValue) (T, error)) T {
	var converted T
	value, isSet := f.get(name)
	if !isSet {
		return converted
	}
	converted, err := convert(value)
	f.fail(name, err)
	return converted
}

func (f *fields) require(name string) {
	if _, isSet := f.get(name); !isSet {
		f.fail(name, errors.New("it is not set"))
	}
}

func (f *fields) text(name string) string { return read(f, name, toText) }

func (f *fields) flag(name string) bool { return read(f, name, toBool) }

func (f *fields) number(name string, bits int) uint64 {
	return read(f, name, func(value lua.LValue) (uint64, error) { return toUint(value, bits) })
}

func (f *fields) enum(name string, enum protoreflect.EnumDescriptor) protoreflect.EnumNumber {
	return read(f, name, func(value lua.LValue) (protoreflect.EnumNumber, error) { return toEnum(enum, value) })
}

// optional reads a number that is not 0 when it is not set.
func (f *fields) optional(name string) *float64 {
	return read(f, name, func(value lua.LValue) (*float64, error) {
		number, err := toDouble(value)
		return &number, err
	})
}

func (f *fields) time(name string) time.Time { return read(f, name, toTime) }

func (f *fields) value(name string) any {
	return read(f, name, func(value lua.LValue) (any, error) { return f.api.toAny(value, 0) })
}

func (f *fields) attributes(name string) blitzplugin.Attributes {
	return read(f, name, func(value lua.LValue) (blitzplugin.Attributes, error) {
		table, err := toTable(value)
		if err != nil {
			return nil, err
		}
		f.api.fill(table)
		return f.api.toAttributes(table, 0)
	})
}

func list[T any](f *fields, name string, convert func(lua.LValue) (T, error)) []T {
	return read(f, name, func(value lua.LValue) ([]T, error) { return toList(value, convert) })
}

// finish returns the first error. A field that nothing has asked for is one, since
// it is most likely a typing mistake.
func (f *fields) finish() error {
	if f.err != nil {
		return f.err
	}
	return eachField(f.table, func(key, _ lua.LValue) error {
		if name, ok := key.(lua.LString); !ok || !f.known[string(name)] {
			return fmt.Errorf("there is no field %q", key.String())
		}
		return nil
	})
}

func toText(value lua.LValue) (string, error) {
	if text, ok := value.(lua.LString); ok {
		return string(text), nil
	}
	return "", fmt.Errorf("%s is not text", describeValue(value))
}

func toBool(value lua.LValue) (bool, error) {
	if b, ok := value.(lua.LBool); ok {
		return bool(b), nil
	}
	return false, fmt.Errorf("%s is not true or false", describeValue(value))
}

func toTable(value lua.LValue) (*lua.LTable, error) {
	if table, ok := value.(*lua.LTable); ok {
		return table, nil
	}
	return nil, fmt.Errorf("%s is not a table", describeValue(value))
}

func toList[T any](value lua.LValue, convert func(lua.LValue) (T, error)) ([]T, error) {
	table, err := toTable(value)
	if err != nil {
		return nil, err
	}
	items, err := listItems(table)
	if err != nil {
		return nil, err
	}
	converted := make([]T, len(items))
	for i, item := range items {
		if converted[i], err = convert(item); err != nil {
			return nil, err
		}
	}
	return converted, nil
}

func toTime(value lua.LValue) (time.Time, error) {
	n, err := toInt64(value)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(0, n).UTC(), nil
}

// recorder is one of the record types of the Go SDK.
type recorder interface {
	Record() (*blitzplugin.Record, error)
}

// recordFunction returns a function for scripts that makes a record from a table.
func (a *api) recordFunction(read func(*fields) recorder, required ...string) lua.LGFunction {
	return func(L *lua.LState) int {
		f := newFields(a, L.CheckTable(1))
		for _, name := range required {
			f.require(name)
		}
		described := read(f)
		if err := f.finish(); err != nil {
			raise(L, err)
		}
		record, err := described.Record()
		if err != nil {
			raise(L, err)
		}
		L.Push(a.object(a.records, record))
		return 1
	}
}

func (a *api) recordFunctions() map[string]lua.LGFunction {
	return map[string]lua.LGFunction{
		"log_record": a.recordFunction(func(f *fields) recorder {
			return blitzplugin.LogRecord{
				Time:           f.time("time_unix_nano"),
				Body:           f.value("body"),
				Original:       f.text("original"),
				SeverityText:   f.text("severity_text"),
				SeverityNumber: logspb.SeverityNumber(f.enum("severity_number", logspb.SeverityNumber(0).Descriptor())),
				Attributes:     f.attributes("attributes"),
				Resource:       f.attributes("resource"),
				SyslogFramed:   f.flag("syslog_framed"),
			}
		}, "body", "time_unix_nano", "resource"),
		"gauge": a.recordFunction(func(f *fields) recorder {
			return blitzplugin.Gauge{
				Name: f.text("name"), Value: f.value("value"), Time: f.time("time_unix_nano"),
				Unit: f.text("unit"), Description: f.text("description"),
				Attributes: f.attributes("attributes"), Resource: f.attributes("resource"),
			}
		}, "name", "value", "time_unix_nano", "resource"),
		"counter": a.recordFunction(func(f *fields) recorder {
			_, isSet := f.get("monotonic")
			return blitzplugin.Counter{
				Name: f.text("name"), Value: f.value("value"), Time: f.time("time_unix_nano"),
				StartTime: f.time("start_time_unix_nano"), CanFall: isSet && !f.flag("monotonic"),
				Unit: f.text("unit"), Description: f.text("description"),
				Attributes: f.attributes("attributes"), Resource: f.attributes("resource"),
			}
		}, "name", "value", "time_unix_nano", "resource"),
		"histogram": a.recordFunction(func(f *fields) recorder {
			return blitzplugin.Histogram{
				Name: f.text("name"), Bounds: list(f, "bounds", toDouble),
				BucketCounts: list(f, "bucket_counts", func(value lua.LValue) (uint64, error) { return toUint(value, 64) }),
				Sum:          read(f, "total", toDouble), Min: f.optional("minimum"), Max: f.optional("maximum"),
				Time: f.time("time_unix_nano"), StartTime: f.time("start_time_unix_nano"),
				Unit: f.text("unit"), Description: f.text("description"),
				Attributes: f.attributes("attributes"), Resource: f.attributes("resource"),
			}
		}, "name", "bounds", "bucket_counts", "total", "time_unix_nano", "resource"),
		"span": a.recordFunction(func(f *fields) recorder {
			return blitzplugin.Span{
				Name: f.text("name"), TraceID: []byte(f.text("trace_id")), SpanID: []byte(f.text("span_id")),
				ParentSpanID: []byte(f.text("parent_span_id")),
				Kind:         tracepb.Span_SpanKind(f.enum("kind", tracepb.Span_SpanKind(0).Descriptor())),
				StartTime:    f.time("start_time_unix_nano"), EndTime: f.time("end_time_unix_nano"),
				StatusCode:    tracepb.Status_StatusCode(f.enum("status_code", tracepb.Status_StatusCode(0).Descriptor())),
				StatusMessage: f.text("status_message"),
				Attributes:    f.attributes("attributes"), Resource: f.attributes("resource"),
			}
		}, "name", "trace_id", "span_id", "start_time_unix_nano", "end_time_unix_nano", "resource"),
		"flow": a.recordFunction(func(f *fields) recorder {
			// #nosec G115 -- number checks that the value has no more bits than asked for
			return blitzplugin.Flow{
				Time: f.time("time_unix_nano"), StartTime: f.time("start_time_unix_nano"), EndTime: f.time("end_time_unix_nano"),
				SrcIP: f.text("src_ip"), DstIP: f.text("dst_ip"), NextHop: f.text("next_hop"), ExporterIP: f.text("exporter_ip"),
				SrcPort: uint16(f.number("src_port", 16)), DstPort: uint16(f.number("dst_port", 16)),
				Protocol: uint8(f.number("protocol", 8)), TOS: uint8(f.number("tos", 8)), TCPFlags: uint8(f.number("tcp_flags", 8)),
				InputIface: uint32(f.number("input_iface", 32)), OutputIface: uint32(f.number("output_iface", 32)),
				Packets: f.number("packets", 64), Bytes: f.number("bytes", 64),
				SrcAS: uint32(f.number("src_as", 32)), DstAS: uint32(f.number("dst_as", 32)),
				SrcMask: uint8(f.number("src_mask", 8)), DstMask: uint8(f.number("dst_mask", 8)),
				SamplingRate: uint32(f.number("sampling_rate", 32)), ExporterBootTime: f.time("exporter_boot_time_unix_nano"),
				Attributes: f.attributes("attributes"), Resource: f.attributes("resource"),
			}
		}, "src_ip", "dst_ip", "time_unix_nano", "start_time_unix_nano", "end_time_unix_nano", "resource"),
		"record": a.newRecord,
		"unpack": a.unpack,
	}
}

// newRecord is blitz.record. The value is a table for a type that the runner knows,
// or the encoded message as text for any type.
func (a *api) newRecord(L *lua.LState) int {
	url := L.CheckString(1)
	record := &blitzplugin.Record{Payload: &anypb.Any{TypeUrl: url}}
	switch value := L.CheckAny(2).(type) {
	case lua.LString:
		record.Payload.Value = []byte(value)
	case *lua.LTable:
		known, err := protoregistry.GlobalTypes.FindMessageByURL(url)
		if err != nil {
			L.RaiseError("the runner does not know the type %q, so its value has to be the encoded message", url)
		}
		message := known.New()
		if err = a.setMessage(message, value, 0); err == nil {
			record, err = blitzplugin.NewRecord(message.Interface())
		}
		if err != nil {
			raise(L, err)
		}
	default:
		L.ArgError(2, "a table or text expected")
	}
	L.Push(a.object(a.records, record))
	return 1
}

// unpack is blitz.unpack: the message in a record as a table.
func (a *api) unpack(L *lua.LState) int {
	record, err := toRecord(L.CheckAny(1))
	if err != nil {
		raise(L, err)
	}
	message, err := record.GetPayload().UnmarshalNew()
	switch {
	case errors.Is(err, protoregistry.NotFound):
		L.RaiseError("the runner does not know the type %q: record.value has the encoded message", record.GetPayload().GetTypeUrl())
	case err != nil:
		raise(L, fmt.Errorf("the record cannot be read: %w", err))
	}
	L.Push(a.messageTable(message.ProtoReflect()))
	return 1
}

func toRecord(value lua.LValue) (*blitzplugin.Record, error) {
	if object, ok := value.(*lua.LUserData); ok {
		if record, ok := object.Value.(*blitzplugin.Record); ok {
			return record, nil
		}
	}
	return nil, fmt.Errorf("%s is not a record", describeValue(value))
}

// toRecords reads what produce and translate return: a record, a list of them or
// nothing.
func toRecords(value lua.LValue) ([]*blitzplugin.Record, error) {
	switch value.(type) {
	case *lua.LNilType:
		return nil, nil
	case *lua.LTable:
		return toList(value, toRecord)
	}
	record, err := toRecord(value)
	return []*blitzplugin.Record{record}, err
}

package recordwire

import (
	"bytes"
	"encoding"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"

	"github.com/observiq/blitz/internal/otlptext"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
)

// plain reduces the value of an attribute to what the wire has: nil, string,
// bool, int64, float64, []byte, []string, []any and map[string]any. Whatever is
// none of these becomes text.
func plain(v any) any {
	switch x := v.(type) {
	case nil, string, bool, int64, float64, []byte, []string:
		return v
	case int:
		return int64(x)
	case []any:
		return list(len(x), func(i int) any { return plain(x[i]) })
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, e := range x {
			m[k] = plain(e)
		}
		return m
	}

	r := reflect.ValueOf(v)
	if r.Kind() == reflect.Pointer && r.IsNil() {
		return nil
	}
	switch x := v.(type) {
	case encoding.TextMarshaler:
		if b, err := x.MarshalText(); err == nil {
			return string(b)
		}
		return fmt.Sprint(v)
	case fmt.Stringer:
		return x.String()
	}
	switch r.Kind() {
	case reflect.Pointer:
		return plain(r.Elem().Interface())
	case reflect.String:
		return r.String()
	case reflect.Bool:
		return r.Bool()
	case reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int, reflect.Int64:
		return r.Int()
	case reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint, reflect.Uint64, reflect.Uintptr:
		if u := r.Uint(); u <= math.MaxInt64 {
			return int64(u)
		}
		return strconv.FormatUint(r.Uint(), 10)
	case reflect.Float32, reflect.Float64:
		return r.Float()
	case reflect.Slice, reflect.Array:
		return list(r.Len(), func(i int) any { return plain(r.Index(i).Interface()) })
	case reflect.Map:
		if r.Type().Key().Kind() == reflect.String {
			m := make(map[string]any, r.Len())
			for it := r.MapRange(); it.Next(); {
				m[it.Key().String()] = plain(it.Value().Interface())
			}
			return m
		}
	}
	return fmt.Sprint(v)
}

// list collects n plain values, as []string when all of them are text. The outputs
// handle that type best, and it is what the generators use.
func list(n int, at func(int) any) any {
	values := make([]any, n)
	texts := make([]string, 0, n)
	for i := range values {
		values[i] = at(i)
		if s, ok := values[i].(string); ok {
			texts = append(texts, s)
		}
	}
	if len(texts) == n {
		return texts
	}
	return values
}

func encodeValue(v any) *commonpb.AnyValue { return encodePlain(plain(v)) }

func encodePlain(v any) *commonpb.AnyValue {
	switch x := v.(type) {
	case string:
		return otlptext.Value(x)
	case bool:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: x}}
	case int64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: x}}
	case float64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: x}}
	case []byte:
		return otlptext.Bytes(x)
	case []string:
		return encodeList(x)
	case []any:
		return encodeList(x)
	case map[string]any:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{
			KvlistValue: &commonpb.KeyValueList{Values: encodeMap(x, encodePlain)},
		}}
	}
	return &commonpb.AnyValue{}
}

func encodeList[T any](values []T) *commonpb.AnyValue {
	list := &commonpb.ArrayValue{Values: make([]*commonpb.AnyValue, len(values))}
	for i, v := range values {
		list.Values[i] = encodePlain(v)
	}
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: list}}
}

func encodeAttributes[V any](m map[string]V) []*commonpb.KeyValue { return encodeMap(m, encodeValue) }

// encodeMap sorts by key, so that the same map gives the same bytes.
func encodeMap[V any](m map[string]V, encode func(any) *commonpb.AnyValue) []*commonpb.KeyValue {
	kvs := make([]*commonpb.KeyValue, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		kvs = append(kvs, &commonpb.KeyValue{Key: otlptext.Valid(k), Value: encode(m[k])})
	}
	return kvs
}

func decodeValue(v *commonpb.AnyValue) any {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return x.StringValue
	case *commonpb.AnyValue_BoolValue:
		return x.BoolValue
	case *commonpb.AnyValue_IntValue:
		return x.IntValue
	case *commonpb.AnyValue_DoubleValue:
		return x.DoubleValue
	case *commonpb.AnyValue_BytesValue:
		return x.BytesValue
	case *commonpb.AnyValue_ArrayValue:
		values := x.ArrayValue.GetValues()
		return list(len(values), func(i int) any { return decodeValue(values[i]) })
	case *commonpb.AnyValue_KvlistValue:
		return decodeMap(x.KvlistValue.GetValues())
	}
	return nil
}

func decodeMap(kvs []*commonpb.KeyValue) map[string]any {
	m := make(map[string]any, len(kvs))
	for _, kv := range kvs {
		m[kv.GetKey()] = decodeValue(kv.GetValue())
	}
	return m
}

// decodeAttributes returns nil for no attributes, as a generator leaves them.
func decodeAttributes(kvs []*commonpb.KeyValue) map[string]any {
	if len(kvs) == 0 {
		return nil
	}
	return decodeMap(kvs)
}

// jsonText writes a plain value as one line of JSON.
func jsonText(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(finite(v)); err != nil { // Safety net: every plain value has a JSON form.
		return fmt.Sprint(v)
	}
	return string(bytes.TrimSuffix(b.Bytes(), []byte("\n")))
}

// finite replaces the numbers JSON does not have by text, as protobuf's own JSON
// form does.
func finite(v any) any {
	switch x := v.(type) {
	case float64:
		switch {
		case math.IsNaN(x):
			return "NaN"
		case math.IsInf(x, 1):
			return "Infinity"
		case math.IsInf(x, -1):
			return "-Infinity"
		}
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = finite(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = finite(e)
		}
		return out
	}
	return v
}

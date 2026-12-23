package blitzplugin

import (
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	flowv1 "github.com/observiq/blitz/proto/blitz/flow/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
)

// unixNano converts a required time. OTLP has nanoseconds since 1970, and Go
// converts to them up to the year 2262.
func unixNano(field string, t time.Time) (uint64, error) {
	if t.IsZero() {
		return 0, fmt.Errorf("%s is not set", field)
	}
	if t.Before(time.Unix(0, 0)) || t.After(time.Unix(0, math.MaxInt64)) {
		return 0, fmt.Errorf("%s has to be from 1970 to 2262, not %v", field, t)
	}
	return uint64(t.UnixNano()), nil // #nosec G115 -- checked above
}

// unixNanos converts the times of a data point, whose start may be unknown.
func unixNanos(at, start time.Time) (atNano, startNano uint64, err error) {
	if atNano, err = unixNano("Time", at); err != nil || start.IsZero() {
		return atNano, 0, err
	}
	startNano, err = unixNano("StartTime", start)
	return atNano, startNano, err
}

func newMetric(from Attributes, metric *metricspb.Metric) (*Record, error) {
	resource, err := newResource(from)
	if err != nil {
		return nil, err
	}
	return NewRecord(&metricspb.ResourceMetrics{
		Resource:     resource,
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{metric}}},
	})
}

func newNumber(value any, at, start time.Time, named Attributes) (*metricspb.NumberDataPoint, error) {
	atNano, startNano, err := unixNanos(at, start)
	if err != nil {
		return nil, err
	}
	attributes, err := newAttributes(named)
	if err != nil {
		return nil, err
	}
	point := &metricspb.NumberDataPoint{TimeUnixNano: atNano, StartTimeUnixNano: startNano, Attributes: attributes}
	number, _ := newValue(value) // Without a number, the switch reports it.
	switch number := number.GetValue().(type) {
	case *commonpb.AnyValue_IntValue:
		point.Value = &metricspb.NumberDataPoint_AsInt{AsInt: number.IntValue}
	case *commonpb.AnyValue_DoubleValue:
		point.Value = &metricspb.NumberDataPoint_AsDouble{AsDouble: number.DoubleValue}
	default:
		return nil, fmt.Errorf("the value of a metric has to be an int64 or a float64, not %v of type %T", value, value)
	}
	return point, nil
}

// checkResource checks for what the contract asks of every resource.
func checkResource(resource Attributes) error {
	var missing []string
	for _, key := range []string{"host.name", "telemetry.source"} {
		// Whatever is no value has no text either.
		if value, _ := newValue(resource[key]); value.GetStringValue() == "" {
			missing = append(missing, "no "+key)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the resource has %s", strings.Join(missing, " and "))
	}
	return nil
}

func newResource(from Attributes) (*resourcepb.Resource, error) {
	if err := checkResource(from); err != nil {
		return nil, err
	}
	attributes, err := newAttributes(from)
	return &resourcepb.Resource{Attributes: attributes}, err
}

// newAttributes converts attributes, sorted because Go gives no order to a map.
func newAttributes(from Attributes) ([]*commonpb.KeyValue, error) {
	var attributes []*commonpb.KeyValue
	for _, key := range slices.Sorted(maps.Keys(from)) {
		value, err := newValue(from[key])
		if err != nil {
			return nil, fmt.Errorf("the attribute %q: %w", key, err)
		}
		attributes = append(attributes, &commonpb.KeyValue{Key: key, Value: value})
	}
	return attributes, nil
}

func newFlowAttributes(from Attributes) ([]*flowv1.Attribute, error) {
	converted, err := newAttributes(from)
	if err != nil {
		return nil, err
	}
	var attributes []*flowv1.Attribute
	for _, one := range converted {
		attribute := &flowv1.Attribute{Key: one.GetKey()}
		fits := true
		switch value := one.GetValue().GetValue().(type) {
		case *commonpb.AnyValue_StringValue:
			attribute.Value = &flowv1.Attribute_StringValue{StringValue: value.StringValue}
		case *commonpb.AnyValue_BoolValue:
			attribute.Value = &flowv1.Attribute_BoolValue{BoolValue: value.BoolValue}
		case *commonpb.AnyValue_IntValue:
			attribute.Value = &flowv1.Attribute_IntValue{IntValue: value.IntValue}
		case *commonpb.AnyValue_DoubleValue:
			attribute.Value = &flowv1.Attribute_DoubleValue{DoubleValue: value.DoubleValue}
		case *commonpb.AnyValue_ArrayValue:
			list := &flowv1.StringList{}
			for _, element := range value.ArrayValue.GetValues() {
				_, isText := element.GetValue().(*commonpb.AnyValue_StringValue)
				fits = fits && isText
				list.Values = append(list.Values, element.GetStringValue())
			}
			attribute.Value = &flowv1.Attribute_StringList{StringList: list}
		default:
			fits = false
		}
		if !fits {
			return nil, fmt.Errorf("%q: a %T cannot be an attribute of a flow", one.GetKey(), from[one.GetKey()])
		}
		attributes = append(attributes, attribute)
	}
	return attributes, nil
}

// newValue converts by kind and not by type, so that named types such as
// `type severity string` work too.
func newValue(from any) (*commonpb.AnyValue, error) {
	v := reflect.ValueOf(from)
	switch v.Kind() {
	case reflect.String:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v.String()}}, nil
	case reflect.Bool:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: v.Bool()}}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v.Int()}}, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if v.Uint() > math.MaxInt64 {
			return nil, fmt.Errorf("%d is too large for a signed 64-bit integer", v.Uint())
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(v.Uint())}}, nil // #nosec G115 -- checked above
	case reflect.Float32, reflect.Float64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: v.Float()}}, nil
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return &commonpb.AnyValue{Value: &commonpb.AnyValue_BytesValue{BytesValue: v.Bytes()}}, nil
		}
		list := &commonpb.ArrayValue{}
		for i := range v.Len() {
			value, err := newValue(v.Index(i).Interface())
			if err != nil {
				return nil, err
			}
			list.Values = append(list.Values, value)
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: list}}, nil
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			break
		}
		values := Attributes{}
		for _, key := range v.MapKeys() {
			values[key.String()] = v.MapIndex(key).Interface()
		}
		attributes, err := newAttributes(values)
		if err != nil {
			return nil, err
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{Values: attributes}}}, nil
	}
	return nil, fmt.Errorf("a %T cannot be a value", from)
}

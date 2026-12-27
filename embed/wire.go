package embed

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/observiq/blitz/internal/runtime"
	"github.com/observiq/blitz/telemetry"
)

// wired is a consumer that Wire made.
type wired interface {
	attributes() map[string]any
	backpressure() ConsumerBackpressure
	claim() bool
	stop(ctx context.Context) error
	unused() bool
}

// link is one signal of a Config, with the consumer that a Host has for it.
type link struct {
	signal   telemetry.Type
	setting  ConsumerBackpressure
	consumer any // nil if the host has none
}

func (c Config) links(h Host) []link {
	return []link{
		{telemetry.Logs, c.Logs, h.Logs},
		{telemetry.Metrics, c.Metrics, h.Metrics},
		{telemetry.Traces, c.Traces, h.Traces},
		{telemetry.Flows, c.Flows, h.Flows},
	}
}

var errNoConsumer = errors.New("the attributes in Host.Resource have no effect, since the Host has no consumer")

// Wire puts what c and host ask for between the modules and the consumers of host. It
// replaces each consumer in host with one that follows the backpressure setting of its
// signal, adds the attributes of host.Resource to each record, and counts errors in the
// metric blitz.embed.consumer_errors. A record that has the same key keeps its own value.
//
// Set host.Resource and host.Telemetry before. After the call, construct the modules with
// the consumers that host then has, and pass the same host to Runner.Start. A program that
// has no attributes and keeps BackpressureBlock for all signals needs Wire only for the
// metric, and only if it constructs its modules itself.
//
// Wire copies the attributes, with the lists and maps in them, and host.Resource is a
// copy afterwards. So the program can go on using its own map.
//
// A second call wires only the consumers that are new in host. Several runners can use
// the same host if all signals block. A consumer with another setting is for one runner:
// call Wire again, with the original consumers, for the next.
//
// Wire returns an error, and leaves host as it is, for
//   - a setting that is invalid, or is not BackpressureBlock and has no consumer or one
//     that is wired already,
//   - attributes without any consumer, or with one that an earlier call wired with others,
//   - an attribute with a value that does not equal its copy, such as NaN.
func (c Config) Wire(host *Host) error {
	if err := c.validateBackpressure(); err != nil {
		return err
	}
	links := c.links(*host)
	for _, l := range links {
		if l.setting.Mode == BackpressureBlock {
			continue
		}
		if l.consumer == nil {
			return fmt.Errorf("the backpressure for %s has no effect, since the host has no consumer for them", l.signal)
		}
		if _, ok := l.consumer.(wired); ok {
			return fmt.Errorf("the consumer of %s is wired already", l.signal)
		}
	}
	attrs, err := attributesFor(host.Resource, links)
	if err != nil {
		return err
	}
	tel := host.Telemetry
	metrics, err := runtime.NewMetrics(tel.MeterProvider)
	if err != nil {
		return fmt.Errorf("build embed metrics: %w", err)
	}
	logger := tel.BridgedLogger(tel.Logger)
	if _, ok := host.Logs.(wired); !ok && host.Logs != nil {
		host.Logs = logChannel{newChannel(telemetry.Logs, c.Logs, attrs,
			func(r *LogRecord) *map[string]any { return &r.Metadata.Resource }, host.Logs.ConsumeLogs, metrics, logger)}
	}
	if _, ok := host.Metrics.(wired); !ok && host.Metrics != nil {
		host.Metrics = metricChannel{newChannel(telemetry.Metrics, c.Metrics, attrs,
			func(p *MetricPoint) *map[string]any { return &p.Metadata.Resource }, host.Metrics.ConsumeMetrics, metrics, logger)}
	}
	if _, ok := host.Traces.(wired); !ok && host.Traces != nil {
		host.Traces = traceChannel{newChannel(telemetry.Traces, c.Traces, attrs,
			func(s *Span) *map[string]any { return &s.Metadata.Resource }, host.Traces.ConsumeTraces, metrics, logger)}
	}
	if _, ok := host.Flows.(wired); !ok && host.Flows != nil {
		host.Flows = flowChannel{newChannel(telemetry.Flows, c.Flows, attrs,
			func(r *FlowRecord) *map[string]any { return &r.Metadata.Resource }, host.Flows.ConsumeFlows, metrics, logger)}
	}
	if len(attrs) > 0 {
		// Not the map of the program, whose changes would look like other attributes to
		// Start, and not the one that the workers read.
		host.Resource = copyAttributes(attrs)
	}
	return nil
}

// attributesFor returns a copy of resource for the consumers in links, or nil if it is empty.
func attributesFor(resource map[string]any, links []link) (map[string]any, error) {
	if len(resource) == 0 {
		return nil, nil
	}
	attrs := copyAttributes(resource)
	for k, v := range attrs {
		// Start could never tell that these are the attributes of the Host.
		if !reflect.DeepEqual(v, resource[k]) {
			return nil, fmt.Errorf("the attribute %q in Host.Resource has a value that cannot be compared: %v", k, v)
		}
	}
	found := false
	for _, l := range links {
		if l.consumer == nil {
			continue
		}
		found = true
		if w, ok := l.consumer.(wired); ok && !reflect.DeepEqual(w.attributes(), attrs) {
			return nil, fmt.Errorf("an earlier Config.Wire gave the consumer of %s other attributes, or none: call it with the original consumer", l.signal)
		}
	}
	if !found {
		return nil, errNoConsumer
	}
	return attrs, nil
}

// copyAttributes copies attrs with the slices and maps in it.
func copyAttributes(attrs map[string]any) map[string]any {
	return copyValue(reflect.ValueOf(attrs)).Interface().(map[string]any)
}

func copyValue(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Interface:
		if !v.IsNil() {
			return copyValue(v.Elem())
		}
	case reflect.Slice:
		if !v.IsNil() {
			out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			for i := range v.Len() {
				out.Index(i).Set(copyValue(v.Index(i)))
			}
			return out
		}
	case reflect.Map:
		if !v.IsNil() {
			out := reflect.MakeMapWithSize(v.Type(), v.Len())
			for it := v.MapRange(); it.Next(); {
				out.SetMapIndex(it.Key(), copyValue(it.Value()))
			}
			return out
		}
	}
	return v
}

// checkResource returns an error if records of modules would miss attributes of
// host.Resource.
func (c Config) checkResource(host Host) error {
	if len(host.Resource) == 0 {
		return nil
	}
	found := false
	for _, l := range c.links(host) {
		if l.consumer == nil {
			// The runner cannot see whether the module drops the signal or has a
			// consumer from elsewhere, whose records would miss the attributes.
			for _, m := range c.Modules {
				if yields(m, l.signal) {
					return fmt.Errorf("the Host has Resource attributes but no consumer for the %s of module %q: "+
						"set one, call Config.Wire, and construct the module with the consumer that the Host then has", l.signal, m.Name())
				}
			}
			continue
		}
		found = true
		if w, ok := l.consumer.(wired); !ok || !reflect.DeepEqual(w.attributes(), host.Resource) {
			return fmt.Errorf("the consumer of %s does not add the attributes in Host.Resource: call Config.Wire with the original consumers, "+
				"and use the Host that it changed for the modules and for Start", l.signal)
		}
	}
	if !found {
		return errNoConsumer
	}
	return nil
}

func yields(m ProducerModule, signal telemetry.Type) bool {
	y, ok := m.(interface{ SupportedTelemetry() []telemetry.Type })
	return ok && telemetry.Supports(y.SupportedTelemetry(), signal)
}

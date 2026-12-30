package embed

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync/atomic"

	"go.uber.org/zap"

	"github.com/observiq/blitz/telemetry"
)

// adder is one signal on its way to the consumer of the host. It adds the attributes of
// Host.Resource to each record.
type adder[R any] struct {
	attrs    map[string]any // Workers read it at the same time, so nothing writes to it.
	resource func(*R) *map[string]any
	consume  func(context.Context, []R) error
	used     atomic.Bool // a module has sent something
}

// send is the Consume method that modules call.
func (a *adder[R]) send(ctx context.Context, records []R) error {
	if a.unused() { // Workers would slow each other down if all of them wrote.
		a.used.Store(true)
	}
	// The slice and the maps in it belong to the module, which may share them between
	// records and workers.
	records = slices.Clone(records)
	var last, merged map[string]any
	for i := range records {
		r := a.resource(&records[i])
		// Records that share a map share the merged one too. That saves most of the work.
		if *r == nil || !sameMap(*r, last) {
			last, merged = *r, a.merge(*r)
		}
		*r = merged
	}
	return a.consume(ctx, records)
}

func (a *adder[R]) merge(own map[string]any) map[string]any {
	out := make(map[string]any, len(a.attrs)+len(own))
	maps.Copy(out, a.attrs)
	maps.Copy(out, own)
	return out
}

func (a *adder[R]) attributes() map[string]any { return a.attrs }

func (a *adder[R]) unused() bool { return !a.used.Load() }

func sameMap(a, b map[string]any) bool {
	return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
}

// wired is a consumer that Wire made.
type wired interface {
	attributes() map[string]any
	unused() bool
}

type (
	logAdder    struct{ *adder[LogRecord] }
	metricAdder struct{ *adder[MetricPoint] }
	traceAdder  struct{ *adder[Span] }
	flowAdder   struct{ *adder[FlowRecord] }
)

func (a logAdder) ConsumeLogs(ctx context.Context, records []LogRecord) error {
	return a.send(ctx, records)
}

func (a metricAdder) ConsumeMetrics(ctx context.Context, points []MetricPoint) error {
	return a.send(ctx, points)
}

func (a traceAdder) ConsumeTraces(ctx context.Context, spans []Span) error {
	return a.send(ctx, spans)
}

func (a flowAdder) ConsumeFlows(ctx context.Context, records []FlowRecord) error {
	return a.send(ctx, records)
}

// link is the consumer that a Host has for one signal.
type link struct {
	signal   telemetry.Type
	consumer any // nil if the host has none
}

func (h Host) links() []link {
	return []link{
		{telemetry.Logs, h.Logs},
		{telemetry.Metrics, h.Metrics},
		{telemetry.Traces, h.Traces},
		{telemetry.Flows, h.Flows},
	}
}

var errNoConsumer = errors.New("the attributes in Host.Resource have no effect, since the Host has no consumer")

// Wire makes the records carry the attributes of host.Resource: it replaces each
// consumer in host with one that adds them. A record that has the same key keeps its
// own value. After the call, construct the modules with the consumers that host then
// has, and pass the same host to Runner.Start.
//
// Wire copies the attributes, with the lists and maps in them, and host.Resource is a
// copy afterwards. So the program can go on using its own map.
//
// Without attributes Wire changes nothing, and a program does not have to call it. A
// second call wires only the consumers that are new in host. Several runners can use
// the same host.
//
// Wire returns an error, and leaves host as it is, if host has attributes but no
// consumer, if a consumer adds other attributes from an earlier call, or if an
// attribute has a value that does not equal its copy, such as NaN.
func (Config) Wire(host *Host) error {
	if len(host.Resource) == 0 {
		return nil
	}
	attrs := copyAttributes(host.Resource)
	for k, v := range attrs {
		// Start could never tell that these are the attributes of the Host.
		if !reflect.DeepEqual(v, host.Resource[k]) {
			return fmt.Errorf("the attribute %q in Host.Resource has a value that cannot be compared: %v", k, v)
		}
	}
	found := false
	for _, l := range host.links() {
		if l.consumer == nil {
			continue
		}
		found = true
		if w, ok := l.consumer.(wired); ok && !reflect.DeepEqual(w.attributes(), attrs) {
			return fmt.Errorf("the consumer of %s adds the attributes of an earlier Config.Wire: call it with the original consumer", l.signal)
		}
	}
	if !found {
		return errNoConsumer
	}
	if _, ok := host.Logs.(wired); !ok && host.Logs != nil {
		host.Logs = logAdder{&adder[LogRecord]{
			attrs: attrs, consume: host.Logs.ConsumeLogs,
			resource: func(r *LogRecord) *map[string]any { return &r.Metadata.Resource },
		}}
	}
	if _, ok := host.Metrics.(wired); !ok && host.Metrics != nil {
		host.Metrics = metricAdder{&adder[MetricPoint]{
			attrs: attrs, consume: host.Metrics.ConsumeMetrics,
			resource: func(p *MetricPoint) *map[string]any { return &p.Metadata.Resource },
		}}
	}
	if _, ok := host.Traces.(wired); !ok && host.Traces != nil {
		host.Traces = traceAdder{&adder[Span]{
			attrs: attrs, consume: host.Traces.ConsumeTraces,
			resource: func(s *Span) *map[string]any { return &s.Metadata.Resource },
		}}
	}
	if _, ok := host.Flows.(wired); !ok && host.Flows != nil {
		host.Flows = flowAdder{&adder[FlowRecord]{
			attrs: attrs, consume: host.Flows.ConsumeFlows,
			resource: func(r *FlowRecord) *map[string]any { return &r.Metadata.Resource },
		}}
	}
	// Not the map of the program, whose changes would look like other attributes to
	// Start, and not the one that the workers read.
	host.Resource = copyAttributes(attrs)
	return nil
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
func checkResource(host Host, modules []ProducerModule) error {
	if len(host.Resource) == 0 {
		return nil
	}
	found := false
	for _, l := range host.links() {
		if l.consumer == nil {
			// The runner cannot see whether the module drops the signal or has a
			// consumer from elsewhere, whose records would miss the attributes.
			for _, m := range modules {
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

// warnUnused tells of consumers from Wire that no batch has met although a module yields
// the signal. The runner cannot ask a module which consumer it was constructed with.
func warnUnused(logger *zap.Logger, host Host, modules []ProducerModule) {
	for _, l := range host.links() {
		if w, ok := l.consumer.(wired); !ok || !w.unused() {
			continue
		}
		for _, m := range modules {
			if yields(m, l.signal) {
				logger.Warn("No records went through the consumer that Config.Wire put into the Host. If the module has sent some, "+
					"it was constructed with another one, and they miss the attributes in Host.Resource",
					zap.String("module", m.Name()), zap.String("telemetry_type", string(l.signal)))
			}
		}
	}
}

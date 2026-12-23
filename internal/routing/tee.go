package routing

import (
	"context"
	"errors"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/recordwire"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
)

// With returns the consumers for a built-in generator: native, and the plugins next to
// it. A signal that no plugin takes keeps its consumer as it is, and its telemetry is
// never turned into records. The name is that of the generator, for logs and metrics.
func (m *Outputs) With(native Native, name string) Native {
	source := func(typeURL string) *Source {
		if len(m.router.byType[typeURL]) == 0 {
			return nil
		}
		return m.router.Source(name, []string{typeURL}, m.logger)
	}
	if s := source(recordwire.LogsURL); s != nil {
		next := native.Logs
		t := tee[embed.LogRecord]{encode: recordwire.EncodeLog, source: s}
		if next != nil {
			t.native = next.ConsumeLogs
		}
		native.Logs = logTee(t)
	}
	if s := source(recordwire.MetricsURL); s != nil {
		next := native.Metrics
		t := tee[embed.MetricPoint]{encode: recordwire.EncodeMetric, source: s}
		if next != nil {
			t.native = next.ConsumeMetrics
		}
		native.Metrics = metricTee(t)
	}
	if s := source(recordwire.TracesURL); s != nil {
		next := native.Traces
		t := tee[embed.Span]{encode: recordwire.EncodeSpan, source: s}
		if next != nil {
			t.native = next.ConsumeTraces
		}
		native.Traces = traceTee(t)
	}
	if s := source(recordwire.FlowsURL); s != nil {
		next := native.Flows
		t := tee[embed.FlowRecord]{encode: recordwire.EncodeFlow, source: s}
		if next != nil {
			t.native = next.ConsumeFlows
		}
		native.Flows = flowTee(t)
	}
	return native
}

type (
	logTee    tee[embed.LogRecord]
	metricTee tee[embed.MetricPoint]
	traceTee  tee[embed.Span]
	flowTee   tee[embed.FlowRecord]
)

func (t logTee) ConsumeLogs(ctx context.Context, batch []embed.LogRecord) error {
	return tee[embed.LogRecord](t).consume(ctx, batch)
}

func (t metricTee) ConsumeMetrics(ctx context.Context, batch []embed.MetricPoint) error {
	return tee[embed.MetricPoint](t).consume(ctx, batch)
}

func (t traceTee) ConsumeTraces(ctx context.Context, batch []embed.Span) error {
	return tee[embed.Span](t).consume(ctx, batch)
}

func (t flowTee) ConsumeFlows(ctx context.Context, batch []embed.FlowRecord) error {
	return tee[embed.FlowRecord](t).consume(ctx, batch)
}

// tee hands a batch to a native consumer and, as records, to plugins.
type tee[T any] struct {
	native func(context.Context, []T) error // nil without a built-in output
	encode func(T) (*pluginv1.Record, error)
	source *Source
}

// consume fails only when nobody took the batch, as a fan-out does. When only one of
// the two failed, a count permit in ctx still comes back.
func (t tee[T]) consume(ctx context.Context, batch []T) error {
	if t.native == nil {
		return t.route(ctx, batch)
	}
	nativeErr := t.native(ctx, batch)
	routeErr := t.route(ctx, batch)
	switch {
	case nativeErr == nil && (routeErr == nil || errors.Is(routeErr, ErrDropped)):
		return nil // A record that plugins cannot use counts if the output has it.
	case nativeErr != nil && routeErr != nil:
		return errors.Join(nativeErr, routeErr)
	}
	count.Hold(ctx)(errors.Join(nativeErr, routeErr))
	return nil
}

func (t tee[T]) route(ctx context.Context, batch []T) error {
	records := make([]*pluginv1.Record, len(batch))
	for i, item := range batch {
		var err error
		if records[i], err = t.encode(item); err != nil {
			return err
		}
	}
	// Not every generator limits its writes, and a stop has to get through.
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return t.source.Route(ctx, records)
}

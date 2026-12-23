package routing

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/recordwire"
	"github.com/observiq/blitz/output"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/telemetry"
)

// writeTimeout is how long one write to a native consumer may take. The
// native generators allow the same.
const writeTimeout = 5 * time.Second

// Native is the consumers of the native signals, which are the configured outputs
// or those of an embedding host. Nil means that nobody takes the signal.
type Native struct {
	Logs    embed.LogConsumer
	Metrics embed.MetricConsumer
	Traces  embed.TraceConsumer
	Flows   embed.FlowConsumer
}

// nativeSignals has the type URL of each signal.
var nativeSignals = []struct {
	telemetry telemetry.Type
	typeURL   string
}{
	{telemetry.Logs, recordwire.LogsURL},
	{telemetry.Metrics, recordwire.MetricsURL},
	{telemetry.Traces, recordwire.TracesURL},
	{telemetry.Flows, recordwire.FlowsURL},
}

// Only returns n with the consumers of the named signals alone. An output can have
// the methods for more signals than it delivers, as a fan-out does, so pass its
// SupportedTelemetry.
func (n Native) Only(signals []telemetry.Type) Native {
	if !slices.Contains(signals, telemetry.Logs) {
		n.Logs = nil
	}
	if !slices.Contains(signals, telemetry.Metrics) {
		n.Metrics = nil
	}
	if !slices.Contains(signals, telemetry.Traces) {
		n.Traces = nil
	}
	if !slices.Contains(signals, telemetry.Flows) {
		n.Flows = nil
	}
	return n
}

// nativeConsumer turns records into the native types and hands them to the native
// consumers.
type nativeConsumer struct {
	native  Native
	timeout time.Duration
}

func (c *nativeConsumer) TypeURLs() []string {
	var types []string
	if c.native.Logs != nil {
		types = append(types, recordwire.LogsURL)
	}
	if c.native.Metrics != nil {
		types = append(types, recordwire.MetricsURL)
	}
	if c.native.Traces != nil {
		types = append(types, recordwire.TracesURL)
	}
	if c.native.Flows != nil {
		types = append(types, recordwire.FlowsURL)
	}
	return types
}

func (c *nativeConsumer) Consume(ctx context.Context, records []*pluginv1.Record) []Failure {
	parts := map[string]*parcel{}
	for i, rec := range records {
		typeURL := rec.GetPayload().GetTypeUrl()
		p := parts[typeURL]
		if p == nil {
			p = &parcel{}
			parts[typeURL] = p
		}
		p.records, p.indexes = append(p.records, rec), append(p.indexes, i)
	}
	var failures []Failure
	if p := parts[recordwire.LogsURL]; p != nil {
		failures = append(failures, write(ctx, c.timeout, p, recordwire.DecodeLog, c.native.Logs, embed.LogConsumer.ConsumeLogs)...)
	}
	if p := parts[recordwire.MetricsURL]; p != nil {
		failures = append(failures, write(ctx, c.timeout, p, recordwire.DecodeMetric, c.native.Metrics, embed.MetricConsumer.ConsumeMetrics)...)
	}
	if p := parts[recordwire.TracesURL]; p != nil {
		failures = append(failures, write(ctx, c.timeout, p, recordwire.DecodeSpan, c.native.Traces, embed.TraceConsumer.ConsumeTraces)...)
	}
	if p := parts[recordwire.FlowsURL]; p != nil {
		failures = append(failures, write(ctx, c.timeout, p, recordwire.DecodeFlow, c.native.Flows, embed.FlowConsumer.ConsumeFlows)...)
	}
	return failures
}

// write hands records to a consumer of one signal, one by one: the adapters of the
// outputs give up on a batch at its first error. A fan-out does not, and its queues
// have a hundred places whatever the size of a batch, so it gets all at once.
func write[C, T any](ctx context.Context, timeout time.Duration, p *parcel,
	decode func(*pluginv1.Record) (T, error), consumer C, consume func(C, context.Context, []T) error) []Failure {
	var failures []Failure
	var batch []T
	var indexes []int
	flush := func() {
		err := ctx.Err() // A consumer may ignore the end of ctx.
		if err == nil {
			ctx, cancel := context.WithTimeout(ctx, timeout)
			err = consume(consumer, ctx, batch)
			cancel()
		}
		if err != nil {
			for _, i := range indexes {
				failures = append(failures, Failure{i, err})
			}
		}
		batch, indexes = nil, nil // The consumer may have kept the batch.
	}
	_, whole := any(consumer).(*output.MultiOutput)
	for i, rec := range p.records {
		native, err := decode(rec)
		if err != nil {
			failures = append(failures, Failure{p.indexes[i], fmt.Errorf("%w by the built-in outputs: %w", ErrUnusable, err)})
			continue
		}
		batch, indexes = append(batch, native), append(indexes, p.indexes[i])
		if !whole {
			flush()
		}
	}
	if len(batch) > 0 {
		flush()
	}
	return failures
}

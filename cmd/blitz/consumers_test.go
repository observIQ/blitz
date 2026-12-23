package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/dispatch"
	"github.com/observiq/blitz/output"
	flowout "github.com/observiq/blitz/output/flow"
	"github.com/observiq/blitz/output/nop"
	"github.com/observiq/blitz/output/stdout"
	"github.com/observiq/blitz/telemetry"
)

// TestFanOutTakesWholeBatches pins that a generator writing to a fan-out
// hands it whole batches: every consumer is the MultiOutput itself, not a
// per-record adapter, so a hostmetrics scrape is one queue slot per child.
func TestFanOutTakesWholeBatches(t *testing.T) {
	child, err := nop.New(zap.NewNop(), embed.NopTelemetry())
	require.NoError(t, err)
	m, err := output.NewMultiOutput(zap.NewNop(), embed.NopTelemetry(), output.FanOutChild{Type: "nop", Output: child})
	require.NoError(t, err)

	c := consumersFor(m, embed.NopTelemetry())
	require.Same(t, m, c.LogConsumer)
	require.Same(t, m, c.MetricConsumer)
	require.Same(t, m, c.TraceConsumer)
}

// TestSingleOutputConsumersFollowItsWriters pins that a single output gets a
// consumer for each signal it writes, and none for the others.
func TestSingleOutputConsumersFollowItsWriters(t *testing.T) {
	logOnly, err := nop.New(zap.NewNop(), embed.NopTelemetry())
	require.NoError(t, err)
	c := consumersFor(logOnly, embed.NopTelemetry())
	require.NotNil(t, c.LogConsumer)
	require.Nil(t, c.MetricConsumer)
	require.Nil(t, c.TraceConsumer)

	all, err := stdout.New(zap.NewNop())
	require.NoError(t, err)
	t.Cleanup(func() { _ = all.Stop(t.Context()) })
	c = consumersFor(all, embed.NopTelemetry())
	require.NotNil(t, c.LogConsumer)
	require.NotNil(t, c.MetricConsumer)
	require.NotNil(t, c.TraceConsumer)
}

// TestFlowOutputIsTheFlowConsumer pins that a generator writing to the flow
// output gets that output as its FlowConsumer, so a flow generator can run.
func TestFlowOutputIsTheFlowConsumer(t *testing.T) {
	o, err := flowout.New(zap.NewNop(), "127.0.0.1", "9", flowout.ProtocolNetFlowV5, "", "", embed.NopTelemetry())
	require.NoError(t, err)
	t.Cleanup(func() { _ = o.Stop(context.Background()) })
	require.Same(t, o, consumersFor(o, embed.NopTelemetry()).FlowConsumer)
}

// TestGeneratorsKeepTheirWayWithoutOutputPlugins pins that the built-in outputs get
// telemetry as before, with nothing in between.
func TestGeneratorsKeepTheirWayWithoutOutputPlugins(t *testing.T) {
	o := &runOutputs{builtIn: benchOutput{}}
	require.Equal(t, consumersFor(o.builtIn, embed.NopTelemetry()), o.consumers("json", embed.NopTelemetry()))
}

func TestRunOutputsSupportEverySignalOnce(t *testing.T) {
	logs, both := []telemetry.Type{telemetry.Logs}, []telemetry.Type{telemetry.Logs, telemetry.Flows}
	o := &runOutputs{signals: []dispatch.OutputSignals{{Signals: logs}, {Signals: both}}}
	require.Equal(t, both, o.SupportedTelemetry())
}

type benchOutput struct{}

func (benchOutput) WriteLog(context.Context, output.LogRecord) error { return nil }
func (benchOutput) Stop(context.Context) error                       { return nil }
func (benchOutput) SupportedTelemetry() []telemetry.Type             { return []telemetry.Type{telemetry.Logs} }

// BenchmarkGeneratorWrite compares the consumer that a generator gets with the plain
// one of the output.
func BenchmarkGeneratorWrite(b *testing.B) {
	o := &runOutputs{builtIn: benchOutput{}}
	for name, c := range map[string]embed.LogConsumer{
		"plain": consumersFor(o.builtIn, embed.NopTelemetry()).LogConsumer,
		"run":   o.consumers("json", embed.NopTelemetry()).LogConsumer,
	} {
		b.Run(name, func(b *testing.B) {
			batch := []embed.LogRecord{{Message: "a line"}}
			b.ReportAllocs()
			for b.Loop() {
				_ = c.ConsumeLogs(context.Background(), batch)
			}
		})
	}
}

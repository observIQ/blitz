package dispatch

import (
	"testing"

	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/telemetry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateSignalCompat_ValidMixedPairing(t *testing.T) {
	// A: logs-only output + metrics-only output, log gen + metric gen.
	// Every generator and output has a compatible counterpart.
	err := ValidateSignalCompat(
		[]config.GeneratorType{config.GeneratorTypeJSON, config.GeneratorTypeHostMetrics},
		[]OutputSignals{
			{Name: "stdout", Signals: []telemetry.Type{telemetry.Logs}},
			{Name: "prometheus", Signals: []telemetry.Type{telemetry.Metrics}},
		},
	)
	assert.NoError(t, err)
}

func TestValidateSignalCompat_OrphanOutputFails(t *testing.T) {
	// B: same two outputs, but only a metric generator. Metrics still have a
	// sink, yet the logs-only output is orphaned, so the config fails.
	err := ValidateSignalCompat(
		[]config.GeneratorType{config.GeneratorTypeHostMetrics},
		[]OutputSignals{
			{Name: "stdout", Signals: []telemetry.Type{telemetry.Logs}},
			{Name: "prometheus", Signals: []telemetry.Type{telemetry.Metrics}},
		},
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stdout")
}

func TestValidateSignalCompat_OrphanGeneratorAndOutputAggregated(t *testing.T) {
	// Metric generator with only a logs-only output: metrics have no sink
	// (orphan generator) AND the output receives nothing (orphan output).
	// Both surface in one error.
	err := ValidateSignalCompat(
		[]config.GeneratorType{config.GeneratorTypeHostMetrics},
		[]OutputSignals{
			{Name: "stdout", Signals: []telemetry.Type{telemetry.Logs}},
		},
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "metrics")
	assert.Contains(t, err.Error(), "stdout")
}

func TestValidateSignalCompat_NoSignalsEmittedIsValid(t *testing.T) {
	// Degenerate do-nothing config (the packaged default): a nop generator
	// emits nothing and a nop output accepts logs. With no signal emitted at
	// all there is nothing to route, so the config is valid rather than an
	// orphaned output.
	err := ValidateSignalCompat(
		[]config.GeneratorType{config.GeneratorTypeNop},
		[]OutputSignals{{Name: "nop", Signals: []telemetry.Type{telemetry.Logs}}},
	)
	assert.NoError(t, err)
}

func TestValidateSignalCompat_AllCompatible(t *testing.T) {
	err := ValidateSignalCompat(
		[]config.GeneratorType{config.GeneratorTypeJSON},
		[]OutputSignals{{Name: "stdout", Signals: []telemetry.Type{telemetry.Logs}}},
	)
	assert.NoError(t, err)
}

func TestValidateSignalCompat_DuplicateOrphansDeduped(t *testing.T) {
	// Two metric generators, one logs-only output: the metrics-orphan message
	// should appear once, not per generator.
	err := ValidateSignalCompat(
		[]config.GeneratorType{config.GeneratorTypeHostMetrics, config.GeneratorTypeHostMetrics},
		[]OutputSignals{{Name: "stdout", Signals: []telemetry.Type{telemetry.Logs}}},
	)
	require.Error(t, err)
	// "metrics" appears once in the aggregated message.
	assert.Equal(t, 1, countSubstr(err.Error(), "no output accepts metrics"))
}

func countSubstr(s, sub string) int {
	n := 0
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			n++
		}
	}
	return n
}

// TestValidateSignalCompat_Flows pins flow pairing: a flow generator needs a
// flow-capable output (flow or otlp-grpc), and fails against a logs-only one.
func TestValidateSignalCompat_Flows(t *testing.T) {
	flows := []config.GeneratorType{config.GeneratorTypeFlow}
	require.NoError(t, ValidateSignalCompat(flows, []OutputSignals{{Name: "flow", Signals: []telemetry.Type{telemetry.Flows}}}))
	require.NoError(t, ValidateSignalCompat(flows, []OutputSignals{{Name: "otlp-grpc", Signals: []telemetry.Type{telemetry.Logs, telemetry.Metrics, telemetry.Traces, telemetry.Flows}}}))
	err := ValidateSignalCompat(flows, []OutputSignals{{Name: "tcp", Signals: []telemetry.Type{telemetry.Logs}}})
	require.Error(t, err, "a flow generator into a logs-only output has no sink")
}

// TestValidateSignalCompat_Plugins pins that the records of plugins keep an output
// busy as those of generators do. That none of them has an output is no error here,
// since a plugin can make more than a run needs.
func TestValidateSignalCompat_Plugins(t *testing.T) {
	logs, metrics := OutputSignals{Name: "file", Signals: []telemetry.Type{telemetry.Logs}}, OutputSignals{Name: "scrape", Signals: []telemetry.Type{telemetry.Metrics}}
	generators := []config.GeneratorType{config.GeneratorTypeHostMetrics}
	nop := []config.GeneratorType{config.GeneratorTypeNop}

	require.NoError(t, ValidateSignalCompat(generators, []OutputSignals{logs, metrics}, telemetry.Logs))
	require.NoError(t, ValidateSignalCompat(nop, []OutputSignals{logs}, telemetry.Logs, telemetry.Traces))
	require.ErrorContains(t, ValidateSignalCompat(nop, []OutputSignals{logs, metrics}, telemetry.Logs), `"scrape" accepts no generated signal`)
	require.ErrorContains(t, ValidateSignalCompat(generators, []OutputSignals{logs}, telemetry.Metrics), "no output accepts metrics")

	plugin := OutputSignals{Name: "plugin", Plugin: true}
	require.NoError(t, ValidateSignalCompat(generators, []OutputSignals{metrics, plugin}), "it may take a type of its own")
	plugin.Signals = metrics.Signals
	require.NoError(t, ValidateSignalCompat(generators, []OutputSignals{plugin}))
}

package main

import (
	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/pluginhost"
	"github.com/observiq/blitz/internal/plugins"
	"github.com/observiq/blitz/internal/routing"
	"github.com/observiq/blitz/output"
)

// pluginRestarts is a variable so that tests can shorten the waits.
var pluginRestarts pluginhost.RestartPolicy

// runClock is what the plugins, their records, the simulated machines and the end of a
// run go by. It is a variable so that tests can move all of them at once.
var runClock = clockwork.NewRealClock()

// newProducers connects the plugins that make records with the outputs. It returns
// nil when there are none.
func newProducers(loaded *plugins.Set, out output.Output, tel embed.TelemetrySettings) (*routing.Producers, error) {
	var makers []routing.PluginProducer
	for _, p := range loaded.Plugins() {
		if p.Description().GetProducer() == nil {
			continue
		}
		maker := routing.PluginProducer{Plugin: p.Plugin}
		if p.Config.Rate != nil {
			maker.Rate = *p.Config.Rate
		}
		makers = append(makers, maker)
	}
	if len(makers) == 0 {
		return nil, nil
	}
	c := consumersFor(out, tel)
	native := routing.Native{Logs: c.LogConsumer, Metrics: c.MetricConsumer, Traces: c.TraceConsumer, Flows: c.FlowConsumer}
	return routing.NewProducers(routing.Options{
		Plugins: makers, Native: native.Only(out.SupportedTelemetry()), Telemetry: tel, Clock: runClock,
	})
}

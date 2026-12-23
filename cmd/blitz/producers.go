package main

import (
	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/pluginhost"
	"github.com/observiq/blitz/internal/plugins"
	"github.com/observiq/blitz/internal/routing"
)

// pluginRestarts is a variable so that tests can shorten the waits.
var pluginRestarts pluginhost.RestartPolicy

// runClock is what the plugins, their records, the simulated machines and the end of a
// run go by. It is a variable so that tests can move all of them at once.
var runClock = clockwork.NewRealClock()

// newProducers connects the plugins that make records with the outputs. It returns
// nil when there are none.
func newProducers(loaded *plugins.Set, out *runOutputs, tel embed.TelemetrySettings) (*routing.Producers, error) {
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
	opts := routing.Options{Plugins: makers, Native: out.native(tel), Telemetry: tel, Clock: runClock}
	if out.plugins != nil {
		opts.Consumers = out.plugins.Consumers()
	}
	return routing.NewProducers(opts)
}

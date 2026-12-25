package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/dispatch"
	"github.com/observiq/blitz/internal/pluginhost"
	"github.com/observiq/blitz/internal/plugins"
	"github.com/observiq/blitz/internal/routing"
	"github.com/observiq/blitz/output"
	"github.com/observiq/blitz/telemetry"
	"go.uber.org/zap"
)

// runOutputs is everything that takes the telemetry of a run.
type runOutputs struct {
	builtIn     output.Output        // nil if plugins are the only outputs
	plugins     *routing.Outputs     // nil without plugins that take anything
	translators *routing.Translators // nil without translations
	signals     []dispatch.OutputSignals
}

// newRunOutputs builds the configured outputs, and connects the plugins that are
// outputs. With one of those, a singular output of type nop, which is the default,
// means that there is no built-in output. As an entry of outputs: it is one that
// discards.
func newRunOutputs(logger *zap.Logger, cfg *config.Config, loaded *plugins.Set, tel embed.TelemetrySettings) (*runOutputs, error) {
	var takers []*pluginhost.Plugin
	for _, p := range loaded.Plugins() {
		if p.Description().GetOutput() != nil {
			takers = append(takers, p.Plugin)
		}
	}
	o := &runOutputs{}
	onlyPlugins := len(takers) > 0 && len(cfg.Outputs) == 0 && cfg.Output.Type == config.OutputTypeNop
	if !onlyPlugins {
		var err error
		if o.builtIn, o.signals, err = buildOutputs(logger, cfg.EffectiveOutputs(), tel); err != nil {
			return nil, err
		}
	}
	stop := func(err error) (*runOutputs, error) {
		return nil, errors.Join(err, o.Stop(context.Background()))
	}
	if _, queued := o.builtIn.(*output.MultiOutput); o.builtIn != nil && len(takers) > 0 && !queued {
		// Next to others, an output needs a queue, or it could slow them down.
		single, err := output.NewMultiOutput(logger, tel, output.FanOutChild{Type: string(cfg.EffectiveOutputs()[0].Type), Output: o.builtIn})
		if err != nil { // Safety net: a broken meter provider.
			return stop(err)
		}
		o.builtIn = single
	}
	if len(takers) > 0 {
		var err error
		if o.plugins, err = routing.NewOutputs(routing.OutputOptions{
			Plugins: takers, Alone: o.builtIn == nil && len(takers) == 1, Telemetry: tel, Clock: runClock,
		}); err != nil { // Safety net, as above.
			return stop(err)
		}
	}
	if err := o.translate(cfg, loaded, tel); err != nil {
		logger.Error("Telemetry of this run would go nowhere", zap.Error(err))
		return stop(err)
	}
	if o.plugins == nil {
		return o, nil
	}
	o.signals = append(o.signals, dispatch.OutputSignals{Name: "plugins", Signals: o.plugins.Signals(), Plugin: true})
	return o, nil
}

// translate connects the plugins that translate what the outputs do not take. Without
// one that is needed, o stays as it is.
func (o *runOutputs) translate(cfg *config.Config, loaded *plugins.Set, tel embed.TelemetrySettings) error {
	if len(loaded.Plugins()) == 0 {
		return nil
	}
	opts := routing.TranslatorOptions{Native: o.native(tel), Outputs: o.plugins, Telemetry: tel, Clock: runClock}
	for _, g := range cfg.EffectiveGenerators() {
		opts.Makers = append(opts.Makers, routing.Maker{
			Name: fmt.Sprintf("generator %q", g.Type), TypeURLs: routing.SignalURLs(dispatch.SignalsFor(g.Type)), Generator: true,
		})
	}
	for _, p := range loaded.Plugins() {
		desc := p.Description()
		if declared := desc.GetProducer(); declared != nil {
			opts.Makers = append(opts.Makers, routing.Maker{
				Name: fmt.Sprintf("plugin %q", p.Name()), TypeURLs: declared.GetTypeUrls(),
				Only: desc.GetOutput() == nil && desc.GetTranslator() == nil && desc.GetEffector() == nil && desc.GetDatagenProvider() == nil,
			})
		}
		if desc.GetTranslator() != nil {
			translator := routing.PluginTranslator{Plugin: p.Plugin}
			if p.Config.Priority != nil {
				translator.Priority = *p.Config.Priority
			}
			opts.Plugins = append(opts.Plugins, translator)
		}
	}
	translators, err := routing.NewTranslators(opts)
	if err != nil || translators.Len() == 0 {
		return err
	}
	o.translators = translators
	if o.plugins == nil {
		if o.plugins, err = routing.NewOutputs(routing.OutputOptions{Telemetry: tel}); err != nil {
			return err // Safety net, as above.
		}
	}
	return o.plugins.Connect(translators, tel.MeterProvider)
}

// consumers returns where the generator of this name sends its telemetry.
func (o *runOutputs) consumers(name string, tel embed.TelemetrySettings) dispatch.EmbedConsumers {
	if o.plugins == nil {
		return consumersFor(o.builtIn, tel)
	}
	n := o.plugins.With(o.native(tel), name)
	return dispatch.EmbedConsumers{LogConsumer: n.Logs, MetricConsumer: n.Metrics, TraceConsumer: n.Traces, FlowConsumer: n.Flows}
}

// native returns the built-in outputs, by signal.
func (o *runOutputs) native(tel embed.TelemetrySettings) routing.Native {
	if o.builtIn == nil {
		return routing.Native{}
	}
	c := consumersFor(o.builtIn, tel)
	native := routing.Native{Logs: c.LogConsumer, Metrics: c.MetricConsumer, Traces: c.TraceConsumer, Flows: c.FlowConsumer}
	return native.Only(o.builtIn.SupportedTelemetry())
}

// entry returns the built-in output of the entry at i. There has to be one.
func (o *runOutputs) entry(i int) output.Output {
	if m, ok := o.builtIn.(*output.MultiOutput); ok {
		return m.Child(i)
	}
	return o.builtIn
}

// SetLaunched tells the built-in outputs when Blitz was launched.
func (o *runOutputs) SetLaunched(t time.Time) {
	if out, ok := o.builtIn.(interface{ SetLaunched(time.Time) }); ok {
		out.SetLaunched(t)
	}
}

// Stop stops all of them at the same time, after the translators in front of them.
func (o *runOutputs) Stop(ctx context.Context) error {
	var translatorErr, builtInErr, pluginErr error
	if o.translators != nil {
		translatorErr = o.translators.Stop(ctx)
	}
	var wg sync.WaitGroup
	if o.builtIn != nil {
		wg.Go(func() { builtInErr = o.builtIn.Stop(ctx) })
	}
	if o.plugins != nil {
		wg.Go(func() { pluginErr = o.plugins.Stop(ctx) })
	}
	wg.Wait()
	return errors.Join(translatorErr, builtInErr, pluginErr)
}

// SupportedTelemetry returns the signals that at least one of them takes.
func (o *runOutputs) SupportedTelemetry() []telemetry.Type {
	var all []telemetry.Type
	for _, s := range o.signals {
		for _, signal := range s.Signals {
			if !slices.Contains(all, signal) {
				all = append(all, signal)
			}
		}
	}
	return all
}

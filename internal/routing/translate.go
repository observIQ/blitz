package routing

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/pluginhost"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/telemetry"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// PluginTranslator is a plugin with the priority of its translations.
type PluginTranslator struct {
	// Plugin has been launched. One without the Translator capability is left alone.
	Plugin *pluginhost.Plugin
	// Priority decides between plugins that can translate the same type.
	Priority int32
}

// TranslatorOptions says what NewTranslators connects.
type TranslatorOptions struct {
	// Plugins are the plugins that can translate.
	Plugins []PluginTranslator
	// Makers are all sources of records in the run.
	Makers []Maker
	// Native are the consumers of the native signals.
	Native Native
	// Outputs are the plugins that deliver, or nil.
	Outputs *Outputs
	// Telemetry has the logger and the providers.
	Telemetry embed.TelemetrySettings
	// Clock times the waits. Nil is the real one.
	Clock clockwork.Clock
}

// Translators hands records that no output takes to plugins that turn them into
// others, which an output takes. Stop it after everything that makes records, and
// before the outputs.
type Translators struct {
	outputs []*pluginOutput
}

// NewTranslators decides which translations the run needs, see plan, and starts to
// wait for records. The plugins can be run later. Outputs.Connect makes the result
// known to the makers. The error is about all types that would go nowhere.
func NewTranslators(opts TranslatorOptions) (*Translators, error) {
	logger := opts.Telemetry.Logger
	if logger == nil {
		logger = zap.NewNop()
	}
	clock := opts.Clock
	if clock == nil {
		clock = clockwork.NewRealClock()
	}
	consumers := []Consumer{&nativeConsumer{native: opts.Native, timeout: writeTimeout}}
	names := []string{"the built-in outputs"}
	if opts.Outputs != nil {
		for _, o := range opts.Outputs.outputs {
			consumers, names = append(consumers, o), append(names, fmt.Sprintf("plugin %q", o.plugin.Name()))
		}
	}
	router, err := NewRouter(opts.Telemetry.MeterProvider, consumers...)
	if err != nil {
		return nil, err
	}
	var offers []offer
	for i, p := range opts.Plugins {
		for _, pair := range p.Plugin.Description().GetTranslator().GetTranslations() {
			offers = append(offers, offer{i, p.Plugin.Name(), p.Priority, pair.GetFromTypeUrl(), pair.GetToTypeUrl()})
		}
	}
	links, err := plan(opts.Makers, offers, func(typeURL string) bool { return len(router.byType[typeURL]) > 0 })
	if err != nil {
		return nil, err
	}

	t := &Translators{}
	turns := make([]chan struct{}, len(opts.Plugins))
	for _, l := range links {
		if turns[l.plugin] == nil {
			turns[l.plugin] = make(chan struct{}, 1)
		}
		o, err := newTranslation(opts.Plugins[l.plugin].Plugin, l, router.Source(l.name, []string{l.to}, logger), turns[l.plugin], opts.Telemetry, logger, clock)
		if err != nil { // Safety net: a broken meter provider.
			return nil, errors.Join(err, t.Stop(context.Background()))
		}
		t.outputs = append(t.outputs, o)
		var takers []string
		for _, c := range router.byType[l.to] {
			takers = append(takers, names[c])
		}
		logger.Info("records are translated", zap.String("plugin", l.name), zap.String("from", typeText(l.from)), zap.String("to", typeText(l.to)),
			zap.Strings("made_by", l.makers), zap.Strings("taken_by", takers))
	}
	for i, p := range opts.Plugins {
		if turns[i] == nil && p.Plugin.Description().GetTranslator() != nil {
			logger.Warn("nothing needs the translations of the plugin", zap.String("plugin", p.Plugin.Name()))
		}
	}
	return t, nil
}

// newTranslation returns a consumer of l.from. A full queue makes the maker wait, since
// there is no other way for its records.
func newTranslation(p outputPlugin, l link, onward *Source, turn chan struct{}, tel embed.TelemetrySettings, logger *zap.Logger, clock clockwork.Clock) (*pluginOutput, error) {
	pair := &pluginv1.Translation{FromTypeUrl: l.from, ToTypeUrl: l.to}
	o := &pluginOutput{
		plugin: p, kind: translatorType, types: []string{l.from}, alone: true, clock: clock, tel: tel,
		limit: maxRequest - proto.Size(&pluginv1.ConsumeRequest{Translation: pair}),
		pair:  pair, onward: onward, turn: turn,
	}
	// The name of the type keeps several translations of a plugin apart.
	return o.start(p.Name()+" "+messageName(l.from), logger)
}

// Len returns the number of types that are translated.
func (t *Translators) Len() int { return len(t.outputs) }

// Signals returns the native signals that come out of the translators.
func (t *Translators) Signals() []telemetry.Type {
	var signals []telemetry.Type
	for _, signal := range nativeSignals {
		if slices.ContainsFunc(t.outputs, func(o *pluginOutput) bool { return o.pair.GetToTypeUrl() == signal.typeURL }) {
			signals = append(signals, signal.telemetry)
		}
	}
	return signals
}

// Stop takes no more records, and has the ones that wait translated and handed on, for
// half of the time that ctx has, or ten seconds.
func (t *Translators) Stop(ctx context.Context) error { return stopAll(ctx, t.outputs) }

// SignalURLs returns the type URLs of native signals.
func SignalURLs(signals []telemetry.Type) []string {
	var urls []string
	for _, signal := range nativeSignals {
		if slices.Contains(signals, signal.telemetry) {
			urls = append(urls, signal.typeURL)
		}
	}
	return urls
}

// results ties the records that a batch was turned into to the batch. The plugin does
// not say which result belongs to which record, so if one is lost, none of the batch
// counts.
type results struct {
	counted bool // a record of the batch has a permit
	settled func(error)
	permit  count.Permit // for the results of the last try. The zero one is no permit.
	lost    bool         // an output refused a result
}

func newResults(counted bool, settled func(error)) *results {
	return &results{counted: counted, settled: settled}
}

// begin forgets an earlier try, whose results can still be on their way.
func (r *results) begin() {
	r.lost = false
	if r.counted {
		r.permit = count.NewPermit(r.settled)
	}
}

// settle has the permit wait for nothing but the outputs.
func (r *results) settle() {
	if r.lost {
		r.permit.Release()
	} else {
		r.permit.Commit()
	}
}

// translate is one try. Both calls belong together: a new process of the plugin knows
// nothing of a batch that the old one took.
func (o *pluginOutput) translate(ctx context.Context, req *pluginv1.ConsumeRequest, results *results) (map[int]string, error) {
	select {
	case o.turn <- struct{}{}:
		defer func() { <-o.turn }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	results.begin()
	resp, err := o.plugin.Consume(ctx, req)
	if err != nil {
		return nil, err
	}
	rejected, err := rejections(resp, len(req.GetRecords()))
	if err != nil {
		return nil, err
	}
	generate := &pluginv1.GenerateRequest{Purpose: &pluginv1.GenerateRequest_Translation{Translation: o.pair}}
	err = o.plugin.Generate(ctx, generate, func(records []*pluginv1.Record) error {
		if err := o.onward.Route(count.WithPermit(ctx, results.permit), records); err != nil {
			results.lost = true
			if !errors.Is(err, ErrDropped) { // Route has reported those.
				o.logger.Warn("an output did not take what the plugin translated", zap.Error(err))
			}
		}
		return ctx.Err()
	})
	if errors.Is(err, pluginhost.ErrNotRunning) {
		// Unlike before Consume, the batch may be the reason, so it was a try.
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	return rejected, err
}

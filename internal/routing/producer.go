package routing

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/generator/pacing"
	"github.com/observiq/blitz/internal/pluginhost"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/telemetry"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// DefaultRate is the time between ticks of a plugin without a rate, the same as
// that of a native generator.
const DefaultRate = time.Second

const (
	// restartPoll is the time between looks at a plugin that is restarting.
	restartPoll = 250 * time.Millisecond
	// firstPause and longestPause are the waits after a consumer failed.
	firstPause   = 10 * time.Millisecond
	longestPause = 5 * time.Second
	// stopTimeout is how long Stop waits at most.
	stopTimeout = 10 * time.Second
)

// PluginProducer is a plugin and how to run its Producer.
type PluginProducer struct {
	// Plugin has been launched and run. One without the Producer capability is
	// left alone.
	Plugin *pluginhost.Plugin
	// Rate is the time from the start of one tick to the start of the next. 0 is
	// DefaultRate.
	Rate time.Duration
}

// Options says what NewProducers connects.
type Options struct {
	// Plugins are the plugins whose records are wanted.
	Plugins []PluginProducer
	// Native are the consumers of the native signals.
	Native Native
	// Consumers take records as they are, next to Native. They may be the only ones
	// for a type, or get the native signals as well.
	Consumers []Consumer
	// Telemetry has the logger and the meter provider.
	Telemetry embed.TelemetrySettings
	// Clock times the ticks and is the time the plugins are told. Nil is the real
	// one.
	Clock clockwork.Clock
}

// Producers asks plugins for records, tick by tick, and routes them. It is an
// embed.ProducerModule, so a runtime can start and stop it like a generator. Stop it
// before the plugins and before the outputs.
type Producers struct {
	embed.ProducerMarker

	producers   []*producer
	logger      *zap.Logger
	stopTimeout time.Duration

	ctx    context.Context // ends with Stop
	cancel context.CancelFunc

	mu      sync.Mutex
	started bool
}

var _ embed.ProducerModule = (*Producers)(nil)

// NewProducers connects plugins with consumers. Nothing runs until Start.
func NewProducers(opts Options) (*Producers, error) {
	logger := opts.Telemetry.Logger
	if logger == nil {
		logger = zap.NewNop()
	}
	clock := opts.Clock
	if clock == nil {
		clock = clockwork.NewRealClock()
	}
	consumers := append([]Consumer{&nativeConsumer{native: opts.Native, timeout: writeTimeout}}, opts.Consumers...)
	router, err := NewRouter(opts.Telemetry.MeterProvider, consumers...)
	if err != nil {
		return nil, err
	}
	var producers []*producer
	for _, p := range opts.Plugins {
		if p.Rate < 0 {
			return nil, fmt.Errorf("plugin %q: the rate must not be negative, got %s", p.Plugin.Name(), p.Rate)
		}
		declared := p.Plugin.Description().GetProducer()
		if declared == nil {
			continue
		}
		source := router.Source(p.Plugin.Name(), declared.GetTypeUrls(), logger)
		producers = append(producers, newProducer(p.Plugin, source, cmp.Or(p.Rate, DefaultRate), clock))
	}
	return newModule(producers, logger), nil
}

func newModule(producers []*producer, logger *zap.Logger) *Producers {
	m := &Producers{producers: producers, logger: logger, stopTimeout: stopTimeout}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	return m
}

// Name returns the name of the module.
func (m *Producers) Name() string { return "plugins" }

// SetCountTracker makes every record take a permit of t. Call it before Start.
func (m *Producers) SetCountTracker(t *count.Tracker) {
	for _, p := range m.producers {
		p.tracker = t
	}
}

// UnconsumedType is a type that a plugin declares and that no consumer takes.
type UnconsumedType struct {
	Plugin  string
	TypeURL string
}

// Unconsumed returns the types whose records have nowhere to go, in the order of
// the plugins. Start warns about them, and their records are dropped. A caller that
// wants more than a warning asks before Start.
func (m *Producers) Unconsumed() []UnconsumedType {
	var all []UnconsumedType
	for _, p := range m.producers {
		for _, typeURL := range p.source.Unconsumed() {
			all = append(all, UnconsumedType{p.plugin.Name(), typeURL})
		}
	}
	return all
}

// Signals returns the native signals that the plugins declare, with an output or not.
func (m *Producers) Signals() []telemetry.Type {
	var signals []telemetry.Type
	for _, signal := range nativeSignals {
		for _, p := range m.producers {
			if _, declared := p.source.routes[signal.typeURL]; declared {
				signals = append(signals, signal.telemetry)
				break
			}
		}
	}
	return signals
}

// CheckCount returns an error for a run that could never end: it has a count, and
// every type its plugins make lacks a consumer. others says whether anything else
// uses up the count. Call it after SetCountTracker and before Start.
//
// This is the one place that decides so. Whatever gives more types a consumer has to
// be among the Options.Consumers by then.
func (m *Producers) CheckCount(others bool) error {
	if others {
		return nil
	}
	var errs []error
	for _, p := range m.producers {
		unconsumed := p.source.Unconsumed()
		if p.tracker == nil || len(unconsumed) < len(p.source.routes) {
			return nil
		}
		for _, typeURL := range unconsumed {
			errs = append(errs, fmt.Errorf("plugin %q makes %s, which no output takes", p.plugin.Name(), shorten(typeURL)))
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("nothing can reach the count of this run: %w", errors.Join(errs...))
}

// JoinCount adds the plugins that can use up the count of the run to its sources. Each
// can go on until it fails for good.
func (m *Producers) JoinCount(sources *count.Sources) {
	for _, p := range m.producers {
		if p.tracker != nil && len(p.source.Unconsumed()) < len(p.source.routes) {
			sources.Add(p.stuck)
		}
	}
}

func (p *producer) stuck() error {
	select {
	case <-p.ended:
		return p.failure // Nil if Blitz stops.
	default:
		return nil
	}
}

// Start starts the ticks of every plugin. The end of ctx does not stop them.
func (m *Producers) Start(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started || m.ctx.Err() != nil {
		return errors.New("the producers of the plugins were already started or stopped")
	}
	m.started = true
	for _, u := range m.Unconsumed() {
		m.logger.Warn("no output takes a type that a plugin makes, so its records are dropped",
			zap.String("plugin", u.Plugin), zap.String("type_url", shorten(u.TypeURL)))
	}
	for _, p := range m.producers {
		m.logger.Info("starting the producer of a plugin", zap.String("plugin", p.plugin.Name()), zap.Duration("rate", p.rate))
		go func() {
			defer close(p.ended)
			p.failure = p.run(m.ctx)
		}()
	}
	return nil
}

// Stop ends the ticks and waits for the records on their way, until ctx ends or for
// ten seconds. A consumer that ignores the end of its context can take longer, and
// is left behind then. The plugins keep running.
func (m *Producers) Stop(ctx context.Context) error {
	m.mu.Lock()
	m.cancel() // Under the lock, so that a Start at the same time comes before or fails.
	started := m.started
	m.mu.Unlock()
	if !started {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, m.stopTimeout)
	defer cancel()
	var stuck []error
	for _, p := range m.producers {
		select {
		case <-p.ended:
			continue
		default:
		}
		select {
		case <-p.ended:
		case <-ctx.Done():
			stuck = append(stuck, fmt.Errorf("a consumer still holds a record of plugin %q: %w", p.plugin.Name(), ctx.Err()))
		}
	}
	return errors.Join(stuck...)
}

// plugin is the part of pluginhost.Plugin that a producer uses.
type plugin interface {
	Name() string
	Status() pluginhost.Status
	Done() <-chan struct{}
	Generate(context.Context, *pluginv1.GenerateRequest, func([]*pluginv1.Record) error) error
}

// producer runs the ticks of one plugin. A plugin takes one Generate at a time, so
// it has one goroutine, and no workers.
type producer struct {
	plugin  plugin
	source  *Source
	rate    time.Duration
	clock   clockwork.Clock
	logger  *zap.Logger    // says each thing once a minute at most
	tracker *count.Tracker // nil without a count. Set before run.
	ended   chan struct{}  // closed after run
	failure error          // what run returned, once ended is closed

	// calm paces the records after a consumer failed. Only run uses it.
	calm *backoff.ExponentialBackOff
}

func newProducer(plugin plugin, source *Source, rate time.Duration, clock clockwork.Clock) *producer {
	calm := backoff.NewExponentialBackOff(
		backoff.WithInitialInterval(firstPause), backoff.WithMaxInterval(longestPause), backoff.WithMultiplier(2),
		backoff.WithRandomizationFactor(0), backoff.WithMaxElapsedTime(0))
	return &producer{
		plugin: plugin, source: source, rate: rate, clock: clock, calm: calm, ended: make(chan struct{}),
		logger: source.logger.WithOptions(zap.WrapCore(func(core zapcore.Core) zapcore.Core {
			return zapcore.NewSamplerWithOptions(core, time.Minute, 1, 0)
		})),
	}
}

// errEnough ends a tick early, because the run needs no more records.
var errEnough = errors.New("no more records are needed")

// run returns when ctx ends or the plugin is gone, with an error if the plugin has
// failed for good.
func (p *producer) run(ctx context.Context) error {
	metrics, name := p.source.router.metrics, p.plugin.Name()
	retry := pacing.NewWriteBackoff(p.rate, nil)

	index := uint64(0)
	due := p.clock.Now().Add(p.rate)
	for {
		if !p.awaitTick(ctx, due.Sub(p.clock.Now())) {
			return p.farewell(ctx)
		}
		permit, wait, ok := p.tracker.Acquire()
		if !ok {
			select {
			case <-wait:
				continue
			case <-p.plugin.Done():
			case <-ctx.Done():
			}
			return p.farewell(ctx)
		}
		began := p.clock.Now()
		if began.Sub(due) >= p.rate {
			due = began // Missed ticks are not made up for.
		}
		err := p.tick(ctx, index, began, permit)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, pluginhost.ErrNotRunning) {
			// The plugin did not see this tick, so it stays the next one.
			due = p.clock.Now().Add(restartPoll)
			continue
		}
		index++
		now := p.clock.Now()
		if err != nil {
			metrics.BlitzPluginTicksCounter.Add(ctx, 1, name, tickResultFailed)
			p.logger.Warn("a tick of the plugin failed", zap.Uint64("tick", index-1), zap.Error(err))
			due = now.Add(retry.NextBackOff())
			continue
		}
		metrics.BlitzPluginTicksCounter.Add(ctx, 1, name, tickResultCompleted)
		retry.Reset()
		if due = due.Add(p.rate); now.After(due) {
			metrics.BlitzPluginTickOverrunsCounter.Add(ctx, 1, name)
		}
	}
}

// awaitTick reports whether the next tick is due. It is not when ctx has ended or the
// plugin is gone.
func (p *producer) awaitTick(ctx context.Context, d time.Duration) bool {
	timer := p.clock.NewTimer(max(d, 0))
	defer timer.Stop()
	select {
	case <-timer.Chan():
	case <-p.plugin.Done():
		return false
	case <-ctx.Done():
	}
	return ctx.Err() == nil
}

// farewell is how run ends when no more ticks come.
func (p *producer) farewell(ctx context.Context) error {
	status := p.plugin.Status()
	if ctx.Err() != nil || status.State != pluginhost.StateFailed {
		return nil
	}
	p.logger.Error("the plugin failed for good, so no more records come from it")
	return fmt.Errorf("plugin %q failed for good: %w", p.plugin.Name(), status.Err)
}

// tick asks for the records of one tick and routes them as they come. In a counted
// run every record needs a permit. The first one is there before the plugin is
// asked, so that nobody makes records that are not wanted.
func (p *producer) tick(ctx context.Context, index uint64, at time.Time, permit count.Permit) error {
	held := true
	defer func() {
		if held {
			permit.Release()
		}
	}()
	req := &pluginv1.GenerateRequest{Purpose: &pluginv1.GenerateRequest_Tick{Tick: &pluginv1.Tick{
		Index: index, Time: timestamppb.New(at),
	}}}
	err := p.plugin.Generate(ctx, req, func(records []*pluginv1.Record) error {
		if p.tracker == nil {
			return p.pace(ctx, p.source.Route(ctx, records))
		}
		for i := range records {
			if !held {
				if permit, _, held = p.tracker.Acquire(); !held {
					return errEnough
				}
			}
			err := p.source.Route(count.WithPermit(ctx, permit), records[i:i+1])
			held = false
			if err != nil {
				permit.Release()
			} else {
				permit.Commit()
			}
			if err := p.pace(ctx, err); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, errEnough) {
		return nil
	}
	return err
}

// pace waits after a consumer failed, longer each time in a row. The plugin waits
// with it. The error of Route is dealt with here, and the one that pace returns ends
// the tick.
func (p *producer) pace(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, ErrDropped):
		return nil // The consumers are fine, and Route has reported it.
	case err != nil:
		p.logger.Warn("an output did not take a record of the plugin", zap.Error(err))
		return p.sleep(ctx, p.calm.NextBackOff())
	}
	p.calm.Reset()
	return nil
}

// sleep returns an error when ctx ends first.
func (p *producer) sleep(ctx context.Context, d time.Duration) error {
	if d > 0 {
		timer := p.clock.NewTimer(d)
		defer timer.Stop()
		select {
		case <-timer.Chan():
		case <-ctx.Done():
		}
	}
	return ctx.Err()
}

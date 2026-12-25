// Package hardware reports the health of a simulated machine's components, such as
// its power supplies, fans and disks, in the metrics of the OpenTelemetry hardware
// conventions (semantic conventions 1.45.0, where they have Development status).
package hardware

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/generator/resource"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/generator/pacing"
	"github.com/observiq/blitz/telemetry"
	"go.uber.org/zap"
)

const generatorType = "hardware"

// Config configures the hardware generator.
type Config struct {
	// Logger is the zap logger used for diagnostic output. Required.
	Logger *zap.Logger
	// Rate is the scrape interval. Required, > 0.
	Rate time.Duration
	// Machine is the simulated machine whose hardware is reported, as
	// datagen.Environment.Machines has it. Required, with its hardware.
	Machine datagen.Machine
	// Hook tells the state of that machine and of its components. Nil means that
	// nothing happens to them.
	Hook *condition.Hook
	// Launched is when Blitz was launched. The counters of a device without a
	// management controller began then, or at its last reboot. Zero means now.
	Launched time.Time
	// Consumer receives every scraped batch. Required.
	Consumer embed.MetricConsumer
	// Telemetry supplies the OTel providers blitz routes its own
	// self-telemetry through. The zero value falls back to the process
	// global providers.
	Telemetry embed.TelemetrySettings
}

// Generator implements embed.ProducerModule for hardware metrics. One generator
// speaks for one machine, with one worker.
type Generator struct {
	embed.ProducerMarker

	logger   *zap.Logger
	load     *pacing.Load
	machine  *machine
	static   *resource.StaticResources
	consumer embed.MetricConsumer
	metrics  *generator.Metrics
	wg       sync.WaitGroup
	stopCh   chan struct{}
	tracker  *count.Tracker
}

var _ embed.ProducerModule = (*Generator)(nil)

// New creates a hardware generator. It has no seed: the readings follow from the
// machine and the time alone.
func New(cfg Config) (*Generator, error) {
	if cfg.Logger == nil {
		return nil, errors.New("logger cannot be nil")
	}
	if cfg.Consumer == nil {
		return nil, errors.New("MetricConsumer cannot be nil")
	}
	if cfg.Rate <= 0 {
		return nil, fmt.Errorf("rate must be greater than 0, got %s", cfg.Rate)
	}
	if len(cfg.Machine.Hardware()) == 0 {
		return nil, fmt.Errorf("machine %q has no hardware to report on", cfg.Machine.ID)
	}
	if cfg.Launched.IsZero() {
		cfg.Launched = cfg.Hook.Time()
	}
	metrics, err := generator.NewMetrics(cfg.Telemetry.MeterProvider)
	if err != nil {
		return nil, fmt.Errorf("build generator metrics: %w", err)
	}
	load := pacing.NewLoad(1, cfg.Rate)
	load.FixWorkers("a machine has one that reads its sensors")
	return &Generator{
		logger:   cfg.Logger.Named("generator-hardware"),
		load:     load,
		machine:  newMachine(cfg.Machine, cfg.Hook, cfg.Launched),
		static:   resource.FromMachine(cfg.Machine, generatorType).Under(cfg.Hook),
		consumer: cfg.Consumer,
		metrics:  metrics,
		stopCh:   make(chan struct{}),
	}, nil
}

// Source is what the generator speaks for: the machine, or its management
// controller when it has one, which outlives the operating system.
func Source(m datagen.Machine, hook *condition.Hook) condition.Source {
	s := condition.Source{Hook: hook, Share: 1, Steady: true}
	for _, h := range m.Hardware() {
		s.OutOfBand = s.OutOfBand || h.ManagementController != ""
	}
	return s
}

// Name returns the module identifier for ProducerModule.
func (g *Generator) Name() string { return generatorType }

// Load is how much the generator sends, which can change while it runs.
func (g *Generator) Load() *pacing.Load { return g.load }

// SetCountTracker sets the count tracker for finite generation.
func (g *Generator) SetCountTracker(tracker *count.Tracker) { g.tracker = tracker }

// SupportedTelemetry returns the telemetry types this generator produces.
func (g *Generator) SupportedTelemetry() []telemetry.Type {
	return []telemetry.Type{telemetry.Metrics}
}

// Start launches the single worker.
func (g *Generator) Start(_ context.Context) error {
	_, rate := g.load.Get()
	g.logger.Info("Starting hardware generator",
		zap.Duration("rate", rate),
		zap.String("machine", g.machine.id),
		zap.Int("components", g.machine.components()),
		zap.Bool("management_controller", g.machine.source.OutOfBand),
	)
	g.load.Start(func(int) {
		g.wg.Add(1)
		go g.worker()
	}, g.metrics.WorkersRecorder(generatorType))
	return nil
}

// Stop signals the worker to drain and waits for it to exit.
func (g *Generator) Stop(ctx context.Context) error {
	g.logger.Info("Stopping hardware generator")
	g.load.Stop()
	close(g.stopCh)
	g.metrics.BlitzGeneratorActiveWorkersGauge.Record(ctx, 0, generatorType)

	done := make(chan struct{})
	go func() {
		g.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		g.logger.Info("Hardware generator stopped")
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *Generator) worker() {
	defer g.wg.Done()
	ticker := g.load.Ticker(0, g.machine.source)
	defer ticker.Stop()
	for {
		select {
		case <-g.stopCh:
			return
		case <-ticker.Changed():
			if !ticker.Adapt(g.stopCh) {
				return
			}
		case <-ticker.C:
			if !ticker.Hold() {
				g.scrape()
			}
		}
	}
}

// scrape sends one batch with every reading of the machine. It takes one permit.
func (g *Generator) scrape() {
	permit, _, ok := g.tracker.Acquire()
	if !ok {
		return
	}
	ctx := count.WithPermit(context.Background(), permit)
	points := g.machine.points(g.static.Record())
	if err := g.consumer.ConsumeMetrics(ctx, points); err != nil {
		g.logger.Error("Consume metrics error", zap.Error(err))
		g.metrics.BlitzGeneratorWriteErrorsCounter.Add(ctx, 1, generatorType)
		permit.Release()
		return
	}
	g.metrics.BlitzGeneratorEntriesCounter.Add(ctx, int64(len(points)), generatorType)
	permit.Commit()
}

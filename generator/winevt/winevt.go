package winevt

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/generator/pacing"
	"github.com/observiq/blitz/internal/generators/winevt/templates"
	"github.com/observiq/blitz/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
)

const componentName = "winevt"

// WinevtGenerator generates Windows Event XML logs using templates.
// It is deprecated, so config.LoadModules refuses it. Use generator/wel instead.
type WinevtGenerator struct {
	embed.ProducerMarker

	logger   *zap.Logger
	load     *pacing.Load
	consumer embed.LogConsumer

	wg      sync.WaitGroup
	stopCh  chan struct{}
	tracker *count.Tracker
	metrics *generator.Metrics
}

// New creates a new Windows Event generator. The consumer receives each
// generated record as a size-1 batch via ConsumeLogs.
func New(logger *zap.Logger, workers int, rate time.Duration, consumer embed.LogConsumer, tel embed.TelemetrySettings) (*WinevtGenerator, error) {
	if logger == nil {
		return nil, fmt.Errorf("logger cannot be nil")
	}
	if workers < 1 {
		return nil, fmt.Errorf("workers must be 1 or greater, got %d", workers)
	}
	if consumer == nil {
		return nil, fmt.Errorf("consumer cannot be nil")
	}

	metrics, err := generator.NewMetrics(tel.MeterProvider)
	if err != nil {
		return nil, fmt.Errorf("build generator metrics: %w", err)
	}

	return &WinevtGenerator{
		logger:   logger,
		load:     pacing.NewLoad(workers, rate),
		consumer: consumer,
		metrics:  metrics,
		stopCh:   make(chan struct{}),
	}, nil
}

// Name returns the module identifier.
func (g *WinevtGenerator) Name() string { return componentName }

// Start starts the Windows Event generator.
func (g *WinevtGenerator) Start(_ context.Context) error {
	workers, rate := g.load.Get()
	g.logger.Info("Starting Windows Event generator",
		zap.Int("workers", workers),
		zap.Duration("rate", rate),
	)

	g.load.Start(func(id int) {
		g.wg.Add(1)
		go g.worker(id) // #nosec G118 -- workers are bounded by Stop() and the WaitGroup, not the Start context
	}, g.metrics.WorkersRecorder(componentName))
	return nil
}

// Stop stops the generator.
func (g *WinevtGenerator) Stop(ctx context.Context) error {
	g.logger.Info("Stopping Windows Event generator")
	g.load.Stop()

	g.metrics.BlitzGeneratorActiveWorkersGauge.Record(ctx, 0, componentName)

	close(g.stopCh)

	done := make(chan struct{})
	go func() {
		g.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		g.logger.Info("All workers stopped gracefully")
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop cancelled due to context cancellation: %w", ctx.Err())
	}
}

// Load is how much the generator sends, which can change while it runs.
func (g *WinevtGenerator) Load() *pacing.Load { return g.load }

// SetCountTracker sets the finite generation count tracker.
func (g *WinevtGenerator) SetCountTracker(t *count.Tracker) {
	g.tracker = t
}

func (g *WinevtGenerator) worker(workerID int) {
	defer g.wg.Done()
	g.logger.Debug("Starting worker", zap.Int("worker_id", workerID))

	backoffConfig := g.load.Backoff(workerID, nil)

	// Drive the timer from this goroutine only. backoff.ExponentialBackOff is
	// not safe for concurrent use, so we never hand it to backoff.NewTicker's
	// internal goroutine; instead we own every NextBackOff/Reset call here.
	timer := time.NewTimer(backoffConfig.NextBackOff())
	defer timer.Stop()

	for {
		select {
		case <-g.stopCh:
			g.logger.Debug("Worker stopping", zap.Int("worker_id", workerID))
			return
		case <-backoffConfig.Changed():
			if !backoffConfig.Adapt(g.stopCh, timer) {
				return
			}
		case <-timer.C:
			permit, wait, ok := g.tracker.Acquire()
			if !ok {
				if !pacing.AwaitWake(g.stopCh, wait, backoffConfig, timer) {
					return
				}
				continue
			}
			if err := g.generateAndWrite(count.WithPermit(context.Background(), permit)); err != nil {
				g.logger.Error("Failed to write log", zap.Int("worker_id", workerID), zap.Error(err))
				permit.Release()
				timer.Reset(backoffConfig.NextBackOff())
				continue
			}
			permit.Commit()
			backoffConfig.Reset()
			timer.Reset(backoffConfig.NextBackOff())
		}
	}
}

func (g *WinevtGenerator) generateAndWrite(ctx context.Context) error {
	data, err := templates.RenderTemplate(templates.RenderOptions{})
	if err != nil {
		g.recordWriteError("unknown", err)
		return fmt.Errorf("render template: %w", err)
	}

	g.metrics.BlitzGeneratorEntriesCounter.Add(context.Background(), 1, componentName)

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	logRecord := embed.LogRecord{
		Message: data,
		Metadata: embed.LogRecordMetadata{
			Severity:         "WARN",
			SplunkSourceType: "XmlWinEventLog",
		},
	}

	if err := g.consumer.ConsumeLogs(ctx, []embed.LogRecord{logRecord}); err != nil {
		errorType := "unknown"
		if ctx.Err() == context.DeadlineExceeded {
			errorType = "timeout"
		}
		g.recordWriteError(errorType, err)
		return err
	}
	return nil
}

func (g *WinevtGenerator) recordWriteError(errorType string, _ error) {
	g.metrics.BlitzGeneratorWriteErrorsCounter.Add(context.Background(), 1, componentName,
		metric.WithAttributeSet(attribute.NewSet(attribute.String("error_type", errorType))),
	)
}

// SupportedTelemetry returns the telemetry types this generator produces.
func (g *WinevtGenerator) SupportedTelemetry() []telemetry.Type {
	return []telemetry.Type{telemetry.Logs}
}

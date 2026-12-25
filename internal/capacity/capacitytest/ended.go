package capacitytest

import (
	"context"
	"testing"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// Ended checks what an output does with records after the end of the measurement: they
// are neither delivered nor failed.
type Ended struct {
	Tel    embed.TelemetrySettings
	Logger *zap.Logger

	logs   *observer.ObservedLogs
	reader *sdkmetric.ManualReader
	meter  *capacity.Meter
}

// NewEnded returns the telemetry to make the output with.
func NewEnded() *Ended {
	core, logs := observer.New(zap.WarnLevel)
	reader := sdkmetric.NewManualReader()
	logger := zap.New(core)
	return &Ended{
		Tel:    embed.TelemetrySettings{Logger: logger, MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))},
		Logger: logger, logs: logs, reader: reader,
	}
}

// Require writes records to o in a measurement that has ended. received are the metrics
// that count what the generator handed over, so they may rise. If the output sends in the
// background, it has to do so before flush returns, or on its own.
func (e *Ended) Require(t *testing.T, o capacity.Output, write func(context.Context) error, flush func(), received ...string) {
	t.Helper()
	e.meter = capacity.NewMeter(1<<20, clockwork.NewRealClock())
	e.meter.Stop(capacity.StopTime, "")
	o.Measure(e.meter)
	var permits []count.Permit
	for range 3 {
		ctx, p := counttest.Held(t)
		require.NoError(t, write(ctx), "the generator would report a failure")
		p.Commit()
		permits = append(permits, p)
	}
	flush()
	for _, p := range permits {
		require.True(t, counttest.Settled(p))
		require.False(t, p.Delivered(), "it was not sent")
	}
	e.RequireSilence(t, received...)
}

// RequireSilence fails if there was a warning, or if a metric other than those counted
// something, or if the measurement did.
func (e *Ended) RequireSilence(t *testing.T, received ...string) {
	t.Helper()
	require.Empty(t, e.logs.All())
	var all metricdata.ResourceMetrics
	require.NoError(t, e.reader.Collect(context.Background(), &all))
	for _, scope := range all.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, point := range data.DataPoints {
					if point.Value != 0 {
						require.Contains(t, received, m.Name)
					}
				}
			case metricdata.Sum[float64]:
				for _, point := range data.DataPoints {
					if point.Value != 0 {
						require.Contains(t, received, m.Name)
					}
				}
			case metricdata.Histogram[int64]:
				require.Empty(t, data.DataPoints, m.Name)
			case metricdata.Histogram[float64]:
				require.Empty(t, data.DataPoints, m.Name)
			}
		}
	}
	require.Zero(t, e.meter.Totals(), "the report counts it")
	reason, detail := e.meter.Stopped()
	require.Equal(t, capacity.StopTime, reason)
	require.Empty(t, detail)
}

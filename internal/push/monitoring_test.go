package push

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/observiq/blitz/embed"
)

func TestTheNumberOfConnectionsIsAMetric(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	h := NewHub(HubOptions{OutputType: "test", Telemetry: embed.TelemetrySettings{
		MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
	}})
	requireConnections := func(want int64) {
		t.Helper()
		var all metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(t.Context(), &all))
		require.Len(t, all.ScopeMetrics, 1)
		require.Len(t, all.ScopeMetrics[0].Metrics, 1)
		m := all.ScopeMetrics[0].Metrics[0]
		require.Equal(t, "blitz.push.connections", m.Name)
		points := m.Data.(metricdata.Gauge[int64]).DataPoints
		require.Len(t, points, 1)
		require.Equal(t, attribute.NewSet(attribute.String("output_type", "test")), points[0].Attributes)
		require.Equal(t, want, points[0].Value)
	}
	requireConnections(0)
	a, err := h.Connect("a")
	require.NoError(t, err)
	_, err = h.Connect("b")
	require.NoError(t, err)
	requireConnections(2)
	a.Close()
	requireConnections(1)
	stop(t, h)
	requireConnections(0)
}

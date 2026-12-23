package blitzplugin_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/recordwire"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBlitzReadsEveryKindOfRecord sends each through the code with which Blitz itself
// reads it. Blitz drops a record that it cannot read, so a gap here shows nowhere else. Set
// every field that Blitz needs, and add new kinds.
func TestBlitzReadsEveryKindOfRecord(t *testing.T) {
	type maker interface {
		Record() (*blitzplugin.Record, error)
	}
	decoded := func(m maker, decode func(*blitzplugin.Record) (any, error)) any {
		t.Helper()
		record, err := m.Record()
		require.NoError(t, err)
		got, err := decode(record)
		require.NoErrorf(t, err, "%T", m)
		return got
	}
	metric := func(record *blitzplugin.Record) (any, error) { return recordwire.DecodeMetric(record) }

	log := decoded(blitzplugin.LogRecord{Time: noon, Body: "badge 7", Resource: resource},
		func(record *blitzplugin.Record) (any, error) { return recordwire.DecodeLog(record) }).(embed.LogRecord)
	assert.Equal(t, "badge 7", log.Message)

	gauge := decoded(blitzplugin.Gauge{Name: "battery", Value: 0.5, Time: noon, Resource: resource}, metric).(embed.MetricPoint)
	assert.Equal(t, embed.MetricTypeGauge, gauge.Type)
	assert.Equal(t, 0.5, *gauge.DoubleValue)
	counter := decoded(blitzplugin.Counter{Name: "alarms", Value: 3, Time: noon, Resource: resource}, metric).(embed.MetricPoint)
	assert.EqualValues(t, 3, *counter.IntValue)

	low, high := 0.5, 7.5
	histogram := decoded(blitzplugin.Histogram{
		Name: "latency", Bounds: []float64{1, 5}, BucketCounts: []uint64{1, 2, 1}, Sum: 14, Min: &low, Max: &high, Time: noon, Resource: resource,
	}, metric).(embed.MetricPoint)
	assert.Equal(t, []any{uint64(4), 14.0, 0.5, 7.5},
		[]any{histogram.HistogramCount, histogram.HistogramSum, histogram.HistogramMin, histogram.HistogramMax})
	empty := decoded(blitzplugin.Histogram{Name: "latency", Bounds: []float64{1}, BucketCounts: []uint64{0, 0}, Time: noon, Resource: resource}, metric)
	assert.Zero(t, empty.(embed.MetricPoint).HistogramCount, "without observations there is no min and max")

	span := decoded(blitzplugin.Span{
		Name: "open", TraceID: bytes.Repeat([]byte{1}, 16), SpanID: bytes.Repeat([]byte{2}, 8), StartTime: noon, EndTime: noon.Add(time.Second), Resource: resource,
	}, func(record *blitzplugin.Record) (any, error) { return recordwire.DecodeSpan(record) }).(embed.Span)
	assert.Equal(t, "open", span.Name)

	conversation := decoded(flow(), func(record *blitzplugin.Record) (any, error) { return recordwire.DecodeFlow(record) }).(embed.FlowRecord)
	assert.Equal(t, flow().Packets, conversation.Packets)
}

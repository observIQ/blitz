package recordwire

import (
	"errors"
	"fmt"
	"math"
	"math/big"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/otlptext"
	"github.com/observiq/blitz/internal/prommap"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
)

const cumulativeTemporality = metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE

// EncodeMetric converts a metric data point.
func EncodeMetric(point embed.MetricPoint) (*pluginv1.Record, error) {
	metric := &metricspb.Metric{Name: otlptext.Valid(point.Name), Description: otlptext.Valid(point.Description), Unit: otlptext.Valid(point.Unit)}
	switch point.Type {
	case embed.MetricTypeGauge:
		metric.Data = &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: encodeNumber(point)}}
	case embed.MetricTypeSum, embed.MetricTypeCounter:
		points := encodeNumber(point)
		points[0].StartTimeUnixNano = nanos(point.Metadata.StartTime)
		metric.Data = &metricspb.Metric_Sum{Sum: &metricspb.Sum{
			DataPoints:             points,
			AggregationTemporality: cumulativeTemporality,
			IsMonotonic:            point.Type == embed.MetricTypeCounter,
		}}
	case embed.MetricTypeHistogram:
		metric.Data = &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{
			AggregationTemporality: cumulativeTemporality,
			DataPoints: []*metricspb.HistogramDataPoint{{
				StartTimeUnixNano: nanos(point.Metadata.StartTime),
				TimeUnixNano:      nanos(point.Metadata.Timestamp),
				Attributes:        encodeAttributes(point.Metadata.Attributes),
				Count:             point.HistogramCount,
				Sum:               &point.HistogramSum,
				Min:               &point.HistogramMin,
				Max:               &point.HistogramMax,
				ExplicitBounds:    point.HistogramBucketBounds,
				BucketCounts:      point.HistogramBucketCounts,
			}},
		}}
	default:
		return nil, fmt.Errorf("metric %q has the unknown type %q", point.Name, point.Type)
	}
	return pack(MetricsURL, &metricspb.ResourceMetrics{
		Resource:     encodeResource(point.Metadata.Resource),
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{metric}}},
	})
}

func encodeNumber(point embed.MetricPoint) []*metricspb.NumberDataPoint {
	dp := &metricspb.NumberDataPoint{
		TimeUnixNano: nanos(point.Metadata.Timestamp),
		Attributes:   encodeAttributes(point.Metadata.Attributes),
	}
	if point.IntValue != nil {
		dp.Value = &metricspb.NumberDataPoint_AsInt{AsInt: *point.IntValue}
	} else if point.DoubleValue != nil {
		dp.Value = &metricspb.NumberDataPoint_AsDouble{AsDouble: *point.DoubleValue}
	}
	return []*metricspb.NumberDataPoint{dp}
}

// DecodeMetric converts a record of type MetricsURL.
func DecodeMetric(rec *pluginv1.Record) (point embed.MetricPoint, err error) {
	var payload metricspb.ResourceMetrics
	if err := unpack(rec, MetricsURL, &payload); err != nil {
		return point, err
	}
	scope, err := only("scope", payload.GetScopeMetrics())
	if err != nil {
		return point, err
	}
	metric, err := only("metric", scope.GetMetrics())
	if err != nil {
		return point, err
	}
	point = embed.MetricPoint{Name: metric.GetName(), Description: metric.GetDescription(), Unit: metric.GetUnit()}
	point.Metadata.Resource = decodeAttributes(payload.GetResource().GetAttributes())

	switch data := metric.GetData().(type) {
	case *metricspb.Metric_Gauge:
		point.Type = embed.MetricTypeGauge
		err = decodeNumber(&point, data.Gauge.GetDataPoints())
	case *metricspb.Metric_Sum:
		point.Type = embed.MetricTypeSum
		if data.Sum.GetIsMonotonic() {
			point.Type = embed.MetricTypeCounter
		}
		if err = checkTemporality(data.Sum.GetAggregationTemporality()); err == nil {
			err = decodeNumber(&point, data.Sum.GetDataPoints())
		}
		if err == nil {
			point.Metadata.StartTime = fromNanos(data.Sum.GetDataPoints()[0].GetStartTimeUnixNano())
		}
	case *metricspb.Metric_Histogram:
		point.Type = embed.MetricTypeHistogram
		if err = checkTemporality(data.Histogram.GetAggregationTemporality()); err == nil {
			err = decodeHistogram(&point, data.Histogram.GetDataPoints())
		}
	default:
		err = fmt.Errorf("the kind of metric %q is not a gauge, a sum or a histogram", metric.GetName())
	}
	return point, err
}

// checkTemporality refuses increments, which the outputs would take for totals.
func checkTemporality(t metricspb.AggregationTemporality) error {
	if t != cumulativeTemporality {
		return fmt.Errorf("the metric is %s, and only cumulative ones are supported", t)
	}
	return nil
}

// checkRecorded refuses the point that says that a series has ended. The native types
// have no such point, so the outputs would write a 0 that nobody measured.
func checkRecorded(flags uint32) error {
	if flags&uint32(metricspb.DataPointFlags_DATA_POINT_FLAGS_NO_RECORDED_VALUE_MASK) != 0 {
		return errors.New("the data point has the flag for no recorded value, which the outputs cannot show")
	}
	return nil
}

func decodeNumber(point *embed.MetricPoint, points []*metricspb.NumberDataPoint) error {
	dp, err := only("data point", points)
	if err != nil {
		return err
	}
	if err := checkRecorded(dp.GetFlags()); err != nil {
		return err
	}
	switch v := dp.GetValue().(type) {
	case *metricspb.NumberDataPoint_AsInt:
		point.IntValue = &v.AsInt
	case *metricspb.NumberDataPoint_AsDouble:
		point.DoubleValue = &v.AsDouble
	default:
		return errors.New("the data point has no value")
	}
	point.Metadata.Timestamp = fromNanos(dp.GetTimeUnixNano())
	point.Metadata.Attributes = decodeTexts(dp.GetAttributes())
	return nil
}

// checkCount refuses a count that is not the sum of the buckets. Prometheus takes the
// +Inf bucket from the count, so its buckets would fall, or show values that nobody
// measured. Without buckets there is nothing to compare.
func checkCount(count uint64, buckets []uint64) error {
	if len(buckets) == 0 {
		return nil
	}
	left, matches := count, true
	for _, n := range buckets {
		matches = matches && n <= left // so that a sum over 64 bits does not pass
		left -= n
	}
	if matches && left == 0 {
		return nil
	}
	sum := new(big.Int)
	for _, n := range buckets {
		sum.Add(sum, new(big.Int).SetUint64(n))
	}
	return fmt.Errorf("the count of the histogram is %d, but its buckets hold %d", count, sum)
}

func decodeHistogram(point *embed.MetricPoint, points []*metricspb.HistogramDataPoint) error {
	dp, err := only("data point", points)
	if err != nil {
		return err
	}
	if err := checkRecorded(dp.GetFlags()); err != nil {
		return err
	}
	bounds, counts := len(dp.GetExplicitBounds()), len(dp.GetBucketCounts())
	if counts != bounds+1 && (counts != 0 || bounds != 0) {
		return fmt.Errorf("the histogram has %d bucket counts for %d bounds, and needs one more than bounds", counts, bounds)
	}
	if err := checkCount(dp.GetCount(), dp.GetBucketCounts()); err != nil {
		return err
	}
	for i, bound := range dp.GetExplicitBounds() {
		// OTLP leaves out the bound of the last bucket, +Inf. With it, Prometheus would
		// get two buckets up to there.
		if math.IsNaN(bound) || math.IsInf(bound, 0) || i > 0 && dp.GetExplicitBounds()[i-1] >= bound {
			return fmt.Errorf("the bounds of the histogram have to rise and be finite, but they are %v", dp.GetExplicitBounds())
		}
	}
	if dp.GetCount() > 0 && (dp.Sum == nil || dp.Min == nil || dp.Max == nil) {
		// The native type has no way to leave one out, and 0 would be made up.
		return errors.New("the histogram has observations, but not all of sum, min and max")
	}
	point.HistogramCount = dp.GetCount()
	point.HistogramSum, point.HistogramMin, point.HistogramMax = dp.GetSum(), dp.GetMin(), dp.GetMax()
	point.HistogramBucketBounds, point.HistogramBucketCounts = dp.GetExplicitBounds(), dp.GetBucketCounts()
	point.Metadata.StartTime = fromNanos(dp.GetStartTimeUnixNano())
	point.Metadata.Timestamp = fromNanos(dp.GetTimeUnixNano())
	point.Metadata.Attributes = decodeTexts(dp.GetAttributes())
	return nil
}

// decodeTexts returns the attributes of a metric, which are all text in a native
// record.
func decodeTexts(kvs []*commonpb.KeyValue) map[string]string {
	if len(kvs) == 0 {
		return nil
	}
	m := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		v := decodeValue(kv.GetValue())
		line, ok := asLine(v)
		if !ok {
			line = prommap.AttrString(v)
		}
		m[kv.GetKey()] = line
	}
	return m
}

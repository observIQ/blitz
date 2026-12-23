package routing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/recordwire"
	"github.com/observiq/blitz/output"
	"github.com/observiq/blitz/output/promrw"
	"github.com/observiq/blitz/output/promscrape"
	"github.com/observiq/blitz/output/stdout"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/telemetry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"go.uber.org/zap"
	"google.golang.org/protobuf/types/known/anypb"
)

// collector takes every native signal and keeps it.
type collector struct {
	fail func(ctx context.Context, message string) error // for logs

	mu      sync.Mutex
	calls   int
	logs    []embed.LogRecord
	metrics []embed.MetricPoint
	spans   []embed.Span
	flows   []embed.FlowRecord
}

func keep[T any](c *collector, to *[]T, records []T) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	*to = append(*to, records...)
	return nil
}

func (c *collector) ConsumeLogs(ctx context.Context, records []embed.LogRecord) error {
	if c.fail != nil {
		if err := c.fail(ctx, records[0].Message); err != nil {
			return err
		}
	}
	return keep(c, &c.logs, records)
}

func (c *collector) ConsumeMetrics(_ context.Context, points []embed.MetricPoint) error {
	return keep(c, &c.metrics, points)
}

func (c *collector) ConsumeTraces(_ context.Context, spans []embed.Span) error {
	return keep(c, &c.spans, spans)
}

func (c *collector) ConsumeFlows(_ context.Context, flows []embed.FlowRecord) error {
	return keep(c, &c.flows, flows)
}

func (c *collector) native() Native { return Native{Logs: c, Metrics: c, Traces: c, Flows: c} }

func (c *collector) messages() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, rec := range c.logs {
		out = append(out, rec.Message)
	}
	return out
}

func consumerOf(n Native) *nativeConsumer {
	return &nativeConsumer{native: n, timeout: writeTimeout}
}

func oneOfEach(t testing.TB) []*pluginv1.Record {
	t.Helper()
	value := 1.5
	metric, err := recordwire.EncodeMetric(embed.MetricPoint{Name: "m", Type: embed.MetricTypeGauge, DoubleValue: &value})
	require.NoError(t, err)
	span, err := recordwire.EncodeSpan(embed.Span{TraceID: "0102030405060708090a0b0c0d0e0f10", SpanID: "0102030405060708", Name: "s"})
	require.NoError(t, err)
	flow, err := recordwire.EncodeFlow(embed.FlowRecord{Bytes: 7})
	require.NoError(t, err)
	return []*pluginv1.Record{logRecord(t, "l"), metric, span, flow}
}

func TestNativeSignals(t *testing.T) {
	c := &collector{}
	assert.Empty(t, consumerOf(c.native()).Consume(context.Background(), oneOfEach(t)))
	assert.Equal(t, []string{"l"}, c.messages())
	require.Len(t, c.metrics, 1)
	assert.Equal(t, "m", c.metrics[0].Name)
	require.Len(t, c.spans, 1)
	assert.Equal(t, "s", c.spans[0].Name)
	require.Len(t, c.flows, 1)
	assert.EqualValues(t, 7, c.flows[0].Bytes)
}

func TestNativeTypes(t *testing.T) {
	c := &collector{}
	all := []string{recordwire.LogsURL, recordwire.MetricsURL, recordwire.TracesURL, recordwire.FlowsURL}
	assert.Equal(t, all, consumerOf(c.native()).TypeURLs())
	assert.Empty(t, consumerOf(Native{}).TypeURLs())
	assert.Equal(t, all[1:3], consumerOf(c.native().Only([]telemetry.Type{telemetry.Traces, telemetry.Metrics})).TypeURLs())
	assert.Equal(t, all[:1], consumerOf(Native{Logs: c}.Only([]telemetry.Type{telemetry.Logs, telemetry.Flows})).TypeURLs())
	assert.Equal(t, all[3:], consumerOf(c.native().Only([]telemetry.Type{telemetry.Flows})).TypeURLs())
}

// TestOneBadRecordDoesNotTakeOthersWithIt pins that records are written one by
// one, since the adapters of the outputs stop at the first error of a batch.
func TestOneBadRecordDoesNotTakeOthersWithIt(t *testing.T) {
	c := &collector{fail: func(_ context.Context, message string) error {
		if message == "2" {
			return errDown
		}
		return nil
	}}
	records := []*pluginv1.Record{
		logRecord(t, "1"), logRecord(t, "2"),
		{Payload: &anypb.Any{TypeUrl: recordwire.LogsURL, Value: []byte("\xff")}}, logRecord(t, "4"),
	}
	failures := consumerOf(c.native()).Consume(context.Background(), records)
	assert.Equal(t, []string{"1", "4"}, c.messages())
	slices.SortFunc(failures, func(a, b Failure) int { return a.Index - b.Index })
	require.Len(t, failures, 2)
	assert.Equal(t, 1, failures[0].Index)
	assert.ErrorIs(t, failures[0].Err, errDown)
	assert.NotErrorIs(t, failures[0].Err, ErrUnusable)
	assert.Equal(t, 2, failures[1].Index)
	assert.ErrorIs(t, failures[1].Err, ErrUnusable)
}

// TestKindsOnlyPluginsHandle pins what the contract says about an exponential
// histogram: the built-in outputs skip it, and an Output plugin gets it.
func TestKindsOnlyPluginsHandle(t *testing.T) {
	payload, err := anypb.New(&metricspb.ResourceMetrics{ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
		Data: &metricspb.Metric_ExponentialHistogram{ExponentialHistogram: &metricspb.ExponentialHistogram{}},
	}}}}})
	require.NoError(t, err)
	records := []*pluginv1.Record{{Payload: payload}}
	o, c := observe(), &collector{}
	alone := newRouter(t, o, consumerOf(c.native())).Source("p", []string{recordwire.MetricsURL}, o.Logger)
	assert.ErrorIs(t, alone.Route(context.Background(), records), ErrDropped)

	other := &sink{urls: []string{recordwire.MetricsURL}}
	both := newRouter(t, o, consumerOf(c.native()), other).Source("p", []string{recordwire.MetricsURL}, o.Logger)
	assert.NoError(t, both.Route(context.Background(), records))
	assert.Len(t, other.records(), 1)
	assert.Empty(t, c.metrics)
}

// TestHistogramWithoutBuckets pins that the Prometheus outputs and stdout take a
// histogram that has only its count, sum, min and max.
func TestHistogramWithoutBuckets(t *testing.T) {
	record, err := recordwire.EncodeMetric(embed.MetricPoint{
		Name: "latency", Type: embed.MetricTypeHistogram,
		HistogramCount: 3, HistogramSum: 6, HistogramMin: 1, HistogramMax: 3,
	})
	require.NoError(t, err)
	receiver := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(receiver.Close)
	tel := embed.TelemetrySettings{}
	scrape, err := promscrape.New("127.0.0.1:0", "/metrics", false, time.Minute, tel, zap.NewNop())
	require.NoError(t, err)
	write, err := promrw.New(receiver.URL, "2.0", 1, 0, time.Hour, time.Minute, nil, tel, zap.NewNop())
	require.NoError(t, err)
	lines, err := stdout.New(zap.NewNop())
	require.NoError(t, err)
	for name, o := range map[string]interface {
		output.MetricWriter
		Stop(context.Context) error
	}{"prometheus-scrape": scrape, "prometheus-remote-write": write, "stdout": lines} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(func() { assert.NoError(t, o.Stop(context.Background())) })
			c := consumerOf(Native{Metrics: output.WriterAsMetricConsumer(o, tel)})
			assert.Empty(t, c.Consume(context.Background(), []*pluginv1.Record{record}))
		})
	}
}

func TestAWriteHasATimeLimit(t *testing.T) {
	c := &collector{fail: func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }}
	n := consumerOf(c.native())
	n.timeout = moment
	failures := n.Consume(context.Background(), []*pluginv1.Record{logRecord(t, "1"), logRecord(t, "2")})
	require.Len(t, failures, 2, "each record gets its own chance")
	assert.ErrorIs(t, failures[0].Err, context.DeadlineExceeded)
}

// TestNothingIsWrittenAfterTheEnd pins that a consumer which ignores its context
// holds up a stop for one record at most.
func TestNothingIsWrittenAfterTheEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := &collector{fail: func(context.Context, string) error { cancel(); return nil }}
	failures := consumerOf(c.native()).Consume(ctx, []*pluginv1.Record{logRecord(t, "1"), logRecord(t, "2"), logRecord(t, "3")})
	assert.Equal(t, []string{"1"}, c.messages())
	require.Len(t, failures, 2)
	assert.ErrorIs(t, failures[1].Err, context.Canceled)
}

type logOutput struct {
	mu       sync.Mutex
	messages []string
	block    chan struct{}
}

func (o *logOutput) WriteLog(ctx context.Context, rec output.LogRecord) error {
	if o.block != nil {
		select {
		case <-o.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.messages = append(o.messages, rec.Message)
	return nil
}

func (o *logOutput) Stop(context.Context) error           { return nil }
func (o *logOutput) SupportedTelemetry() []telemetry.Type { return []telemetry.Type{telemetry.Logs} }

// TestAFanOutGetsWholeBatches pins that a large batch takes one place in the
// queues of a fan-out. One by one, all but the first hundred would be dropped.
func TestAFanOutGetsWholeBatches(t *testing.T) {
	out := &logOutput{block: make(chan struct{})}
	fan, err := output.NewMultiOutput(nil, embed.NopTelemetry(), output.FanOutChild{Type: "a", Output: out})
	require.NoError(t, err)
	var records []*pluginv1.Record
	for range 1000 {
		records = append(records, logRecord(t, "x"))
	}
	n := consumerOf(Native{Logs: fan, Metrics: fan, Traces: fan, Flows: fan}.Only(fan.SupportedTelemetry()))
	assert.Equal(t, []string{recordwire.LogsURL}, n.TypeURLs(), "a fan-out has the methods for every signal")
	assert.Empty(t, n.Consume(context.Background(), records))
	close(out.block)
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	require.NoError(t, fan.Stop(ctx))
	assert.Len(t, out.messages, 1000)
}

// TestThePermitReachesTheOutput pins that an output can hold the permit of a
// record until it has sent it.
func TestThePermitReachesTheOutput(t *testing.T) {
	var sent func(error)
	c := &collector{fail: func(ctx context.Context, _ string) error { sent = count.Hold(ctx); return nil }}
	permit, _, _ := count.NewTracker(1).Acquire()
	require.Empty(t, consumerOf(c.native()).Consume(count.WithPermit(context.Background(), permit), []*pluginv1.Record{logRecord(t, "1")}))
	permit.Commit()
	select {
	case <-permit.Settled():
		t.Fatal("the permit did not wait for the output")
	default:
	}
	sent(nil)
	<-permit.Settled()
	assert.True(t, permit.Delivered())
}

package routing

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/recordwire"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/protobuf/types/known/anypb"
)

const (
	patience = 30 * time.Second // how long a test waits for something that must happen
	moment   = time.Millisecond

	pumpURL  = "type.googleapis.com/acme.medical.v1.InfusionPump"
	alarmURL = "type.googleapis.com/acme.medical.v1.Alarm"
)

var errDown = errors.New("destination is down")

// record has a payload that is no valid message, since routing must not care.
func record(typeURL, payload string) *pluginv1.Record {
	return &pluginv1.Record{Payload: &anypb.Any{TypeUrl: typeURL, Value: []byte("\xff" + payload)}}
}

func logRecord(t testing.TB, message string) *pluginv1.Record {
	t.Helper()
	rec, err := recordwire.EncodeLog(embed.LogRecord{Message: message})
	require.NoError(t, err)
	return rec
}

// payloads returns the text that record was given.
func payloads(records []*pluginv1.Record) []string {
	var out []string
	for _, rec := range records {
		out = append(out, strings.TrimPrefix(string(rec.GetPayload().GetValue()), "\xff"))
	}
	return out
}

// sink is a Consumer that keeps what it gets.
type sink struct {
	urls []string
	// take, if set, says what becomes of a call.
	take func(ctx context.Context, records []*pluginv1.Record) []Failure

	mu    sync.Mutex
	calls [][]*pluginv1.Record
}

func (s *sink) TypeURLs() []string { return s.urls }

func (s *sink) Consume(ctx context.Context, records []*pluginv1.Record) []Failure {
	s.mu.Lock()
	s.calls = append(s.calls, slices.Clone(records))
	s.mu.Unlock()
	if s.take != nil {
		return s.take(ctx, records)
	}
	return nil
}

func (s *sink) records() []*pluginv1.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Concat(s.calls...)
}

// observed is where a test reads logs and metrics.
type observed struct {
	embed.TelemetrySettings
	logs   *observer.ObservedLogs
	reader *sdkmetric.ManualReader
}

func observe() *observed {
	core, logs := observer.New(zapcore.InfoLevel)
	reader := sdkmetric.NewManualReader()
	return &observed{
		TelemetrySettings: embed.TelemetrySettings{
			Logger: zap.New(core), MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
		},
		logs: logs, reader: reader,
	}
}

// counter returns the value of a counter for the series that has all these
// attribute values.
func (o *observed) counter(t *testing.T, name string, values ...string) int64 {
	t.Helper()
	var all metricdata.ResourceMetrics
	require.NoError(t, o.reader.Collect(context.Background(), &all))
	var total int64
	for _, scope := range all.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != name {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				var has []string
				for _, kv := range dp.Attributes.ToSlice() {
					has = append(has, kv.Value.AsString())
				}
				if !slices.ContainsFunc(values, func(v string) bool { return !slices.Contains(has, v) }) {
					total += dp.Value
				}
			}
		}
	}
	return total
}

func newRouter(t *testing.T, o *observed, consumers ...Consumer) *Router {
	t.Helper()
	r, err := NewRouter(o.MeterProvider, consumers...)
	require.NoError(t, err)
	return r
}

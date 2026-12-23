package routing

import (
	"context"
	"fmt"
	"strings"
	"testing"

	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/protobuf/proto"
)

func TestRouteByType(t *testing.T) {
	o := observe()
	pumps, alarms, all := &sink{urls: []string{pumpURL}}, &sink{urls: []string{alarmURL}}, &sink{urls: []string{alarmURL, pumpURL, pumpURL}}
	source := newRouter(t, o, pumps, alarms, all).Source("ward", []string{pumpURL, alarmURL}, o.Logger)

	records := []*pluginv1.Record{record(pumpURL, "1"), record(alarmURL, "2"), record(pumpURL, "3")}
	want := make([]proto.Message, len(records))
	for i, rec := range records {
		want[i] = proto.Clone(rec)
	}
	require.NoError(t, source.Route(context.Background(), records))

	assert.Equal(t, []string{"1", "3"}, payloads(pumps.records()))
	assert.Equal(t, []string{"2"}, payloads(alarms.records()))
	assert.Equal(t, []string{"1", "2", "3"}, payloads(all.records()), "in order, and each once")
	assert.Len(t, all.calls, 1, "a batch stays a batch")
	for i, rec := range all.records() {
		assert.Same(t, records[i], rec, "nothing is copied or decoded")
		assert.True(t, proto.Equal(want[i], rec), "nothing is changed")
	}
	assert.Empty(t, source.Unconsumed())
	assert.EqualValues(t, 3, o.counter(t, "blitz.routing.records", "ward"))
	assert.Zero(t, o.counter(t, "blitz.routing.records_dropped"))
	assert.Zero(t, o.logs.Len())
	require.NoError(t, source.Route(context.Background(), nil))
}

// TestTypesAreComparedWhole pins that a type URL with another prefix is another
// type, as the contract says.
func TestTypesAreComparedWhole(t *testing.T) {
	o := observe()
	pumps := &sink{urls: []string{pumpURL}}
	source := newRouter(t, o, pumps).Source("ward", []string{pumpURL}, o.Logger)
	other := record("example.com/acme.medical.v1.InfusionPump", "")
	assert.ErrorIs(t, source.Route(context.Background(), []*pluginv1.Record{other}), ErrDropped)
	assert.Empty(t, pumps.records())
}

func TestUndeclaredTypesAreDropped(t *testing.T) {
	o := observe()
	all := &sink{urls: []string{pumpURL, alarmURL}}
	source := newRouter(t, o, all).Source("ward", []string{pumpURL}, o.Logger)

	for range 500 {
		err := source.Route(context.Background(), []*pluginv1.Record{record(alarmURL, "no"), record(pumpURL, "yes"), {}})
		require.ErrorIs(t, err, ErrDropped)
	}
	assert.Len(t, all.records(), 500)
	assert.EqualValues(t, 1000, o.counter(t, "blitz.routing.records_dropped", "ward", "undeclared"))
	logs := o.logs.All()
	require.Len(t, logs, 2, "each type is reported once")
	assert.Equal(t, alarmURL, logs[0].ContextMap()["type_url"])
	assert.Equal(t, "ward", logs[0].ContextMap()["producer"])
}

// TestMadeUpTypesDoNotFloodTheLog is about a plugin that puts something new into
// every type URL.
func TestMadeUpTypesDoNotFloodTheLog(t *testing.T) {
	o := observe()
	source := newRouter(t, o).Source("ward", []string{pumpURL}, o.Logger)
	for i := range 1000 {
		rec := record(fmt.Sprintf("type.googleapis.com/t%d%s", i, strings.Repeat("x", 10_000)), "")
		require.ErrorIs(t, source.Route(context.Background(), []*pluginv1.Record{rec}), ErrDropped)
	}
	assert.LessOrEqual(t, o.logs.Len(), maxWarnings)
	assert.Less(t, len(o.logs.All()[0].ContextMap()["type_url"].(string)), 300)
	assert.EqualValues(t, 1000, o.counter(t, "blitz.routing.records_dropped", "undeclared"))
}

func TestATypeWithoutAConsumer(t *testing.T) {
	o := observe()
	pumps := &sink{urls: []string{pumpURL}}
	source := newRouter(t, o, pumps).Source("ward", []string{pumpURL, "z", alarmURL, alarmURL}, o.Logger)
	assert.Equal(t, []string{alarmURL, "z"}, source.Unconsumed())

	for range 10 {
		err := source.Route(context.Background(), []*pluginv1.Record{record(alarmURL, ""), record(pumpURL, "")})
		require.ErrorIs(t, err, ErrDropped)
	}
	assert.Len(t, pumps.records(), 10)
	assert.EqualValues(t, 10, o.counter(t, "blitz.routing.records_dropped", "ward", "unconsumed"))
	assert.Equal(t, 1, o.logs.Len())
}

func fail(err error, indexes ...int) func(context.Context, []*pluginv1.Record) []Failure {
	return func(context.Context, []*pluginv1.Record) []Failure {
		var out []Failure
		for _, i := range indexes {
			out = append(out, Failure{i, err})
		}
		return out
	}
}

func TestFailures(t *testing.T) {
	unusable := fmt.Errorf("a kind of its own: %w", ErrUnusable)
	tests := map[string]struct {
		first, second    func(context.Context, []*pluginv1.Record) []Failure
		is, isNot        error
		unusable, failed int64
	}{
		"both take all":                {nil, nil, nil, nil, 0, 0},
		"one cannot use a record":      {fail(unusable, 0), nil, nil, nil, 0, 0},
		"none can use a record":        {fail(unusable, 0, 1), fail(unusable, 1), ErrDropped, errDown, 1, 0},
		"one fails":                    {fail(errDown, 1), nil, errDown, ErrDropped, 0, 1},
		"one fails, one cannot use it": {fail(unusable, 1), fail(errDown, 1), errDown, ErrDropped, 0, 1},
		"both fail":                    {fail(errDown, 0, 1), fail(errDown, 1), errDown, ErrDropped, 0, 2},
		"a failure counts more":        {fail(unusable, 0), func(context.Context, []*pluginv1.Record) []Failure { return []Failure{{0, unusable}, {1, errDown}} }, errDown, ErrDropped, 1, 1},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			o := observe()
			// Another type comes first, so that a position in a call is not one in the
			// batch.
			source := newRouter(t, o, &sink{urls: []string{alarmURL}},
				&sink{urls: []string{pumpURL}, take: tt.first}, &sink{urls: []string{pumpURL}, take: tt.second},
			).Source("ward", []string{pumpURL, alarmURL}, o.Logger)
			err := source.Route(context.Background(), []*pluginv1.Record{record(alarmURL, ""), record(pumpURL, "a"), record(pumpURL, "b")})
			if tt.is == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tt.is)
				require.NotErrorIs(t, err, tt.isNot)
			}
			assert.Equal(t, tt.unusable, o.counter(t, "blitz.routing.records_dropped", "unusable"))
			assert.Equal(t, tt.failed, o.counter(t, "blitz.routing.records_dropped", "failed"))
			assert.EqualValues(t, min(tt.unusable, 1), o.logs.Len(), "failures are for the caller to report")
		})
	}
}

// badProvider makes no instruments.
type badProvider struct{ noop.MeterProvider }

type badMeter struct{ noop.Meter }

func (badProvider) Meter(string, ...metric.MeterOption) metric.Meter { return badMeter{} }

func (badMeter) Int64Counter(string, ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return nil, errDown
}

func TestRouterWithoutMetrics(t *testing.T) {
	_, err := NewRouter(badProvider{})
	assert.ErrorIs(t, err, errDown)
}

func TestALongTypeURLIsCutBetweenCharacters(t *testing.T) {
	assert.Equal(t, strings.Repeat("x", 200), shorten(strings.Repeat("x", 200)))
	assert.Equal(t, strings.Repeat("€", 66)+"...", shorten(strings.Repeat("€", 100)))
}

package routing

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/pluginhost"
	"github.com/observiq/blitz/internal/recordwire"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/telemetry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

const nurseURL = "type.googleapis.com/acme.medical.v1.NurseCall"

// TestPlan has pumps and alarms made, and outputs that take what each case says.
func TestPlan(t *testing.T) {
	const logs, metrics = recordwire.LogsURL, recordwire.MetricsURL
	ward := Maker{Name: `plugin "ward"`, TypeURLs: []string{pumpURL}, Only: true}
	json := Maker{Name: `generator "json"`, TypeURLs: []string{logs}, Generator: true}
	a := func(from, to string) offer { return offer{0, "a", 0, from, to} }
	b := func(from, to string) offer { return offer{1, "b", 0, from, to} }
	first := func(o offer) offer { o.priority = 5; return o }
	for name, tt := range map[string]struct {
		makers []Maker
		offers []offer
		taken  []string
		links  []string // what is used
		errs   []string // parts of the error
	}{
		"nothing to translate":          {[]Maker{ward}, []offer{a(pumpURL, logs)}, []string{pumpURL, logs}, nil, nil},
		"an output takes it as well":    {[]Maker{ward}, []offer{a(pumpURL, logs)}, []string{logs, pumpURL}, nil, nil},
		"the standard way":              {[]Maker{ward}, []offer{a(pumpURL, logs)}, []string{logs}, []string{"a pump logs"}, nil},
		"a type nobody makes":           {[]Maker{ward}, []offer{a(alarmURL, logs), a(pumpURL, logs)}, []string{logs}, []string{"a pump logs"}, nil},
		"a generator":                   {[]Maker{json}, []offer{a(logs, pumpURL)}, []string{pumpURL}, []string{"a logs pump"}, nil},
		"both ways, no cycle":           {[]Maker{ward, json}, []offer{a(pumpURL, logs), a(logs, pumpURL)}, []string{logs}, []string{"a pump logs"}, nil},
		"one target of two is taken":    {[]Maker{ward}, []offer{a(pumpURL, alarmURL), b(pumpURL, logs)}, []string{logs}, []string{"b pump logs"}, nil},
		"one plugin, logs come first":   {[]Maker{ward}, []offer{a(pumpURL, alarmURL), a(pumpURL, metrics), a(pumpURL, logs)}, []string{alarmURL, logs, metrics}, []string{"a pump logs"}, nil},
		"one plugin, then by name":      {[]Maker{ward}, []offer{a(pumpURL, nurseURL), a(pumpURL, alarmURL)}, []string{alarmURL, nurseURL}, []string{"a pump alarm"}, nil},
		"the priority settles it":       {[]Maker{ward}, []offer{a(pumpURL, logs), first(b(pumpURL, logs))}, []string{logs}, []string{"b pump logs"}, nil},
		"priority comes before logs":    {[]Maker{ward}, []offer{a(pumpURL, logs), first(b(pumpURL, alarmURL))}, []string{logs, alarmURL}, []string{"b pump alarm"}, nil},
		"priority of a useless one":     {[]Maker{ward}, []offer{a(pumpURL, logs), first(b(pumpURL, alarmURL))}, []string{logs}, []string{"a pump logs"}, nil},
		"the same pair twice":           {[]Maker{ward}, []offer{a(pumpURL, logs), b(pumpURL, logs)}, []string{logs}, nil, []string{`plugins "a" and "b"`, "priority", pumpURL}},
		"two ways":                      {[]Maker{ward}, []offer{a(pumpURL, logs), b(pumpURL, metrics)}, []string{logs, metrics}, nil, []string{`plugins "a" and "b"`, "priority 0"}},
		"a target nobody takes":         {[]Maker{ward}, []offer{a(pumpURL, alarmURL)}, []string{logs}, nil, []string{pumpURL, `plugin "ward"`, `plugin "a": ` + pumpURL + " to " + alarmURL}},
		"no chain":                      {[]Maker{ward}, []offer{a(pumpURL, alarmURL), b(alarmURL, logs)}, []string{logs}, nil, []string{"one translation", pumpURL, `plugin "b": ` + alarmURL + " to logs"}},
		"a cycle":                       {[]Maker{ward}, []offer{a(pumpURL, alarmURL), b(alarmURL, pumpURL)}, []string{logs}, nil, []string{pumpURL + ", made by"}},
		"no translator at all":          {[]Maker{ward}, nil, []string{logs}, nil, []string{pumpURL, `plugin "ward"`, "There are no translators"}},
		"a generator without any":       {[]Maker{json}, nil, []string{metrics}, nil, nil}, // Another check says so.
		"a generator is not translated": {[]Maker{json}, []offer{a(pumpURL, metrics)}, []string{metrics}, nil, []string{`logs, made by generator "json"`, `plugin "a": ` + pumpURL + " to metrics"}},
		"a plugin with other work":      {[]Maker{{Name: "x", TypeURLs: []string{pumpURL}}}, nil, []string{logs}, nil, nil},
		"some of it arrives":            {[]Maker{{Name: "x", TypeURLs: []string{pumpURL, logs}, Only: true}}, []offer{a(alarmURL, logs)}, []string{logs}, nil, nil},
		"some of it, one is offered":    {[]Maker{{Name: "x", TypeURLs: []string{pumpURL, logs}, Only: true}}, []offer{a(pumpURL, alarmURL)}, []string{logs}, nil, []string{pumpURL + ", made by x"}},
		"some of it is translated":      {[]Maker{{Name: "x", TypeURLs: []string{alarmURL, pumpURL}, Only: true}}, []offer{a(pumpURL, logs)}, []string{logs}, []string{"a pump logs"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			short := strings.NewReplacer(pumpURL, "pump", alarmURL, "alarm", logs, "logs", nurseURL, "nurse", metrics, "metrics")
			links, err := plan(tt.makers, tt.offers, func(typeURL string) bool { return slices.Contains(tt.taken, typeURL) })
			if len(tt.errs) == 0 {
				require.NoError(t, err)
			}
			for _, part := range tt.errs {
				assert.ErrorContains(t, err, part)
			}
			var got []string
			for _, l := range links {
				got = append(got, short.Replace(l.name+" "+l.from+" "+l.to))
			}
			assert.Equal(t, tt.links, got)
		})
	}
}

// TestPlanNamesEveryMaker pins the makers of a link, the order of links, and that the
// order in which plugins list things changes nothing.
func TestPlanNamesEveryMaker(t *testing.T) {
	makers := []Maker{{Name: "x", TypeURLs: []string{pumpURL, alarmURL}}, {Name: "y", TypeURLs: []string{alarmURL, alarmURL}}, {Name: "z", TypeURLs: []string{nurseURL}, Only: true}}
	offers := []offer{{0, "a", 0, pumpURL, recordwire.LogsURL}, {0, "a", 0, alarmURL, recordwire.LogsURL}, {0, "a", 0, alarmURL, recordwire.MetricsURL}}
	taken := func(typeURL string) bool { return typeURL != alarmURL && typeURL != pumpURL && typeURL != nurseURL }
	links, err := plan(makers, offers, taken)
	require.Error(t, err)
	require.Len(t, links, 2)
	assert.Equal(t, []string{"x"}, links[0].makers)
	assert.Equal(t, []string{"x", "y"}, links[1].makers)
	slices.Reverse(offers)
	again, other := plan(makers, offers, taken)
	assert.Equal(t, links, again)
	assert.Equal(t, err.Error(), other.Error())
}

// bench is a translator of pumps between a maker and a sink that takes alarms.
type bench struct {
	*target
	sink *sink
	in   *Source
}

// newBench has every pump turned into results[payload] alarms, or into one.
func newBench(t *testing.T, clock clockwork.Clock, results map[string]int) *bench {
	t.Helper()
	b := &bench{target: &target{observed: observe(), plugin: newReceiver()}, sink: &sink{urls: []string{alarmURL}}}
	b.plugin.translate = func(_ context.Context, _ *pluginv1.Translation, receive receiver) error {
		requests := b.plugin.seenRequests()
		for _, payload := range payloads(requests[len(requests)-1].GetRecords()) {
			n, known := results[payload]
			if !known {
				n = 1
			}
			for i := range n {
				if err := receive([]*pluginv1.Record{record(alarmURL, fmt.Sprint(payload, i))}); err != nil {
					return err
				}
			}
		}
		return nil
	}
	onward := newRouter(t, b.observed, b.sink).Source("ward", []string{alarmURL}, b.Logger)
	var err error
	b.o, err = newTranslation(b.plugin, link{offer: offer{name: "ward", from: pumpURL, to: alarmURL}}, onward, make(chan struct{}, 1), b.TelemetrySettings, b.Logger, clock)
	require.NoError(t, err)
	b.Outputs, err = newOutputs(nil, b.MeterProvider, b.Logger)
	require.NoError(t, err)
	require.NoError(t, b.Connect(&Translators{outputs: []*pluginOutput{b.o}}, b.MeterProvider))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*moment)
		defer cancel()
		_ = (&Translators{outputs: []*pluginOutput{b.o}}).Stop(ctx)
	})
	return b
}

// together has records wait so that they share a request.
func (b *bench) together(t *testing.T, tracker *count.Tracker, records ...string) []count.Permit {
	t.Helper()
	b.plugin.become(pluginhost.StateRestarting)
	gate, _ := b.give(tracker, "gate")
	eventually(t, "the gate", func() bool { return b.o.waiting.Load() == 0 })
	var permits []count.Permit
	for _, payload := range records {
		permit, failures := b.give(tracker, payload)
		require.Empty(t, failures)
		permits = append(permits, permit)
	}
	b.plugin.become(pluginhost.StateRunning)
	require.True(t, settled(t, gate))
	return permits
}

// TestTranslation pins the calls, and that one record can give none, one or many.
func TestTranslation(t *testing.T) {
	b := newBench(t, clockwork.NewRealClock(), map[string]int{"none": 0, "many": 3})
	source := newRouter(t, b.observed, b.Consumers()...).Source("maker", []string{pumpURL}, b.Logger)
	require.NoError(t, source.Route(context.Background(), []*pluginv1.Record{record(pumpURL, "none"), record(pumpURL, "one"), record(pumpURL, "many")}))
	eventually(t, "the results", func() bool { return len(b.sink.records()) == 4 })
	assert.Equal(t, []string{"one0", "many0", "many1", "many2"}, payloads(b.sink.records()))
	want := &pluginv1.Translation{FromTypeUrl: pumpURL, ToTypeUrl: alarmURL}
	for _, req := range b.plugin.seenRequests() {
		assert.True(t, proto.Equal(want, req.GetTranslation()))
	}
	assert.EqualValues(t, 4, b.counter(t, "blitz.routing.records", "ward"))
	assert.EqualValues(t, 3, b.counter(t, "blitz.output.entries_received", "translator", "acme.medical.v1.InfusionPump"))
	assert.Empty(t, b.logs.FilterLevelExact(1).All())
}

// TestACountOfTranslatedRecords pins that what counts is the record that was made, and
// that it counts once all it was turned into is delivered.
func TestACountOfTranslatedRecords(t *testing.T) {
	down := func(text string) func(context.Context, []*pluginv1.Record) []Failure {
		return func(_ context.Context, records []*pluginv1.Record) []Failure {
			if payloads(records)[0] == text {
				return []Failure{{0, errDown}}
			}
			return nil
		}
	}
	for name, tt := range map[string]struct {
		take    func(context.Context, []*pluginv1.Record) []Failure
		records []string
		want    []bool
	}{
		"none and many":        {nil, []string{"none", "many"}, []bool{true, true}},
		"the last of many":     {down("many2"), []string{"many"}, []bool{false}},
		"the first of many":    {down("many0"), []string{"many"}, []bool{false}},
		"nobody can say whose": {down("many1"), []string{"one", "many"}, []bool{false, false}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, clockwork.NewRealClock(), map[string]int{"none": 0, "many": 3})
			b.sink.take = tt.take
			tracker := count.NewTracker(10)
			for i, permit := range b.together(t, tracker, tt.records...) {
				assert.Equal(t, tt.want[i], settled(t, permit), "record %d", i)
			}
		})
	}
}

// TestACountWaitsForSlowOutputs has the output of the results deliver later.
func TestACountWaitsForSlowOutputs(t *testing.T) {
	b := newBench(t, clockwork.NewRealClock(), map[string]int{"many": 2})
	var mu sync.Mutex
	var owed []func(error)
	b.sink.take = func(ctx context.Context, _ []*pluginv1.Record) []Failure {
		mu.Lock()
		defer mu.Unlock()
		owed = append(owed, count.Hold(ctx))
		return nil
	}
	tracker := count.NewTracker(1)
	permit, _ := b.give(tracker, "many")
	eventually(t, "both results", func() bool { mu.Lock(); defer mu.Unlock(); return len(owed) == 2 })
	owed[0](nil)
	select {
	case <-permit.Settled():
		t.Fatal("one result is still on its way")
	case <-time.After(20 * moment):
	}
	owed[1](nil)
	assert.True(t, settled(t, permit))
	assert.EqualValues(t, 1, tracker.Emitted())
}

// TestResultsAreChecked has a translator return what it did not declare.
func TestResultsAreChecked(t *testing.T) {
	b := newBench(t, clockwork.NewRealClock(), nil)
	b.plugin.translate = func(_ context.Context, _ *pluginv1.Translation, receive receiver) error {
		return errors.Join(receive(nil), receive([]*pluginv1.Record{record(nurseURL, "x"), record(alarmURL, "y"), nil}))
	}
	permit, _ := b.give(count.NewTracker(1), "a")
	assert.False(t, settled(t, permit))
	assert.Equal(t, []string{"y"}, payloads(b.sink.records()))
	assert.EqualValues(t, 2, b.counter(t, "blitz.routing.records_dropped", "ward", "undeclared"))
}

// TestRejectedByATranslator pins that the others of the batch are translated, and that
// a wrong index leads to no results.
func TestRejectedByATranslator(t *testing.T) {
	for name, tt := range map[string]struct {
		index   uint32
		want    []bool
		results int
	}{
		"one":          {1, []bool{true, false, true}, 3},
		"out of range": {3, []bool{false, false, false}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, clockwork.NewRealClock(), nil)
			var refuse []*pluginv1.RejectedRecord
			b.plugin.answer = func(_ context.Context, _ int, req *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
				if len(req.GetRecords()) == 3 {
					refuse = []*pluginv1.RejectedRecord{{Index: tt.index}}
				}
				return &pluginv1.ConsumeResponse{Rejected: refuse}, nil
			}
			whole := b.plugin.translate
			b.plugin.translate = func(ctx context.Context, pair *pluginv1.Translation, receive receiver) error {
				return whole(ctx, pair, func(records []*pluginv1.Record) error {
					if name == "one" && payloads(records)[0] == "r10" {
						return nil // The plugin does not translate what it rejected.
					}
					return receive(records)
				})
			}
			for i, permit := range b.together(t, count.NewTracker(10), "r0", "r1", "r2") {
				assert.Equal(t, tt.want[i], settled(t, permit), "record %d", i)
			}
			assert.Len(t, b.sink.records(), tt.results, "the gate is one of them")
		})
	}
}

// TestATranslatorThatCrashes pins that a batch starts over with Consume, and that only
// the last try decides what counts.
func TestATranslatorThatCrashes(t *testing.T) {
	for name, tt := range map[string]struct {
		err       error
		crashes   int
		delivered bool
		tries     int
	}{
		"once":                     {errBusy, 1, true, 2},
		"always":                   {errBusy, 100, false, 3},
		"between the calls":        {pluginhost.ErrNotRunning, 1, true, 2},
		"always between them":      {pluginhost.ErrNotRunning, 100, false, 3},
		"an error of another kind": {errDown, 1, false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			clock := clockwork.NewFakeClock()
			b := newBench(t, clock, nil)
			b.sink.take = func(_ context.Context, records []*pluginv1.Record) []Failure {
				if payloads(records)[0] == "half" {
					return []Failure{{0, errDown}}
				}
				return nil
			}
			whole := b.plugin.translate
			b.plugin.translate = func(ctx context.Context, pair *pluginv1.Translation, receive receiver) error {
				if len(b.plugin.seenRequests()) <= tt.crashes {
					return errors.Join(receive([]*pluginv1.Record{record(alarmURL, "half")}), tt.err)
				}
				return whole(ctx, pair, receive)
			}
			permit, _ := b.give(count.NewTracker(1), "a")
			for tries := 1; tries < tt.tries; tries++ {
				ctx, cancel := context.WithTimeout(context.Background(), patience)
				require.NoError(t, clock.BlockUntilContext(ctx, 1))
				cancel()
				clock.Advance(4 * time.Second)
			}
			assert.Equal(t, tt.delivered, settled(t, permit))
			assert.Len(t, b.plugin.seenRequests(), tt.tries)
		})
	}
}

// TestTranslationsOfOnePluginTakeTurns pins that no batch gets between the two calls
// for another one.
func TestTranslationsOfOnePluginTakeTurns(t *testing.T) {
	x := newTarget(t, clockwork.NewRealClock(), true, nurseURL)
	turn := make(chan struct{}, 1)
	var mu sync.Mutex
	var calls []string
	note := func(what, from string) { mu.Lock(); defer mu.Unlock(); calls = append(calls, what+from) }
	x.plugin.answer = func(_ context.Context, _ int, req *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
		note("consume ", req.GetTranslation().GetFromTypeUrl())
		return nil, nil
	}
	x.plugin.translate = func(_ context.Context, pair *pluginv1.Translation, _ receiver) error {
		if len(x.plugin.seenRequests()) == 1 { // Give the other one time to get in between.
			assert.Never(t, func() bool { return len(x.plugin.seenRequests()) > 1 }, 20*moment, moment)
		}
		note("generate ", pair.GetFromTypeUrl())
		return nil
	}
	onward := newRouter(t, x.observed).Source("ward", []string{nurseURL}, x.Logger)
	var both []*pluginOutput
	for _, from := range []string{pumpURL, alarmURL} {
		o, err := newTranslation(x.plugin, link{offer: offer{from: from, to: nurseURL}}, onward, turn, x.TelemetrySettings, x.Logger, clockwork.NewRealClock())
		require.NoError(t, err)
		both = append(both, o)
	}
	for range 20 {
		require.Empty(t, both[0].Consume(context.Background(), []*pluginv1.Record{record(pumpURL, "")}))
		require.Empty(t, both[1].Consume(context.Background(), []*pluginv1.Record{record(alarmURL, "")}))
	}
	require.NoError(t, (&Translators{outputs: both}).Stop(context.Background()))
	require.NotEmpty(t, calls)
	for i := 0; i < len(calls); i += 2 {
		require.Equal(t, strings.Replace(calls[i], "consume", "generate", 1), calls[i+1])
	}
	assert.False(t, x.plugin.overlap)
}

// TestStopWhileAnotherTranslationHasItsTurn has one that is stuck, and one behind it.
func TestStopWhileAnotherTranslationHasItsTurn(t *testing.T) {
	b := newBench(t, clockwork.NewRealClock(), nil)
	b.o.turn <- struct{}{}
	b.give(nil, "a")
	eventually(t, "it is on its way", func() bool { return b.o.waiting.Load() == 0 })
	ctx, cancel := context.WithTimeout(context.Background(), 20*moment)
	defer cancel()
	require.ErrorContains(t, (&Translators{outputs: []*pluginOutput{b.o}}).Stop(ctx), "1 records")
	assert.Empty(t, b.plugin.seenRequests())
}

// TestACrashWhileTheBatchIsTaken pins that there is no Generate then.
func TestACrashWhileTheBatchIsTaken(t *testing.T) {
	b := newBench(t, clockwork.NewRealClock(), nil)
	b.plugin.answer = func(context.Context, int, *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
		return nil, errDown
	}
	permit, _ := b.give(count.NewTracker(1), "a")
	assert.False(t, settled(t, permit))
	assert.Empty(t, b.sink.records())
}

// TestAvailable pins that an error stays readable.
func TestAvailable(t *testing.T) {
	var offers []offer
	for i := range 23 {
		offers = append(offers, offer{0, "a", 0, fmt.Sprint("x", i), "y"})
	}
	text := available(offers)
	assert.Contains(t, text, `plugin "a": x19 to y, 3 more`)
	assert.NotContains(t, text, "x20")
}

// TestTheLargestBatchToTranslate pins that the names of the types fit in as well.
func TestTheLargestBatchToTranslate(t *testing.T) {
	b := newBench(t, clockwork.NewRealClock(), nil)
	n := 4<<20 - 1
	for proto.Size(&pluginv1.ConsumeRequest{Records: []*pluginv1.Record{record(pumpURL, strings.Repeat("x", n))}}) >= 4<<20 {
		n--
	}
	failures := b.o.Consume(context.Background(), []*pluginv1.Record{record(pumpURL, strings.Repeat("x", n)), record(pumpURL, "a")})
	require.Len(t, failures, 1)
	require.ErrorIs(t, failures[0].Err, ErrUnusable)
	require.Empty(t, b.o.Consume(context.Background(), []*pluginv1.Record{record(pumpURL, strings.Repeat("x", n-200))}))
	eventually(t, "both", func() bool { return len(b.plugin.got()) == 2 })
	for _, req := range b.plugin.seenRequests() {
		assert.Less(t, proto.Size(req), 4<<20)
	}
}

// TestStopOfTranslators pins that what waits is translated and handed on, within the
// time there is.
func TestStopOfTranslators(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // A busy computer cannot use up the time in it.
		b := newBench(t, clockwork.NewRealClock(), nil)
		all := &Translators{outputs: []*pluginOutput{b.o}}
		b.plugin.become(pluginhost.StateRestarting)
		tracker := count.NewTracker(1000)
		for range outputQueue {
			b.give(tracker, "a")
		}
		stopped := make(chan error)
		go func() { stopped <- all.Stop(context.Background()) }()
		eventually(t, "the stop", func() bool { return b.o.closing.Err() != nil })
		b.plugin.become(pluginhost.StateRunning)
		require.NoError(t, <-stopped)
		assert.Len(t, b.sink.records(), outputQueue)
		assert.EqualValues(t, outputQueue, tracker.Emitted())

		b = newBench(t, clockwork.NewRealClock(), nil)
		b.sink.take = func(ctx context.Context, _ []*pluginv1.Record) []Failure {
			<-ctx.Done()
			return []Failure{{0, ctx.Err()}}
		}
		permit, _ := b.give(tracker, "a")
		ctx, cancel := context.WithTimeout(context.Background(), 60*moment)
		defer cancel()
		require.ErrorContains(t, (&Translators{outputs: []*pluginOutput{b.o}}).Stop(ctx), "1 records")
		assert.NoError(t, ctx.Err())
		assert.False(t, settled(t, permit))
	})
}

// TestGeneratorsAreTranslated pins that a generator writes to a translator as it does
// to an output, and that Outputs counts it as a use of what comes out.
func TestGeneratorsAreTranslated(t *testing.T) {
	x := newTarget(t, clockwork.NewRealClock(), true, alarmURL)
	x.o.only = true
	require.Error(t, x.CheckUse([]telemetry.Type{telemetry.Logs}, nil))
	translator := newReceiver()
	translator.translate = func(_ context.Context, _ *pluginv1.Translation, receive receiver) error {
		return receive([]*pluginv1.Record{record(alarmURL, "from a log")})
	}
	onward := newRouter(t, x.observed, x.Consumers()...).Source("ward", []string{alarmURL}, x.Logger)
	o, err := newTranslation(translator, link{offer: offer{from: recordwire.LogsURL, to: alarmURL}}, onward, make(chan struct{}, 1), x.TelemetrySettings, x.Logger, clockwork.NewRealClock())
	require.NoError(t, err)
	all := &Translators{outputs: []*pluginOutput{o}}
	require.NoError(t, x.Connect(all, x.MeterProvider))
	assert.Equal(t, []telemetry.Type{telemetry.Logs}, x.Signals())
	assert.Empty(t, all.Signals(), "alarms are no signal")
	require.NoError(t, x.CheckUse([]telemetry.Type{telemetry.Logs}, nil))
	assert.Len(t, x.Consumers(), 2)

	native := x.With(Native{}, "json")
	require.NotNil(t, native.Logs)
	require.NoError(t, native.Logs.ConsumeLogs(context.Background(), []embed.LogRecord{{Message: "a"}}))
	eventually(t, "the alarm", func() bool { return len(x.plugin.got()) == 1 })

	require.NoError(t, x.Stuck(telemetry.Logs))
	x.plugin.become(pluginhost.StateFailed)
	eventually(t, "the end", func() bool { return x.Stuck(telemetry.Logs) != nil })
	assert.ErrorContains(t, x.Stuck(telemetry.Logs), `plugin "ward" failed for good`)
	require.NoError(t, all.Stop(context.Background()))
}

// TestATranslatorThatIsGone pins that the count is out of reach without it.
func TestATranslatorThatIsGone(t *testing.T) {
	b := newBench(t, clockwork.NewRealClock(), nil)
	r := newRig(t, clockwork.NewFakeClock(), time.Hour, count.NewTracker(1), send(1))
	r.p.source = newRouter(t, b.observed, b.Consumers()...).Source("ward", []string{pumpURL}, b.Logger)
	r.start()
	var sources count.Sources
	r.modules.JoinCount(&sources)
	require.NoError(t, sources.Stuck())
	b.plugin.become(pluginhost.StateFailed)
	eventually(t, "the end", func() bool { return sources.Stuck() != nil })
}

// TestNewTranslators uses real plugins.
func TestNewTranslators(t *testing.T) {
	o := observe()
	c := &collector{}
	plugins := launch(t, o, "", "pumps-to-logs", "idle", "alarms-to-logs")
	var translators []PluginTranslator
	for _, p := range plugins {
		translators = append(translators, PluginTranslator{Plugin: p.Plugin})
	}
	maker := Maker{Name: "x", TypeURLs: []string{pumpURL}, Only: true}
	opts := TranslatorOptions{Plugins: translators, Makers: []Maker{maker}, Native: c.native(), Telemetry: o.TelemetrySettings}
	m, err := NewTranslators(opts)
	require.NoError(t, err)
	assert.Equal(t, 1, m.Len())
	assert.Equal(t, []telemetry.Type{telemetry.Logs}, m.Signals())
	wired := o.logs.FilterMessage("records are translated").All()
	require.Len(t, wired, 1)
	assert.Equal(t, map[string]any{
		"plugin": "pumps-to-logs", "from": pumpURL, "to": "logs", "made_by": []any{"x"}, "taken_by": []any{"the built-in outputs"},
	}, wired[0].ContextMap())
	unused := o.logs.FilterMessage("nothing needs the translations of the plugin").All()
	require.Len(t, unused, 1)
	assert.Equal(t, "alarms-to-logs", unused[0].ContextMap()["plugin"])

	outputs, err := NewOutputs(OutputOptions{Telemetry: o.TelemetrySettings})
	require.NoError(t, err)
	require.NoError(t, outputs.Connect(m, o.MeterProvider))
	source := newRouter(t, o, outputs.Consumers()...).Source("x", []string{pumpURL}, o.Logger)
	tracker := count.NewTracker(1)
	permit, _, _ := tracker.Acquire()
	require.NoError(t, source.Route(count.WithPermit(context.Background(), permit), []*pluginv1.Record{record(pumpURL, "a"), record(pumpURL, "b")}))
	permit.Commit()
	assert.True(t, settled(t, permit))
	assert.Equal(t, []string{"\\xffa", "\\xffb"}, []string{c.logs[0].Message, c.logs[1].Message})
	require.NoError(t, m.Stop(context.Background()))

	opts.Native = Native{}
	_, err = NewTranslators(opts)
	require.ErrorContains(t, err, pumpURL+", made by x")
	opts = TranslatorOptions{Telemetry: embed.TelemetrySettings{MeterProvider: badProvider{}}}
	_, err = NewTranslators(opts)
	require.ErrorIs(t, err, errDown)
}

func TestSignalURLs(t *testing.T) {
	assert.Equal(t, []string{recordwire.LogsURL, recordwire.FlowsURL}, SignalURLs([]telemetry.Type{telemetry.Flows, telemetry.Logs}))
	assert.Empty(t, SignalURLs(nil))
}

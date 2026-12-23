package routing

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/observiq/blitz/output"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/telemetry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

var errBusy = status.Error(codes.Unavailable, "come back later")

// fakeReceiver is a plugin with the Output capability, without a process.
type fakeReceiver struct {
	fakePlugin
	// answer, if set, says what becomes of a request, which has a number from 1.
	answer func(ctx context.Context, n int, req *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error)

	calls    sync.Mutex
	requests []*pluginv1.ConsumeRequest
	busy     int
	overlap  bool
}

func newReceiver() *fakeReceiver {
	return &fakeReceiver{fakePlugin: fakePlugin{state: pluginhost.StateRunning, done: make(chan struct{})}}
}

func (p *fakeReceiver) Consume(ctx context.Context, req *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
	if state := p.Status().State; state != pluginhost.StateRunning {
		return nil, fmt.Errorf("%w: it is %s", pluginhost.ErrNotRunning, state)
	}
	p.calls.Lock()
	p.requests = append(p.requests, req)
	n := len(p.requests)
	p.busy++
	p.overlap = p.overlap || p.busy > 1
	p.calls.Unlock()
	defer func() {
		p.calls.Lock()
		p.busy--
		p.calls.Unlock()
	}()
	if p.answer != nil {
		return p.answer(ctx, n, req)
	}
	return &pluginv1.ConsumeResponse{}, nil
}

func (p *fakeReceiver) seenRequests() []*pluginv1.ConsumeRequest {
	p.calls.Lock()
	defer p.calls.Unlock()
	return append([]*pluginv1.ConsumeRequest(nil), p.requests...)
}

func (p *fakeReceiver) got() []string {
	var out []string
	for _, req := range p.seenRequests() {
		out = append(out, payloads(req.GetRecords())...)
	}
	return out
}

// target is a fake plugin behind Outputs.
type target struct {
	*observed
	*Outputs
	plugin *fakeReceiver
	o      *pluginOutput
}

func newTarget(t *testing.T, clock clockwork.Clock, alone bool, types ...string) *target {
	t.Helper()
	x := &target{observed: observe(), plugin: newReceiver()}
	var err error
	x.o, err = newPluginOutput(x.plugin, types, alone, x.TelemetrySettings, x.Logger, clock)
	require.NoError(t, err)
	x.Outputs, err = newOutputs([]*pluginOutput{x.o}, x.MeterProvider, x.Logger)
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*moment)
		defer cancel()
		_ = x.Outputs.Stop(ctx)
	})
	return x
}

// give hands over one record with a permit of tracker.
func (x *target) give(tracker *count.Tracker, payload string) (count.Permit, []Failure) {
	permit, _, _ := tracker.Acquire()
	failures := x.o.Consume(count.WithPermit(context.Background(), permit), []*pluginv1.Record{record(pumpURL, payload)})
	if len(failures) > 0 {
		permit.Release()
	} else {
		permit.Commit()
	}
	return permit, failures
}

func settled(t *testing.T, permit count.Permit) bool {
	t.Helper()
	select {
	case <-permit.Settled():
	case <-time.After(patience):
		t.Fatal("the permit is never settled")
	}
	return permit.Delivered()
}

// TestOutputGetsItsTypesOnly routes from a Producer and from generators.
func TestOutputGetsItsTypesOnly(t *testing.T) {
	x := newTarget(t, clockwork.NewRealClock(), true, pumpURL, recordwire.MetricsURL)
	source := newRouter(t, x.observed, x.Consumers()...).Source("ward", []string{pumpURL, alarmURL, recordwire.LogsURL}, x.Logger)
	pump := record(pumpURL, "a")
	require.ErrorIs(t, source.Route(context.Background(), []*pluginv1.Record{record(alarmURL, ""), pump, logRecord(t, "")}), ErrDropped)

	c := &collector{}
	native := x.With(c.native(), "hostmetrics")
	assert.Same(t, c, native.Logs, "nothing is converted for a signal that no plugin takes")
	assert.Same(t, c, native.Traces)
	assert.Same(t, c, native.Flows)
	one := int64(1)
	require.NoError(t, native.Metrics.ConsumeMetrics(context.Background(), []embed.MetricPoint{{Name: "load", Type: embed.MetricTypeGauge, IntValue: &one}}))

	eventually(t, "both records", func() bool { return len(x.plugin.got()) == 2 })
	var got []*pluginv1.Record
	for _, req := range x.plugin.seenRequests() {
		assert.Nil(t, req.GetTranslation())
		got = append(got, req.GetRecords()...)
	}
	assert.Same(t, pump, got[0], "the record itself, unopened")
	assert.Equal(t, recordwire.MetricsURL, got[1].GetPayload().GetTypeUrl())
	point, err := recordwire.DecodeMetric(got[1])
	require.NoError(t, err)
	assert.Equal(t, "load", point.Name)
	assert.Len(t, c.metrics, 1, "the built-in output has it too")
	assert.Equal(t, []telemetry.Type{telemetry.Metrics}, x.Signals())
}

// TestEverySignalReachesAnOutputPlugin does so without a built-in output.
func TestEverySignalReachesAnOutputPlugin(t *testing.T) {
	x := newTarget(t, clockwork.NewRealClock(), true, recordwire.LogsURL, recordwire.MetricsURL, recordwire.TracesURL, recordwire.FlowsURL)
	n, ctx := x.With(Native{}, "x"), context.Background()
	require.NoError(t, n.Logs.ConsumeLogs(ctx, []embed.LogRecord{{Message: "a"}, {Message: "b"}}))
	require.NoError(t, n.Metrics.ConsumeMetrics(ctx, []embed.MetricPoint{{Name: "a", Type: embed.MetricTypeGauge}}))
	require.NoError(t, n.Traces.ConsumeTraces(ctx, []embed.Span{{TraceID: strings.Repeat("0a", 16), SpanID: strings.Repeat("0b", 8)}}))
	require.NoError(t, n.Flows.ConsumeFlows(ctx, []embed.FlowRecord{{Packets: 1}}))
	eventually(t, "all records", func() bool { return len(x.plugin.got()) == 5 })
	assert.EqualValues(t, 2, x.counter(t, "blitz.output.entries_received", "plugin", "logs"))
	assert.EqualValues(t, 1, x.counter(t, "blitz.output.entries_received", "plugin", "flows"))
	assert.EqualValues(t, 5, x.counter(t, "blitz.routing.records", "x"))
	assert.Error(t, n.Metrics.ConsumeMetrics(ctx, []embed.MetricPoint{{Type: "made up"}}), "there is no record for that")
	assert.Len(t, x.Signals(), 4)

	c := &collector{}
	n = x.With(c.native(), "y")
	require.NoError(t, n.Logs.ConsumeLogs(ctx, make([]embed.LogRecord, 1)))
	require.NoError(t, n.Traces.ConsumeTraces(ctx, []embed.Span{{TraceID: strings.Repeat("0a", 16), SpanID: strings.Repeat("0b", 8)}}))
	require.NoError(t, n.Flows.ConsumeFlows(ctx, make([]embed.FlowRecord, 1)))
	eventually(t, "the others", func() bool { return len(x.plugin.got()) == 8 })
	assert.Equal(t, []int{1, 1, 1}, []int{len(c.logs), len(c.spans), len(c.flows)}, "a built-in output has them too")
}

// TestBatches pins that a request takes what is there up to the limit, that requests
// do not overlap, and that nothing changes places.
func TestBatches(t *testing.T) {
	x := newTarget(t, clockwork.NewRealClock(), true, pumpURL)
	first := make(chan struct{})
	x.plugin.answer = func(_ context.Context, n int, _ *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
		if n == 1 {
			<-first
		}
		return nil, nil
	}
	padding := strings.Repeat("x", 1<<20)
	var want []string
	give := func(records ...*pluginv1.Record) {
		require.Empty(t, x.o.Consume(context.Background(), records))
		want = append(want, payloads(records)...)
	}
	give(record(pumpURL, "first"))
	eventually(t, "a request", func() bool { return len(x.plugin.seenRequests()) == 1 })
	for i := range 3 {
		give(record(pumpURL, fmt.Sprint("a", i, padding)), record(pumpURL, fmt.Sprint("b", i, padding)), record(pumpURL, fmt.Sprint("c", i)))
	}
	assert.EqualValues(t, 9, x.o.waiting.Load())
	close(first)
	eventually(t, "all records", func() bool { return len(x.plugin.got()) == len(want) })
	assert.Equal(t, want, x.plugin.got())
	requests := x.plugin.seenRequests()
	assert.Len(t, requests, 3, "three of these records fill a request")
	for _, req := range requests {
		assert.Less(t, proto.Size(req), 4<<20)
	}
	assert.False(t, x.plugin.overlap)
	assert.Zero(t, x.o.waiting.Load())
}

// TestTheLargestRecord is about the last byte below the limit.
func TestTheLargestRecord(t *testing.T) {
	x := newTarget(t, clockwork.NewRealClock(), true, pumpURL)
	sized := func(n int) *pluginv1.Record {
		return &pluginv1.Record{Payload: &anypb.Any{TypeUrl: pumpURL, Value: make([]byte, n)}}
	}
	n := 4<<20 - 1
	for proto.Size(&pluginv1.ConsumeRequest{Records: []*pluginv1.Record{sized(n)}}) >= 4<<20 {
		n--
	}
	failures := x.o.Consume(context.Background(), []*pluginv1.Record{sized(n), sized(n + 1), sized(1)})
	require.Len(t, failures, 1)
	assert.Equal(t, 1, failures[0].Index)
	assert.ErrorIs(t, failures[0].Err, ErrUnusable)
	eventually(t, "the others", func() bool { return len(x.plugin.got()) == 2 })
	assert.Len(t, x.o.Consume(context.Background(), []*pluginv1.Record{sized(n + 1)}), 1)
}

// TestRepeats pins what is sent again, how often, and how long after.
func TestRepeats(t *testing.T) {
	broken := status.Error(codes.Internal, "bug")
	for name, tt := range map[string]struct {
		answers   []error // the last one is for all later requests
		requests  int
		delivered bool
	}{
		"available again":  {[]error{errBusy, errBusy, nil}, 3, true},
		"never available":  {[]error{errBusy}, 3, false},
		"another error":    {[]error{broken}, 1, false},
		"another one next": {[]error{errBusy, broken}, 2, false},
	} {
		t.Run(name, func(t *testing.T) {
			clock := clockwork.NewFakeClock()
			x := newTarget(t, clock, false, pumpURL)
			x.plugin.answer = func(_ context.Context, n int, _ *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
				return nil, tt.answers[min(n, len(tt.answers))-1]
			}
			permit, failures := x.give(count.NewTracker(1), "a")
			require.Empty(t, failures)
			ctx, cancel := context.WithTimeout(context.Background(), patience)
			defer cancel()
			for i := 1; i < tt.requests; i++ {
				require.NoError(t, clock.BlockUntilContext(ctx, 1))
				require.Len(t, x.plugin.seenRequests(), i)
				clock.Advance(time.Duration(i)*time.Second - 1)
				require.Never(t, func() bool { return len(x.plugin.seenRequests()) > i }, 5*moment, moment)
				clock.Advance(1)
			}
			assert.Equal(t, tt.delivered, settled(t, permit))
			assert.Len(t, x.plugin.seenRequests(), tt.requests)
			lost := int64(1)
			if tt.delivered {
				lost = 0
			}
			eventually(t, "the metrics", func() bool {
				return x.counter(t, "blitz.output.fanout_write_errors", "ward", "plugin") == lost
			})
			assert.EqualValues(t, tt.requests, x.counter(t, "blitz.output.send_errors")+1-lost)
		})
	}
}

// TestOutputAcrossARestart pins that a batch waits for the plugin, however long the
// restart takes.
func TestOutputAcrossARestart(t *testing.T) {
	clock := clockwork.NewFakeClock()
	x := newTarget(t, clock, true, pumpURL)
	x.plugin.become(pluginhost.StateRestarting)
	permit, failures := x.give(count.NewTracker(1), "a")
	require.Empty(t, failures)
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	for range 20 {
		require.NoError(t, clock.BlockUntilContext(ctx, 1))
		clock.Advance(restartPoll)
	}
	require.NoError(t, clock.BlockUntilContext(ctx, 1))
	x.plugin.become(pluginhost.StateRunning)
	clock.Advance(restartPoll)
	assert.True(t, settled(t, permit))
	assert.Equal(t, []string{"a"}, x.plugin.got())
	assert.Zero(t, x.counter(t, "blitz.output.send_errors"))
}

// TestACallThatFindsNoPlugin has the plugin crash right before the call.
func TestACallThatFindsNoPlugin(t *testing.T) {
	x := newTarget(t, clockwork.NewRealClock(), true, pumpURL)
	x.plugin.answer = func(_ context.Context, n int, _ *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
		if n <= maxTries {
			return nil, pluginhost.ErrNotRunning
		}
		return nil, nil
	}
	permit, _ := x.give(count.NewTracker(1), "a")
	assert.True(t, settled(t, permit), "it was no try, as the plugin did not see it")
	assert.Zero(t, x.counter(t, "blitz.output.send_errors"))
}

// TestAnOutputThatIsGone pins that nothing waits for a plugin that failed for good.
func TestAnOutputThatIsGone(t *testing.T) {
	for state, want := range map[pluginhost.State]string{pluginhost.StateFailed: `plugin "ward" failed for good`, pluginhost.StateStopped: errOutputStopped.Error()} {
		t.Run(string(state), func(t *testing.T) {
			x := newTarget(t, clockwork.NewRealClock(), true, pumpURL)
			tracker := count.NewTracker(outputQueue + 10)
			x.plugin.become(pluginhost.StateRestarting)
			first, _ := x.give(tracker, "a")
			eventually(t, "it is on its way", func() bool { return x.o.waiting.Load() == 0 })
			permits := []count.Permit{first}
			for range outputQueue {
				permit, _ := x.give(tracker, "b")
				permits = append(permits, permit)
			}
			waits := make(chan []Failure, 1)
			go func() { _, failures := x.give(tracker, "c"); waits <- failures }()
			require.Never(t, func() bool { return len(waits) > 0 }, 10*moment, moment)

			x.plugin.become(state)
			failures := <-waits
			if len(failures) > 0 { // Or it got a place when the queue was given up.
				assert.ErrorContains(t, failures[0].Err, want)
			}
			for _, permit := range permits {
				assert.False(t, settled(t, permit))
			}
			_, failures = x.give(tracker, "d")
			require.Len(t, failures, 1)
			assert.ErrorContains(t, failures[0].Err, want)
			assert.Empty(t, x.plugin.got())
			require.NoError(t, x.Outputs.Stop(context.Background()), "there is nothing left to abandon")
		})
	}
}

// TestRejected pins that rejected records count as not delivered, and that a plugin
// that names a record that is not there puts the whole batch in doubt.
func TestRejected(t *testing.T) {
	for name, tt := range map[string]struct {
		indexes   []uint32
		delivered []bool
		errors    int64
	}{
		"one":          {[]uint32{1}, []bool{true, false, true}, 1},
		"twice":        {[]uint32{0, 0}, []bool{false, true, true}, 1},
		"out of range": {[]uint32{1, 3}, []bool{false, false, false}, 1},
		"far out":      {[]uint32{1<<32 - 1}, []bool{false, false, false}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			x := newTarget(t, clockwork.NewRealClock(), false, pumpURL)
			x.plugin.become(pluginhost.StateRestarting)
			x.plugin.answer = func(_ context.Context, _ int, req *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
				resp := &pluginv1.ConsumeResponse{}
				for _, i := range tt.indexes {
					resp.Rejected = append(resp.Rejected, &pluginv1.RejectedRecord{Index: i, Reason: "too old"})
				}
				if len(req.GetRecords()) == 1 {
					return nil, nil // It only makes the others wait, so that they share a request.
				}
				return resp, nil
			}
			tracker := count.NewTracker(10)
			gate, _ := x.give(tracker, "gate")
			eventually(t, "the gate", func() bool { return x.o.waiting.Load() == 0 })
			var permits []count.Permit
			for i := range 3 {
				p, _ := x.give(tracker, fmt.Sprint(i))
				permits = append(permits, p)
			}
			x.plugin.become(pluginhost.StateRunning)
			require.True(t, settled(t, gate))
			for i, permit := range permits {
				assert.Equal(t, tt.delivered[i], settled(t, permit), "record %d", i)
			}
			assert.EqualValues(t, tt.errors, x.counter(t, "blitz.output.send_errors"))
			assert.Len(t, x.plugin.seenRequests(), 2, "nothing is sent again")
		})
	}
}

// TestOnePermitForABatch is about generators whose permit covers many records.
func TestOnePermitForABatch(t *testing.T) {
	x := newTarget(t, clockwork.NewRealClock(), true, pumpURL)
	x.plugin.answer = func(_ context.Context, n int, _ *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
		return &pluginv1.ConsumeResponse{Rejected: []*pluginv1.RejectedRecord{{Index: 1}}[:n%2]}, nil
	}
	tracker := count.NewTracker(2)
	for _, delivered := range []bool{false, true} {
		permit, _, _ := tracker.Acquire()
		require.Empty(t, x.o.Consume(count.WithPermit(context.Background(), permit),
			[]*pluginv1.Record{record(pumpURL, "a"), record(pumpURL, "b"), record(pumpURL, "c")}))
		permit.Commit()
		assert.Equal(t, delivered, settled(t, permit))
	}
}

// TestAFullQueue pins that an output drops records rather than hold up others, and
// that the only one makes the writer wait.
func TestAFullQueue(t *testing.T) {
	fill := func(t *testing.T, alone bool) *target {
		x := newTarget(t, clockwork.NewRealClock(), alone, pumpURL)
		x.plugin.become(pluginhost.StateRestarting)
		require.Empty(t, x.o.Consume(context.Background(), []*pluginv1.Record{record(pumpURL, "")}))
		eventually(t, "it is on its way", func() bool { return x.o.waiting.Load() == 0 })
		for range outputQueue {
			require.Empty(t, x.o.Consume(context.Background(), []*pluginv1.Record{record(pumpURL, "")}))
		}
		return x
	}
	two := []*pluginv1.Record{record(pumpURL, "a"), record(pumpURL, "b")}

	x := fill(t, false)
	failures := x.o.Consume(context.Background(), two)
	require.Len(t, failures, 2)
	assert.ErrorIs(t, failures[1].Err, output.ErrQueueFull)
	assert.EqualValues(t, 2, x.counter(t, "blitz.output.fanout_dropped", "ward", "acme.medical.v1.InfusionPump"))
	assert.EqualValues(t, outputQueue, x.o.waiting.Load())

	x = fill(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*moment)
	defer cancel()
	failures = x.o.Consume(ctx, two)
	require.Len(t, failures, 2)
	assert.ErrorIs(t, failures[0].Err, context.DeadlineExceeded)
	waits := make(chan []Failure, 1)
	go func() { waits <- x.o.Consume(context.Background(), two) }()
	require.Never(t, func() bool { return len(waits) > 0 }, 10*moment, moment)
	x.plugin.become(pluginhost.StateRunning)
	assert.Empty(t, <-waits)
	assert.Zero(t, x.counter(t, "blitz.output.fanout_dropped"))
}

// TestAWriterThatWaits pins that a writer that waits for room is let go when the plugin
// is gone, and when Blitz stops.
func TestAWriterThatWaits(t *testing.T) {
	for name, end := range map[string]func(*target){
		"gone":    func(x *target) { x.plugin.become(pluginhost.StateFailed) },
		"stopped": func(x *target) { x.o.close() },
	} {
		t.Run(name, func(t *testing.T) {
			x := newTarget(t, clockwork.NewRealClock(), true, pumpURL)
			x.plugin.answer = func(ctx context.Context, _ int, _ *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			one := []*pluginv1.Record{record(pumpURL, "")}
			require.Empty(t, x.o.Consume(context.Background(), one))
			eventually(t, "a request", func() bool { return len(x.plugin.seenRequests()) == 1 })
			for range outputQueue {
				require.Empty(t, x.o.Consume(context.Background(), one))
			}
			waits := make(chan []Failure, 1)
			go func() { waits <- x.o.Consume(context.Background(), one) }()
			require.Never(t, func() bool { return len(waits) > 0 }, 10*moment, moment)
			end(x)
			require.Len(t, <-waits, 1)
			assert.EqualValues(t, outputQueue, x.o.waiting.Load())
		})
	}
}

// TestStopDeliversWhatWaits has the queue full.
func TestStopDeliversWhatWaits(t *testing.T) {
	x := newTarget(t, clockwork.NewRealClock(), true, pumpURL)
	x.plugin.become(pluginhost.StateRestarting)
	tracker := count.NewTracker(1000)
	for range outputQueue {
		x.give(tracker, "a")
	}
	stopped := make(chan error)
	go func() { stopped <- x.Outputs.Stop(context.Background()) }()
	eventually(t, "the stop", func() bool { return x.o.closing.Err() != nil })
	_, failures := x.give(tracker, "late")
	assert.NotEmpty(t, failures)
	x.plugin.become(pluginhost.StateRunning)
	require.NoError(t, <-stopped)
	assert.EqualValues(t, outputQueue, tracker.Emitted())
	assert.Len(t, x.plugin.got(), outputQueue)
	require.NoError(t, x.Outputs.Stop(context.Background()), "a second time")
}

// TestStopHasALimit is about a plugin that is stuck, and one that is restarting.
// The bubble keeps a busy computer from using up the time.
func TestStopHasALimit(t *testing.T) {
	for name, state := range map[string]pluginhost.State{"stuck": pluginhost.StateRunning, "restarting": pluginhost.StateRestarting} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := newTarget(t, clockwork.NewRealClock(), true, pumpURL)
				x.plugin.answer = func(ctx context.Context, _ int, _ *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
					<-ctx.Done()
					return nil, status.FromContextError(ctx.Err()).Err()
				}
				x.plugin.become(state)
				tracker := count.NewTracker(1000)
				var permits []count.Permit
				for range 50 {
					p, _ := x.give(tracker, "a")
					permits = append(permits, p)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 60*moment)
				defer cancel()
				assert.ErrorContains(t, x.Outputs.Stop(ctx), `plugin "ward" did not take the last 50 records in time`)
				assert.NoError(t, ctx.Err(), "others need time as well")
				for _, p := range permits {
					assert.False(t, settled(t, p))
				}
				assert.Equal(t, 1, x.logs.FilterMessageSnippet("abandoned").Len())
			})
		})
	}
}

// TestGeneratorsWithSeveralOutputs pins when a generator sees an error, and when its
// permit comes back.
func TestGeneratorsWithSeveralOutputs(t *testing.T) {
	down := &collector{fail: func(context.Context, string) error { return errDown }}
	for name, tt := range map[string]struct {
		builtIn          Native
		pluginFails      bool
		message          string
		isError, counted bool
	}{
		"both have it":          {(&collector{}).native(), false, "a", false, true},
		"the plugin fails":      {(&collector{}).native(), true, "a", false, false},
		"the built-in one does": {down.native(), false, "a", false, false},
		"both fail":             {down.native(), true, "a", true, false},
		"only the plugin":       {Native{}, false, "a", false, true},
		"too large for plugins": {(&collector{}).native(), false, strings.Repeat("a", 4<<20), false, true},
	} {
		t.Run(name, func(t *testing.T) {
			x := newTarget(t, clockwork.NewRealClock(), false, recordwire.LogsURL)
			if tt.pluginFails {
				x.plugin.become(pluginhost.StateFailed)
			}
			permit, _, _ := count.NewTracker(1).Acquire()
			err := x.With(tt.builtIn, "json").Logs.ConsumeLogs(count.WithPermit(context.Background(), permit), []embed.LogRecord{{Message: tt.message}})
			assert.Equal(t, tt.isError, err != nil, "%v", err)
			if err != nil {
				permit.Release()
			} else {
				permit.Commit()
			}
			assert.Equal(t, tt.counted, settled(t, permit))
		})
	}
}

// TestAFailedOutputDoesNotSlowOthersDown has one of two outputs fail for good.
func TestAFailedOutputDoesNotSlowOthersDown(t *testing.T) {
	x := newTarget(t, clockwork.NewRealClock(), false, pumpURL)
	x.plugin.become(pluginhost.StateFailed)
	builtIn := &sink{urls: []string{pumpURL}, take: fail(errDown, 0)}
	for name, broken := range map[string]Consumer{"a plugin": x.o, "a built-in output": builtIn} {
		healthy := &sink{urls: []string{pumpURL}}
		source := newRouter(t, x.observed, broken, healthy).Source(name, []string{pumpURL}, x.Logger)
		permit, _, _ := count.NewTracker(1).Acquire()
		require.NoError(t, source.Route(count.WithPermit(context.Background(), permit), []*pluginv1.Record{record(pumpURL, "a")}))
		permit.Commit()
		assert.False(t, settled(t, permit), "a record counts once every output has it")
		assert.Len(t, healthy.records(), 1)
		assert.EqualValues(t, 1, x.counter(t, "blitz.routing.records_dropped", "failed", name))
	}
}

// TestJoinCountWithOutputs pins that a failed output ends every way through it.
func TestJoinCountWithOutputs(t *testing.T) {
	x := newTarget(t, clockwork.NewRealClock(), true, recordwire.LogsURL, pumpURL)
	var none *Outputs
	logs := func() error { return x.Stuck(telemetry.Logs) }

	alarms := &sink{urls: []string{alarmURL}}
	r := newRig(t, clockwork.NewFakeClock(), time.Hour, count.NewTracker(1), send(1))
	r.p.source = newRouter(t, x.observed, append(x.Consumers(), alarms)...).Source("ward", []string{pumpURL, alarmURL}, x.Logger)
	r.start()
	var both count.Sources
	both.Add(logs)
	r.modules.JoinCount(&both)
	require.NoError(t, logs())
	require.NoError(t, both.Stuck())
	x.plugin.become(pluginhost.StateFailed)
	eventually(t, "the end", func() bool { return logs() != nil })
	assert.EqualError(t, logs(), `plugin "ward" failed for good: `+errDown.Error())
	require.NoError(t, none.Stuck(telemetry.Logs), "built-in outputs do not fail for good")
	require.NoError(t, x.Stuck(telemetry.Metrics), "metrics go elsewhere")
	require.NoError(t, both.Stuck(), "alarms still arrive")
	r.plugin.become(pluginhost.StateFailed)
	eventually(t, "the end", func() bool { return both.Stuck() != nil })
	assert.EqualError(t, both.Stuck(), `plugin "ward" failed for good: `+errDown.Error(), "each problem once")

	x = newTarget(t, clockwork.NewRealClock(), true, recordwire.LogsURL)
	x.plugin.become(pluginhost.StateStopped)
	require.NoError(t, x.Stuck(telemetry.Logs), "a stop is no failure")
}

// TestCheckUse pins that an output plugin without work is an error, unless the plugin
// has something else to do.
func TestCheckUse(t *testing.T) {
	x := newTarget(t, clockwork.NewRealClock(), true, recordwire.LogsURL, pumpURL)
	x.o.only = true
	r := newRig(t, clockwork.NewFakeClock(), time.Hour, nil, send(1))
	require.ErrorContains(t, x.CheckUse([]telemetry.Type{telemetry.Metrics}, nil), `output plugin "ward" takes: `+recordwire.LogsURL)
	require.NoError(t, x.CheckUse([]telemetry.Type{telemetry.Logs}, nil))
	require.NoError(t, x.CheckUse(nil, r.modules))
	assert.Zero(t, x.logs.Len())
	x.o.only = false
	require.NoError(t, x.CheckUse(nil, nil))
	assert.Equal(t, 1, x.logs.FilterMessageSnippet("its output does nothing").Len())
}

func TestNewOutputs(t *testing.T) {
	none, err := NewOutputs(OutputOptions{})
	require.NoError(t, err)
	assert.Empty(t, none.Consumers())
	require.NoError(t, none.Stop(context.Background()))

	idle := launch(t, observe(), "", "idle")
	none, err = NewOutputs(OutputOptions{Plugins: []*pluginhost.Plugin{idle[0].Plugin}})
	require.NoError(t, err)
	assert.Empty(t, none.Consumers(), "it is no output")

	_, err = newOutputs(nil, badProvider{}, nil)
	require.ErrorIs(t, err, errDown)
	_, err = newPluginOutput(newReceiver(), nil, true, embed.TelemetrySettings{MeterProvider: badProvider{}}, observe().Logger, nil)
	require.True(t, errors.Is(err, errDown))
}

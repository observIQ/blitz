package coordination

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	coordinationv1 "github.com/observiq/blitz/proto/blitz/coordination/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/protobuf/proto"
)

func TestMembersJoinAndLeave(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	requireInstances(t, a, "a")
	b := startNode(t, testConfig(srv.ClientURL(), "b"), Options{})

	requireInstances(t, a, "a", "b")
	requireInstances(t, b, "a", "b")
	require.True(t, member(a, "a").Self)
	require.False(t, member(a, "b").Self)
	require.NotZero(t, member(a, "b").Incarnation)

	// The heartbeat timeout is minutes away, so only the leave message can
	// remove b this fast.
	stopNode(t, b)
	requireInstances(t, a, "a")
}

func TestSimulationsAreIsolated(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	other := testConfig(srv.ClientURL(), "b")
	other.Simulation = "other"
	b := startNode(t, other, Options{})
	c := startNode(t, testConfig(srv.ClientURL(), "c"), Options{})

	requireInstances(t, a, "a", "c")
	requireInstances(t, c, "a", "c")
	require.Equal(t, []string{"b"}, instances(b))
}

func TestSilentMemberTimesOut(t *testing.T) {
	srv := startServer(t, nil)
	clock := fakeClock()
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{Clock: clock})
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)
	peer.join(0)
	requireInstances(t, a, "a", "b")

	// A heartbeat restarts the timeout.
	clock.Advance(2 * time.Minute)
	peer.heartbeat(1)
	require.Eventually(t, func() bool { return !member(a, "b").Synced }, waitFor, tick, "heartbeat processed")
	clock.Advance(2 * time.Minute)
	require.Never(t, func() bool { return len(instances(a)) != 2 }, quiet, tick, "b is within its timeout")

	clock.Advance(time.Minute)
	requireInstances(t, a, "a")

	// A heartbeat alone brings it back, as after a network partition.
	peer.heartbeat(1)
	requireInstances(t, a, "a", "b")
}

func TestHeartbeatsKeepAnIdleMemberAlive(t *testing.T) {
	srv := startServer(t, nil)
	clock := fakeClock()
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{Clock: clock})
	beats, err := newRawPeer(t, srv.ClientURL(), "b", 1).nc.SubscribeSync("blitz.sim.member")
	require.NoError(t, err)
	require.NoError(t, a.nc.Flush())

	require.Eventually(t, func() bool {
		clock.Advance(time.Minute)
		m, err := beats.NextMsg(50 * time.Millisecond)
		return err == nil && wire(t, m).GetHeartbeat() != nil && wire(t, m).Instance == "a"
	}, waitFor, tick, "a sends heartbeats")
}

func TestLateJoinerGetsExistingState(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	sc := spanContext(t)
	ctx := trace.ContextWithSpanContext(context.Background(), sc)
	require.NoError(t, a.SetState(ctx, "partition", text("old")))
	require.NoError(t, a.SetState(ctx, "partition", text("new")))
	require.NoError(t, a.SetState(context.Background(), "environment", Payload{Type: "x.Env", Version: math.MaxUint32, Data: []byte{0, 1, 2}}))

	b := startNode(t, testConfig(srv.ClientURL(), "b"), Options{})
	requireState(t, b, "a", map[string]string{"environment": "\x00\x01\x02", "partition": "new"})
	got := member(b, "a").States
	require.Equal(t, []string{"environment", "partition"}, []string{got[0].Name, got[1].Name}, "sorted by name")
	require.Equal(t, "x.Env", got[0].Payload.Type)
	require.Equal(t, uint32(math.MaxUint32), got[0].Payload.Version)
	require.False(t, got[0].SpanContext.IsValid())
	require.True(t, got[1].SpanContext.Equal(sc.WithRemote(true)), "trace context survives the sync")

	// Live updates follow on from the synced copy.
	require.NoError(t, a.SetState(context.Background(), "partition", text("newer")))
	requireState(t, b, "a", map[string]string{"environment": "\x00\x01\x02", "partition": "newer"})
	require.Equal(t, member(a, "a").States[1].Payload, member(b, "a").States[1].Payload, "a sees its own state")
}

func TestSnapshotDoesNotShareMemory(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	data := []byte("abc")
	require.NoError(t, a.SetState(context.Background(), "s", Payload{Type: "t", Data: data}))
	data[0] = 'X'
	a.Snapshot()[0].States[0].Payload.Data[1] = 'X'
	require.Equal(t, "abc", string(a.Snapshot()[0].States[0].Payload.Data))
}

// TestLostStateIsRepaired pins the sync exchange on the wire: a node that sees
// a revision it does not hold asks the owner for everything.
func TestLostStateIsRepaired(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	peer := newRawPeer(t, srv.ClientURL(), "b", 7)
	direct, err := peer.nc.SubscribeSync("blitz.sim.direct.b")
	require.NoError(t, err)
	peer.join(0)
	m, err := direct.NextMsg(waitFor)
	require.NoError(t, err)
	require.NotNil(t, wire(t, m).GetHeartbeat(), "a answers a join directly")
	require.Equal(t, uint32(1), wire(t, m).ProtocolVersion)
	require.Equal(t, "a", wire(t, m).Instance)

	peer.state(1, "one", "1")
	requireState(t, a, "b", map[string]string{"one": "1"})

	// Revision 2 is lost.
	peer.state(3, "three", "3")
	m, err = direct.NextMsg(waitFor)
	require.NoError(t, err)
	require.NotNil(t, wire(t, m).GetSyncRequest())
	require.False(t, member(a, "b").Synced)
	require.Equal(t, map[string]string{"one": "1", "three": "3"}, stateValues(member(a, "b")))

	// One request at a time, however many updates arrive meanwhile.
	peer.state(4, "three", "3b")
	require.Eventually(t, func() bool { return stateValues(member(a, "b"))["three"] == "3b" }, waitFor, tick)
	_, err = direct.NextMsg(quiet)
	require.Error(t, err, "no second sync request")

	// An unanswered request is repeated on the next heartbeat.
	peer.heartbeat(4)
	m, err = direct.NextMsg(waitFor)
	require.NoError(t, err)
	require.NotNil(t, wire(t, m).GetSyncRequest())

	// NATS drops a state when the queue is full. The end tells, and a asks again.
	peer.syncState("a", 1, "one", "1")
	peer.syncState("a", 4, "three", "3b")
	peer.syncEnd("a", 4, 1+4+2)
	peer.heartbeat(4)
	m, err = direct.NextMsg(waitFor)
	require.NoError(t, err)
	require.NotNil(t, wire(t, m).GetSyncRequest())
	require.False(t, member(a, "b").Synced)

	peer.syncState("a", 1, "one", "1")
	peer.syncState("a", 4, "three", "3b")
	peer.syncState("a", 2, "two", "2")
	// A replay older than what a holds changes nothing.
	peer.syncState("a", 3, "three", "3")
	peer.syncEnd("a", 4, 1+4+2)
	requireState(t, a, "b", map[string]string{"one": "1", "two": "2", "three": "3b"})
}

func TestRestartedMemberReplacesItsOldSelf(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	events := make(chan Event, 10)
	_, err := a.Subscribe("t", func(_ context.Context, e Event) { events <- e })
	require.NoError(t, err)
	require.NoError(t, a.nc.Flush())

	old := newRawPeer(t, srv.ClientURL(), "b", 1)
	old.join(0)
	old.state(1, "s", "old")
	requireState(t, a, "b", map[string]string{"s": "old"})

	restarted := newRawPeer(t, srv.ClientURL(), "b", 2)
	restarted.join(0)
	require.Eventually(t, func() bool { return member(a, "b").Incarnation == 2 }, waitFor, tick)
	require.Empty(t, member(a, "b").States, "the old run's state is gone")

	// Whatever the old run still sends is ignored.
	old.heartbeat(1)
	old.state(1, "s", "old")
	old.event("t", 1, "old")
	old.syncEnd("a", 9, 0)
	old.leave()
	require.NoError(t, old.nc.Flush())
	restarted.event("t", 1, "new")
	require.Equal(t, "new", string((<-events).Payload.Data))
	require.Equal(t, uint64(2), member(a, "b").Incarnation)
	require.Empty(t, member(a, "b").States)
}

func TestStateFromAnUnknownMemberIsIgnored(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)
	peer.state(1, "s", "v")
	peer.leave()
	require.Never(t, func() bool { return len(instances(a)) != 1 }, quiet, tick)
}

func TestWatchSignalsEveryKindOfChange(t *testing.T) {
	srv := startServer(t, nil)
	n, err := New(testConfig(srv.ClientURL(), "a"), Options{})
	require.NoError(t, err)
	changed, cancel := n.Watch()
	require.NoError(t, n.Start(context.Background()))
	t.Cleanup(func() { stopNode(t, n) })

	// Wait on the signal alone, as a consumer does.
	until := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.After(waitFor)
		for !cond() {
			select {
			case <-changed:
			case <-deadline:
				t.Fatalf("no signal led to: %s", what)
			}
		}
	}
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)
	peer.join(0)
	until("join", func() bool { return len(instances(n)) == 2 })
	peer.state(1, "s", "v")
	until("state", func() bool { return stateValues(member(n, "b"))["s"] == "v" })
	peer.heartbeat(2)
	until("behind", func() bool { return !member(n, "b").Synced })
	peer.syncState("a", 2, "s", "w")
	peer.syncEnd("a", 2, 2)
	until("synced", func() bool { return member(n, "b").Synced })
	peer.leave()
	until("leave", func() bool { return len(instances(n)) == 1 })
	require.NoError(t, n.SetState(context.Background(), "mine", text("v")))
	until("own state", func() bool { return len(member(n, "a").States) == 1 })

	// Drain, cancel, change: no more signals.
	select {
	case <-changed:
	default:
	}
	cancel()
	cancel()
	require.NoError(t, n.SetState(context.Background(), "mine", text("w")))
	require.Empty(t, changed)
}

func TestEventsCarryTraceContextAndOrder(t *testing.T) {
	srv := startServer(t, nil)
	type received struct {
		Event
		span trace.SpanContext
	}
	got := make(chan received, 10)
	b, err := New(testConfig(srv.ClientURL(), "b"), Options{})
	require.NoError(t, err)
	// Subscribing before Start means no event after the join can be missed.
	_, err = b.Subscribe("failure.cascade", func(ctx context.Context, e Event) {
		got <- received{e, trace.SpanContextFromContext(ctx)}
	})
	require.NoError(t, err)
	_, err = b.Subscribe("other", func(context.Context, Event) { t.Error("wrong topic") })
	require.NoError(t, err)
	require.NoError(t, b.Start(context.Background()))
	t.Cleanup(func() { stopNode(t, b) })
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	_, err = a.Subscribe("failure.cascade", func(context.Context, Event) { t.Error("a got its own event") })
	require.NoError(t, err)

	sc := spanContext(t)
	require.NoError(t, a.Publish(trace.ContextWithSpanContext(context.Background(), sc), "failure.cascade", 42, text("one")))
	require.NoError(t, a.Publish(context.Background(), "failure.cascade", math.MaxUint64, text("two")))

	first, second := <-got, <-got
	require.Equal(t, Event{Topic: "failure.cascade", Instance: "a", Tick: 42, Sequence: 1, Payload: text("one")}, first.Event)
	require.True(t, first.span.Equal(sc.WithRemote(true)), "got %v", first.span)
	require.Equal(t, Event{Topic: "failure.cascade", Instance: "a", Tick: math.MaxUint64, Sequence: 2, Payload: text("two")}, second.Event)
	require.False(t, second.span.IsValid())
}

func TestSubscribeAndCancelWhileRunning(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)

	first, second := make(chan Event, 10), make(chan Event, 10)
	s1, err := a.Subscribe("t", func(_ context.Context, e Event) { first <- e })
	require.NoError(t, err)
	s2, err := a.Subscribe("t", func(_ context.Context, e Event) { second <- e })
	require.NoError(t, err)
	require.NoError(t, a.nc.Flush())
	peer.event("t", 1, "x")
	require.Equal(t, "x", string((<-first).Payload.Data))
	require.Equal(t, "x", string((<-second).Payload.Data))

	s1.Cancel()
	s1.Cancel()
	peer.event("t", 2, "y")
	require.Equal(t, "y", string((<-second).Payload.Data))
	require.Empty(t, first)

	s2.Cancel()
	require.NoError(t, a.nc.Flush())
	require.Equal(t, 3, a.nc.NumSubscriptions(), "the member, state and direct subscriptions remain")
}

// TestSlowSubscriberMissesEventsButNothingElse blocks one handler until its
// queue overflows. The node keeps working, and the handler learns exactly how
// many events it lost.
func TestSlowSubscriberMissesEventsButNothingElse(t *testing.T) {
	srv := startServer(t, nil)
	reader := sdkmetric.NewManualReader()
	logger, logs := observedLogger()
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{
		Logger: logger, MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
	})
	release := make(chan struct{})
	var once bool
	slow, fast := make(chan Event, 3*eventQueueSize), make(chan Event, 3*eventQueueSize)
	_, err := a.Subscribe("t", func(_ context.Context, e Event) {
		if !once {
			once = true
			<-release
		}
		slow <- e
	})
	require.NoError(t, err)
	_, err = a.Subscribe("t", func(_ context.Context, e Event) { fast <- e })
	require.NoError(t, err)
	b := startNode(t, testConfig(srv.ClientURL(), "b"), Options{})
	requireInstances(t, a, "a", "b")

	const total = 2 * eventQueueSize
	for i := range total {
		require.NoError(t, b.Publish(context.Background(), "t", uint64(i), text("x")))
		// Keep pace with the fast subscriber, so only the slow one loses any.
		require.Zero(t, (<-fast).Missed)
	}
	require.Len(t, instances(a), 2, "the blocked handler does not stop membership")
	require.NoError(t, b.SetState(context.Background(), "s", text("v")))
	requireState(t, a, "b", map[string]string{"s": "v"})
	require.NotZero(t, logs.FilterMessageSnippet("queue is full").Len())

	close(release)
	var delivered, missed uint64
	for delivered < eventQueueSize+1 {
		e := <-slow
		delivered++
		missed += e.Missed
	}
	require.NoError(t, b.Publish(context.Background(), "t", total, text("last")))
	e := <-slow
	require.Equal(t, "last", string(e.Payload.Data))
	require.Equal(t, uint64(total+1), delivered+1+missed+e.Missed, "every event is delivered or counted as missed")
	require.NotZero(t, e.Missed)
	require.Equal(t, int64(e.Missed), metricValue(t, reader, "blitz.coordination.events_missed", ""))
}

func TestUnreadableMessagesAreRejected(t *testing.T) {
	srv := startServer(t, nil)
	reader := sdkmetric.NewManualReader()
	logger, logs := observedLogger()
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{
		Logger: logger, MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
	})
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)

	marshal := func(e *coordinationv1.Envelope) []byte {
		b, err := proto.Marshal(e)
		require.NoError(t, err)
		return b
	}
	join := &coordinationv1.Envelope_Join{Join: &coordinationv1.Join{}}
	state := func(s *coordinationv1.State) *coordinationv1.Envelope {
		return &coordinationv1.Envelope{ProtocolVersion: 1, Instance: "b", Incarnation: 1, Body: &coordinationv1.Envelope_State{State: s}}
	}
	event := func(e *coordinationv1.Event) *coordinationv1.Envelope {
		return &coordinationv1.Envelope{ProtocolVersion: 1, Instance: "b", Incarnation: 1, Body: &coordinationv1.Envelope_Event{Event: e}}
	}
	bad := [][]byte{
		nil, // a version of 0
		[]byte("\xff\xfe not protobuf"),
		marshal(&coordinationv1.Envelope{Instance: "b", Incarnation: 1, Body: join}),
		marshal(&coordinationv1.Envelope{ProtocolVersion: 1, Incarnation: 1, Body: join}),
		marshal(&coordinationv1.Envelope{ProtocolVersion: 1, Instance: "not a token", Incarnation: 1, Body: join}),
		marshal(&coordinationv1.Envelope{ProtocolVersion: 1, Instance: "b", Body: join}),
		marshal(&coordinationv1.Envelope{ProtocolVersion: 1, Instance: "b", Incarnation: 1}),
		marshal(state(&coordinationv1.State{Revision: 1, Payload: wireText("x")})),
		marshal(state(&coordinationv1.State{Name: "s", Payload: wireText("x")})),
		marshal(state(&coordinationv1.State{Name: "s", Revision: 1})),
		marshal(state(&coordinationv1.State{Name: "s", Revision: 1, Payload: &coordinationv1.Payload{Type: "a b"}})),
		marshal(&coordinationv1.Envelope{ProtocolVersion: 1, Instance: "b", Incarnation: 1, Body: &coordinationv1.Envelope_SyncState{}}),
		marshal(event(&coordinationv1.Event{Topic: "t", Payload: wireText("x")})),
		marshal(event(&coordinationv1.Event{Topic: "*", Sequence: 1, Payload: wireText("x")})),
		marshal(&coordinationv1.Envelope{ProtocolVersion: 1, Instance: "b", Incarnation: 1, Body: &coordinationv1.Envelope_FetchRequest{}}),
		marshal(&coordinationv1.Envelope{ProtocolVersion: 1, Instance: "b", Incarnation: 1, Body: &coordinationv1.Envelope_Chunk{}}),
	}
	for _, b := range bad {
		peer.sendRaw("blitz.sim.member", b)
	}
	require.Eventually(t, func() bool {
		return metricValue(t, reader, "blitz.coordination.messages_rejected", "malformed") == int64(len(bad))
	}, waitFor, tick, "every malformed message is counted")
	require.Equal(t, []string{"a"}, instances(a))
	require.Equal(t, 1, logs.FilterMessageSnippet("unreadable").Len(), "a flood logs once")

	// A well-formed message still gets through.
	peer.join(0)
	requireInstances(t, a, "a", "b")
	// The metric comes after the member.
	require.Eventually(t, func() bool { return metricValue(t, reader, "blitz.coordination.members", "") == 2 }, waitFor, tick)
	require.NotZero(t, metricValue(t, reader, "blitz.coordination.messages", "received"))
	require.NotZero(t, metricValue(t, reader, "blitz.coordination.messages", "sent"))
}

func TestOtherProtocolVersionIsNotAMember(t *testing.T) {
	srv := startServer(t, nil)
	reader := sdkmetric.NewManualReader()
	logger, logs := observedLogger()
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{
		Logger: logger, MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
	})
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)
	// Version 2 may change everything but the version and the instance.
	b, err := proto.Marshal(&coordinationv1.Envelope{ProtocolVersion: 2, Instance: "b"})
	require.NoError(t, err)
	peer.sendRaw("blitz.sim.member", b)

	require.Eventually(t, func() bool {
		return metricValue(t, reader, "blitz.coordination.messages_rejected", "protocol_version") == 1
	}, waitFor, tick)
	require.Equal(t, []string{"a"}, instances(a))
	// The warning comes after the metric.
	require.Eventually(t, func() bool { return logs.FilterMessageSnippet("protocol version").Len() == 1 }, waitFor, tick)
	entries := logs.FilterMessageSnippet("protocol version").All()
	require.Equal(t, "b", entries[0].ContextMap()["instance"])
	require.Equal(t, uint32(2), entries[0].ContextMap()["version"])
}

func TestReconnectAfterServerRestart(t *testing.T) {
	g := startGate(t)
	srv := g.open(t, nil)
	aLogger, aLogs := observedLogger()
	a := startNode(t, testConfig(g.url, "a"), Options{Logger: aLogger})
	events := make(chan Event, 10)
	b := startNode(t, testConfig(g.url, "b"), Options{})
	_, err := b.Subscribe("t", func(_ context.Context, e Event) { events <- e })
	require.NoError(t, err)
	requireInstances(t, a, "a", "b")

	g.stop(srv)
	require.Eventually(t, func() bool {
		return errors.Is(a.Publish(context.Background(), "t", 0, text("lost")), ErrNotConnected)
	}, waitFor, tick, "publishing while disconnected fails")
	require.Len(t, instances(a), 2, "a short outage does not drop members")
	require.NoError(t, a.SetState(context.Background(), "s", text("set while down")))

	g.open(t, nil)
	// The heartbeat is a minute away: reconnecting alone must trigger this.
	requireState(t, b, "a", map[string]string{"s": "set while down"})
	require.Eventually(t, func() bool {
		if err := a.Publish(context.Background(), "t", 0, text("back")); err != nil {
			return false
		}
		select {
		case e := <-events:
			return string(e.Payload.Data) == "back"
		case <-time.After(20 * time.Millisecond):
			return false
		}
	}, waitFor, tick, "events flow again")
	require.NotZero(t, aLogs.FilterMessageSnippet("lost the connection").Len())
	require.NotZero(t, aLogs.FilterMessageSnippet("reconnected").Len())
}

// TestDuplicateInstanceCannotStart pins that the running instance keeps its
// name, also when its clock is ahead of the newcomer's.
func TestDuplicateInstanceCannotStart(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{Clock: clockwork.NewFakeClockAt(time.Now().Add(time.Hour))})
	b := startNode(t, testConfig(srv.ClientURL(), "b"), Options{})
	requireInstances(t, b, "a", "b")
	before := member(b, "a").Incarnation
	dup, err := New(testConfig(srv.ClientURL(), "a"), Options{})
	require.NoError(t, err)
	err = dup.Start(context.Background())
	require.ErrorIs(t, err, ErrDuplicateInstance)
	require.ErrorContains(t, err, `"a"`)
	require.ErrorIs(t, dup.Err(), ErrDuplicateInstance)
	require.NoError(t, dup.Stop(context.Background()))
	require.NoError(t, a.SetState(context.Background(), "s", text("v")), "the first instance is unaffected")
	require.NoError(t, a.Err())
	requireState(t, b, "a", map[string]string{"s": "v"})
	require.Equal(t, before, member(b, "a").Incarnation, "the others never saw the newcomer")
}

// TestOnlyOneOfManyStartsWins starts processes of one name together. Every
// start ends, and exactly one instance is left.
func TestOnlyOneOfManyStartsWins(t *testing.T) {
	srv := startServer(t, nil)
	for range 20 {
		nodes := make([]*Node, 4)
		errs := make([]error, len(nodes))
		clock := fakeClock() // the same moment for all of them
		for i := range nodes {
			var err error
			nodes[i], err = New(testConfig(srv.ClientURL(), "a"), Options{})
			require.NoError(t, err)
			nodes[i].claimTimeout = quiet
			nodes[i].incarnation = newIncarnation(clock.Now())
		}
		var wg sync.WaitGroup
		for i, n := range nodes {
			wg.Go(func() { errs[i] = n.Start(context.Background()) })
		}
		wg.Wait()
		started := 0
		for i, n := range nodes {
			if errs[i] == nil {
				started++
				require.NoError(t, n.SetState(context.Background(), "s", text("v")))
			} else {
				require.ErrorIs(t, errs[i], ErrDuplicateInstance)
			}
		}
		require.Equal(t, 1, started)
		for _, n := range nodes {
			stopNode(t, n)
		}
	}
}

func TestIncarnationsDiffer(t *testing.T) {
	now := time.Now()
	seen := map[uint64]bool{}
	for range 100 {
		seen[newIncarnation(now)] = true
	}
	require.Greater(t, len(seen), 90, "two runs of the same moment can be told apart")
	require.Less(t, newIncarnation(now), newIncarnation(now.Add(time.Second)))
	require.NotZero(t, newIncarnation(time.Unix(0, 0)))
	require.NotZero(t, newIncarnation(time.Unix(-5, 0)))
}

// claimFrom sends a claim as a starting process does, and returns the kind of
// answer, or "" when there is none for a while.
func claimFrom(t *testing.T, p *rawPeer, subject string) string {
	t.Helper()
	m, err := p.nc.Request(subject, p.encode(&coordinationv1.Envelope{Body: &coordinationv1.Envelope_Claim{Claim: &coordinationv1.Claim{}}}), quiet)
	if err != nil {
		return ""
	}
	require.NotNil(t, wire(t, m).GetClaimed())
	return "claimed"
}

// TestClaimOrder pins the rule between processes that start together: the
// earlier run stays. A process that already runs always does.
func TestClaimOrder(t *testing.T) {
	srv := startServer(t, nil)
	const direct = "blitz.sim.direct.a"
	starting := func(t *testing.T, incarnation uint64) (n *Node, result chan error) {
		// A subscriber that never answers keeps the start waiting.
		silent, err := nats.Connect(srv.ClientURL())
		require.NoError(t, err)
		t.Cleanup(silent.Close)
		claims, err := silent.SubscribeSync(direct)
		require.NoError(t, err)
		require.NoError(t, silent.Flush())
		n, err = New(testConfig(srv.ClientURL(), "a"), Options{})
		require.NoError(t, err)
		n.incarnation = incarnation
		result = make(chan error, 1)
		go func() { result <- n.Start(context.Background()) }()
		t.Cleanup(func() { stopNode(t, n) })
		_, err = claims.NextMsg(waitFor)
		require.NoError(t, err)
		return n, result
	}

	t.Run("later one is refused", func(t *testing.T) {
		n, result := starting(t, 5)
		require.Equal(t, "claimed", claimFrom(t, newRawPeer(t, srv.ClientURL(), "a", 6), direct))
		require.Empty(t, result)
		stopNode(t, n)
		require.ErrorIs(t, <-result, context.Canceled)
	})
	t.Run("earlier one is not", func(t *testing.T) {
		_, result := starting(t, 5)
		require.Empty(t, claimFrom(t, newRawPeer(t, srv.ClientURL(), "a", 4), direct))
		require.ErrorIs(t, <-result, ErrDuplicateInstance)
	})
	for name, incarnation := range map[string]uint64{"earlier run is alive": 4, "later run is alive": 6} {
		t.Run(name, func(t *testing.T) {
			_, result := starting(t, 5)
			newRawPeer(t, srv.ClientURL(), "a", incarnation).heartbeat(0)
			require.ErrorIs(t, <-result, ErrDuplicateInstance)
		})
	}
	t.Run("a running one that asks for the name", func(t *testing.T) {
		_, result := starting(t, 5)
		p := newRawPeer(t, srv.ClientURL(), "a", 6)
		require.NoError(t, p.nc.PublishRequest(direct, direct, p.encode(&coordinationv1.Envelope{Body: &coordinationv1.Envelope_Claim{Claim: &coordinationv1.Claim{}}})))
		require.ErrorIs(t, <-result, ErrDuplicateInstance)
	})
	t.Run("another version", func(t *testing.T) {
		_, result := starting(t, 5)
		b, err := proto.Marshal(&coordinationv1.Envelope{ProtocolVersion: 99, Instance: "a", Incarnation: 1})
		require.NoError(t, err)
		newRawPeer(t, srv.ClientURL(), "a", 1).sendRaw("blitz.sim.member", b)
		require.ErrorIs(t, <-result, ErrDuplicateInstance)
	})
	t.Run("messages that decide nothing", func(t *testing.T) {
		n, result := starting(t, 5)
		newRawPeer(t, srv.ClientURL(), "b", 1).heartbeat(0)
		newRawPeer(t, srv.ClientURL(), "a", 1).leave()
		newRawPeer(t, srv.ClientURL(), "a", 1).sendRaw("blitz.sim.member", []byte("?"))
		require.Never(t, func() bool { return len(result) > 0 }, quiet, tick)
		stopNode(t, n)
		require.Error(t, <-result)
	})
}

// The server can restart while a claim waits for a silent connection. The name is then
// free, unless somebody answers.
func TestAClaimOutlastsAServerRestart(t *testing.T) {
	for name, tc := range map[string]struct {
		back bool // the server
		err  error
	}{"the server comes back": {true, nil}, "it does not": {false, nats.ErrReconnectBufExceeded}} {
		t.Run(name, func(t *testing.T) {
			g := startGate(t)
			srv := g.open(t, nil)
			stale := newRawPeer(t, g.url, "a", 1)
			claims, err := stale.nc.SubscribeSync("blitz.sim.direct.a")
			require.NoError(t, err)
			require.NoError(t, stale.nc.Flush())
			logger, logs := observedLogger()
			clock := fakeClock()
			n, err := New(testConfig(g.url, "a"), Options{Logger: logger, Clock: clock})
			require.NoError(t, err)
			result := make(chan error, 1)
			go func() { result <- n.Start(context.Background()) }()
			t.Cleanup(func() { stopNode(t, n) })
			_, err = claims.NextMsg(waitFor)
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(context.Background(), waitFor)
			defer cancel()
			require.NoError(t, clock.BlockUntilContext(ctx, 1))

			stale.nc.Close()
			g.stop(srv)
			require.Eventually(t, func() bool { return logs.FilterMessageSnippet("lost the connection").Len() > 0 }, waitFor, tick)
			clock.Advance(n.claimTimeout)
			require.NoError(t, clock.BlockUntilContext(ctx, 1), "it goes on waiting")
			require.Empty(t, result)
			if !tc.back {
				clock.Advance(n.cfg.StartTimeout)
				require.ErrorIs(t, <-result, tc.err)
				return
			}
			g.open(t, nil)
			require.Eventually(t, func() bool { return logs.FilterMessageSnippet("reconnected").Len() > 0 }, waitFor, tick)
			clock.Advance(n.claimTimeout)
			require.NoError(t, <-result)
		})
	}
}

// Two messages can tell an instance that its name is taken before it has stopped.
func TestAnInstanceStepsAsideOnce(t *testing.T) {
	srv := startServer(t, nil)
	logger, logs := observedLogger()
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{Logger: logger})
	a.stepAside()
	a.stepAside()
	<-a.Done()
	require.Equal(t, 1, logs.FilterMessageSnippet("same instance name").Len())
	require.Zero(t, logs.FilterMessageSnippet("could not announce leaving").Len())
}

// TestTwoRunningInstancesOfOneName covers two that met only after a network
// split: the one that started first stays, whoever notices the other.
func TestTwoRunningInstancesOfOneName(t *testing.T) {
	srv := startServer(t, nil)
	const direct = "blitz.sim.direct.a"

	t.Run("the later one gives way", func(t *testing.T) {
		logger, logs := observedLogger()
		b := startNode(t, testConfig(srv.ClientURL(), "b"), Options{})
		a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{Logger: logger})
		requireInstances(t, b, "a", "b")
		old := newRawPeer(t, srv.ClientURL(), "a", 1)

		// An older run that does not answer is dead, and changes nothing.
		old.heartbeat(0)
		require.Never(t, func() bool { return a.Err() != nil }, quiet, tick)

		old.serve(direct, func(*coordinationv1.Envelope) []byte {
			return old.encode(&coordinationv1.Envelope{Body: &coordinationv1.Envelope_Claimed{Claimed: &coordinationv1.Claimed{}}})
		})
		old.heartbeat(0)
		select {
		case <-a.Done():
		case <-time.After(waitFor):
			t.Fatal("still running")
		}
		require.ErrorIs(t, a.Err(), ErrDuplicateInstance)
		require.ErrorIs(t, a.Publish(context.Background(), "t", 0, text("x")), ErrDuplicateInstance)
		require.ErrorIs(t, a.SetState(context.Background(), "s", text("x")), ErrDuplicateInstance)
		require.Equal(t, 1, logs.FilterMessageSnippet("same instance name").Len())
		requireInstances(t, b, "b") // it says that it leaves
		old.heartbeat(0)
		requireInstances(t, b, "a", "b")
		require.Equal(t, uint64(1), member(b, "a").Incarnation)
		stopNode(t, a)
		require.ErrorIs(t, a.Err(), ErrDuplicateInstance, "Stop does not hide the reason")
	})

	t.Run("the earlier one stays", func(t *testing.T) {
		a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
		later := newRawPeer(t, srv.ClientURL(), "a", math.MaxUint64)
		answers, err := later.nc.SubscribeSync(direct)
		require.NoError(t, err)
		later.heartbeat(0)
		m, err := answers.NextMsg(waitFor)
		require.NoError(t, err)
		require.NotNil(t, wire(t, m).GetClaimed(), "it tells the other")
		// What a later run claims to be does not matter.
		later.send(direct, &coordinationv1.Envelope{Body: &coordinationv1.Envelope_Claimed{Claimed: &coordinationv1.Claimed{}}})
		later.leave()
		require.Never(t, func() bool { return a.Err() != nil }, quiet, tick)
		require.NoError(t, a.Publish(context.Background(), "t", 0, text("x")))
	})
}

// TestInstancesMeetAfterASplit joins two servers that each have an instance of
// one name.
func TestInstancesMeetAfterASplit(t *testing.T) {
	route := func(o *server.Options) {
		o.Cluster = server.ClusterOpts{Name: "c", Host: "127.0.0.1", Port: server.RANDOM_PORT}
	}
	one := startServer(t, route)
	g := startGate(t)
	alone := g.open(t, nil)
	earlier := startNode(t, testConfig(one.ClientURL(), "a"), Options{})
	later, err := New(testConfig(g.url, "a"), Options{})
	require.NoError(t, err)
	// Two nodes made within a millisecond can be numbered either way.
	later.incarnation = earlier.incarnation + 1
	require.NoError(t, later.Start(context.Background()))
	t.Cleanup(func() { stopNode(t, later) })

	g.stop(alone)
	g.open(t, func(o *server.Options) {
		route(o)
		o.Routes = server.RoutesFromStr("nats://" + one.ClusterAddr().String())
	})
	require.Eventually(t, func() bool { return errors.Is(later.Err(), ErrDuplicateInstance) }, waitFor, tick)
	<-later.Done()
	require.NoError(t, earlier.Err())
	require.NoError(t, earlier.Publish(context.Background(), "t", 0, text("x")))
}

// TestStaleConnectionHoldsTheNameUntilItTimesOut covers a crashed run whose
// connection the server has not noticed is dead.
func TestStaleConnectionHoldsTheNameUntilItTimesOut(t *testing.T) {
	srv := startServer(t, nil)
	stale := newRawPeer(t, srv.ClientURL(), "a", 1)
	claims, err := stale.nc.SubscribeSync("blitz.sim.direct.a")
	require.NoError(t, err)
	require.NoError(t, stale.nc.Flush())
	alone := srv.NumSubscriptions()
	start := func() (*Node, *clockwork.FakeClock, *observer.ObservedLogs, chan error) {
		logger, logs := observedLogger()
		clock := fakeClock()
		n, err := New(testConfig(srv.ClientURL(), "a"), Options{Logger: logger, Clock: clock})
		require.NoError(t, err)
		result := make(chan error, 1)
		go func() { result <- n.Start(context.Background()) }()
		t.Cleanup(func() { stopNode(t, n) })
		_, err = claims.NextMsg(waitFor)
		require.NoError(t, err)
		return n, clock, logs, result
	}
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()

	n, clock, logs, result := start()
	require.NoError(t, clock.BlockUntilContext(ctx, 1))
	clock.Advance(n.claimTimeout)
	_, err = claims.NextMsg(waitFor)
	require.NoError(t, err, "it asks again")
	require.NoError(t, clock.BlockUntilContext(ctx, 1))
	require.Empty(t, result)
	require.Equal(t, 1, logs.FilterMessageSnippet("does not answer").Len())
	clock.Advance(n.cfg.MemberTimeout)
	require.NoError(t, <-result)
	stopNode(t, n)
	require.Eventually(t, func() bool { return srv.NumSubscriptions() == alone }, waitFor, tick, "the server dropped the node")

	// The name is free as soon as the server drops the connection.
	n, clock, _, result = start()
	require.NoError(t, clock.BlockUntilContext(ctx, 1))
	before, dropped := srv.NumSubscriptions(), uint32(stale.nc.NumSubscriptions()) // #nosec G115 -- a few
	stale.nc.Close()
	// The server hears of it later, and until then nobody answers the next claim.
	require.Eventually(t, func() bool { return srv.NumSubscriptions() == before-dropped }, waitFor, tick)
	clock.Advance(n.claimTimeout)
	require.NoError(t, <-result)
}

func TestPayloadTooLarge(t *testing.T) {
	srv := startServer(t, func(o *server.Options) { o.MaxPayload = 1024 })
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	big := text(strings.Repeat("x", 1024))
	require.ErrorIs(t, a.SetState(context.Background(), "s", big), ErrPayloadTooLarge)
	require.Empty(t, member(a, "a").States, "a rejected state is not kept")
	require.ErrorIs(t, a.Publish(context.Background(), "t", 0, big), ErrPayloadTooLarge)
	require.NoError(t, a.SetState(context.Background(), "s", text("small")))
}

// TestTheLargestStateReachesALateJoiner sends a state as large as SetState takes. An
// instance that joins later gets it in another message than the others.
func TestTheLargestStateReachesALateJoiner(t *testing.T) {
	srv := startServer(t, func(o *server.Options) { o.MaxPayload = 1024 })
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	largest := ""
	for size := 1024; largest == ""; size-- {
		big := strings.Repeat("x", size)
		if err := a.SetState(context.Background(), "big", text(big)); err == nil {
			largest = big
		} else {
			require.ErrorIs(t, err, ErrPayloadTooLarge)
		}
	}
	require.Greater(t, len(largest), 900, "close to the limit of the server")
	require.NoError(t, a.SetState(context.Background(), "small", text("y")))
	b := startNode(t, testConfig(srv.ClientURL(), "b"), Options{})
	requireState(t, b, "a", map[string]string{"big": largest, "small": "y"})
}

// TestAFailedStartIsNotALostConnection keeps the log from naming another problem than the
// error does.
func TestAFailedStartIsNotALostConnection(t *testing.T) {
	srv := startServer(t, nil)
	startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	logger, logs := observedLogger()
	second, err := New(testConfig(srv.ClientURL(), "a"), Options{Logger: logger})
	require.NoError(t, err)
	require.ErrorIs(t, second.Start(context.Background()), ErrDuplicateInstance)
	require.Zero(t, logs.FilterMessageSnippet("lost the connection").Len())
}

func TestInvalidNamesAreRejected(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	for _, name := range []string{"", "a b", "a.*", ">", "a..b", ".a", "a\r\nX: y", strings.Repeat("x", 129)} {
		require.Error(t, a.SetState(context.Background(), name, text("")), "%q", name)
		require.Error(t, a.SetState(context.Background(), "s", Payload{Type: name}), "%q", name)
		require.Error(t, a.Publish(context.Background(), name, 0, text("")), "%q", name)
		require.Error(t, a.Publish(context.Background(), "t", 0, Payload{Type: name}), "%q", name)
		_, err := a.Subscribe(name, func(context.Context, Event) {})
		require.Error(t, err, "%q", name)
	}
	_, err := a.Subscribe("t", nil)
	require.Error(t, err)
}

func TestLifecycle(t *testing.T) {
	srv := startServer(t, nil)
	n, err := New(testConfig(srv.ClientURL(), "a"), Options{})
	require.NoError(t, err)
	require.ErrorIs(t, n.SetState(context.Background(), "s", text("")), ErrNotRunning)
	require.ErrorIs(t, n.Publish(context.Background(), "t", 0, text("")), ErrNotRunning)
	require.Equal(t, []string{"a"}, instances(n))

	// A host may cancel Start's context once Start returns.
	ctx, cancel := context.WithCancel(context.Background())
	require.NoError(t, n.Start(ctx))
	cancel()
	require.Error(t, n.Start(context.Background()), "started twice")
	require.NoError(t, n.SetState(context.Background(), "s", text("")))

	stopNode(t, n)
	stopNode(t, n)
	require.ErrorIs(t, n.SetState(context.Background(), "s", text("")), ErrNotRunning)
	_, err = n.Subscribe("t", func(context.Context, Event) {})
	require.ErrorIs(t, err, ErrNotRunning)
	require.Error(t, n.Start(context.Background()), "started after Stop")

	unused, err := New(testConfig(srv.ClientURL(), "b"), Options{})
	require.NoError(t, err)
	stopNode(t, unused)
	require.Error(t, unused.Start(context.Background()), "started after Stop")
}

// TestNothingIsPublishedOnceStopBegins pins what a caller that waits for Done relies on.
// Stop closes it first, and takes a moment to do the rest.
func TestNothingIsPublishedOnceStopBegins(t *testing.T) {
	srv := startServer(t, nil)
	n := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	n.cancel()
	<-n.Done()
	require.ErrorIs(t, n.SetState(context.Background(), "s", text("x")), ErrNotRunning)
	require.ErrorIs(t, n.Publish(context.Background(), "t", 0, text("x")), ErrNotRunning)
	require.ErrorIs(t, n.Offer(context.Background(), "doc", text("x")), ErrNotRunning)
}

func TestStopLeavesNoGoroutines(t *testing.T) {
	srv := startServer(t, nil)
	owned := func() string {
		buf := make([]byte, 1<<20)
		var out []string
		for g := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			if strings.Contains(g, "nats-io/nats.go.") || strings.Contains(g, "coordination.(*") {
				out = append(out, g)
			}
		}
		return strings.Join(out, "\n\n")
	}
	require.Eventually(t, func() bool { return owned() == "" }, waitFor, tick, "clean before the test")
	for i := range 3 {
		n, err := New(testConfig(srv.ClientURL(), fmt.Sprintf("n%d", i)), Options{})
		require.NoError(t, err)
		_, err = n.Subscribe("t", func(context.Context, Event) {})
		require.NoError(t, err)
		require.NoError(t, n.Start(context.Background()))
		require.NotEmpty(t, owned())
		stopNode(t, n)
	}
	// A failed Start cleans up as well.
	blocker := startNode(t, testConfig(srv.ClientURL(), "dup"), Options{})
	dup, err := New(testConfig(srv.ClientURL(), "dup"), Options{})
	require.NoError(t, err)
	_, err = dup.Subscribe("t", func(context.Context, Event) {})
	require.NoError(t, err)
	require.Error(t, dup.Start(context.Background()))
	stopNode(t, blocker)
	if !assert.Eventually(t, func() bool { return owned() == "" }, waitFor, tick) {
		t.Fatalf("goroutines left:\n%s", owned())
	}
}

func TestStopIsBoundedByItsContext(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	entered, release := make(chan struct{}), make(chan struct{})
	_, err := a.Subscribe("t", func(ctx context.Context, _ Event) {
		close(entered)
		<-ctx.Done() // Stop cancels the handler's context.
		<-release    // This one ignores it.
	})
	require.NoError(t, err)
	require.NoError(t, a.nc.Flush())
	newRawPeer(t, srv.ClientURL(), "b", 1).event("t", 1, "x")
	<-entered

	ctx, cancel := context.WithTimeout(context.Background(), quiet)
	defer cancel()
	require.ErrorIs(t, a.Stop(ctx), context.DeadlineExceeded)
	close(release)
}

// TestStopWithAServerThatHangs has a server that no longer answers, on a connection that
// is still there. It never confirms that the offer is withdrawn.
func TestStopWithAServerThatHangs(t *testing.T) {
	srv := startServer(t, nil)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	var hangs atomic.Bool
	go func() {
		client, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = client.Close() }()
		backend, err := net.Dial("tcp", srv.Addr().String())
		if err != nil {
			return
		}
		defer func() { _ = backend.Close() }()
		go func() { _, _ = io.Copy(backend, client) }()
		buf := make([]byte, 4096)
		for {
			count, err := backend.Read(buf)
			if err != nil {
				return
			}
			if !hangs.Load() {
				_, _ = client.Write(buf[:count])
			}
		}
	}()
	a := startNode(t, testConfig("nats://"+l.Addr().String(), "a"), Options{})
	require.NoError(t, a.Offer(context.Background(), "doc", text("x")))
	hangs.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), quiet)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = a.Stop(ctx) // An error or not, depending on what ends first.
	}()
	select {
	case <-done:
	case <-time.After(flushTimeout / 2):
		t.Fatal("Stop waits longer than its context")
	}
}

func TestStartWithoutAServer(t *testing.T) {
	g := startGate(t)

	t.Run("gives up after the start timeout", func(t *testing.T) {
		cfg := testConfig(g.url, "a")
		cfg.StartTimeout = 300 * time.Millisecond
		n, err := New(cfg, Options{})
		require.NoError(t, err)
		require.ErrorContains(t, n.Start(context.Background()), "connect to NATS")
		require.NoError(t, n.Stop(context.Background()))
	})
	t.Run("stops waiting when its context ends", func(t *testing.T) {
		logger, logs := observedLogger()
		n, err := New(testConfig(g.url, "a"), Options{Logger: logger})
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- n.Start(ctx) }()
		require.Eventually(t, func() bool { return logs.FilterMessageSnippet("waiting for").Len() == 1 }, waitFor, tick)
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	})
	t.Run("tells that its context ran out of time", func(t *testing.T) {
		n, err := New(testConfig(g.url, "a"), Options{})
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), quiet)
		defer cancel()
		require.ErrorIs(t, n.Start(ctx), context.DeadlineExceeded)
	})
	t.Run("stops waiting on Stop", func(t *testing.T) {
		logger, logs := observedLogger()
		n, err := New(testConfig(g.url, "a"), Options{Logger: logger})
		require.NoError(t, err)
		done := make(chan error, 1)
		go func() { done <- n.Start(context.Background()) }()
		require.Eventually(t, func() bool { return logs.FilterMessageSnippet("waiting for").Len() == 1 }, waitFor, tick)
		stopNode(t, n)
		require.Error(t, <-done)
	})
	t.Run("waits for a server that comes up late", func(t *testing.T) {
		logger, logs := observedLogger()
		n, err := New(testConfig(g.url, "a"), Options{Logger: logger})
		require.NoError(t, err)
		done := make(chan error, 1)
		go func() { done <- n.Start(context.Background()) }()
		require.Eventually(t, func() bool { return logs.FilterMessageSnippet("waiting for").Len() == 1 }, waitFor, tick)
		g.open(t, nil)
		require.NoError(t, <-done)
		stopNode(t, n)
	})
}

// A Subscribe that found the node alive starts its handler although Start has failed
// meanwhile. Start must not wait for the handlers before that.
func TestAFailedStartWaitsForASubscribeInProgress(t *testing.T) {
	n, err := New(testConfig("nats://127.0.0.1:1", "a"), Options{})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	n.mu.Lock() // as Subscribe does before it looks whether the node has ended
	var returned atomic.Bool
	done := make(chan error, 1)
	go func() {
		err := n.Start(ctx)
		returned.Store(true)
		done <- err
	}()
	<-n.Done()
	assert.Never(t, returned.Load, quiet, tick)
	release := make(chan struct{})
	n.handlers.Go(func() { <-release })
	n.mu.Unlock()
	assert.Never(t, returned.Load, quiet, tick, "the handler still runs")
	close(release)
	require.ErrorIs(t, <-done, context.Canceled)
}

// TestDerivedStateIgnoresArrivalOrder feeds two instances the same facts in
// opposite orders and expects the same view and the same event order.
func TestDerivedStateIgnoresArrivalOrder(t *testing.T) {
	type view struct {
		members []Member
		events  []Event
	}
	observe := func(reverse bool) view {
		srv := startServer(t, nil)
		events := make(chan Event, 100)
		z, err := New(testConfig(srv.ClientURL(), "z"), Options{Clock: fakeClock()})
		require.NoError(t, err)
		for _, topic := range []string{"t1", "t2"} {
			_, err = z.Subscribe(topic, func(_ context.Context, e Event) { events <- e })
			require.NoError(t, err)
		}
		require.NoError(t, z.Start(context.Background()))
		defer stopNode(t, z)

		names := []string{"a", "b", "c", "d"}
		if reverse {
			slices.Reverse(names)
		}
		for _, name := range names {
			n := startNode(t, testConfig(srv.ClientURL(), name), Options{Clock: fakeClock()})
			states := []string{"p", "q", "r"}
			if reverse {
				slices.Reverse(states)
			}
			for _, s := range states {
				require.NoError(t, n.SetState(context.Background(), s, text(name+s)))
			}
			for tick := range uint64(3) {
				require.NoError(t, n.Publish(context.Background(), "t1", tick, text(name)))
				require.NoError(t, n.Publish(context.Background(), "t2", tick, text(name)))
			}
		}
		v := view{}
		for range 4 * 3 * 2 {
			v.events = append(v.events, <-events)
		}
		slices.SortFunc(v.events, CompareEvents)
		for _, name := range names {
			requireState(t, z, name, map[string]string{"p": name + "p", "q": name + "q", "r": name + "r"})
		}
		v.members = z.Snapshot()
		for i := range v.members {
			require.NotZero(t, v.members[i].Incarnation)
			v.members[i].Incarnation = 0 // documented as differing between runs
		}
		return v
	}
	require.Equal(t, observe(false), observe(true))
}

func TestCompareEvents(t *testing.T) {
	sorted := []Event{
		{Tick: 1, Topic: "z", Instance: "z", Sequence: 9},
		{Tick: 2, Topic: "a", Instance: "z", Sequence: 9},
		{Tick: 2, Topic: "b", Instance: "a", Sequence: 9},
		{Tick: 2, Topic: "b", Instance: "b", Sequence: 1},
		{Tick: 2, Topic: "b", Instance: "b", Sequence: 2},
	}
	got := slices.Clone(sorted)
	slices.Reverse(got)
	slices.SortFunc(got, CompareEvents)
	require.Equal(t, sorted, got)
	require.Zero(t, CompareEvents(sorted[0], sorted[0]))
}

type failingMeterProvider struct{ metric.MeterProvider }

func (failingMeterProvider) Meter(string, ...metric.MeterOption) metric.Meter {
	return failingMeter{metricnoop.NewMeterProvider().Meter("test")}
}

type failingMeter struct{ metric.Meter }

func (failingMeter) Int64Counter(string, ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return nil, errors.New("instrument error")
}

func TestNewReportsProblems(t *testing.T) {
	_, err := New(Config{}, Options{})
	require.ErrorContains(t, err, "at least one server")
	_, err = New(testConfig("nats://127.0.0.1:4222", "a"), Options{MeterProvider: failingMeterProvider{}})
	require.ErrorContains(t, err, "metrics")
}

// metricValue sums the points of a metric that carry attr as a value, or all
// of them for an empty attr.
func metricValue(t *testing.T, reader *sdkmetric.ManualReader, name, attr string) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	var sum int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			var points []metricdata.DataPoint[int64]
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				points = d.DataPoints
			case metricdata.Gauge[int64]:
				points = d.DataPoints
			}
			for _, p := range points {
				match := attr == ""
				for _, kv := range p.Attributes.ToSlice() {
					match = match || kv.Value.AsString() == attr
				}
				if match {
					sum += p.Value
				}
			}
		}
	}
	return sum
}

// TestHeartbeatsThatArrivedCountAfterAStall gives the run loop a due tick and a
// waiting heartbeat at once, as after a suspended laptop. The order in which a
// select takes them is random, so try it often.
func TestHeartbeatsThatArrivedCountAfterAStall(t *testing.T) {
	for range 30 {
		clock := fakeClock()
		cfg := testConfig("nats://unused", "a")
		logger, logs := observedLogger()
		n, err := New(cfg, Options{Clock: clock, Logger: logger})
		require.NoError(t, err)
		n.peers["b"] = &peer{incarnation: 1, lastSeen: clock.Now(), states: map[string]heldState{}}
		ticker := clock.NewTicker(cfg.HeartbeatInterval)
		clock.Advance(cfg.MemberTimeout)
		m, err := envelope{kind: kindHeartbeat, instance: "b", incarnation: 1}.encode("blitz.sim.member")
		require.NoError(t, err)
		n.inbound <- m
		go n.run(ticker)
		require.Eventually(t, func() bool { return len(n.inbound) == 0 && len(ticker.Chan()) == 0 }, waitFor, tick)
		n.cancel()
		<-n.loopDone
		require.Zero(t, logs.FilterMessageSnippet("timed out").Len())
	}
}

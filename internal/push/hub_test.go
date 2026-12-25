package push

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/generator/json"
	"github.com/observiq/blitz/internal/counttest"
)

var errBroken = errors.New("broken pipe")

// client reads one connection, as the handler of an adapter does.
type client struct {
	conn   *Conn
	leave  context.CancelFunc
	served chan error // the result of Serve

	mu    sync.Mutex
	got   []string
	fault error         // what the next write returns
	stuck chan struct{} // if set, a write waits until it closes
}

// connect starts a client. synctest.Test fails if its goroutine never ends.
func connect(t *testing.T, h *Hub, id string) *client {
	t.Helper()
	conn, err := h.Connect(id)
	require.NoError(t, err)
	return serve(conn)
}

func serve(conn *Conn) *client {
	ctx, cancel := context.WithCancel(context.Background())
	cl := &client{conn: conn, leave: cancel, served: make(chan error, 1)}
	go func() { cl.served <- conn.Serve(ctx, cl.write) }()
	synctest.Wait()
	return cl
}

func (cl *client) write(d *Delivery) error {
	cl.mu.Lock()
	stuck := cl.stuck
	cl.mu.Unlock()
	if stuck != nil {
		<-stuck
	}
	cl.mu.Lock()
	defer cl.mu.Unlock()
	if cl.fault != nil {
		return cl.fault
	}
	cl.got = append(cl.got, d.Message.Log.Message)
	return nil
}

func (cl *client) records() []string {
	cl.mu.Lock()
	defer cl.mu.Unlock()
	return slices.Clone(cl.got)
}

// block makes the client stop reading, until the returned function is called.
func (cl *client) block() (resume func()) {
	cl.mu.Lock()
	defer cl.mu.Unlock()
	stuck := make(chan struct{})
	cl.stuck = stuck
	return func() {
		cl.mu.Lock()
		cl.stuck = nil
		cl.mu.Unlock()
		close(stuck)
	}
}

func (cl *client) fail(err error) {
	cl.mu.Lock()
	defer cl.mu.Unlock()
	cl.fault = err
}

func logs(messages ...string) []embed.LogRecord {
	var records []embed.LogRecord
	for _, m := range messages {
		records = append(records, embed.LogRecord{Message: m})
	}
	return records
}

func stop(t *testing.T, h *Hub) {
	t.Helper()
	require.NoError(t, h.Stop(context.Background()))
	require.Zero(t, h.registry.Len())
}

// inBackground runs a call that is expected to wait.
func inBackground(call func() error) (result chan error) {
	result = make(chan error, 1)
	go func() { result <- call() }()
	synctest.Wait()
	return result
}

func requireWaiting(t *testing.T, result chan error) {
	t.Helper()
	select {
	case err := <-result:
		t.Fatalf("it did not wait, and returned %v", err)
	default:
	}
}

// requireCounted settles the generator's part, as it does after a write, and checks
// what became of the record.
func requireCounted(t *testing.T, p count.Permit, delivered bool) {
	t.Helper()
	p.Commit()
	synctest.Wait()
	require.True(t, closed(p.Settled()), "nobody settled the record")
	require.Equal(t, delivered, p.Delivered())
}

func TestABatchReachesEveryConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		a, b, c := connect(t, h, "a"), connect(t, h, "b"), connect(t, h, "c")
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("1", "2", "3")))
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("4")))
		synctest.Wait()
		for _, cl := range []*client{a, b, c} {
			require.Equal(t, []string{"1", "2", "3", "4"}, cl.records())
		}
		stop(t, h)
	})
}

// TestEverySignalIsPublished pins that the hub takes the batches of every generator,
// and that the caller may use its slice again.
func TestEverySignalIsPublished(t *testing.T) {
	var _ interface {
		embed.LogConsumer
		embed.MetricConsumer
		embed.TraceConsumer
		embed.FlowConsumer
	} = (*Hub)(nil)

	log, metric := embed.LogRecord{Message: "m"}, embed.MetricPoint{Name: "cpu"}
	span, flow := embed.Span{Name: "GET"}, embed.FlowRecord{Packets: 7}
	for name, tc := range map[string]struct {
		publish func(context.Context, *Hub) error
		want    Message
	}{
		"logs": {func(ctx context.Context, h *Hub) error {
			batch := []embed.LogRecord{log}
			defer clear(batch)
			return h.ConsumeLogs(ctx, batch)
		}, Message{Log: &log}},
		"metrics": {func(ctx context.Context, h *Hub) error {
			batch := []embed.MetricPoint{metric}
			defer clear(batch)
			return h.ConsumeMetrics(ctx, batch)
		}, Message{Metric: &metric}},
		"traces": {func(ctx context.Context, h *Hub) error {
			batch := []embed.Span{span}
			defer clear(batch)
			return h.ConsumeTraces(ctx, batch)
		}, Message{Span: &span}},
		"flows": {func(ctx context.Context, h *Hub) error {
			batch := []embed.FlowRecord{flow}
			defer clear(batch)
			return h.ConsumeFlows(ctx, batch)
		}, Message{Flow: &flow}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := NewHub(HubOptions{})
				conn, err := h.Connect("a")
				require.NoError(t, err)
				var got []*Message
				go func() {
					_ = conn.Serve(context.Background(), func(d *Delivery) error {
						got = append(got, d.Message)
						return nil
					})
				}()
				synctest.Wait()
				require.NoError(t, tc.publish(t.Context(), h))
				synctest.Wait()
				require.Equal(t, []*Message{&tc.want}, got)
				stop(t, h)
			})
		})
	}
}

// TestWithoutAConnectionRecordsGoNowhere is an endless run that nobody listens to.
func TestWithoutAConnectionRecordsGoNowhere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		conn, err := h.Connect("a")
		require.NoError(t, err)
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("before")), "nobody has finished a handshake")
		cl := serve(conn)
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("after")))
		synctest.Wait()
		require.Equal(t, []string{"after"}, cl.records())
		stop(t, h)
	})
}

func TestACountedRecordWaitsForTheFirstConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		ctx, p := counttest.Held(t)
		result := inBackground(func() error { return h.ConsumeLogs(ctx, logs("1")) })
		requireWaiting(t, result)
		conn, err := h.Connect("a")
		require.NoError(t, err)
		synctest.Wait()
		requireWaiting(t, result) // The handshake is not over.
		cl := serve(conn)
		require.NoError(t, <-result)
		requireCounted(t, p, true)
		require.Equal(t, []string{"1"}, cl.records())
		stop(t, h)
	})
}

func TestConnectedTellsWhetherAClientIsThere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		here, changed := h.Connected()
		require.False(t, here)
		require.False(t, closed(changed))
		conn, err := h.Connect("a")
		require.NoError(t, err)
		require.True(t, closed(changed))
		here, changed = h.Connected()
		require.False(t, here, "nobody serves it yet, so it gets no records")
		cl := serve(conn)
		require.True(t, closed(changed))
		here, changed = h.Connected()
		require.True(t, here)
		cl.leave()
		<-cl.served
		conn.Close()
		require.True(t, closed(changed))
		here, _ = h.Connected()
		require.False(t, here)
		stop(t, h)
	})
}

func TestTheWaitForAConnectionEnds(t *testing.T) {
	for name, tc := range map[string]struct {
		end  func(context.CancelFunc, *Hub)
		want error
	}{
		"with the write":   {func(cancel context.CancelFunc, _ *Hub) { cancel() }, context.Canceled},
		"when Blitz stops": {func(_ context.CancelFunc, h *Hub) { _ = h.Stop(context.Background()) }, ErrHubStopped},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := NewHub(HubOptions{})
				held, _ := counttest.Held(t)
				ctx, cancel := context.WithCancel(held)
				defer cancel()
				result := inBackground(func() error { return h.ConsumeLogs(ctx, logs("1")) })
				requireWaiting(t, result)
				tc.end(cancel, h)
				require.ErrorIs(t, <-result, tc.want)
			})
		})
	}
}

// TestASlowClientMakesThePublisherWaitButNotTheOthers has the slow client first in
// the order.
func TestASlowClientMakesThePublisherWaitButNotTheOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		slow, fast := connect(t, h, "slow"), connect(t, h, "fast")
		resume := slow.block()
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("1")), "the slow client has it in its hands")
		result := inBackground(func() error { return h.ConsumeLogs(t.Context(), logs("2")) })
		requireWaiting(t, result)
		require.Equal(t, []string{"1", "2"}, fast.records())
		time.Sleep(time.Hour) // On the clock of synctest.
		requireWaiting(t, result)

		resume()
		require.NoError(t, <-result)
		synctest.Wait()
		require.Equal(t, []string{"1", "2"}, slow.records())
		stop(t, h)
	})
}

// TestARecordCountsOnceEveryConnectionHasWrittenIt pins that being handed over is
// not enough.
func TestARecordCountsOnceEveryConnectionHasWrittenIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		connect(t, h, "fast")
		resume := connect(t, h, "slow").block()
		ctx, p := counttest.Held(t)
		require.NoError(t, h.ConsumeLogs(ctx, logs("1")))
		p.Commit()
		synctest.Wait()
		require.False(t, closed(p.Settled()), "one client has not got it yet")
		resume()
		requireCounted(t, p, true)
		stop(t, h)
	})
}

// TestTheWriteEndsWhileAClientIsSlow pins what is left of a record when the generator
// gives up on it.
func TestTheWriteEndsWhileAClientIsSlow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		slow := connect(t, h, "slow")
		resume := slow.block()
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("1")))
		write := func(message string) (count.Permit, error) {
			held, p := counttest.Held(t)
			ctx, cancel := context.WithTimeout(held, 5*time.Second)
			defer cancel()
			return p, h.ConsumeLogs(ctx, logs(message))
		}

		p, err := write("2")
		require.ErrorIs(t, err, context.DeadlineExceeded, "nobody has it")
		requireCounted(t, p, false)

		fast := connect(t, h, "fast")
		p, err = write("3")
		require.NoError(t, err, "one client has it")
		requireCounted(t, p, false)
		require.Equal(t, []string{"3"}, fast.records())

		require.Equal(t, StateActive, slow.conn.State(), "a slow client stays connected")
		resume()
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("4")))
		synctest.Wait()
		require.Equal(t, []string{"1", "4"}, slow.records())
		stop(t, h)
	})
}

// TestTheRestOfABatchFailsOnceTheWriteIsOver pins that the error tells of records
// that reached nobody, even when others of the batch did.
func TestTheRestOfABatchFailsOnceTheWriteIsOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		slow := connect(t, h, "slow")
		resume := slow.block()
		held, p := counttest.Held(t)
		ctx, cancel := context.WithTimeout(held, 5*time.Second)
		defer cancel()
		require.ErrorIs(t, h.ConsumeLogs(ctx, logs("1", "2", "3")), context.DeadlineExceeded)
		resume()
		requireCounted(t, p, false)
		require.Equal(t, []string{"1"}, slow.records())
		stop(t, h)
	})
}

// TestAConnectionLeavesWhileThePublisherWaitsForIt ends it in each way there is, with
// one record in its hands and another waiting.
func TestAConnectionLeavesWhileThePublisherWaitsForIt(t *testing.T) {
	for name, tc := range map[string]struct {
		end           func(*Hub, *client)
		first, second bool // delivered
	}{
		"removed": {func(h *Hub, _ *client) { h.registry.Remove("slow") }, true, false},
		"closed":  {func(_ *Hub, cl *client) { cl.conn.Close() }, true, false},
		"drained": {func(_ *Hub, cl *client) { cl.conn.Drain() }, true, true},
		"broken":  {func(_ *Hub, cl *client) { cl.fail(errBroken) }, false, false},
		"left":    {func(_ *Hub, cl *client) { cl.leave() }, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := NewHub(HubOptions{})
				slow, fast := connect(t, h, "slow"), connect(t, h, "fast")
				resume := slow.block()
				first, second := permit(t), permit(t)
				require.NoError(t, h.ConsumeLogs(first.ctx, logs("1")))
				result := inBackground(func() error { return h.ConsumeLogs(second.ctx, logs("2")) })
				requireWaiting(t, result)

				tc.end(h, slow)
				if name == "removed" || name == "closed" {
					require.NoError(t, <-result, "the publisher does not wait for the write to return")
					resume()
				} else {
					resume()
					require.NoError(t, <-result, "the other client has it")
				}
				synctest.Wait()
				require.Equal(t, StateClosed, slow.conn.State())
				requireCounted(t, first.p, tc.first)
				requireCounted(t, second.p, tc.second)
				require.Equal(t, []string{"1", "2"}, fast.records())
				require.Equal(t, []*Conn{fast.conn}, h.registry.Active())
				stop(t, h)
			})
		})
	}
}

type held struct {
	ctx context.Context
	p   count.Permit
}

func permit(t *testing.T) held {
	t.Helper()
	ctx, p := counttest.Held(t)
	return held{ctx, p}
}

// TestServeReturnsWhy pins the result for the adapter, and that the connection is
// over in any case.
func TestServeReturnsWhy(t *testing.T) {
	for name, tc := range map[string]struct {
		end  func(*Hub, *client)
		want error
	}{
		"client left":  {func(_ *Hub, cl *client) { cl.leave() }, context.Canceled},
		"closed":       {func(_ *Hub, cl *client) { cl.conn.Close() }, ErrConnClosed},
		"drained":      {func(_ *Hub, cl *client) { cl.conn.Drain() }, nil},
		"write failed": {func(h *Hub, cl *client) { cl.fail(errBroken); _ = h.ConsumeLogs(context.Background(), logs("1")) }, errBroken},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := NewHub(HubOptions{})
				cl := connect(t, h, "a")
				tc.end(h, cl)
				require.ErrorIs(t, <-cl.served, tc.want)
				require.Equal(t, StateClosed, cl.conn.State())
				require.Zero(t, h.registry.Len())
			})
		})
	}
}

func TestAConnectionHasOneReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		cl := connect(t, h, "a")
		require.ErrorIs(t, cl.conn.Serve(t.Context(), cl.write), ErrServed)
		require.Equal(t, StateActive, cl.conn.State(), "the first reader goes on")
		stop(t, h)
	})
}

// TestAConnectionThatEndedCannotBeServed is a client that leaves in the handshake.
func TestAConnectionThatEndedCannotBeServed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		conn, err := h.Connect("a")
		require.NoError(t, err)
		conn.Close()
		require.ErrorIs(t, conn.Serve(t.Context(), nil), ErrConnClosed)
	})
}

// TestAPanicInAWriteLosesNoPermit is what net/http makes of http.ErrAbortHandler: the
// handler is gone and Blitz goes on.
func TestAPanicInAWriteLosesNoPermit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		conn, err := h.Connect("a")
		require.NoError(t, err)
		go func() {
			defer func() { _ = recover() }()
			_ = conn.Serve(context.Background(), func(*Delivery) error { panic("abort") })
		}()
		synctest.Wait()
		ctx, p := counttest.Held(t)
		require.NoError(t, h.ConsumeLogs(ctx, logs("1")))
		requireCounted(t, p, false)
		require.Equal(t, StateClosed, conn.State())
	})
}

func TestStopLetsClientsFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		slow := connect(t, h, "slow")
		resume := slow.block()
		ctx, p := counttest.Held(t)
		require.NoError(t, h.ConsumeLogs(ctx, logs("1")))
		result := inBackground(func() error { return h.Stop(context.Background()) })
		requireWaiting(t, result)
		require.Equal(t, StateDraining, slow.conn.State())

		require.ErrorIs(t, h.ConsumeLogs(t.Context(), logs("2")), ErrHubStopped)
		_, err := h.Connect("late")
		require.ErrorIs(t, err, ErrHubStopped)

		resume()
		require.NoError(t, <-result)
		require.NoError(t, <-slow.served)
		requireCounted(t, p, true)
		require.Equal(t, []string{"1"}, slow.records())
		require.NoError(t, h.Stop(t.Context()), "a second stop has nothing to do")
	})
}

// TestConnectWhileTheHubStops covers a client that comes in shortly before Stop: the hub
// has not been told to stop yet when Connect looks, and the registry is closed when
// Connect gets there.
func TestConnectWhileTheHubStops(t *testing.T) {
	h := NewHub(HubOptions{})
	stop := func(*Conn) { require.NoError(t, h.Stop(t.Context())) } // An option runs in between.
	_, err := h.Connect("late", stop)
	require.ErrorIs(t, err, ErrHubStopped)

	h = NewHub(HubOptions{})
	_, err = h.Connect("")
	require.ErrorIs(t, err, ErrNoID, "any other error stays as it is")
}

// TestStopGivesUpOnAStuckClient pins how long that takes: half of the time there is,
// so that the adapter has the rest.
func TestStopGivesUpOnAStuckClient(t *testing.T) {
	for name, tc := range map[string]struct{ limit, want time.Duration }{
		"with a deadline":    {30 * time.Second, 15 * time.Second},
		"without a deadline": {0, stopTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := NewHub(HubOptions{})
				stuck := connect(t, h, "stuck")
				resume := stuck.block()
				require.NoError(t, h.ConsumeLogs(t.Context(), logs("1")))
				_, err := h.Connect("in its handshake")
				require.NoError(t, err)
				ctx := context.Background()
				if tc.limit > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.limit)
					defer cancel()
				}
				waiting := permit(t)
				result := inBackground(func() error { return h.ConsumeLogs(waiting.ctx, logs("2")) })
				requireWaiting(t, result)
				began := time.Now()
				require.ErrorContains(t, h.Stop(ctx), "1 push connection")
				require.Equal(t, tc.want, time.Since(began))
				require.ErrorIs(t, <-result, ErrConnClosed)
				requireCounted(t, waiting.p, false)
				require.True(t, closed(stuck.conn.Done()), "the adapter needs this to free the write")
				require.Zero(t, h.registry.Len())
				resume()
			})
		})
	}
}

// TestNoRecordSlipsInAtTheEnd races a record against the end of its connection. It is
// refused, or the connection settles it. There is no reader, so nothing else would.
func TestNoRecordSlipsInAtTheEnd(t *testing.T) {
	r := NewRegistry(Hooks{})
	for i := range 2000 {
		c := active(t, r, "a")
		settled := make(chan struct{})
		d := &Delivery{sent: func(error) { close(settled) }}
		var refused error
		var race sync.WaitGroup
		race.Go(func() { refused = c.put(d) })
		race.Go(func() { c.Close() })
		race.Wait()
		require.NotEqual(t, refused != nil, closed(settled), "round %d", i)
	}
}

// TestCloseIsNotTakenForADrain pins that an adapter can tell the two apart.
func TestCloseIsNotTakenForADrain(t *testing.T) {
	r := NewRegistry(Hooks{})
	for i := range 2000 {
		c := active(t, r, "a")
		result := make(chan error, 1)
		go func() { result <- c.Serve(context.Background(), nil) }()
		c.Close()
		require.ErrorIs(t, <-result, ErrConnClosed, "round %d", i)
	}
}

// TestClientsComeAndGoWhileRecordsFlow is the whole life of a hub under load. At its
// end each record is settled and, or synctest would fail, no goroutine is left.
func TestClientsComeAndGoWhileRecordsFlow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		steady := connect(t, h, "steady")
		const publishers, records, visitors, visits = 4, 200, 8, 30
		var run sync.WaitGroup
		permits := make([][]count.Permit, publishers)
		for p := range publishers {
			run.Go(func() {
				for i := range records {
					h := h
					ctx, permit := counttest.Held(t)
					if err := h.ConsumeLogs(ctx, logs(fmt.Sprintf("%d-%03d", p, i))); err != nil {
						t.Error(err)
					}
					permit.Commit()
					permits[p] = append(permits[p], permit)
				}
			})
		}
		for v := range visitors {
			run.Go(func() {
				for i := range visits {
					conn, err := h.Connect(fmt.Sprintf("%d-%d", v, i))
					if err != nil {
						t.Error(err)
						return
					}
					left := i % 5
					_ = conn.Serve(context.Background(), func(*Delivery) error {
						if left--; left < 0 {
							switch i % 3 {
							case 0:
								return errBroken
							case 1:
								conn.Close()
							case 2:
								go conn.Drain()
							}
						}
						return nil
					})
				}
			})
		}
		// The visitors that wait for a record after the last one are sent home.
		published := make(chan struct{})
		go func() { run.Wait(); close(published) }()
		for !closed(published) {
			synctest.Wait()
			for _, c := range h.registry.Active() {
				if c != steady.conn {
					c.Close()
				}
			}
		}
		stop(t, h)
		require.NoError(t, <-steady.served)
		for p := range publishers {
			for _, permit := range permits[p] {
				require.True(t, closed(permit.Settled()), "nobody settled a record")
			}
			var own []string
			for _, m := range steady.records() {
				if m[0] == byte('0'+p) {
					own = append(own, m)
				}
			}
			require.Len(t, own, records, "the steady client has each one")
			require.True(t, slices.IsSorted(own), "in the order of its publisher")
		}
	})
}

// TestAGeneratorDeliversItsCount runs a real generator into the hub, with a client
// that is late and one that leaves early.
func TestAGeneratorDeliversItsCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		gen, err := json.New(zap.NewNop(), 3, 10*time.Millisecond, "", h, embed.NopTelemetry())
		require.NoError(t, err)
		tracker := count.NewTracker(50)
		gen.SetCountTracker(tracker)
		require.NoError(t, gen.Start(t.Context()))
		time.Sleep(3 * time.Second) // On the clock of synctest.
		require.Zero(t, tracker.Emitted())

		early := connect(t, h, "early")
		time.Sleep(100 * time.Millisecond)
		late := connect(t, h, "late")
		time.Sleep(50 * time.Millisecond)
		early.leave()
		<-tracker.Done()
		require.NoError(t, gen.Stop(t.Context()))
		stop(t, h)
		require.Equal(t, int64(50), tracker.Emitted())
		require.NotEmpty(t, early.records())
		require.NotEmpty(t, late.records())
		require.GreaterOrEqual(t, len(early.records())+len(late.records()), 50)
	})
}

package push

import (
	"context"
	"fmt"
	"net"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/counttest"
)

func connectWith(t *testing.T, h *Hub, id string, policy Policy) *client {
	t.Helper()
	conn, err := h.Connect(id, WithPolicy(policy))
	require.NoError(t, err)
	return serve(conn)
}

func numbers(from, to int) (all []string) {
	for i := from; i <= to; i++ {
		all = append(all, fmt.Sprint(i))
	}
	return all
}

// TestPoliciesWithASlowAndAFastClient publishes ten records while one client is stuck
// with the first in its hands. The other one reads, and has a policy of its own.
func TestPoliciesWithASlowAndAFastClient(t *testing.T) {
	for name, tc := range map[string]struct {
		policy Policy
		// waitsAt is the record at which the publisher has to wait, 0 for never.
		waitsAt int
		slow    []string // what the slow client gets in the end
	}{
		"block":             {Block(), 2, numbers(1, 10)},
		"zero value":        {Policy{}, 2, numbers(1, 10)},
		"buffer of 3":       {Buffer(3), 5, numbers(1, 10)},
		"buffer of 9":       {Buffer(9), 0, numbers(1, 10)},
		"drop beyond 3":     {Drop(3), 0, numbers(1, 4)},
		"drop beyond 1":     {Drop(1), 0, numbers(1, 2)},
		"retain the last 3": {Retain(3), 0, []string{"1", "8", "9", "10"}},
		"retain the last 1": {Retain(1), 0, []string{"1", "10"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := NewHub(HubOptions{})
				slow, fast := connectWith(t, h, "slow", tc.policy), connectWith(t, h, "fast", Block())
				resume := slow.block()
				require.NoError(t, h.ConsumeLogs(t.Context(), logs("1")))
				synctest.Wait()
				published := 1
				done := inBackground(func() error {
					for _, m := range numbers(2, 10) {
						if err := h.ConsumeLogs(context.Background(), logs(m)); err != nil {
							return err
						}
						published++
					}
					return nil
				})
				time.Sleep(time.Hour) // On the clock of synctest.
				synctest.Wait()
				if tc.waitsAt == 0 {
					require.Equal(t, 10, published)
				} else {
					require.Equal(t, tc.waitsAt-1, published)
					requireWaiting(t, done)
					require.Equal(t, numbers(1, tc.waitsAt), fast.records(), "the fast client has what the slow one waits for")
				}
				resume()
				require.NoError(t, <-done)
				synctest.Wait()
				require.Equal(t, tc.slow, slow.records())
				require.Equal(t, numbers(1, 10), fast.records())
				stop(t, h)
			})
		})
	}
}

// TestAStuckSSEClientIsDisconnected has a client that stops reading. After five seconds its
// connection is over, and everyone else goes on.
func TestAStuckSSEClientIsDisconnected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader := sdkmetric.NewManualReader()
		h := NewHub(HubOptions{OutputType: "test", Telemetry: embed.TelemetrySettings{
			MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
		}})
		slow, fast := connectWith(t, h, "slow", SSE()), connectWith(t, h, "fast", SSE())
		resume := slow.block()
		first := publishCounted(t, h, "1")
		begin := time.Now()
		second := publishCounted(t, h, "2")
		require.Equal(t, 5*time.Second, time.Since(begin), "the generator waits that long, and no longer")
		require.Equal(t, StateClosed, slow.conn.State())
		require.Equal(t, map[string]int64{"test logs timeout": 1}, dropped(t, reader))
		requireCounted(t, second, false)
		require.Equal(t, numbers(1, 2), fast.records())

		third := publishCounted(t, h, "3")
		require.Equal(t, 5*time.Second, time.Since(begin), "nobody waits for it again")
		requireCounted(t, third, true)

		slow.fail(net.ErrClosed) // As the write of an adapter does once Done is closed.
		resume()
		err := <-slow.served
		require.ErrorIs(t, err, ErrStuck)
		require.ErrorIs(t, err, net.ErrClosed)
		requireCounted(t, first, false)
		require.Empty(t, slow.records())

		again := connectWith(t, h, "slow", SSE())
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("4")))
		synctest.Wait()
		require.Equal(t, []string{"4"}, again.records(), "a client that comes back is a new connection")
		require.Equal(t, numbers(1, 4), fast.records())
		stop(t, h)
	})
}

// TestAStuckSSEClientIsTheOnlyOne pins the error for the generator, and that the time counts
// also while no record waits.
func TestAStuckSSEClientIsTheOnlyOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		cl := connectWith(t, h, "a", SSE())
		resume := cl.block()
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("1")))
		time.Sleep(3 * time.Second)
		err := h.ConsumeLogs(t.Context(), logs("2"))
		require.ErrorIs(t, err, ErrStuck)
		require.ErrorIs(t, err, context.DeadlineExceeded, "as when the write itself has ended")
		resume() // The write comes through after all, but too late.
		require.ErrorIs(t, <-cl.served, ErrStuck)

		cl = connectWith(t, h, "a", SSE())
		resume = cl.block()
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("3")))
		time.Sleep(5 * time.Second)
		synctest.Wait()
		require.Equal(t, StateClosed, cl.conn.State())
		resume()
		stop(t, h)
	})
}

// TestAStuckSSEClientDuringTheStop pins that the stop tells of a client that missed its last
// records, also when it still had time to wait for it.
func TestAStuckSSEClientDuringTheStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		cl := connectWith(t, h, "a", SSE())
		resume := cl.block()
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("1")))
		begin := time.Now()
		require.EqualError(t, h.Stop(t.Context()), "1 push connections did not take their last records in time")
		require.Equal(t, 5*time.Second, time.Since(begin))
		resume()
		<-cl.served
	})
}

// TestASlowSSEClientStays pins that a client is not stuck as long as it takes something, and
// that the other policies wait for any time.
func TestASlowSSEClientStays(t *testing.T) {
	for name, tc := range map[string]struct {
		policy Policy
		each   time.Duration // for one record
	}{"sse": {SSE(), 4900 * time.Millisecond}, "block": {Block(), time.Hour}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := NewHub(HubOptions{})
				cl := connectWith(t, h, "a", tc.policy)
				for _, m := range numbers(1, 10) {
					resume := cl.block()
					require.NoError(t, h.ConsumeLogs(t.Context(), logs(m)))
					time.Sleep(tc.each)
					resume()
					synctest.Wait()
				}
				require.Equal(t, StateActive, cl.conn.State())
				require.Equal(t, numbers(1, 10), cl.records())
				stop(t, h)
			})
		})
	}
}

// TestAFastClientLosesNothing pins that no policy costs a client that keeps up.
func TestAFastClientLosesNothing(t *testing.T) {
	for name, policy := range map[string]Policy{"block": Block(), "drop": Drop(1), "buffer": Buffer(1), "retain": Retain(1)} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := NewHub(HubOptions{})
				cl := connectWith(t, h, "a", policy)
				for _, m := range numbers(1, 20) {
					p := publishCounted(t, h, m)
					require.True(t, p.Delivered())
				}
				require.Equal(t, numbers(1, 20), cl.records())
				stop(t, h)
			})
		})
	}
}

// TestALostRecordDoesNotCount pins that a policy settles what it loses, and that this
// is no error for the generator, which would slow down.
func TestALostRecordDoesNotCount(t *testing.T) {
	for name, tc := range map[string]struct {
		policy    Policy
		delivered []bool
	}{
		"drop":   {Drop(1), []bool{true, true, false, false}},
		"retain": {Retain(1), []bool{true, false, false, true}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := NewHub(HubOptions{})
				cl := connectWith(t, h, "a", tc.policy)
				resume := cl.block()
				var permits []count.Permit
				for _, m := range numbers(1, len(tc.delivered)) {
					permits = append(permits, publishCounted(t, h, m))
				}
				for i, delivered := range tc.delivered {
					require.Equal(t, !delivered, closed(permits[i].Settled()), "record %d, while the client is stuck", i+1)
				}
				resume()
				synctest.Wait()
				for i, delivered := range tc.delivered {
					require.True(t, closed(permits[i].Settled()))
					require.Equal(t, delivered, permits[i].Delivered(), "record %d", i+1)
				}
				stop(t, h)
			})
		})
	}
}

// TestWhatIsBufferedAtTheEnd pins that a drain writes it and a close loses it.
func TestWhatIsBufferedAtTheEnd(t *testing.T) {
	for name, tc := range map[string]struct {
		end  func(*Conn) bool
		want []string
	}{
		"drain": {(*Conn).Drain, numbers(1, 3)},
		"close": {(*Conn).Close, numbers(1, 1)},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := NewHub(HubOptions{})
				cl := connectWith(t, h, "a", Buffer(5))
				resume := cl.block()
				var permits []count.Permit
				for _, m := range numbers(1, 3) {
					permits = append(permits, publishCounted(t, h, m))
				}
				tc.end(cl.conn)
				resume()
				<-cl.served
				require.Equal(t, tc.want, cl.records())
				for i, p := range permits {
					require.True(t, closed(p.Settled()))
					require.Equal(t, i < len(tc.want), p.Delivered())
				}
				stop(t, h)
			})
		})
	}
}

// TestABufferLetsTheFirstPublisherOnFirst has three publishers wait for one place each.
func TestABufferLetsTheFirstPublisherOnFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		cl := connectWith(t, h, "a", Buffer(1))
		resume := cl.block()
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("1", "2")))
		ctx, cancel := context.WithCancel(t.Context())
		third := inBackground(func() error { return h.ConsumeLogs(t.Context(), logs("3")) })
		fourth := inBackground(func() error { return h.ConsumeLogs(ctx, logs("4")) })
		fifth := inBackground(func() error { return h.ConsumeLogs(t.Context(), logs("5")) })
		requireWaiting(t, third)
		cancel()
		require.ErrorIs(t, <-fourth, context.Canceled, "one gives up, and the others keep their places")
		requireWaiting(t, third)
		requireWaiting(t, fifth)
		resume()
		require.NoError(t, <-third)
		require.NoError(t, <-fifth)
		synctest.Wait()
		require.Equal(t, []string{"1", "2", "3", "5"}, cl.records())
		stop(t, h)
	})
}

// TestARecordInTheBufferIsNotTakenBack pins that the end of a write does not reach
// what was accepted.
func TestARecordInTheBufferIsNotTakenBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		cl := connectWith(t, h, "a", Buffer(1))
		resume := cl.block()
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("1")))
		held, p := counttest.Held(t)
		ctx, cancel := context.WithCancel(held)
		require.NoError(t, h.ConsumeLogs(ctx, logs("2")))
		cancel()
		resume()
		requireCounted(t, p, true)
		require.Equal(t, []string{"1", "2"}, cl.records())
		stop(t, h)
	})
}

// TestKnobsAreThoseOfTheRealSystem pins the only ways there are to make a policy: one
// takes a setting exactly when the real system has it. Nothing else can change it, and
// the hub has no policy for all.
func TestKnobsAreThoseOfTheRealSystem(t *testing.T) {
	var _, _ func() Policy = SSE, Block
	var _, _, _ func(int) Policy = Drop, Buffer, Retain
	require.Equal(t, embed.BackpressureBlock, SSE().mode)

	policy := reflect.TypeFor[Policy]()
	for i := range policy.NumField() {
		require.False(t, policy.Field(i).IsExported(), "%s would let anyone turn fidelity off", policy.Field(i).Name)
	}
	hub := reflect.TypeFor[HubOptions]()
	for i := range hub.NumField() {
		require.NotEqual(t, policy, hub.Field(i).Type, "a policy is for one connection")
	}
}

func TestALimitHasToBePositive(t *testing.T) {
	h := NewHub(HubOptions{})
	for name, policy := range map[string]Policy{"drop": Drop(0), "buffer": Buffer(-1), "retain": Retain(0)} {
		_, err := h.Connect("a", WithPolicy(policy))
		require.ErrorIs(t, err, ErrBadLimit, name)
	}
	require.Zero(t, h.registry.Len())
}

// TestLossesAreCountedByReason loses one record in each way, and pins the metric and
// the log.
func TestLossesAreCountedByReason(t *testing.T) {
	timeout := func(t *testing.T, h *Hub) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.Error(t, h.ConsumeLogs(ctx, logs("2")))
	}
	for name, tc := range map[string]struct {
		policy Policy
		lose   func(*testing.T, *Hub)
		want   int64
	}{
		"full": {Drop(1), func(t *testing.T, h *Hub) {
			require.NoError(t, h.ConsumeLogs(t.Context(), logs("2", "3", "4")))
		}, 2},
		"evicted": {Retain(1), func(t *testing.T, h *Hub) {
			require.NoError(t, h.ConsumeLogs(t.Context(), logs("2", "3", "4")))
		}, 2},
		"timeout": {Block(), timeout, 1},
		"closed": {Buffer(3), func(t *testing.T, h *Hub) {
			require.NoError(t, h.ConsumeLogs(t.Context(), logs("2", "3")))
			h.registry.Remove("a")
		}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader := sdkmetric.NewManualReader()
				core, logged := observer.New(zap.WarnLevel)
				h := NewHub(HubOptions{OutputType: "test", Telemetry: embed.TelemetrySettings{
					Logger: zap.New(core), MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
				}})
				cl := connectWith(t, h, "a", tc.policy)
				resume := cl.block()
				require.NoError(t, h.ConsumeLogs(t.Context(), logs("1")))
				synctest.Wait()
				tc.lose(t, h)
				require.Equal(t, map[string]int64{"test logs " + name: tc.want}, dropped(t, reader))
				require.Equal(t, 1, logged.Len(), "one message in a second is enough")
				require.Equal(t, map[string]any{"connection": "a", "output_type": "test", "telemetry_type": "logs", "drop_reason": name},
					logged.All()[0].ContextMap())
				resume()
				_ = h.Stop(t.Context())
			})
		})
	}
}

// dropped returns the counter by its attributes.
func dropped(t *testing.T, reader sdkmetric.Reader) map[string]int64 {
	t.Helper()
	var all metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &all))
	got := map[string]int64{}
	for _, scope := range all.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "blitz.push.entries_dropped" {
				continue
			}
			for _, point := range m.Data.(metricdata.Sum[int64]).DataPoints {
				key := ""
				for _, attr := range []string{attrOutputType, attrTelemetryType, attrDropReason} {
					value, _ := point.Attributes.Value(attribute.Key(attr))
					key += value.AsString() + " "
				}
				got[key[:len(key)-1]] = point.Value
			}
		}
	}
	return got
}

// TestATimeoutCostsOnlyTheSlowClient publishes a batch whose write times out at the
// second record. The rest is still offered to everyone, and each loss is counted.
func TestATimeoutCostsOnlyTheSlowClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader := sdkmetric.NewManualReader()
		h := NewHub(HubOptions{OutputType: "test", Telemetry: embed.TelemetrySettings{
			MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
		}})
		slow, fast := connectWith(t, h, "slow", Block()), connectWith(t, h, "fast", Drop(10))
		resume := slow.block()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.NoError(t, h.ConsumeLogs(ctx, logs(numbers(1, 5)...)))
		synctest.Wait()
		require.Equal(t, numbers(1, 5), fast.records())
		require.Equal(t, map[string]int64{"test logs timeout": 4}, dropped(t, reader))
		resume()
		stop(t, h)
		require.Equal(t, numbers(1, 1), slow.records())
	})
}

func TestSignalOfAMessage(t *testing.T) {
	for want, m := range map[string]Message{
		"logs": {Log: &embed.LogRecord{}}, "metrics": {Metric: &embed.MetricPoint{}}, "traces": {Span: &embed.Span{}}, "flows": {Flow: &embed.FlowRecord{}},
	} {
		require.Equal(t, want, string(m.Signal()))
	}
}

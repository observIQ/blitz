package routing

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/internal/pluginhost"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestMeasurable(t *testing.T) {
	x := newTarget(t, clockwork.NewRealClock(), true, pumpURL)
	out, _ := x.Measurable()
	require.Nil(t, out, "it can do more than deliver")
	x.o.only = true
	out, _ = x.Measurable()
	require.Same(t, x.o, out)
	require.Equal(t, capacity.ProofConfirmed, out.CapacityTraits().Proof)
	x.o.alone = false
	out, _ = x.Measurable()
	require.Nil(t, out, "it would drop records when its queue is full")
}

// TestMeasuredPlugin pins what the answers of a plugin mean, and that it gets nothing
// twice and nothing after the end.
func TestMeasuredPlugin(t *testing.T) {
	type answer = func(p *fakeReceiver) (*pluginv1.ConsumeResponse, error)
	fails := func(code codes.Code) answer {
		return func(*fakeReceiver) (*pluginv1.ConsumeResponse, error) { return nil, status.Error(code, "no") }
	}
	for name, c := range map[string]struct {
		answer answer
		want   capacity.StopReason
		detail string
	}{
		"unavailable": {fails(codes.Unavailable), capacity.StopOverload, "no"},
		"exhausted":   {fails(codes.ResourceExhausted), capacity.StopOverload, "no"},
		"too slow":    {fails(codes.DeadlineExceeded), capacity.StopOverload, "no"},
		"broken":      {fails(codes.Internal), capacity.StopError, "no"},
		"rejects": {func(*fakeReceiver) (*pluginv1.ConsumeResponse, error) {
			return &pluginv1.ConsumeResponse{Rejected: []*pluginv1.RejectedRecord{{Reason: "too many"}}}, nil
		}, capacity.StopOverload, "the plugin rejected a record: too many"},
		"crashes": {func(p *fakeReceiver) (*pluginv1.ConsumeResponse, error) {
			p.become(pluginhost.StateRestarting)
			return nil, errBusy
		}, capacity.StopError, "the plugin has ended during the measurement"},
		"is not there": {func(*fakeReceiver) (*pluginv1.ConsumeResponse, error) { return nil, pluginhost.ErrNotRunning },
			capacity.StopError, "the plugin has ended during the measurement"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newTarget(t, clockwork.NewRealClock(), true, pumpURL)
			x.plugin.answer = func(_ context.Context, n int, _ *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
				if n == 1 {
					return &pluginv1.ConsumeResponse{}, nil
				}
				return c.answer(x.plugin)
			}
			m := capacity.NewMeter(1<<20, clockwork.NewRealClock())
			x.o.Measure(m)
			give := func(payload string) {
				require.Empty(t, x.o.Consume(t.Context(), []*pluginv1.Record{record(pumpURL, payload)}))
			}
			give("a")
			require.Eventually(t, func() bool { return m.Totals().Confirmed.Events == 1 }, patience, time.Millisecond)
			give("b")
			select {
			case <-m.Done():
			case <-time.After(patience):
				t.Fatal("the measurement goes on")
			}
			reason, detail := m.Stopped()
			require.Equal(t, c.want, reason)
			require.Contains(t, detail, c.detail)
			x.plugin.become(pluginhost.StateRunning)
			give("c")
			require.NoError(t, x.Outputs.Stop(t.Context()))
			require.Equal(t, []string{"a", "b"}, x.plugin.got())
			require.EqualValues(t, 1, m.Totals().Confirmed.Events)
		})
	}
}

func TestMeasuredPluginThatNeverRuns(t *testing.T) {
	x := newTarget(t, clockwork.NewRealClock(), true, pumpURL)
	m := capacity.NewMeter(1<<20, clockwork.NewRealClock())
	x.o.Measure(m)
	x.plugin.become(pluginhost.StateStarting)
	require.Empty(t, x.o.Consume(t.Context(), []*pluginv1.Record{record(pumpURL, "a")}))
	x.plugin.become(pluginhost.StateFailed)
	<-m.Done()
	reason, _ := m.Stopped()
	require.Equal(t, capacity.StopError, reason)
}

// onlyPlugin is a plugin that can be stopped as an output.
type onlyPlugin struct {
	*pluginOutput
	all *Outputs
}

func (p onlyPlugin) Stop(ctx context.Context) error { return p.all.Stop(ctx) }

func TestPluginCapacityLimit(t *testing.T) {
	const limit = 5000
	synctest.Test(t, func(t *testing.T) {
		x := newTarget(t, clockwork.NewRealClock(), true, pumpURL)
		turns := &capacitytest.Schedule{Limit: limit}
		x.plugin.answer = func(_ context.Context, _ int, req *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
			<-time.After(turns.Take(len(req.GetRecords())))
			return &pluginv1.ConsumeResponse{}, nil
		}
		r := capacitytest.Run{Output: onlyPlugin{x.o, x.Outputs}, Write: func(ctx context.Context) error {
			x.o.Consume(ctx, []*pluginv1.Record{record(pumpURL, "a")})
			return nil
		}}.Measure(t)
		capacitytest.RequireLimit(t, limit, capacity.ProofConfirmed, r)
		require.Equal(t, capacity.StopPlateau, r.StopReason)
		require.Len(t, x.plugin.got(), int(r.Confirmed.Events))
	})
}

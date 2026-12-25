package otlpgrpc

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
)

func TestCapacityLimit(t *testing.T) {
	one := int64(1)
	writes := map[string]func(context.Context, *OTLPGrpc) error{
		"logs": func(ctx context.Context, o *OTLPGrpc) error {
			return o.WriteLog(ctx, output.LogRecord{Message: "some log"})
		},
		"metrics": func(ctx context.Context, o *OTLPGrpc) error {
			return o.WriteMetric(ctx, output.MetricRecord{Name: "load", Type: output.MetricTypeGauge, IntValue: &one})
		},
		"traces": func(ctx context.Context, o *OTLPGrpc) error {
			return o.WriteTrace(ctx, output.TraceRecord{Name: "span"})
		},
		"flows": func(ctx context.Context, o *OTLPGrpc) error {
			return o.ConsumeFlows(ctx, []embed.FlowRecord{{SrcIP: net.IPv4(10, 0, 0, 1), DstIP: net.IPv4(10, 0, 0, 2), Protocol: 6}})
		},
	}
	measured := func(t *testing.T, s *capacitytest.OTLP, signal string, batch int, step time.Duration) capacity.Report {
		ln := capacitytest.Listen()
		s.ServeOn(t, ln)
		inMemory := func(cfg *OTLPGrpcConfig) error {
			cfg.dialer = grpc.WithContextDialer(func(ctx context.Context, address string) (net.Conn, error) {
				return ln.DialContext(ctx, "tcp", address)
			})
			return nil
		}
		o, err := New(zap.NewNop(), inMemory, WithHost("passthrough:///memory"), WithWorkers(1), WithMaxExportBatchSize(batch))
		require.NoError(t, err)
		return capacitytest.Run{Output: o, Step: step, Write: func(ctx context.Context) error { return writes[signal](ctx, o) }}.Measure(t)
	}
	const limit, base = 2000, 20 * time.Millisecond // One worker sends 500 at most.
	for signal := range writes {
		capacitytest.InBubble(t, signal, func(t *testing.T) {
			s := &capacitytest.OTLP{Schedule: capacitytest.Schedule{Limit: limit}, Base: base}
			r := measured(t, s, signal, 10, 0)
			capacitytest.RequireLimit(t, limit, capacity.ProofConfirmed, r)
			require.Equal(t, capacity.StopPlateau, r.StopReason)
			require.Positive(t, r.Recommendation.Workers)
			require.Equal(t, s.Taken.Load(), r.Confirmed.Events)
		})
	}
	// About 18 workers of 250 a second each, so that one more is a small step. The delays of
	// a busy machine are a small part of such a long request.
	for name, s := range map[string]*capacitytest.OTLP{
		"resource exhausted": {Refuse: codes.ResourceExhausted}, "unavailable": {Refuse: codes.Unavailable}, "partial success": {Partial: true},
	} {
		capacitytest.InBubble(t, name, func(t *testing.T) {
			s.Limit, s.Base = 4500, 2*base
			r := measured(t, s, "logs", 10, time.Second)
			capacitytest.RequireLimit(t, s.Limit, capacity.ProofConfirmed, r)
			require.Equal(t, capacity.StopOverload, r.StopReason)
			require.Contains(t, r.StopDetail, "too m")
			require.LessOrEqual(t, s.Refused.Load(), int64(20), "at most what was on its way")
			require.Equal(t, s.Taken.Load(), r.Confirmed.Events)
		})
	}
	capacitytest.InBubble(t, "another error", func(t *testing.T) {
		r := measured(t, &capacitytest.OTLP{Schedule: capacitytest.Schedule{Limit: 1}, Refuse: codes.InvalidArgument}, "logs", 10, 0)
		require.Equal(t, capacity.StopError, r.StopReason)
	})
}

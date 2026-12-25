package hec

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestCapacityLimit has the endpoints that the tests of the command leave out.
func TestCapacityLimit(t *testing.T) {
	measured := func(t *testing.T, s *capacitytest.HEC, step time.Duration, options ...Option) capacity.Report {
		target := capacitytest.ServeHTTP(t, s)
		inMemory := func(cfg *Config) error { cfg.dial = target.DialContext; return nil }
		o, err := New(zap.NewNop(), append([]Option{
			inMemory, WithHost("memory"), WithPort("1"), WithToken(capacitytest.HECToken), WithIndex("main"), WithEnableTLS(false), WithWorkers(1), WithBatchSize(10),
			WithMaxRetries(0), WithEnableACK(s.ACK), WithACKPollInterval(50 * time.Millisecond),
		}, options...)...)
		require.NoError(t, err)
		line := output.LogRecord{Message: strings.Repeat("some words ", 9)}
		return capacitytest.Run{Output: o, Acknowledged: s.ACK, Step: step, Write: func(ctx context.Context) error { return o.WriteLog(ctx, line) }}.Measure(t)
	}
	const limit, base = 2000, 20 * time.Millisecond // One worker sends 500 at most.
	capacitytest.InBubble(t, "gzip", func(t *testing.T) {
		s := &capacitytest.HEC{Limit: limit, Base: base}
		r := measured(t, s, 0, WithCompression("gzip"))
		capacitytest.RequireLimit(t, limit, capacity.ProofConfirmed, r)
		require.True(t, s.Gzipped)
		require.Less(t, r.Capacity.WireBytesPerSecond, r.Capacity.BytesPerSecond/2)
		require.Less(t, r.Recommendation.RequestWireBytes, r.Recommendation.RequestBytes/2)
	})
	capacitytest.InBubble(t, "acknowledged later than accepted", func(t *testing.T) {
		s := &capacitytest.HEC{Limit: 1200, Base: base, ACK: true, Queue: true}
		r := measured(t, s, 0)
		require.InEpsilon(t, s.Limit, r.Capacity.EventsPerSecond, 0.10, "%+v", r)
		require.False(t, r.LowerBound)
		require.LessOrEqual(t, r.Recommendation.EventsPerSecond, 0.72*r.Capacity.EventsPerSecond)
		require.Equal(t, capacity.StopBehind, r.StopReason)
	})
	capacitytest.InBubble(t, "refuses", func(t *testing.T) {
		// About 18 workers of 250 a second each, so that one more is a small step. The
		// delays of a busy machine are a small part of such a long request.
		s := &capacitytest.HEC{Limit: 4500, Base: 2 * base, Refuse: true}
		r := measured(t, s, time.Second)
		capacitytest.RequireLimit(t, s.Limit, capacity.ProofConfirmed, r)
		require.Equal(t, capacity.StopOverload, r.StopReason)
		require.Contains(t, r.StopDetail, "Server is busy")
		require.LessOrEqual(t, s.Refused, 20, "at most what was on its way")
		require.Zero(t, s.After, "requests after the first refusal")
	})
	capacitytest.InBubble(t, "slows down", func(t *testing.T) {
		r := measured(t, &capacitytest.HEC{Limit: limit, Base: 16 * time.Millisecond, Slowed: 0.5}, 0)
		capacitytest.RequireLimit(t, limit, capacity.ProofConfirmed, r)
	})
}

package nop

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestCapacityLimit pins that the result is the speed of the generator.
func TestCapacityLimit(t *testing.T) {
	const speed = 2000
	synctest.Test(t, func(t *testing.T) {
		o, err := New(zap.NewNop(), embed.TelemetrySettings{})
		require.NoError(t, err)
		r := capacitytest.Run{Output: o, Most: speed, Write: func(ctx context.Context) error {
			return o.WriteLog(ctx, output.LogRecord{Message: "0123456789"})
		}}.Measure(t)
		capacitytest.RequireSpeed(t, speed, capacity.ProofGenerated, r)
		require.Equal(t, r.Sent, r.Confirmed)
		require.Equal(t, 10*r.Sent.Events, r.Sent.Bytes)
	})
}

func TestRecordsAfterTheEnd(t *testing.T) {
	ended := capacitytest.NewEnded()
	o, err := New(ended.Logger, ended.Tel)
	require.NoError(t, err)
	ended.Require(t, o, func(ctx context.Context) error { return o.WriteLog(ctx, output.LogRecord{Message: "x"}) }, func() {})
}

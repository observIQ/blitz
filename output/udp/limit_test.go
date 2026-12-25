package udp

import (
	"context"
	"strconv"
	"testing"
	"testing/synctest"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestCapacityLimit pins that the result is the rate at which datagrams are sent. Here
// that is what the generator can make.
func TestCapacityLimit(t *testing.T) {
	const speed = 2000
	port, received := capacitytest.Datagrams(t)
	synctest.Test(t, func(t *testing.T) {
		o, err := New(zap.NewNop(), "127.0.0.1", strconv.Itoa(port), 1, embed.TelemetrySettings{})
		require.NoError(t, err)
		written := int64(0)
		r := capacitytest.Run{Output: o, Most: speed, Write: func(ctx context.Context) error {
			written++
			received.Follow(written)
			return o.WriteLog(ctx, output.LogRecord{Message: "some datagram"})
		}}.Measure(t)
		capacitytest.RequireSpeed(t, speed, capacity.ProofSent, r)
		require.Equal(t, capacity.StopPlateau, r.StopReason)
		received.Require(t, r)
	})
}

func TestRecordsAfterTheEnd(t *testing.T) {
	port, _ := capacitytest.Datagrams(t)
	ended := capacitytest.NewEnded()
	o, err := New(ended.Logger, "127.0.0.1", strconv.Itoa(port), 1, ended.Tel)
	require.NoError(t, err)
	t.Cleanup(func() { _ = o.Stop(context.Background()) })
	ended.Require(t, o, func(ctx context.Context) error { return o.WriteLog(ctx, output.LogRecord{Message: "x"}) }, func() {},
		"blitz.output.entries_received")
}

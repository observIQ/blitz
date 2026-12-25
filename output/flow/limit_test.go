package flow

import (
	"context"
	"net"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestCapacityLimit pins that the result is the rate at which packets are sent, not
// flows. Here that is what the generator can make.
func TestCapacityLimit(t *testing.T) {
	const speed, packets = 1000, 2 // A packet of NetFlow v5 has room for 30 flows.
	port, received := capacitytest.Datagrams(t)
	synctest.Test(t, func(t *testing.T) {
		o, err := New(zap.NewNop(), "127.0.0.1", strconv.Itoa(port), ProtocolNetFlowV5, "", "", embed.TelemetrySettings{})
		require.NoError(t, err)
		now := time.Now()
		flows := make([]embed.FlowRecord, 45)
		for i := range flows {
			flows[i] = embed.FlowRecord{
				SrcIP: net.IPv4(10, 0, 0, 1), DstIP: net.IPv4(10, 0, 0, 2), ExporterIP: net.IPv4(10, 0, 0, 3),
				Protocol: 6, Bytes: 100, Packets: 1, StartTime: now, EndTime: now,
			}
		}
		written := int64(0)
		r := capacitytest.Run{Output: o, Most: speed, Write: func(ctx context.Context) error {
			written += packets
			received.Follow(written)
			return o.ConsumeFlows(ctx, flows)
		}}.Measure(t)
		capacitytest.RequireSpeed(t, speed*packets, capacity.ProofSent, r)
		received.Require(t, r)
	})
}

// afterTheEnd has more flows than a packet of NetFlow v5 has room for.
func afterTheEnd() []embed.FlowRecord {
	flows := make([]embed.FlowRecord, 45)
	for i := range flows {
		flows[i] = embed.FlowRecord{SrcIP: net.IPv4(10, 0, 0, 1), DstIP: net.IPv4(10, 0, 0, 2), ExporterIP: net.IPv4(10, 0, 0, 3), Protocol: 6, Bytes: 100, Packets: 1}
	}
	return flows
}

func TestRecordsAfterTheEnd(t *testing.T) {
	port, _ := capacitytest.Datagrams(t)
	for _, protocol := range []Protocol{ProtocolNetFlowV5, ProtocolSFlow} {
		t.Run(string(protocol), func(t *testing.T) {
			ended := capacitytest.NewEnded()
			o, err := New(ended.Logger, "127.0.0.1", strconv.Itoa(port), protocol, "", "", ended.Tel)
			require.NoError(t, err)
			t.Cleanup(func() { _ = o.Stop(context.Background()) })
			ended.Require(t, o, func(ctx context.Context) error { return o.ConsumeFlows(ctx, afterTheEnd()) }, func() {},
				"blitz.output.entries_received")
		})
	}
}

// TestTheEndBetweenTwoPackets pins that flows count only if all of their packets went out.
func TestTheEndBetweenTwoPackets(t *testing.T) {
	port, _ := capacitytest.Datagrams(t)
	o, err := New(zap.NewNop(), "127.0.0.1", strconv.Itoa(port), ProtocolNetFlowV5, "", "", embed.TelemetrySettings{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = o.Stop(context.Background()) })
	for limit, all := range map[int64]bool{2000: false, 4000: true} {
		m := capacity.NewMeter(limit, clockwork.NewRealClock())
		o.Measure(m)
		ctx, p := counttest.Held(t)
		require.NoError(t, o.ConsumeFlows(ctx, afterTheEnd()))
		p.Commit()
		require.True(t, counttest.Settled(p))
		require.Equal(t, all, p.Delivered(), "%d packets were sent", m.Totals().Sent.Events)
	}
}

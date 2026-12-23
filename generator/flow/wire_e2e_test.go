package flow

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	nf "github.com/netsampler/goflow2/v2/decoders/netflow"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/flow/netflow"
	"github.com/observiq/blitz/generator"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestGeneratedFlowsPostDateExporterBoot runs the generator's flows through
// the v9 encoder of an exporter that booted a moment ago, and checks that their
// switched times lie between its boot and the packet's sysUptime.
func TestGeneratedFlowsPostDateExporterBoot(t *testing.T) {
	now := time.Unix(1700000000, 0)
	booted := now.Add(-20 * time.Second) // less than the active timeout
	g, err := New(zap.NewNop(), 1, time.Second, ScenarioDefault, 1, &captureConsumer{}, embed.NopTelemetry(), generator.WithLaunched(booted))
	require.NoError(t, err)
	g.clock, g.victim = clockwork.NewFakeClockAt(now), testVictim
	enc := netflow.NewV9Encoder(booted, 0)
	r := rand.New(rand.NewSource(3))
	ts := nf.CreateTemplateSystem()
	clamped := false
	for i := 0; i < 200; i++ {
		f := g.next(r)
		require.False(t, f.StartTime.Before(booted))
		clamped = clamped || f.StartTime.Equal(booted)
		pkt := enc.Encode(now, []embed.FlowRecord{f})[0]
		var v9 nf.NFv9Packet
		var ipfix nf.IPFIXPacket
		require.NoError(t, nf.DecodeMessageVersion(bytes.NewBuffer(pkt), ts, &v9, &ipfix))
		for _, fs := range v9.FlowSets {
			d, ok := fs.(nf.DataFlowSet)
			if !ok {
				continue
			}
			for _, rec := range d.Records {
				var first, last uint32
				for _, v := range rec.Values {
					b, _ := v.Value.([]byte)
					switch v.Type {
					case 22:
						first = binary.BigEndian.Uint32(b)
					case 21:
						last = binary.BigEndian.Uint32(b)
					}
				}
				require.LessOrEqual(t, first, last)
				require.LessOrEqual(t, last, v9.SystemUptime)
				require.EqualValues(t, 20_000, v9.SystemUptime)
			}
		}
	}
	require.True(t, clamped, "some flows would have begun before the boot")
}

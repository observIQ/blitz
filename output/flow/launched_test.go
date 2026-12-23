package flow

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"testing"
	"time"

	gsf "github.com/netsampler/goflow2/v2/decoders/sflow"
	"github.com/observiq/blitz/embed"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// uptimeOf reads the uptime from the header of a datagram, in milliseconds.
func uptimeOf(t *testing.T, protocol Protocol, d []byte) uint32 {
	t.Helper()
	if protocol != ProtocolSFlow {
		return binary.BigEndian.Uint32(d[4:8])
	}
	var p gsf.Packet
	require.NoError(t, gsf.DecodeMessageVersion(bytes.NewBuffer(d), &p))
	return p.Uptime
}

// The exporter has booted when Blitz was launched, or when the output was made if
// nobody says when that was.
func TestTheExporterBootsAtTheLaunch(t *testing.T) {
	for _, protocol := range []Protocol{ProtocolNetFlowV5, ProtocolNetFlowV9, ProtocolSFlow} {
		for _, ago := range []time.Duration{0, time.Hour} {
			srv, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			require.NoError(t, err)
			_, port, _ := net.SplitHostPort(srv.LocalAddr().String())
			o, err := New(zap.NewNop(), "127.0.0.1", port, protocol, "", "", embed.TelemetrySettings{})
			require.NoError(t, err)
			if ago > 0 {
				o.SetLaunched(time.Now().Add(-ago))
			}
			require.NoError(t, o.ConsumeFlows(context.Background(), []embed.FlowRecord{testFlow()}))
			buf := make([]byte, 65535)
			require.NoError(t, srv.SetReadDeadline(time.Now().Add(2*time.Second)))
			n, _, err := srv.ReadFromUDP(buf)
			require.NoError(t, err)
			got := time.Duration(uptimeOf(t, protocol, buf[:n])) * time.Millisecond
			require.GreaterOrEqual(t, got, ago-time.Millisecond, protocol)
			require.Less(t, got, ago+time.Minute, protocol)
			require.NoError(t, o.Stop(context.Background()))
			require.NoError(t, srv.Close())
		}
	}
}

// A record that says when its exporter booted counts from there, whatever the launch.
func TestTheExporterBootsAgain(t *testing.T) {
	for _, protocol := range []Protocol{ProtocolNetFlowV5, ProtocolNetFlowV9, ProtocolSFlow} {
		srv, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		require.NoError(t, err)
		_, port, _ := net.SplitHostPort(srv.LocalAddr().String())
		o, err := New(zap.NewNop(), "127.0.0.1", port, protocol, "", "", embed.TelemetrySettings{})
		require.NoError(t, err)
		o.SetLaunched(time.Now().Add(-10 * time.Hour))
		buf := make([]byte, 65535)
		for _, ago := range []time.Duration{10 * time.Hour, time.Hour} {
			f := testFlow()
			f.ExporterBootTime = time.Now().Add(-ago)
			require.NoError(t, o.ConsumeFlows(context.Background(), []embed.FlowRecord{f}))
			require.NoError(t, srv.SetReadDeadline(time.Now().Add(2*time.Second)))
			n, _, err := srv.ReadFromUDP(buf)
			require.NoError(t, err)
			got := time.Duration(uptimeOf(t, protocol, buf[:n])) * time.Millisecond
			require.GreaterOrEqual(t, got, ago-time.Millisecond, protocol)
			require.Less(t, got, ago+time.Minute, protocol)
		}
		require.NoError(t, o.Stop(context.Background()))
		require.NoError(t, srv.Close())
	}
}

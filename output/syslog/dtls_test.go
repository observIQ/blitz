package syslog

import (
	"context"
	"crypto/tls"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/dtlstest"
	"github.com/observiq/blitz/internal/tlstest"
	"github.com/observiq/blitz/output"
	"github.com/observiq/blitz/output/udp"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// framed writes msg through a Syslog with cfg and returns what reaches the transport.
func framed(t *testing.T, cfg Config, msg string) string {
	t.Helper()
	cfg.RFC, cfg.Facility, cfg.AppName, cfg.Hostname, cfg.ProcID, cfg.MsgID = RFC5424Mode, 1, "app", "host", "1", "id"
	stub := &stubOutput{}
	s := newWithTransport(zap.NewNop(), cfg, stub)
	require.NoError(t, s.WriteLog(context.Background(), output.LogRecord{Message: msg,
		Metadata: output.LogRecordMetadata{Timestamp: time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC), Severity: "info"}}))
	return stub.lastWrite
}

// TestDTLSFrame pins RFC 6012 section 5.4: the length in octets, a space, the message.
// Every other transport gets the message alone.
func TestDTLSFrame(t *testing.T) {
	const line = "<14>1 2025-01-02T03:04:05Z host app 1 id - h\u00e9llo"
	enabled := &tls.Config{MinVersion: tls.VersionTLS12}
	require.Equal(t, "49 "+line, framed(t, Config{Transport: TransportUDP, TLSConfig: enabled}, "h\u00e9llo"))
	require.Equal(t, "49 "+line, framed(t, Config{Transport: "UDP", TLSConfig: enabled}, "h\u00e9llo"))
	require.Equal(t, line, framed(t, Config{Transport: TransportUDP}, "h\u00e9llo"))
	require.Equal(t, line, framed(t, Config{Transport: TransportTCP, TLSConfig: enabled}, "h\u00e9llo"))
}

// TestDTLSTruncation pins that the datagram stays within maxDatagramBytes with everything
// that DTLS adds, that the length counts the truncated message, and that no octet of the
// limit is wasted unless a longer length field needs it.
func TestDTLSTruncation(t *testing.T) {
	long := strings.Repeat("x", 1<<17)
	for limit := MinDTLSDatagramBytes; limit < 20000; limit++ {
		if limit > 1300 && limit < 10000 {
			continue
		}
		got := framed(t, Config{Transport: TransportUDP, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}, MaxDatagramBytes: limit}, long)
		length, msg, ok := strings.Cut(got, " ")
		require.True(t, ok)
		require.Equal(t, strconv.Itoa(len(msg)), length)
		room := min(limit-udp.DTLSOverhead, udp.MaxDTLSMessage)
		require.LessOrEqual(t, len(got), room)
		require.GreaterOrEqual(t, len(got), room-1)
	}
	short := framed(t, Config{Transport: TransportUDP, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}, MaxDatagramBytes: 1400}, "short")
	require.True(t, strings.HasSuffix(short, " short"))
}

func TestNewRefusesALimitThatDTLSFills(t *testing.T) {
	cfg := Config{Host: "127.0.0.1", Port: 6514, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}, MaxDatagramBytes: MinDTLSDatagramBytes - 1}
	s, err := New(zap.NewNop(), cfg)
	if s != nil {
		defer func() { _ = s.Stop(context.Background()) }()
	}
	require.ErrorContains(t, err, "at least")
}

// TestSyslogOverDTLS sends both formats to a DTLS server, with the default transport.
func TestSyslogOverDTLS(t *testing.T) {
	ca := tlstest.NewCA(t)
	cert := ca.Issue(t, "127.0.0.1")
	for _, mode := range []RFCMode{RFC3164Mode, RFC5424Mode} {
		t.Run(string(mode), func(t *testing.T) {
			server := dtlstest.NewServer(t, cert)
			relay := dtlstest.NewRelay(t, "", server.Addr())
			host, port, err := net.SplitHostPort(relay.Addr())
			require.NoError(t, err)
			portNumber, err := strconv.Atoi(port)
			require.NoError(t, err)
			s, err := New(zap.NewNop(), Config{Host: host, Port: portNumber, RFC: mode, AppName: "app", Hostname: "host",
				TLSConfig: &tls.Config{RootCAs: ca.Pool, MinVersion: tls.VersionTLS12}, Telemetry: embed.NopTelemetry()})
			require.NoError(t, err)

			const body = "nobody else may read this"
			require.NoError(t, s.WriteLog(context.Background(), output.LogRecord{Message: body}))
			// Before Stop, which does not wait long for a handshake.
			require.Eventually(t, func() bool { return len(server.Messages()) == 1 }, 15*time.Second, 5*time.Millisecond)
			require.NoError(t, s.Stop(context.Background()))

			length, msg, _ := strings.Cut(server.Messages()[0], " ")
			require.Equal(t, strconv.Itoa(len(msg)), length)
			require.True(t, strings.HasSuffix(msg, body), msg)
			for _, d := range relay.Sent() {
				require.NotContains(t, string(d), body)
			}
		})
	}
}

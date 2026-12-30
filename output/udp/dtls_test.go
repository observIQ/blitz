package udp

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/internal/dtlstest"
	"github.com/observiq/blitz/internal/tlstest"
	"github.com/observiq/blitz/output"
	"github.com/pion/dtls/v3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

const (
	waitFor = 15 * time.Second
	tick    = 5 * time.Millisecond

	secret = "a message that nobody else may read"
)

// startDTLS starts an output for addr and stops it with the test. It returns the output,
// its clock and its log.
func startDTLS(t *testing.T, addr string, cfg *tls.Config) (*UDP, *clockwork.FakeClock, *observer.ObservedLogs) {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	require.NoError(t, err)
	core, logs := observer.New(zapcore.InfoLevel)
	clock := clockwork.NewFakeClock()
	u, err := newDTLS(zap.New(core), host, port, 1, cfg, embed.NopTelemetry(), clock)
	require.NoError(t, err)
	t.Cleanup(func() { stopDTLS(t, u) })
	return u, clock, logs
}

// stopDTLS stops u once, however often it is called.
func stopDTLS(t *testing.T, u *UDP) {
	t.Helper()
	if u.ctx.Err() == nil {
		require.NoError(t, u.Stop(context.Background()))
	}
}

func trusting(ca *tlstest.CA) *tls.Config { return &tls.Config{RootCAs: ca.Pool} } // #nosec G402 -- DTLS 1.2

// newServer starts a server for the loopback address, and returns the CA of its certificate.
func newServer(t *testing.T, opts ...dtls.ServerOption) (*dtlstest.Server, *tlstest.CA) {
	t.Helper()
	ca := tlstest.NewCA(t)
	return dtlstest.NewServer(t, ca.Issue(t, "127.0.0.1"), opts...), ca
}

func write(t *testing.T, u *UDP, msg string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	require.NoError(t, u.WriteLog(ctx, output.LogRecord{Message: msg}))
}

func eventuallyReceived(t *testing.T, s *dtlstest.Server, want ...string) {
	t.Helper()
	require.Eventually(t, func() bool { return len(s.Messages()) >= len(want) }, waitFor, tick)
	require.Equal(t, want, s.Messages())
}

// eventuallyLogged waits for an entry whose error contains text.
func eventuallyLogged(t *testing.T, logs *observer.ObservedLogs, text string) {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, e := range logs.All() {
			if msg, ok := e.ContextMap()["error"].(string); ok && strings.Contains(msg, text) {
				return true
			}
		}
		return false
	}, waitFor, tick, "no logged error contains %q", text)
}

// requireOnlyHandshake checks that every record in the datagrams belongs to a handshake
// (alert 21, change cipher spec 20, handshake 22), and that none shows the message.
func requireOnlyHandshake(t *testing.T, datagrams [][]byte) {
	t.Helper()
	require.NotEmpty(t, datagrams)
	for _, d := range datagrams {
		require.NotContains(t, string(d), secret)
		for len(d) > 0 {
			require.GreaterOrEqual(t, len(d), 13, "a DTLS record has a header of 13 bytes")
			require.Contains(t, []byte{20, 21, 22}, d[0], "content type")
			d = d[13+int(d[11])<<8+int(d[12]):]
		}
	}
}

func TestDTLS_DeliversEachMessageInItsOwnRecord(t *testing.T) {
	ca := tlstest.NewCA(t)
	for name, cert := range map[string]tls.Certificate{"ecdsa": ca.Issue(t, "localhost"), "rsa": ca.IssueRSA(t, "localhost")} {
		t.Run(name, func(t *testing.T) {
			server := dtlstest.NewServer(t, cert)
			relay := dtlstest.NewRelay(t, "", server.Addr())
			cfg := trusting(ca)
			cfg.ServerName = "localhost"
			u, _, _ := startDTLS(t, relay.Addr(), cfg)

			ctx, p := counttest.Held(t)
			require.NoError(t, u.WriteLog(ctx, output.LogRecord{Message: secret}))
			p.Commit()
			write(t, u, "second")

			eventuallyReceived(t, server, secret, "second")
			require.Eventually(t, func() bool { return counttest.Settled(p) }, waitFor, tick)
			require.True(t, p.Delivered())
			for _, d := range relay.Sent() {
				require.NotContains(t, string(d), secret)
			}
		})
	}
}

// TestDTLS_NothingLeavesWithoutATrustedServer pins that a failed check of the server's
// certificate is logged and no message is sent, encrypted or not.
func TestDTLS_NothingLeavesWithoutATrustedServer(t *testing.T) {
	ca := tlstest.NewCA(t)
	cert := ca.Issue(t, "127.0.0.1")
	otherName := trusting(ca)
	otherName.ServerName = "logs.example.com"
	refusing := trusting(ca)
	refusing.VerifyPeerCertificate = func([][]byte, [][]*x509.Certificate) error { return errors.New("refused by the program") }
	for name, tc := range map[string]struct {
		cfg     *tls.Config
		wantLog string
	}{
		"unknown authority":   {trusting(tlstest.NewCA(t)), "certificate signed by unknown authority"},
		"wrong name":          {otherName, "logs.example.com"},
		"refused by callback": {refusing, "refused by the program"},
	} {
		t.Run(name, func(t *testing.T) {
			server := dtlstest.NewServer(t, cert)
			relay := dtlstest.NewRelay(t, "", server.Addr())
			u, _, logs := startDTLS(t, relay.Addr(), tc.cfg)

			ctx, p := counttest.Held(t)
			require.NoError(t, u.WriteLog(ctx, output.LogRecord{Message: secret}))
			p.Commit()
			eventuallyLogged(t, logs, tc.wantLog)
			stopDTLS(t, u)

			require.True(t, counttest.Settled(p))
			require.False(t, p.Delivered())
			require.Empty(t, server.Messages())
			requireOnlyHandshake(t, relay.Sent())
		})
	}
}

// TestDTLS_ChecksTheConfiguredHost pins that the certificate must name the host the
// output connects to when the TLS configuration names none.
func TestDTLS_ChecksTheConfiguredHost(t *testing.T) {
	u := &UDP{host: "logs.example.com"}
	cfg := trusting(tlstest.NewCA(t))
	require.Equal(t, "logs.example.com", serverName(cfg, u.host))
	cfg.ServerName = "other.example.com"
	require.Equal(t, "other.example.com", serverName(cfg, u.host))
}

func TestDTLS_SkipVerifyTakesAnyCertificate(t *testing.T) {
	server, _ := newServer(t)
	u, _, _ := startDTLS(t, server.Addr(), &tls.Config{InsecureSkipVerify: true}) // #nosec G402 -- the setting under test
	write(t, u, "one")
	eventuallyReceived(t, server, "one")
}

func TestDTLS_ClientCertificate(t *testing.T) {
	clients := tlstest.NewCA(t)
	mutual := []dtls.ServerOption{dtls.WithClientAuth(dtls.RequireAndVerifyClientCert), dtls.WithClientCAs(clients.Pool)}

	t.Run("presented", func(t *testing.T) {
		server, ca := newServer(t, mutual...)
		cfg := trusting(ca)
		cfg.Certificates = []tls.Certificate{clients.IssueClient(t)}
		u, _, _ := startDTLS(t, server.Addr(), cfg)
		write(t, u, "one")
		eventuallyReceived(t, server, "one")
	})
	t.Run("missing", func(t *testing.T) {
		server, ca := newServer(t, mutual...)
		relay := dtlstest.NewRelay(t, "", server.Addr())
		u, _, logs := startDTLS(t, relay.Addr(), trusting(ca))
		write(t, u, secret)
		eventuallyLogged(t, logs, "DTLS handshake")
		stopDTLS(t, u)
		require.Empty(t, server.Messages())
		requireOnlyHandshake(t, relay.Sent())
	})
}

// TestDTLS_StopDuringHandshake pins that Stop does not wait for the handshake with a
// server that never answers, and that the queued message stays unsent.
func TestDTLS_StopDuringHandshake(t *testing.T) {
	silent := dtlstest.NewRelay(t, "", "")
	u, _, logs := startDTLS(t, silent.Addr(), trusting(tlstest.NewCA(t)))
	write(t, u, secret)
	require.Eventually(t, func() bool { return len(silent.Sent()) > 0 }, waitFor, tick)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	require.NoError(t, u.Stop(ctx))
	require.Less(t, time.Since(start), DefaultDTLSHandshakeTimeout/2)
	requireOnlyHandshake(t, silent.Sent())
	require.Zero(t, logs.FilterMessage("Failed to establish initial UDP connection").Len(),
		"a handshake that Stop ends has not failed")
}

// TestDTLS_HandshakeTimesOut pins that a server that never answers ends the attempt.
func TestDTLS_HandshakeTimesOut(t *testing.T) {
	silent := dtlstest.NewRelay(t, "", "")
	u, _, _ := startDTLS(t, silent.Addr(), trusting(tlstest.NewCA(t)))
	stopDTLS(t, u)

	u.dtls.handshakeTimeout = 20 * time.Millisecond
	_, err := u.connect(context.Background())
	require.ErrorContains(t, err, "DTLS handshake with "+silent.Addr())
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

// TestDTLS_UnusableClientCertificate pins that settings the library refuses end the attempt.
func TestDTLS_UnusableClientCertificate(t *testing.T) {
	cfg := trusting(tlstest.NewCA(t))
	cfg.Certificates = []tls.Certificate{{}}
	silent := dtlstest.NewRelay(t, "", "")
	_, _, logs := startDTLS(t, silent.Addr(), cfg)
	eventuallyLogged(t, logs, "DTLS client")
	require.Empty(t, silent.Sent())
}

func TestDTLS_StopSendsWhatIsQueuedAndCloseNotify(t *testing.T) {
	server, ca := newServer(t)
	u, _, _ := startDTLS(t, server.Addr(), trusting(ca))
	var want []string
	for i := range 50 {
		want = append(want, "message "+strconv.Itoa(i))
		write(t, u, want[i])
	}
	stopDTLS(t, u)

	require.Eventually(t, func() bool { return len(server.Messages()) == len(want) }, waitFor, tick)
	require.ElementsMatch(t, want, server.Messages())
	require.Eventually(t, func() bool {
		// On a busy computer, a handshake that the output gave up on can stay open.
		_, closed := server.Associations()
		return closed > 0
	}, waitFor, tick, "the server was not told that the association ended")
}

// TestDTLS_ReconnectsWhenTheServerCloses pins that an idle output notices a close_notify
// and makes a new association, so that no message goes to the closed one.
func TestDTLS_ReconnectsWhenTheServerCloses(t *testing.T) {
	server, ca := newServer(t)
	u, _, _ := startDTLS(t, server.Addr(), trusting(ca))
	write(t, u, "one")
	eventuallyReceived(t, server, "one")

	server.Disconnect()
	require.Eventually(t, func() bool { opened, _ := server.Associations(); return opened == 2 }, waitFor, tick)
	write(t, u, "two")
	eventuallyReceived(t, server, "one", "two")
}

// TestDTLS_ReconnectsWhenThePortIsRefused pins the restart of a receiver whose host
// answers that the port is closed.
func TestDTLS_ReconnectsWhenThePortIsRefused(t *testing.T) {
	ca := tlstest.NewCA(t)
	cert := ca.Issue(t, "127.0.0.1")
	before, after := dtlstest.NewServer(t, cert), dtlstest.NewServer(t, cert)
	relay := dtlstest.NewRelay(t, "", before.Addr())
	u, _, logs := startDTLS(t, relay.Addr(), trusting(ca))
	write(t, u, "one")
	eventuallyReceived(t, before, "one")

	relay.Close()
	write(t, u, "lost")
	eventuallyLogged(t, logs, "refused")
	dtlstest.NewRelay(t, relay.Addr(), after.Addr())
	require.Eventually(t, func() bool { opened, _ := after.Associations(); return opened == 1 }, waitFor, tick)
	write(t, u, "two")
	eventuallyReceived(t, after, "two")
}

// TestDTLS_RenewsTheAssociation pins that an association ends at DTLSMaxAge, so a receiver
// that lost it without a word gets messages again.
func TestDTLS_RenewsTheAssociation(t *testing.T) {
	server, ca := newServer(t)
	u, clock, logs := startDTLS(t, server.Addr(), trusting(ca))
	write(t, u, "one")
	eventuallyReceived(t, server, "one")

	clock.Advance(DTLSMaxAge - time.Second)
	write(t, u, "two")
	eventuallyReceived(t, server, "one", "two")
	opened, _ := server.Associations()
	require.Equal(t, 1, opened)

	clock.Advance(time.Second)
	require.Eventually(t, func() bool {
		opened, closed := server.Associations()
		return opened == 2 && closed == 1
	}, waitFor, tick)
	write(t, u, "three")
	eventuallyReceived(t, server, "one", "two", "three")
	require.Zero(t, logs.FilterLevelExact(zapcore.WarnLevel).Len(), "a renewal is not a failure")
}

// TestDTLS_RefusesAMessageThatNoRecordHolds pins that the message fails alone: the one
// after it goes out over the same association.
func TestDTLS_RefusesAMessageThatNoRecordHolds(t *testing.T) {
	server, ca := newServer(t)
	u, _, _ := startDTLS(t, server.Addr(), trusting(ca))

	ctx, p := counttest.Held(t)
	err := u.WriteLog(ctx, output.LogRecord{Message: strings.Repeat("x", MaxDTLSMessage+1)})
	require.ErrorContains(t, err, "16385 bytes")
	p.Release()

	write(t, u, "after")
	eventuallyReceived(t, server, "after")
	opened, _ := server.Associations()
	require.Equal(t, 1, opened)
}

// TestDTLSOverhead pins that no cipher suite adds more than DTLSOverhead to a message.
func TestDTLSOverhead(t *testing.T) {
	ca := tlstest.NewCA(t)
	ecdsa, rsa := ca.Issue(t, "localhost"), ca.IssueRSA(t, "localhost")
	cfg := trusting(ca)
	cfg.ServerName = "localhost"
	most := 0
	for suite, cert := range map[dtls.CipherSuiteID]tls.Certificate{
		dtls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256:       ecdsa,
		dtls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256:         rsa,
		dtls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256: ecdsa,
		dtls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256:   rsa,
		dtls.TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA:          ecdsa,
		dtls.TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA:            rsa,
		dtls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384:       ecdsa,
		dtls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384:         rsa,
	} {
		t.Run(dtls.CipherSuiteName(suite), func(t *testing.T) {
			server := dtlstest.NewServer(t, cert, dtls.WithCipherSuites(suite))
			relay := dtlstest.NewRelay(t, "", server.Addr())
			u, _, _ := startDTLS(t, relay.Addr(), cfg)
			// 16 sizes in a row meet every length of the padding.
			for i := range 16 {
				msg := strings.Repeat("x", 100+i)
				before := len(server.Messages())
				write(t, u, msg)
				require.Eventually(t, func() bool { return len(server.Messages()) > before }, waitFor, tick)
				sent := relay.Sent()
				last := sent[len(sent)-1]
				require.Equal(t, byte(23), last[0], "application data")
				most = max(most, len(last)-len(msg))
			}
		})
	}
	require.Equal(t, DTLSOverhead, most)
}

func TestNewDTLS_RefusesWhatItCannotHonor(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg  *tls.Config
		want string
	}{
		"no configuration": {nil, "TLS config cannot be nil"},
		"version 1.3":      {&tls.Config{MinVersion: tls.VersionTLS13}, "DTLS 1.2"},
		"verify connection": {&tls.Config{ // #nosec G402 -- DTLS 1.2
			VerifyConnection: func(tls.ConnectionState) error { return nil }}, "VerifyConnection"},
	} {
		t.Run(name, func(t *testing.T) {
			u, err := NewDTLS(zap.NewNop(), "127.0.0.1", "6514", 1, tc.cfg, embed.NopTelemetry())
			if u != nil {
				defer stopDTLS(t, u)
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// TestNew_SendsPlainDatagrams pins that UDP without DTLS sends the message as it is.
func TestNew_SendsPlainDatagrams(t *testing.T) {
	relay := dtlstest.NewRelay(t, "", "")
	host, port, err := net.SplitHostPort(relay.Addr())
	require.NoError(t, err)
	u, err := New(zap.NewNop(), host, port, 1, embed.NopTelemetry())
	require.NoError(t, err)
	defer stopDTLS(t, u)
	long := strings.Repeat("x", MaxDTLSMessage+1)
	write(t, u, "plain")
	write(t, u, long)
	require.Eventually(t, func() bool { return len(relay.Sent()) == 2 }, waitFor, tick)
	require.True(t, bytes.Equal([]byte("plain"), relay.Sent()[0]))
	require.Len(t, relay.Sent()[1], len(long))
}

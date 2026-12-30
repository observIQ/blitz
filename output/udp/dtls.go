package udp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/pion/dtls/v3"
	dtlsnet "github.com/pion/dtls/v3/pkg/net"
	"go.uber.org/zap"
)

const (
	// DefaultDTLSHandshakeTimeout limits one handshake. The client repeats an unanswered
	// datagram after 1, 3 and 7 seconds.
	DefaultDTLSHandshakeTimeout = 10 * time.Second

	// DTLSMaxAge is how long an association is used before a new handshake replaces it.
	// A server that restarts forgets its associations, and silently drops what arrives
	// for them. The new handshake limits how long that goes unnoticed.
	DTLSMaxAge = time.Minute

	// MaxDTLSMessage is the most bytes that one DTLS record holds, and so the longest
	// message.
	MaxDTLSMessage = 1 << 14

	// DTLSOverhead is the most bytes that DTLS adds to a message in a datagram: the
	// header, and the IV, MAC and padding of the CBC cipher suites.
	DTLSOverhead = 13 + 16 + 20 + 16
)

// dtlsClient makes the DTLS associations of an output. It does not change after it is made.
type dtlsClient struct {
	options          []dtls.ClientOption
	clock            clockwork.Clock
	handshakeTimeout time.Duration
}

// NewDTLS creates a UDP output that sends each message as one DTLS 1.2 record.
// Nothing is sent before the handshake has succeeded.
//
// From tlsConfig it takes RootCAs, Certificates, InsecureSkipVerify, VerifyPeerCertificate and
// ServerName, which is host when empty. It refuses a MinVersion above TLS 1.2, and
// VerifyConnection, whose argument DTLS cannot supply.
func NewDTLS(logger *zap.Logger, host, port string, workers int, tlsConfig *tls.Config, tel embed.TelemetrySettings) (*UDP, error) {
	return newDTLS(logger, host, port, workers, tlsConfig, tel, clockwork.NewRealClock())
}

func newDTLS(logger *zap.Logger, host, port string, workers int, tlsConfig *tls.Config, tel embed.TelemetrySettings, clock clockwork.Clock) (*UDP, error) {
	if tlsConfig == nil {
		return nil, errors.New("TLS config cannot be nil")
	}
	if tlsConfig.MinVersion > tls.VersionTLS12 {
		return nil, fmt.Errorf("minimum version %s is not supported over UDP, which uses DTLS 1.2", tls.VersionName(tlsConfig.MinVersion))
	}
	if tlsConfig.VerifyConnection != nil {
		return nil, errors.New("VerifyConnection is not supported over UDP, use VerifyPeerCertificate")
	}

	options := []dtls.ClientOption{
		dtls.WithRootCAs(tlsConfig.RootCAs),
		dtls.WithServerName(serverName(tlsConfig, host)),
		dtls.WithInsecureSkipVerify(tlsConfig.InsecureSkipVerify),
	}
	if len(tlsConfig.Certificates) > 0 {
		options = append(options, dtls.WithCertificates(tlsConfig.Certificates...))
	}
	if tlsConfig.VerifyPeerCertificate != nil {
		options = append(options, dtls.WithVerifyPeerCertificate(tlsConfig.VerifyPeerCertificate))
	}
	return newUDP(logger, host, port, workers, tel, &dtlsClient{
		options:          options,
		clock:            clock,
		handshakeTimeout: DefaultDTLSHandshakeTimeout,
	})
}

// serverName is the name that the server's certificate must have. The library skips the
// check of an empty name, so it is never empty.
func serverName(cfg *tls.Config, host string) string {
	if cfg.ServerName != "" {
		return cfg.ServerName
	}
	return host
}

// association is a connection whose handshake has succeeded.
type association struct {
	net.Conn
	expires clockwork.Timer
	// lost is closed when the server has ended the association or its port is closed.
	// err is the reason, set before.
	lost chan struct{}
	err  error
}

// handshake makes an association over conn, which it closes when that fails.
func (c *dtlsClient) handshake(ctx context.Context, conn net.Conn) (net.Conn, error) {
	client, err := dtls.ClientWithOptions(dtlsnet.PacketConnFromConn(conn), conn.RemoteAddr(), c.options...)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("DTLS client: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, c.handshakeTimeout)
	defer cancel()
	if err := client.HandshakeContext(ctx); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("DTLS handshake with %s: %w", conn.RemoteAddr(), err)
	}

	a := &association{Conn: client, expires: c.clock.NewTimer(DTLSMaxAge), lost: make(chan struct{})}
	go a.watch()
	return a, nil
}

// watch reads until the association ends. A syslog server sends no data, but the library
// reports a close_notify and a refused port only to a reader.
func (a *association) watch() {
	defer close(a.lost)
	buf := make([]byte, MaxDTLSMessage)
	for {
		if _, err := a.Read(buf); err != nil {
			if errors.Is(err, io.EOF) {
				err = errors.New("the server closed the DTLS association")
			}
			a.err = err
			return
		}
	}
}

// Close tells the server that the association ends, and waits for the reader.
func (a *association) Close() error {
	a.expires.Stop()
	err := a.Conn.Close()
	<-a.lost
	return err
}

// ends returns the channels that report the end and the age of an association. For plain
// UDP they are nil, so they never report anything.
func ends(conn net.Conn) (lost <-chan struct{}, expired <-chan time.Time) {
	if a, ok := conn.(*association); ok {
		return a.lost, a.expires.Chan()
	}
	return nil, nil
}

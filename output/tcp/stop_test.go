package tcp

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/internal/stoptest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func stopping(t *testing.T, address string) stoptest.Output {
	t.Helper()
	host, port, err := net.SplitHostPort(address)
	require.NoError(t, err)
	o, err := New(zap.NewNop(), host, port, 2, nil, embed.TelemetrySettings{})
	require.NoError(t, err)
	return stoptest.Output{Stop: o.Stop, Write: func(ctx context.Context) error { return o.WriteLog(ctx, output.LogRecord{Message: "x"}) }}
}

func TestStopWhileOthersWrite(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, conn) }()
		}
	}()
	stoptest.Busy(t, stopping(t, l.Addr().String()))
}

// Nobody can listen on port 0, so nothing leaves the queue.
func TestStopWithAFullQueue(t *testing.T) {
	stoptest.Full(t, stopping(t, "127.0.0.1:0"), DefaultTCPChannelSize, nil)
}

// A worker can run for the first time once Stop has begun.
func TestAWorkerThatRunsAfterStop(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	host, port, err := net.SplitHostPort(l.Addr().String())
	require.NoError(t, err)
	core, logs := observer.New(zapcore.WarnLevel)
	o, err := New(zap.New(core), host, port, 1, nil, embed.TelemetrySettings{})
	require.NoError(t, err)
	_, err = l.Accept()
	require.NoError(t, err)
	require.NoError(t, o.Stop(context.Background()))
	m := capacity.NewMeter(0, clockwork.NewRealClock())
	o.Measure(m)

	o.tcpWorker(1)

	require.Zero(t, logs.Len())
	reason, _ := m.Stopped()
	require.Empty(t, reason)
	require.NoError(t, l.(*net.TCPListener).SetDeadline(time.Now().Add(100*time.Millisecond)))
	_, err = l.Accept()
	require.True(t, capacity.TimedOut(err), "the worker connected for nothing")
}

// secure returns an output with TLS. connectTimeout is its limit for the handshake.
func secure(t *testing.T, logger *zap.Logger, address string, connectTimeout time.Duration) *TCP {
	t.Helper()
	host, port, err := net.SplitHostPort(address)
	require.NoError(t, err)
	o, err := newTCP(logger, host, port, 1, tlsConfigs(t)["TLS"][1], embed.TelemetrySettings{}, connectTimeout)
	require.NoError(t, err)
	return o
}

// The handshake could go on for an hour here, so only Stop can end it.
func TestStopWithASilentServer(t *testing.T) {
	core, logs := observer.New(zapcore.ErrorLevel)
	stoptest.Silenced(t, func(t *testing.T, address string) stoptest.Output {
		o := secure(t, zap.New(core), address, time.Hour)
		return stoptest.Output{Stop: o.Stop, Write: func(ctx context.Context) error { return o.WriteLog(ctx, output.LogRecord{Message: "x"}) }}
	})
	require.Zero(t, logs.FilterMessageSnippet("initial").Len(), "a worker that Stop ends has not failed")
	require.Zero(t, logs.FilterMessageSnippet("Failed to close").Len(), "the end of the handshake has closed the connection")
}

// answer completes the handshake on conn and returns the first line.
func answer(t *testing.T, conn net.Conn) string {
	t.Helper()
	server := tls.Server(conn, tlsConfigs(t)["TLS"][0])
	require.NoError(t, server.SetDeadline(time.Now().Add(30*time.Second)))
	line := make([]byte, 2)
	_, err := io.ReadFull(server, line)
	require.NoError(t, err)
	return strings.TrimSpace(string(line))
}

func TestStopSendsWhatWaitedForTheHandshake(t *testing.T) {
	address, accepted := stoptest.Silent(t)
	o := secure(t, zap.NewNop(), address, time.Hour)
	stoptest.Accept(t, accepted) // The worker gets no answer on this one.
	ctx, p := counttest.Held(t)
	require.NoError(t, o.WriteLog(ctx, output.LogRecord{Message: "x"}))
	p.Commit()

	stopped := make(chan error, 1)
	go func() { stopped <- o.Stop(context.Background()) }()
	require.Equal(t, "x", answer(t, stoptest.Accept(t, accepted)))
	require.NoError(t, <-stopped)
	require.True(t, counttest.Settled(p))
	require.True(t, p.Delivered())
}

func TestTheHandshakeHasALimit(t *testing.T) {
	address, accepted := stoptest.Silent(t)
	host, port, err := net.SplitHostPort(address)
	require.NoError(t, err)
	o := &TCP{logger: zap.NewNop(), host: host, port: port, tlsConfig: tlsConfigs(t)["TLS"][1], connectTimeout: 100 * time.Millisecond}
	failed := make(chan error, 1)
	go func() {
		_, err := o.connect(context.Background())
		failed <- err
	}()
	conn := stoptest.Accept(t, accepted)
	select {
	case err := <-failed:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(30 * time.Second):
		require.FailNow(t, "the handshake goes on")
	}
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(30*time.Second)))
	_, err = io.Copy(io.Discard, conn)
	require.False(t, capacity.TimedOut(err), "the connection is still open")
}

func TestTheLimitOfNew(t *testing.T) {
	o, err := New(zap.NewNop(), "127.0.0.1", "0", 1, nil, embed.TelemetrySettings{})
	require.NoError(t, err)
	defer func() { require.NoError(t, o.Stop(context.Background())) }()
	require.Equal(t, DefaultTCPConnectTimeout, o.connectTimeout)
}

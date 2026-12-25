package tcp

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/internal/workermanager"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func measured(t *testing.T, port int, tlsConfig *tls.Config, maxData int64) capacity.Report {
	t.Helper()
	o, err := New(zap.NewNop(), "127.0.0.1", strconv.Itoa(port), 1, tlsConfig, embed.TelemetrySettings{})
	require.NoError(t, err)
	return measure(t, o, maxData)
}

func measure(t *testing.T, o *TCP, maxData int64) capacity.Report {
	t.Helper()
	// So long that a connection has only a small part of a second in its buffers.
	line := output.LogRecord{Message: strings.Repeat("x", 4999)}
	return capacitytest.Run{Output: o, MaxData: maxData, Write: func(ctx context.Context) error { return o.WriteLog(ctx, line) }}.Measure(t)
}

// tlsConfigs returns those of the server and the client.
func tlsConfigs(t *testing.T) map[string][2]*tls.Config {
	return map[string][2]*tls.Config{
		"plain": {}, "TLS": {capacitytest.ServerTLS(t), {InsecureSkipVerify: true}}, // #nosec G402 -- a test server
	}
}

// inMemory returns an output with a connection to l that the system knows nothing of.
func inMemory(t *testing.T, l *capacitytest.Reader, server, client *tls.Config) *TCP {
	t.Helper()
	metrics, err := output.NewMetrics(nil)
	require.NoError(t, err)
	o := &TCP{logger: zap.NewNop(), dataChan: make(chan tcpItem, DefaultTCPChannelSize), metrics: metrics}
	o.ctx, o.cancel = context.WithCancel(context.Background())
	o.workerManager = workermanager.NewWorkerManager(o.logger, 1, func(id int) {
		conn := l.Pipe(t, server)
		if client != nil {
			conn = tls.Client(conn, client)
		}
		defer func() { _ = conn.Close() }()
		o.serve(id, conn)
	})
	o.workerManager.Start()
	return o
}

func TestCapacityLimit(t *testing.T) {
	const limit = 2000
	for name, configs := range tlsConfigs(t) {
		capacitytest.InBubble(t, name, func(t *testing.T) {
			l := &capacitytest.Reader{Schedule: capacitytest.Schedule{Limit: limit}}
			r := measure(t, inMemory(t, l, configs[0], configs[1]), 0)
			capacitytest.RequireLimit(t, limit, capacity.ProofWritten, r)
			require.Equal(t, capacity.StopPlateau, r.StopReason)
			l.RequireAll(t, r)
		})
	}
	for name, configs := range tlsConfigs(t) {
		t.Run("data limit, "+name, func(t *testing.T) {
			t.Parallel()
			l := &capacitytest.Reader{}
			r := measured(t, l.Listen(t, configs[0]), configs[1], 10_001_000)
			require.Equal(t, capacity.StopData, r.StopReason)
			require.EqualValues(t, 10_000_000, r.Sent.Bytes)
			l.RequireAll(t, r)
		})
	}
}

func TestCapacityErrors(t *testing.T) {
	listen := func(t *testing.T, handle func(net.Conn)) int {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				handle(conn)
			}
		}()
		return ln.Addr().(*net.TCPAddr).Port
	}
	t.Run("closes the connection", func(t *testing.T) {
		t.Parallel()
		r := measured(t, listen(t, func(conn net.Conn) {
			_, _ = io.CopyN(io.Discard, conn, 100_000)
			_ = conn.Close()
		}), nil, 0)
		require.Equal(t, capacity.StopError, r.StopReason)
		require.Contains(t, r.StopDetail, "failed to write")
	})
	t.Run("stops reading", func(t *testing.T) {
		t.Parallel()
		start := time.Now()
		r := measured(t, listen(t, func(conn net.Conn) { t.Cleanup(func() { _ = conn.Close() }) }), nil, 0)
		require.Equal(t, capacity.StopOverload, r.StopReason)
		require.GreaterOrEqual(t, time.Since(start), 4*time.Second, "a write waits for 5 seconds")
	})
}

// TestRecordsAfterTheEnd pins also that the connection stays: a worker that gives it up
// logs an error.
func TestRecordsAfterTheEnd(t *testing.T) {
	l := &capacitytest.Reader{}
	ended := capacitytest.NewEnded()
	o, err := New(ended.Logger, "127.0.0.1", strconv.Itoa(l.Listen(t, nil)), 1, nil, ended.Tel)
	require.NoError(t, err)
	t.Cleanup(func() { _ = o.Stop(context.Background()) })
	ended.Require(t, o, func(ctx context.Context) error { return o.WriteLog(ctx, output.LogRecord{Message: "x"}) }, func() {},
		"blitz.output.entries_received")
}

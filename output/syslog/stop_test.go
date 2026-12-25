package syslog

import (
	"context"
	"crypto/tls"
	"net"
	"strconv"
	"testing"

	"github.com/observiq/blitz/internal/stoptest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestStopWithASilentServer(t *testing.T) {
	stoptest.Silenced(t, func(t *testing.T, address string) stoptest.Output {
		host, port, err := net.SplitHostPort(address)
		require.NoError(t, err)
		number, err := strconv.Atoi(port)
		require.NoError(t, err)
		o, err := New(zap.NewNop(), Config{
			Host: host, Port: number, Transport: TransportTCP,
			TLSConfig: &tls.Config{InsecureSkipVerify: true}, // #nosec G402 -- a test server
		})
		require.NoError(t, err)
		return stoptest.Output{Stop: o.Stop, Write: func(ctx context.Context) error { return o.WriteLog(ctx, output.LogRecord{Message: "x"}) }}
	})
}

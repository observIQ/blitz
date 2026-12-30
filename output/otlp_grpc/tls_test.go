package otlpgrpc

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"testing"
	"time"

	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/internal/tlstest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// tlsServer starts a collector that accepts only TLS and returns its port.
func tlsServer(t *testing.T, cert tls.Certificate) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.Creds(credentials.NewServerTLSFromCert(&cert)))
	collectorlogs.RegisterLogsServiceServer(srv, okLogsServer{})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return portOf(t, lis)
}

func portOf(t *testing.T, lis net.Listener) string {
	t.Helper()
	_, port, err := net.SplitHostPort(lis.Addr().String())
	require.NoError(t, err)
	return port
}

// writeOne sends one log record and returns its permit.
func writeOne(t *testing.T, logger *zap.Logger, port string, opts ...OTLPGrpcOption) count.Permit {
	t.Helper()
	opts = append([]OTLPGrpcOption{WithHost("127.0.0.1"), WithPort(port),
		WithBatchTimeout(10 * time.Millisecond), WithRequestTimeout(30 * time.Second)}, opts...)
	o, err := New(logger, opts...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = o.Stop(context.Background()) })
	ctx, p := counttest.Held(t)
	require.NoError(t, o.WriteLog(ctx, output.LogRecord{Message: "x"}))
	p.Commit()
	return p
}

// TestOTLPGrpc_TLSConfigAloneUsesTLS pins that a TLS config is used without any
// further option, and that it checks the certificate of the server.
func TestOTLPGrpc_TLSConfigAloneUsesTLS(t *testing.T) {
	ca, other := tlstest.NewCA(t), tlstest.NewCA(t)
	port := tlsServer(t, ca.Issue(t, "127.0.0.1"))

	trusted := WithTLSConfig(&tls.Config{RootCAs: ca.Pool, MinVersion: tls.VersionTLS12})
	requireSettled(t, writeOne(t, zap.NewNop(), port, trusted), true)

	untrusted := WithTLSConfig(&tls.Config{RootCAs: other.Pool, MinVersion: tls.VersionTLS12})
	requireSettled(t, writeOne(t, zap.NewNop(), port, untrusted), false)
}

// TestOTLPGrpc_FirstBytes pins what goes out first: a TLS handshake with a TLS
// config, and plain HTTP/2 without one or when WithInsecure turns it off.
func TestOTLPGrpc_FirstBytes(t *testing.T) {
	const clientHello, http2 = "\x16\x03", "PR"
	tlsConfig := WithTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12})
	for name, tc := range map[string]struct {
		opts []OTLPGrpcOption
		want string
	}{
		"tls config":                    {[]OTLPGrpcOption{tlsConfig}, clientHello},
		"tls config, insecure false":    {[]OTLPGrpcOption{tlsConfig, WithInsecure(false)}, clientHello},
		"tls config, insecure":          {[]OTLPGrpcOption{tlsConfig, WithInsecure(true)}, http2},
		"no tls config":                 {nil, http2},
		"no tls config, insecure false": {[]OTLPGrpcOption{WithInsecure(false)}, http2},
	} {
		t.Run(name, func(t *testing.T) {
			lis, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			t.Cleanup(func() { _ = lis.Close() })
			first := make(chan string, 1)
			go func() {
				conn, err := lis.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				b := make([]byte, 2)
				_, _ = io.ReadFull(conn, b)
				first <- string(b)
			}()
			core, logs := observer.New(zap.InfoLevel)
			writeOne(t, zap.New(core), portOf(t, lis), tc.opts...)
			started := logs.FilterMessage("Starting OTLP gRPC output").All()
			require.Len(t, started, 1)
			require.Equal(t, tc.want == clientHello, started[0].ContextMap()["tls_enabled"])
			select {
			case got := <-first:
				require.Equal(t, tc.want, got)
			case <-time.After(5 * time.Second):
				t.Fatal("the output never connected")
			}
		})
	}
}

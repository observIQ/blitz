package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/internal/tlstest"
	"github.com/observiq/blitz/output"
)

type acceptLogs struct {
	collectorlogs.UnimplementedLogsServiceServer
}

func (acceptLogs) Export(context.Context, *collectorlogs.ExportLogsServiceRequest) (*collectorlogs.ExportLogsServiceResponse, error) {
	return &collectorlogs.ExportLogsServiceResponse{}, nil
}

// otlpServer starts a collector and returns its port. Without options it
// accepts only plain text.
func otlpServer(t *testing.T, opts ...grpc.ServerOption) int {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer(opts...)
	collectorlogs.RegisterLogsServiceServer(srv, acceptLogs{})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().(*net.TCPAddr).Port
}

// delivers builds the output of cfg, sends it one record, and reports whether
// the record arrived.
func delivers(t *testing.T, cfg *config.Config) bool {
	t.Helper()
	require.NoError(t, cfg.Validate())
	out, _, err := buildOutputs(zap.NewNop(), cfg.EffectiveOutputs(), embed.NopTelemetry())
	require.NoError(t, err)
	t.Cleanup(func() { _ = out.Stop(context.Background()) })
	ctx, p := counttest.Held(t)
	require.NoError(t, out.(output.LogWriter).WriteLog(ctx, output.LogRecord{Message: "x"}))
	p.Commit()
	require.True(t, counttest.Settled(p))
	return p.Delivered()
}

// TestOTLPGrpcEnableTLSAlone pins that enableTLS by itself, from each config
// source, reaches a collector that accepts only TLS, and that a server
// certificate from another CA stops the records.
func TestOTLPGrpcEnableTLSAlone(t *testing.T) {
	ca, other := tlstest.NewCA(t), tlstest.NewCA(t)
	cert := ca.Issue(t, "127.0.0.1")
	port := otlpServer(t, grpc.Creds(credentials.NewServerTLSFromCert(&cert)))
	single := func(tls, caFile string) string {
		return fmt.Sprintf("output:\n  type: otlp-grpc\n  otlp-grpc:\n    host: 127.0.0.1\n    port: %d\n%s    tls:\n      ca: ['%s']\n", port, tls, caFile)
	}
	load := func(t *testing.T, yaml string) *config.Config {
		t.Helper()
		cfg, err := loadConfig(viper.GetViper(), writeConfig(t, yaml))
		require.NoError(t, err)
		return cfg
	}
	t.Run("yaml", func(t *testing.T) {
		require.True(t, delivers(t, load(t, single("    enableTLS: true\n", ca.File))))
	})
	t.Run("environment variable", func(t *testing.T) {
		t.Setenv("BLITZ_OUTPUT_OTLP_GRPC_ENABLE_TLS", "true")
		require.True(t, delivers(t, load(t, single("", ca.File))))
	})
	t.Run("flag", func(t *testing.T) {
		setFlag(t, "output-otlp-grpc-enable-tls", "true")
		require.True(t, delivers(t, load(t, single("", ca.File))))
	})
	t.Run("outputs entry", func(t *testing.T) {
		require.True(t, delivers(t, load(t, fmt.Sprintf(
			"outputs:\n  - type: otlp-grpc\n    otlp-grpc:\n      host: 127.0.0.1\n      port: %d\n      enableTLS: true\n      tls:\n        ca: ['%s']\n", port, ca.File))))
	})
	t.Run("another CA", func(t *testing.T) {
		require.False(t, delivers(t, load(t, single("    enableTLS: true\n", other.File))))
	})
	t.Run("without enableTLS", func(t *testing.T) {
		require.False(t, delivers(t, load(t, single("", ca.File))), "the server accepts only TLS")
	})
}

// TestOTLPGrpcPlainText pins that without enableTLS the records go out as plain
// text, whatever tls.insecure says.
func TestOTLPGrpcPlainText(t *testing.T) {
	port := otlpServer(t)
	for _, tls := range []string{"", "    tls:\n      insecure: false\n", "    tls:\n      insecure: true\n"} {
		cfg, err := loadConfig(viper.GetViper(), writeConfig(t, fmt.Sprintf(
			"output:\n  type: otlp-grpc\n  otlp-grpc:\n    host: 127.0.0.1\n    port: %d\n%s", port, tls)))
		require.NoError(t, err)
		require.True(t, delivers(t, cfg), "%q", tls)
	}
}

// TestOTLPGrpcInsecureWithTLS pins that tls.insecure from each config source is
// an error beside enableTLS, and has no effect without it.
func TestOTLPGrpcInsecureWithTLS(t *testing.T) {
	const yaml = "output:\n  type: otlp-grpc\n  otlp-grpc:\n    enableTLS: %t\n%s"
	for name, set := range map[string]func(t *testing.T) string{
		"yaml": func(*testing.T) string { return "    tls:\n      insecure: true\n" },
		"environment variable": func(t *testing.T) string {
			t.Setenv("BLITZ_OUTPUT_OTLP_GRPC_TLS_INSECURE", "true")
			return ""
		},
		"flag": func(t *testing.T) string {
			setFlag(t, "otlp-grpc-tls-insecure", "true")
			return ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			more := set(t)
			for _, enableTLS := range []bool{true, false} {
				cfg, err := loadConfig(viper.GetViper(), writeConfig(t, fmt.Sprintf(yaml, enableTLS, more)))
				require.NoError(t, err)
				require.True(t, cfg.Output.OTLPGrpc.Insecure)
				if !enableTLS {
					require.NoError(t, cfg.Validate())
					continue
				}
				require.ErrorContains(t, cfg.Validate(), "tls.insecure turns TLS off")
				require.ErrorContains(t, cfg.Validate(), "enableTLS")
				require.ErrorContains(t, cfg.Validate(), "tls.skipVerify skips only the check of the server certificate")
			}
		})
	}
}

// tlsLineServer starts a server that accepts only TLS, and returns its port. For each
// connection the channel gets the first line, or the error that ended it before.
func tlsLineServer(t *testing.T, cert tls.Certificate) (int, <-chan any) {
	t.Helper()
	lis, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	require.NoError(t, err)
	t.Cleanup(func() { _ = lis.Close() })
	got := make(chan any, 100)
	go func() {
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadString('\n')
				if err != nil {
					got <- err
					return
				}
				got <- line
			}()
		}
	}()
	return lis.Addr().(*net.TCPAddr).Port, got
}

// TestTLSOverTCP pins that enableTLS and a CA are enough for the outputs that send over
// TCP, and that the certificate has to be from that CA and name the configured host.
func TestTLSOverTCP(t *testing.T) {
	ca, other := tlstest.NewCA(t), tlstest.NewCA(t)
	for typ, more := range map[string]string{"tcp": "", "syslog": "    transport: tcp\n"} {
		for name, tc := range map[string]struct {
			host       string
			cert       tls.Certificate
			skipVerify bool
			arrives    bool
		}{
			"address":                 {host: "127.0.0.1", cert: ca.Issue(t, "127.0.0.1"), arrives: true},
			"name":                    {host: "localhost", cert: ca.Issue(t, "localhost"), arrives: true},
			"another host":            {host: "127.0.0.1", cert: ca.Issue(t, "blitz.example")},
			"another CA":              {host: "127.0.0.1", cert: other.Issue(t, "127.0.0.1")},
			"another CA, skip verify": {host: "127.0.0.1", cert: other.Issue(t, "blitz.example"), skipVerify: true, arrives: true},
		} {
			t.Run(typ+" "+name, func(t *testing.T) {
				port, got := tlsLineServer(t, tc.cert)
				cfg, err := loadConfig(viper.GetViper(), writeConfig(t, fmt.Sprintf(
					"output:\n  type: %[1]s\n  %[1]s:\n    host: %[2]s\n    port: %[3]d\n%[4]s    enableTLS: true\n    tls:\n      ca: ['%[5]s']\n      skipVerify: %[6]t\n",
					typ, tc.host, port, more, ca.File, tc.skipVerify)))
				require.NoError(t, err)
				require.NoError(t, cfg.Validate())
				out, _, err := buildOutputs(zap.NewNop(), cfg.EffectiveOutputs(), embed.NopTelemetry())
				require.NoError(t, err)
				t.Cleanup(func() { _ = out.Stop(context.Background()) })
				require.NoError(t, out.(output.LogWriter).WriteLog(context.Background(), output.LogRecord{Message: "hello"}))
				select {
				case first := <-got:
					if tc.arrives {
						require.Contains(t, first, "hello")
						return
					}
					require.ErrorContains(t, first.(error), "bad certificate")
				case <-time.After(15 * time.Second):
					t.Fatal("the output made no connection")
				}
			})
		}
	}
}

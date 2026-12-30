package main

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	blitzconfig "github.com/observiq/blitz/config"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/dtlstest"
	"github.com/observiq/blitz/internal/tlstest"
	"github.com/observiq/blitz/output"
	"github.com/pion/dtls/v3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestSyslogDTLSFromConfiguration goes from the YAML to a DTLS server that asks for a
// client certificate, for output and for an entry of outputs, with and without the
// settings that have defaults.
func TestSyslogDTLSFromConfiguration(t *testing.T) {
	ca, clients := tlstest.NewCA(t), tlstest.NewCA(t)
	cert := ca.Issue(t, "127.0.0.1")
	clientCert, clientKey := tlstest.WriteFiles(t, clients.IssueClient(t))
	const settings = `
%[1]stype: syslog
%[1]ssyslog:
%[1]s  host: 127.0.0.1
%[1]s  port: %[2]s
%[1]s  enableTLS: true%[4]s
%[1]s  tls:
%[1]s    ca: [%[3]s]
%[1]s    cert: %[5]s
%[1]s    key: %[6]s
`
	for name, tc := range map[string]struct{ before, indent, more string }{
		"output":         {"output:", "  ", "\n    transport: udp"},
		"output default": {"output:", "  ", ""},
		"outputs":        {"outputs:\n  -", "    ", ""},
	} {
		t.Run(name, func(t *testing.T) {
			server := dtlstest.NewServer(t, cert, dtls.WithClientAuth(dtls.RequireAndVerifyClientCert), dtls.WithClientCAs(clients.Pool))
			_, port, err := net.SplitHostPort(server.Addr())
			require.NoError(t, err)
			yaml := tc.before + fmt.Sprintf(settings, tc.indent, port, ca.File, tc.more, clientCert, clientKey)
			if strings.HasSuffix(tc.before, "-") {
				yaml = strings.Replace(yaml, "-\n    type", "- type", 1)
			}
			cfg, err := blitzconfig.Load([]byte(yaml), blitzconfig.LoadOpts{})
			require.NoError(t, err)

			out, _, err := buildOutputs(zap.NewNop(), cfg.EffectiveOutputs(), embed.NopTelemetry())
			require.NoError(t, err)
			require.NoError(t, out.(output.LogWriter).WriteLog(context.Background(), output.LogRecord{Message: "hello"}))
			require.Eventually(t, func() bool { return len(server.Messages()) == 1 }, 15*time.Second, 5*time.Millisecond)
			require.True(t, strings.HasSuffix(server.Messages()[0], " hello"))
			require.NoError(t, out.Stop(context.Background()))
		})
	}
}

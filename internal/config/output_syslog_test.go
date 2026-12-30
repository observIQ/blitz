package config

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestSyslogOutputConfig_TLS pins that enableTLS checks the TLS settings on every
// transport, and what DTLS cannot do.
func TestSyslogOutputConfig_TLS(t *testing.T) {
	missing := TLS{CertificateAuthority: []string{filepath.Join(t.TempDir(), "missing.pem")}}
	for name, tc := range map[string]struct {
		cfg     SyslogOutputConfig
		wantErr string
	}{
		"dtls":                           {cfg: SyslogOutputConfig{Transport: "udp", EnableTLS: true}},
		"dtls 1.2":                       {cfg: SyslogOutputConfig{Transport: "udp", EnableTLS: true, TLS: TLS{MinTLSVersion: TLSVersion12}}},
		"dtls 1.3":                       {cfg: SyslogOutputConfig{Transport: "udp", EnableTLS: true, TLS: TLS{MinTLSVersion: TLSVersion13}}, wantErr: "DTLS 1.3 is not supported"},
		"dtls 1.3, default transport":    {cfg: SyslogOutputConfig{EnableTLS: true, TLS: TLS{MinTLSVersion: TLSVersion13}}, wantErr: "DTLS 1.3 is not supported"},
		"dtls 1.3, capital letters":      {cfg: SyslogOutputConfig{Transport: "UDP", EnableTLS: true, TLS: TLS{MinTLSVersion: TLSVersion13}}, wantErr: "DTLS 1.3 is not supported"},
		"dtls, bad version":              {cfg: SyslogOutputConfig{EnableTLS: true, TLS: TLS{MinTLSVersion: "1.1"}}, wantErr: "invalid tls version"},
		"dtls, missing authority":        {cfg: SyslogOutputConfig{EnableTLS: true, TLS: missing}, wantErr: "certificate authority"},
		"dtls, limit too small":          {cfg: SyslogOutputConfig{EnableTLS: true, MaxDatagramBytes: 127}, wantErr: "maxDatagramBytes must be at least 128"},
		"dtls, smallest limit":           {cfg: SyslogOutputConfig{EnableTLS: true, MaxDatagramBytes: 128}},
		"udp, unused TLS settings":       {cfg: SyslogOutputConfig{MaxDatagramBytes: 1, TLS: TLS{MinTLSVersion: TLSVersion13}}},
		"tcp 1.3":                        {cfg: SyslogOutputConfig{Transport: "tcp", EnableTLS: true, MaxDatagramBytes: 1, TLS: TLS{MinTLSVersion: TLSVersion13}}},
		"tcp, missing authority":         {cfg: SyslogOutputConfig{Transport: "tcp", EnableTLS: true, TLS: missing}, wantErr: "certificate authority"},
		"tcp without TLS, unused values": {cfg: SyslogOutputConfig{Transport: "tcp", TLS: missing}},
	} {
		t.Run(name, func(t *testing.T) {
			tc.cfg.Host, tc.cfg.Port = "127.0.0.1", 6514
			err := tc.cfg.Validate()
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

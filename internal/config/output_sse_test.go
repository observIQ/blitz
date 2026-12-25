package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSSEOutputConfigValidate(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  SSEOutputConfig
		want string
	}{
		{"valid", SSEOutputConfig{ListenAddress: "127.0.0.1:8080", Path: "/events"}, ""},
		{"empty uses defaults", SSEOutputConfig{}, ""},
		{"every interface", SSEOutputConfig{ListenAddress: ":8080", Path: "/"}, ""},
		{"no port", SSEOutputConfig{ListenAddress: "0.0.0.0"}, "the listen address is not a valid host:port"},
		{"no slash", SSEOutputConfig{Path: "events"}, `the path must start with '/', got "events"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

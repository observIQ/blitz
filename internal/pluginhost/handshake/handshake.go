// Package handshake holds what Blitz and a plugin have to agree on before the
// first call. It is separate from the host so that a plugin can use it without
// linking the host.
package handshake

import goplugin "github.com/hashicorp/go-plugin"

// MaxMessageSize is the largest message either side accepts, in bytes.
const MaxMessageSize = 64 << 20

// StdinVariable is the environment variable with which the host promises to hold
// the plugin's standard input open for as long as it wants the plugin to run. The
// value is then StdinHeld, and the plugin exits when standard input ends. Without
// that promise the end means nothing: other go-plugin clients hand over their own
// standard input, which can be empty. The cookie cannot tell, since those clients
// set it too.
const (
	StdinVariable = "BLITZ_PLUGIN_STDIN"
	StdinHeld     = "held"
)

// Config returns the go-plugin handshake. ProtocolVersion stays 1 for good: the
// version of the plugin interface is negotiated in Describe. The cookie only
// lets a plugin that a person starts by hand say what it is. It is not a secret.
func Config() goplugin.HandshakeConfig {
	return goplugin.HandshakeConfig{
		ProtocolVersion:  1,
		MagicCookieKey:   "BLITZ_PLUGIN",
		MagicCookieValue: "4b1f0c52-6a0e-4d0b-9a55-0f6f3f7f2f6e",
	}
}

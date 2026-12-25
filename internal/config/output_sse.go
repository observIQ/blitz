package config

import (
	"fmt"
	"net"
	"strings"
)

// Default sse output configuration values.
const (
	// DefaultSSEListenAddress is on every interface, since the client under test is usually
	// on another host or in another container.
	DefaultSSEListenAddress = "0.0.0.0:8080"
	// DefaultSSEPath is where the event stream is.
	DefaultSSEPath = "/events"
)

// SSEOutputConfig contains configuration for the sse output, a server for Server-Sent
// Events. There is no setting for slow clients, since the protocol has none.
type SSEOutputConfig struct {
	// ListenAddress is the host:port the server binds to.
	ListenAddress string `yaml:"listenAddress,omitempty" mapstructure:"listenAddress,omitempty"`
	// Path is the URL path of the event stream.
	Path string `yaml:"path,omitempty" mapstructure:"path,omitempty"`
}

// Validate validates the sse output configuration. Empty fields are allowed: the override
// system fills in the defaults.
func (c *SSEOutputConfig) Validate() error {
	if c.ListenAddress != "" {
		if _, _, err := net.SplitHostPort(c.ListenAddress); err != nil {
			return fmt.Errorf("the listen address is not a valid host:port: %w", err)
		}
	}
	if c.Path != "" && !strings.HasPrefix(c.Path, "/") {
		return fmt.Errorf("the path must start with '/', got %q", c.Path)
	}
	return nil
}

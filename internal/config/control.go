package config

import (
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/spf13/viper"
)

// The transports of the controller.
const (
	ControlTransportSocket = "socket"
	ControlTransportHTTP   = "http"
	ControlTransportHTTPS  = "https"
)

// DefaultControlAddress is where the controller listens with HTTP and HTTPS.
const DefaultControlAddress = "127.0.0.1:9180"

// ControlTokenEnv is the environment variable with the token of the controller. There
// is no flag or key for the token itself, so that it is not in the process list or in a
// configuration file that people share.
const ControlTokenEnv = "BLITZ_CONTROL_TOKEN" // #nosec G101 -- a name, not a credential

// Control configures the controller of a running Blitz, and how the blitz control
// command reaches it. See docs/control.md.
type Control struct {
	// Enabled starts the controller.
	Enabled bool `yaml:"enabled,omitempty" mapstructure:"enabled,omitempty"`
	// Transport is socket, http or https.
	Transport string `yaml:"transport,omitempty" mapstructure:"transport,omitempty"`
	// Socket is the path of the Unix socket. Empty is one of the user's own.
	Socket string `yaml:"socket,omitempty" mapstructure:"socket,omitempty"`
	// Address is the host:port for http and https.
	Address string `yaml:"address,omitempty" mapstructure:"address,omitempty"`
	// TokenFile is the path of a file with the token for http and https. Empty takes
	// the token from ControlTokenEnv.
	TokenFile string `yaml:"tokenFile,omitempty" mapstructure:"tokenFile,omitempty"`
	// TLS is the certificate for https.
	TLS ControlTLS `yaml:"tls,omitempty" mapstructure:"tls,omitempty"`
}

// ControlTLS is the certificate of the controller.
type ControlTLS struct {
	// Certificate is the path of the PEM certificate. The blitz control command trusts
	// it next to those that the system trusts.
	Certificate string `yaml:"cert,omitempty" mapstructure:"cert,omitempty"`
	// PrivateKey is the path of its PEM key.
	PrivateKey string `yaml:"key,omitempty" mapstructure:"key,omitempty"`
}

// Validate checks the settings of a controller. They are not used, and so not checked,
// while it is off.
func (c Control) Validate() error {
	if !c.Enabled {
		return nil
	}
	if err := c.ValidateAddress(); err != nil {
		return err
	}
	if c.Transport == ControlTransportHTTPS && (c.TLS.Certificate == "" || c.TLS.PrivateKey == "") {
		return errors.New("control.transport https needs control.tls.cert and control.tls.key")
	}
	return nil
}

// ValidateAddress checks the settings that say where the controller is, which is all
// that the blitz control command needs.
func (c Control) ValidateAddress() error {
	switch c.Transport {
	case ControlTransportSocket:
		return nil
	case ControlTransportHTTP, ControlTransportHTTPS:
	default:
		return fmt.Errorf("control.transport must be one of: socket, http, https; got %q", c.Transport)
	}
	host, port, err := net.SplitHostPort(c.Address)
	if err != nil || port == "" {
		return fmt.Errorf("control.address must be host:port, got %q", c.Address)
	}
	if host == "" {
		return fmt.Errorf("control.address needs a host, got %q", c.Address)
	}
	return nil
}

// ReadControl returns the control settings alone from v, so that the blitz control
// command does not depend on the rest of the configuration.
func ReadControl(v *viper.Viper) Control {
	return Control{
		Enabled:   v.GetBool("control.enabled"),
		Transport: v.GetString("control.transport"),
		Socket:    v.GetString("control.socket"),
		Address:   v.GetString("control.address"),
		TokenFile: v.GetString("control.tokenFile"),
		TLS: ControlTLS{
			Certificate: v.GetString("control.tls.cert"),
			PrivateKey:  v.GetString("control.tls.key"),
		},
	}
}

// controlOverrides creates the overrides of the controller.
func controlOverrides() []*Override {
	tokenFile := NewOverride("control.tokenFile", "path to a file with the token for the http and https controller (empty = the "+ControlTokenEnv+" environment variable)", "")
	tokenFile.Flag, tokenFile.Env = "control-token-file", ControlTokenEnv+"_FILE"
	return []*Override{
		NewOverride("control.enabled", "let blitz control and other clients change the load while blitz runs", false),
		NewOverride("control.transport", "how to reach the controller. One of: "+strings.Join([]string{ControlTransportSocket, ControlTransportHTTP, ControlTransportHTTPS}, "|"), ControlTransportSocket),
		NewOverride("control.socket", "path of the Unix socket of the controller, in a directory that only the user can open (empty = one of the user's own)", ""),
		NewOverride("control.address", "host:port of the controller for http, which has to be a loopback address, and https", DefaultControlAddress),
		tokenFile,
		NewOverride("control.tls.cert", "the path to the TLS certificate of the https controller", ""),
		NewOverride("control.tls.key", "the path to the TLS private key of the https controller", ""),
	}
}

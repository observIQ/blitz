package config

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/observiq/blitz/coordination"
)

// Coordination configures the link between Blitz instances that take part in
// one simulation. See docs/coordination.md.
type Coordination struct {
	// Servers are NATS server URLs, nats://host:port or tls://host:port. Empty
	// turns coordination off.
	Servers []string `yaml:"servers,omitempty" mapstructure:"servers,omitempty"`
	// Simulation isolates one group of instances from others on the same servers.
	Simulation string `yaml:"simulation,omitempty" mapstructure:"simulation,omitempty"`
	// Instance is this instance's name, unique in the simulation.
	Instance string `yaml:"instance,omitempty" mapstructure:"instance,omitempty"`
	// EnvironmentProvider names the instance that builds the simulated
	// environment, which every other instance then uses.
	EnvironmentProvider string `yaml:"environmentProvider,omitempty" mapstructure:"environmentProvider,omitempty"`
	// Partitions are the names of the instances that divide the machines of the
	// environment, the same list everywhere. Empty means that every instance
	// may describe every machine.
	Partitions []string `yaml:"partitions,omitempty" mapstructure:"partitions,omitempty"`
	// HeartbeatInterval is how often this instance reports that it is alive.
	HeartbeatInterval time.Duration `yaml:"heartbeatInterval,omitempty" mapstructure:"heartbeatInterval,omitempty"`
	// MemberTimeout is how long a silent instance stays a member.
	MemberTimeout time.Duration `yaml:"memberTimeout,omitempty" mapstructure:"memberTimeout,omitempty"`
	// StartTimeout is how long to wait at startup for a NATS server, and then
	// again for the environment.
	StartTimeout time.Duration `yaml:"startTimeout,omitempty" mapstructure:"startTimeout,omitempty"`
	// Username and Password authenticate with a user name.
	Username string `yaml:"username,omitempty" mapstructure:"username,omitempty"`
	Password string `yaml:"password,omitempty" mapstructure:"password,omitempty"`
	// Token authenticates with a shared token.
	Token string `yaml:"token,omitempty" mapstructure:"token,omitempty"`
	// CredentialsFile is the path of a NATS .creds file.
	CredentialsFile string `yaml:"credentialsFile,omitempty" mapstructure:"credentialsFile,omitempty"`
	// EnableTLS requires TLS, set up by TLS, on every connection.
	EnableTLS bool `yaml:"enableTLS,omitempty" mapstructure:"enableTLS,omitempty"`
	TLS       TLS  `yaml:"tls,omitempty" mapstructure:"tls,omitempty"`
}

// Enabled reports whether this instance coordinates with others.
func (c Coordination) Enabled() bool { return len(c.Servers) > 0 }

// Validate checks the settings. One that has no effect because another is missing is an
// error, since it shows that more was meant.
func (c Coordination) Validate() error {
	if c.TLS.Insecure {
		return errors.New("coordination.tls.insecure has no effect: leave out coordination.enableTLS for a connection without TLS, or set coordination.tls.skipVerify to not check the server's certificate")
	}
	if !c.Enabled() {
		if name := c.firstSet(); name != "" {
			return fmt.Errorf("coordination.%s is set but coordination.servers is empty", name)
		}
		return nil
	}
	if err := c.nodeConfig().Validate(); err != nil {
		return fmt.Errorf("coordination: %w", err)
	}
	if c.EnvironmentProvider == "" {
		return errors.New("coordination.environmentProvider is required: name the instance that builds the simulated environment for all of them")
	}
	if err := coordination.ValidateInstance(c.EnvironmentProvider); err != nil {
		return fmt.Errorf("coordination: environmentProvider: %w", err)
	}
	if err := c.validatePartitions(); err != nil {
		return err
	}
	if c.CredentialsFile != "" {
		if _, err := os.Stat(c.CredentialsFile); err != nil {
			return fmt.Errorf("coordination: credentialsFile: %w", err)
		}
	}
	if c.EnableTLS {
		if err := c.TLS.Validate(); err != nil {
			return fmt.Errorf("coordination TLS validation failed: %w", err)
		}
		return nil
	}
	if name := c.firstTLSSet(); name != "" {
		return fmt.Errorf("coordination.%s is set but coordination.enableTLS is off", name)
	}
	for i, s := range c.Servers {
		// The client would use TLS with default settings, not the configured ones.
		if strings.HasPrefix(strings.ToLower(s), "tls:") {
			return fmt.Errorf("coordination: servers[%d] is a tls:// URL, which needs coordination.enableTLS", i)
		}
	}
	return nil
}

func (c Coordination) validatePartitions() error {
	if len(c.Partitions) == 0 {
		return nil
	}
	for i, name := range c.Partitions {
		if err := coordination.ValidateInstance(name); err != nil {
			return fmt.Errorf("coordination: partitions[%d]: %w", i, err)
		}
		if slices.Contains(c.Partitions[:i], name) {
			return fmt.Errorf("coordination.partitions lists %q twice", name)
		}
	}
	if !slices.Contains(c.Partitions, c.Instance) {
		return fmt.Errorf("coordination.partitions does not list this instance, %q", c.Instance)
	}
	if !slices.Contains(c.Partitions, c.EnvironmentProvider) {
		return fmt.Errorf("coordination.partitions does not list the environment provider, %q", c.EnvironmentProvider)
	}
	return nil
}

// setting is a setting of the block, and whether its value is another than the default.
type setting struct {
	name string
	set  bool
}

func firstSet(settings []setting) string {
	for _, s := range settings {
		if s.set {
			return s.name
		}
	}
	return ""
}

// firstSet returns the name of a setting that is not at its default, or nothing. Servers
// is not among them.
func (c Coordination) firstSet() string {
	if name := firstSet([]setting{
		{"instance", c.Instance != ""},
		{"environmentProvider", c.EnvironmentProvider != ""},
		{"partitions", len(c.Partitions) > 0},
		{"simulation", c.Simulation != "" && c.Simulation != coordination.DefaultSimulation},
		{"heartbeatInterval", c.HeartbeatInterval != 0 && c.HeartbeatInterval != coordination.DefaultHeartbeatInterval},
		{"memberTimeout", c.MemberTimeout != 0 && c.MemberTimeout != coordination.DefaultMemberTimeout},
		{"startTimeout", c.StartTimeout != 0 && c.StartTimeout != coordination.DefaultStartTimeout},
		{"username", c.Username != ""},
		{"password", c.Password != ""},
		{"token", c.Token != ""},
		{"credentialsFile", c.CredentialsFile != ""},
		{"enableTLS", c.EnableTLS},
	}); name != "" {
		return name
	}
	return c.firstTLSSet()
}

// firstTLSSet is firstSet for the settings that need enableTLS.
func (c Coordination) firstTLSSet() string {
	return firstSet([]setting{
		{"tls.cert", c.TLS.Certificate != ""},
		{"tls.key", c.TLS.PrivateKey != ""},
		{"tls.ca", len(c.TLS.CertificateAuthority) > 0},
		{"tls.skipVerify", c.TLS.InsecureSkipVerify},
		{"tls.minVersion", c.TLS.MinTLSVersion != "" && c.TLS.MinTLSVersion != TLSVersion12},
	})
}

// nodeConfig is NodeConfig without the TLS part, which reads files.
func (c Coordination) nodeConfig() coordination.Config {
	return coordination.Config{
		Servers:           c.Servers,
		Simulation:        c.Simulation,
		Instance:          c.Instance,
		HeartbeatInterval: c.HeartbeatInterval,
		MemberTimeout:     c.MemberTimeout,
		StartTimeout:      c.StartTimeout,
		Username:          c.Username,
		Password:          c.Password,
		Token:             c.Token,
		CredentialsFile:   c.CredentialsFile,
	}
}

// NodeConfig returns the settings of the coordination.Node to run.
func (c Coordination) NodeConfig() (coordination.Config, error) {
	cfg := c.nodeConfig()
	if c.EnableTLS {
		var err error
		if cfg.TLS, err = c.TLS.Convert(); err != nil {
			return coordination.Config{}, fmt.Errorf("coordination TLS: %w", err)
		}
	}
	return cfg, nil
}

// coordinationOverrides creates the coordination overrides. The TLS ones are
// named like those of the outputs.
func coordinationOverrides() []*Override {
	return []*Override{
		NewOverride("coordination.servers", "NATS server URLs that connect this instance to others in one simulation (empty = off)", []string{}),
		NewOverride("coordination.simulation", "name of the simulation, which isolates it from others on the same NATS servers", coordination.DefaultSimulation),
		NewOverride("coordination.instance", "name of this instance, unique in the simulation", ""),
		NewOverride("coordination.environmentProvider", "name of the instance that builds the simulated environment for all of them", ""),
		NewOverride("coordination.partitions", "names of all instances, to give each its own part of the simulated machines (empty = every instance may describe every machine)", []string{}),
		NewOverride("coordination.heartbeatInterval", "how often this instance reports that it is alive", coordination.DefaultHeartbeatInterval),
		NewOverride("coordination.memberTimeout", "how long a silent instance stays part of the simulation", coordination.DefaultMemberTimeout),
		NewOverride("coordination.startTimeout", "how long to wait at startup for a NATS server, and then for the simulated environment", coordination.DefaultStartTimeout),
		NewOverride("coordination.username", "user name for the NATS servers", ""),
		NewOverride("coordination.password", "password for the NATS servers", ""),
		NewOverride("coordination.token", "token for the NATS servers", ""),
		NewOverride("coordination.credentialsFile", "path to a NATS .creds file", ""),
		{
			Field:   "coordination.enableTLS",
			Flag:    "coordination-enable-tls",
			Env:     "BLITZ_COORDINATION_ENABLE_TLS",
			Usage:   "enable TLS for NATS connections",
			Default: false,
		},
		{
			Field:   "coordination.tls.cert",
			Flag:    "coordination-tls-cert",
			Env:     "BLITZ_COORDINATION_TLS_CERT",
			Usage:   "the path to the TLS certificate for NATS connections",
			Default: "",
		},
		{
			Field:   "coordination.tls.key",
			Flag:    "coordination-tls-key",
			Env:     "BLITZ_COORDINATION_TLS_KEY",
			Usage:   "the path to the TLS private key for NATS connections",
			Default: "",
		},
		{
			Field:   "coordination.tls.ca",
			Flag:    "coordination-tls-ca",
			Env:     "BLITZ_COORDINATION_TLS_CA",
			Usage:   "the path to the TLS CA files for NATS connections",
			Default: []string{},
		},
		{
			Field:   "coordination.tls.skipVerify",
			Flag:    "coordination-tls-skip-verify",
			Env:     "BLITZ_COORDINATION_TLS_SKIP_VERIFY",
			Usage:   "whether to skip TLS verification for NATS connections",
			Default: false,
		},
		{
			Field:   "coordination.tls.minVersion",
			Flag:    "coordination-tls-min-version",
			Env:     "BLITZ_COORDINATION_TLS_MIN_VERSION",
			Usage:   "the minimum TLS version to use for NATS connections. One of: 1.2|1.3",
			Default: "1.2",
		},
	}
}

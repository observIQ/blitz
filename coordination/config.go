package coordination

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"time"
)

// Defaults for the Config fields that have one.
const (
	DefaultSimulation        = "default"
	DefaultHeartbeatInterval = 2 * time.Second
	DefaultMemberTimeout     = 10 * time.Second
	DefaultStartTimeout      = 30 * time.Second
)

// maxNameLength bounds every name that goes into a subject or a header.
const maxNameLength = 128

var (
	// tokenPattern is one NATS subject token without wildcards.
	tokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	// namePattern is one or more tokens joined by dots.
	namePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$`)
)

// Config configures a Node.
type Config struct {
	// Servers are the NATS server URLs, nats://host:port or tls://host:port.
	// Credentials do not go here; see Username, Token and CredentialsFile.
	Servers []string
	// Simulation isolates one group of instances from any other on the same
	// NATS servers.
	Simulation string
	// Instance identifies this instance and must be unique in the simulation.
	// Keep it stable between runs: orderings are derived from it.
	Instance string

	// HeartbeatInterval is how often the instance reports that it is alive.
	HeartbeatInterval time.Duration
	// MemberTimeout is how long an instance may stay silent before the others
	// drop it. Give every instance the same value.
	MemberTimeout time.Duration
	// StartTimeout bounds how long Start waits for a NATS server.
	StartTimeout time.Duration

	// Username and Password authenticate with a user name.
	Username string
	Password string
	// Token authenticates with a shared token.
	Token string
	// CredentialsFile is a NATS .creds file (a user JWT and its key).
	CredentialsFile string
	// TLS, when set, makes TLS required on every connection.
	TLS *tls.Config
}

// Validate reports the first problem with the configuration. Errors never
// include a server URL or a credential.
func (c Config) Validate() error {
	if len(c.Servers) == 0 {
		return errors.New("at least one server is required")
	}
	for i, s := range c.Servers {
		if err := validateServer(s); err != nil {
			return fmt.Errorf("servers[%d]: %w", i, err)
		}
	}
	if err := validateToken("simulation", c.Simulation); err != nil {
		return err
	}
	if err := validateToken("instance", c.Instance); err != nil {
		return err
	}
	if c.HeartbeatInterval <= 0 {
		return fmt.Errorf("heartbeatInterval must be greater than 0, got %s", c.HeartbeatInterval)
	}
	// One late heartbeat must not drop a live instance. Subtract, since
	// doubling a huge interval would overflow.
	if c.MemberTimeout-c.HeartbeatInterval < c.HeartbeatInterval {
		return fmt.Errorf("memberTimeout must be at least twice heartbeatInterval (%s), got %s", c.HeartbeatInterval, c.MemberTimeout)
	}
	if c.StartTimeout <= 0 {
		return fmt.Errorf("startTimeout must be greater than 0, got %s", c.StartTimeout)
	}
	if (c.Username == "") != (c.Password == "") {
		return errors.New("username and password must be set together")
	}
	methods := 0
	for _, set := range []bool{c.Username != "", c.Token != "", c.CredentialsFile != ""} {
		if set {
			methods++
		}
	}
	if methods > 1 {
		return errors.New("set only one of username and password, token, or credentialsFile")
	}
	return nil
}

// CheckConfig returns an error that names the first setting of c with another value than
// the Node was created with. It is for a caller that gets the two separately. It does not
// compare StartTimeout, which matters only to Start, nor the certificates in TLS, which
// can be renewed.
func (n *Node) CheckConfig(c Config) error {
	bothTLS := c.TLS != nil && n.cfg.TLS != nil
	for _, s := range []struct {
		name string
		same bool
	}{
		{"servers", slices.Equal(c.Servers, n.cfg.Servers)},
		{"simulation", c.Simulation == n.cfg.Simulation},
		{"instance", c.Instance == n.cfg.Instance},
		{"heartbeatInterval", c.HeartbeatInterval == n.cfg.HeartbeatInterval},
		{"memberTimeout", c.MemberTimeout == n.cfg.MemberTimeout},
		{"username", c.Username == n.cfg.Username},
		{"password", c.Password == n.cfg.Password},
		{"token", c.Token == n.cfg.Token},
		{"credentialsFile", c.CredentialsFile == n.cfg.CredentialsFile},
		{"enableTLS", (c.TLS != nil) == (n.cfg.TLS != nil)},
		{"tls.skipVerify", !bothTLS || c.TLS.InsecureSkipVerify == n.cfg.TLS.InsecureSkipVerify},
		{"tls.minVersion", !bothTLS || c.TLS.MinVersion == n.cfg.TLS.MinVersion},
	} {
		if !s.same {
			return fmt.Errorf("coordination.%s is not what the node was created with", s.name)
		}
	}
	return nil
}

// validateServer checks one server URL. It keeps url.Parse's error out of its
// own, since that repeats the URL and any password in it.
func validateServer(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || (u.Scheme != "nats" && u.Scheme != "tls") {
		return errors.New("must be a URL such as nats://host:4222 or tls://host:4222")
	}
	if u.User != nil {
		return errors.New("must not contain credentials, use the username, token or credentialsFile setting")
	}
	return nil
}

func validateToken(field, v string) error {
	if v == "" {
		return fmt.Errorf("%s is required", field)
	}
	if len(v) > maxNameLength || !tokenPattern.MatchString(v) {
		return fmt.Errorf("%s must be at most %d letters, digits, hyphens or underscores, got %q", field, maxNameLength, v)
	}
	return nil
}

// validateName checks the name of a state or document, a topic or a payload type.
func validateName(field, v string) error {
	if len(v) > maxNameLength || !namePattern.MatchString(v) {
		return fmt.Errorf("%s must be dot-separated letters, digits, hyphens or underscores, at most %d characters, got %q", field, maxNameLength, v)
	}
	return nil
}

// ValidateInstance checks an instance name.
func ValidateInstance(name string) error { return validateToken("instance name", name) }

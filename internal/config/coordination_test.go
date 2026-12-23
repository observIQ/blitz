package config

import (
	"crypto/tls"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/coordination"
	"github.com/stretchr/testify/require"
)

func validCoordination() Coordination {
	return Coordination{
		Servers:             []string{"nats://127.0.0.1:4222"},
		Simulation:          "sim",
		Instance:            "a",
		EnvironmentProvider: "a",
		HeartbeatInterval:   time.Second,
		MemberTimeout:       5 * time.Second,
		StartTimeout:        time.Second,
	}
}

func TestCoordinationValidate(t *testing.T) {
	require.NoError(t, Coordination{}.Validate(), "off")
	require.False(t, Coordination{}.Enabled())
	require.NoError(t, validCoordination().Validate())
	require.True(t, validCoordination().Enabled())

	for name, tc := range map[string]struct {
		edit func(*Coordination)
		want string
	}{
		"provider without servers": {func(c *Coordination) { *c = Coordination{EnvironmentProvider: "a"} }, "coordination.environmentProvider is set but coordination.servers is empty"},
		"node config":              {func(c *Coordination) { c.Instance = "" }, "coordination: instance is required"},
		"no provider":              {func(c *Coordination) { c.EnvironmentProvider = "" }, "coordination.environmentProvider is required"},
		"bad provider":             {func(c *Coordination) { c.EnvironmentProvider = "a b" }, "coordination: environmentProvider"},
		"partitions, no servers":   {func(c *Coordination) { *c = Coordination{Partitions: []string{"a"}} }, "coordination.partitions is set but coordination.servers is empty"},
		"partition name":           {func(c *Coordination) { c.Partitions = []string{"a", "b c"} }, "coordination: partitions[1]"},
		"partition twice":          {func(c *Coordination) { c.Partitions = []string{"a", "b", "a"} }, `coordination.partitions lists "a" twice`},
		"instance not a partition": {func(c *Coordination) { c.Instance, c.Partitions = "c", []string{"a", "b"} }, `coordination.partitions does not list this instance, "c"`},
		"provider not a partition": {func(c *Coordination) { c.EnvironmentProvider, c.Partitions = "c", []string{"a", "b"} }, `coordination.partitions does not list the environment provider, "c"`},
		"missing credentials file": {func(c *Coordination) { c.CredentialsFile = "/does/not/exist" }, "coordination: credentialsFile"},
		"tls server without tls":   {func(c *Coordination) { c.Servers = []string{"nats://x", "tls://y"} }, "coordination.enableTLS"},
		"bad tls":                  {func(c *Coordination) { c.EnableTLS, c.TLS.Certificate = true, "x" }, "coordination TLS validation failed"},
	} {
		t.Run(name, func(t *testing.T) {
			c := validCoordination()
			tc.edit(&c)
			require.ErrorContains(t, c.Validate(), tc.want)
			cfg := &Config{Logging: Logging{Type: LoggingTypeStdout, Level: LogLevelInfo}, Generator: Generator{Type: GeneratorTypeNop}, Output: Output{Type: OutputTypeNop}, Metrics: Metrics{Port: 9100}, Coordination: c}
			require.ErrorContains(t, cfg.Validate(), tc.want, "reached from the whole config")
		})
	}

	c := validCoordination()
	c.EnvironmentProvider, c.Partitions = "b", []string{"b", "a"}
	require.NoError(t, c.Validate())
	c = validCoordination()
	c.TLS.MinTLSVersion = TLSVersion12
	require.NoError(t, c.Validate(), "the default is not a setting of the user")
	c.CredentialsFile = filepath.Join(t.TempDir(), "a.creds")
	require.NoError(t, os.WriteFile(c.CredentialsFile, nil, 0o600))
	require.NoError(t, c.Validate())
	c = validCoordination()
	c.EnableTLS, c.Servers = true, []string{"tls://y"}
	require.NoError(t, c.Validate())
}

// TestCoordinationRefusesSettingsWithoutEffect sets each setting on its own, without the
// one that it needs.
func TestCoordinationRefusesSettingsWithoutEffect(t *testing.T) {
	tlsSettings := map[string]func(*Coordination){
		"tls.cert":       func(c *Coordination) { c.TLS.Certificate = "x" },
		"tls.key":        func(c *Coordination) { c.TLS.PrivateKey = "x" },
		"tls.ca":         func(c *Coordination) { c.TLS.CertificateAuthority = []string{"x"} },
		"tls.skipVerify": func(c *Coordination) { c.TLS.InsecureSkipVerify = true },
		"tls.minVersion": func(c *Coordination) { c.TLS.MinTLSVersion = TLSVersion13 },
	}
	settings := map[string]func(*Coordination){
		"simulation":          func(c *Coordination) { c.Simulation = "sim" },
		"instance":            func(c *Coordination) { c.Instance = "a" },
		"environmentProvider": func(c *Coordination) { c.EnvironmentProvider = "a" },
		"partitions":          func(c *Coordination) { c.Partitions = []string{"a"} },
		"heartbeatInterval":   func(c *Coordination) { c.HeartbeatInterval = time.Second },
		"memberTimeout":       func(c *Coordination) { c.MemberTimeout = time.Second },
		"startTimeout":        func(c *Coordination) { c.StartTimeout = time.Second },
		"username":            func(c *Coordination) { c.Username = "u" },
		"password":            func(c *Coordination) { c.Password = "secret" },
		"token":               func(c *Coordination) { c.Token = "secret" },
		"credentialsFile":     func(c *Coordination) { c.CredentialsFile = "x" },
		"enableTLS":           func(c *Coordination) { c.EnableTLS = true },
	}
	maps.Copy(settings, tlsSettings)

	defaults := Coordination{
		Simulation: coordination.DefaultSimulation, HeartbeatInterval: coordination.DefaultHeartbeatInterval,
		MemberTimeout: coordination.DefaultMemberTimeout, StartTimeout: coordination.DefaultStartTimeout,
		TLS: TLS{MinTLSVersion: TLSVersion12},
	}
	require.NoError(t, defaults.Validate(), "what the command line fills in when the block is missing")
	for name, set := range settings {
		c := defaults
		set(&c)
		require.EqualError(t, c.Validate(), "coordination."+name+" is set but coordination.servers is empty")
	}
	for name, set := range tlsSettings {
		c := validCoordination()
		set(&c)
		require.EqualError(t, c.Validate(), "coordination."+name+" is set but coordination.enableTLS is off")
	}

	// Each setting has to be above, so that a new one is not forgotten.
	v := reflect.TypeFor[Coordination]()
	for i := range v.NumField() {
		name, _, _ := strings.Cut(v.Field(i).Tag.Get("yaml"), ",")
		if name != "servers" && name != "tls" {
			require.Contains(t, settings, name)
		}
	}
}

// TestCoordinationRefusesInsecure covers a setting that only the otlp-grpc output has a
// use for. Next to enableTLS a user could take it for skipVerify.
func TestCoordinationRefusesInsecure(t *testing.T) {
	for _, c := range []Coordination{{}, validCoordination(), {Servers: []string{"tls://y"}, EnableTLS: true}} {
		c.TLS.Insecure = true
		require.ErrorContains(t, c.Validate(), "coordination.tls.insecure")
	}
}

func TestOnlyTheProviderConfiguresTheEnvironment(t *testing.T) {
	cfg := &Config{Logging: Logging{Type: LoggingTypeStdout, Level: LogLevelInfo}, Generator: Generator{Type: GeneratorTypeNop}, Output: Output{Type: OutputTypeNop}, Metrics: Metrics{Port: 9100}}
	cfg.Environment.DomainName = "corp.example.com"
	require.NoError(t, cfg.Validate(), "without coordination, nothing joins")
	cfg.Coordination = validCoordination()
	require.NoError(t, cfg.Validate(), "the provider's own")
	cfg.Coordination.Instance = "b"
	require.EqualError(t, cfg.Validate(), `environment is set, but the instance "b" joins the environment that "a" builds (coordination.environmentProvider): leave it out here, and set it only on "a"`)
	cfg.Coordination.EnvironmentProvider = ""
	require.ErrorContains(t, cfg.Validate(), "coordination.environmentProvider is required", "what is missing comes first")
	cfg.Coordination.EnvironmentProvider, cfg.Coordination.Instance = "a", ""
	require.ErrorContains(t, cfg.Validate(), "instance is required")
	cfg.Coordination.Instance, cfg.Environment = "b", EnvironmentConfig{}
	require.NoError(t, cfg.Validate())
}

func TestCoordinationNodeConfig(t *testing.T) {
	c := validCoordination()
	c.Username, c.Password = "u", "p"
	got, err := c.NodeConfig()
	require.NoError(t, err)
	require.NoError(t, got.Validate())
	require.Equal(t, c.Servers, got.Servers)
	require.Equal(t, "sim", got.Simulation)
	require.Equal(t, "a", got.Instance)
	require.Equal(t, time.Second, got.HeartbeatInterval)
	require.Equal(t, 5*time.Second, got.MemberTimeout)
	require.Equal(t, time.Second, got.StartTimeout)
	require.Equal(t, "u", got.Username)
	require.Equal(t, "p", got.Password)
	require.Nil(t, got.TLS)

	c = validCoordination()
	c.Token, c.EnableTLS, c.TLS.MinTLSVersion = "t", true, TLSVersion12
	got, err = c.NodeConfig()
	require.NoError(t, err)
	require.Equal(t, "t", got.Token)
	require.Equal(t, uint16(tls.VersionTLS12), got.TLS.MinVersion)
	c = validCoordination()
	c.CredentialsFile = "f"
	got, err = c.NodeConfig()
	require.NoError(t, err)
	require.Equal(t, "f", got.CredentialsFile)

	c.EnableTLS, c.TLS.CertificateAuthority = true, []string{"/does/not/exist"}
	_, err = c.NodeConfig()
	require.ErrorContains(t, err, "coordination TLS")
}

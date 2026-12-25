package config

import (
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestControlValidate(t *testing.T) {
	cert := ControlTLS{Certificate: "c", PrivateKey: "k"}
	for want, c := range map[string]Control{
		"": {Transport: "nonsense"}, // It is off.
		`control.transport must be one of: socket, http, https; got "tcp"`: {Enabled: true, Transport: "tcp"},
		`control.address must be host:port, got "localhost"`:               {Enabled: true, Transport: "http", Address: "localhost"},
		`control.address must be host:port, got "localhost:"`:              {Enabled: true, Transport: "http", Address: "localhost:"},
		`control.address needs a host, got ":80"`:                          {Enabled: true, Transport: "https", Address: ":80", TLS: cert},
		"control.transport https needs control.tls.cert and control.tls.key": {
			Enabled: true, Transport: "https", Address: "a:80", TLS: ControlTLS{Certificate: "c"}},
	} {
		err := (&Config{Control: c}).Control.Validate()
		if want == "" {
			require.NoError(t, err)
			continue
		}
		require.EqualError(t, err, want)
	}
	for _, c := range []Control{
		{Enabled: true, Transport: "socket"},
		{Enabled: true, Transport: "http", Address: "localhost:80"},
		{Enabled: true, Transport: "https", Address: "a:80", TLS: cert},
	} {
		require.NoError(t, c.Validate())
	}

	cfg := defaultConfig(t)
	cfg.Control.Enabled, cfg.Control.Transport = true, "tcp"
	require.ErrorContains(t, cfg.Validate(), "control.transport")
}

func defaultConfig(t *testing.T) *Config {
	t.Helper()
	v := viper.New()
	SetDefaults(v)
	cfg := NewConfig()
	require.NoError(t, v.Unmarshal(cfg))
	return cfg
}

func TestReadControl(t *testing.T) {
	want := Control{Enabled: true, Transport: "https", Socket: "s", Address: "a", TokenFile: "f", TLS: ControlTLS{Certificate: "c", PrivateKey: "k"}}
	v := viper.New()
	SetDefaults(v)
	require.Equal(t, defaultConfig(t).Control, ReadControl(v))
	for key, value := range map[string]any{
		"enabled": true, "transport": "https", "socket": "s", "address": "a", "tokenFile": "f", "tls.cert": "c", "tls.key": "k",
	} {
		v.Set("control."+key, value)
	}
	require.Equal(t, want, ReadControl(v))
}

func TestNeedRestart(t *testing.T) {
	const secret = "do-not-show-this"
	// base has two entries of each list and a plugin.
	base := func() *Config {
		c := defaultConfig(t)
		c.Generators = []Generator{c.Generator, c.Generator}
		c.Outputs = []Output{c.Output, c.Output}
		seed := int64(1)
		c.Environment.SeedConfig.Shared = &seed
		c.Plugins = []Plugin{{Name: "acme", Settings: PluginSettings{values: &structpb.Struct{Fields: map[string]*structpb.Value{"password": structpb.NewStringValue("old")}}}}}
		return c
	}
	for name, tc := range map[string]struct {
		change func(c *Config)
		want   []string
	}{
		"nothing": {func(*Config) {}, nil},
		"the load": {func(c *Config) {
			c.Generator.JSON.Rate, c.Generator.HostMetrics.Rate = time.Minute, time.Minute
			c.Generators[1].Nginx.Workers, c.Generators[1].Nginx.Rate = 7, time.Minute
			c.Output.HEC.Workers, c.Output.HEC.BatchSize = 7, 7
			c.Outputs[1].HEC.Workers, c.Outputs[1].HEC.BatchSize = 7, 7
		}, nil},
		"workers of an output that keeps them": {func(c *Config) { c.Outputs[1].TCP.Workers = 7 }, []string{"outputs[1].tcp.workers"}},
		"credentials": {func(c *Config) {
			c.Outputs[0].HEC.Token, c.Coordination.Password = secret, secret
			c.Plugins[0].Settings.values.Fields["password"] = structpb.NewStringValue(secret)
		}, []string{"outputs[0].hec.token", "coordination.password", "plugins[0].config"}},
		"rate of a plugin":   {func(c *Config) { r := time.Second; c.Plugins[0].Rate = &r }, []string{"plugins[0].rate"}},
		"a shared struct":    {func(c *Config) { c.Output.HEC.TLS.InsecureSkipVerify = true }, []string{"output.hec.tls.skipVerify"}},
		"another entry":      {func(c *Config) { c.Generators = c.Generators[:1] }, []string{"generators"}},
		"a pointer":          {func(c *Config) { seed := int64(2); c.Environment.SeedConfig.Shared = &seed }, []string{"environment.seed_config.shared"}},
		"an equal pointer":   {func(c *Config) { seed := int64(1); c.Environment.SeedConfig.Shared = &seed }, nil},
		"a random seed":      {func(c *Config) { seed := int64(2); c.Environment.drawnSeed = &seed }, nil},
		"count and onFinish": {func(c *Config) { c.Generator.Count, c.OnFinish = 5, "idle" }, []string{"generator.count", "onFinish"}},
		"an empty list":      {func(c *Config) { c.Coordination.Servers = nil }, nil},
		"the domain":         {func(c *Config) { c.Environment.DomainType = "samba" }, []string{"environment.domain_type"}},
		"the controller":     {func(c *Config) { c.Control.Enabled = true }, []string{"control.enabled"}},
	} {
		t.Run(name, func(t *testing.T) {
			other := base()
			tc.change(other)
			require.Equal(t, tc.want, base().NeedRestart(other))
		})
	}
}

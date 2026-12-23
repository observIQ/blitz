package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/datagen"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

// loadPlugins decodes YAML the way both loaders do.
func loadPlugins(t *testing.T, yaml string) ([]Plugin, error) {
	t.Helper()
	v := viper.New()
	v.SetConfigType("yaml")
	require.NoError(t, v.ReadConfig(strings.NewReader(yaml)))
	cfg := NewConfig()
	require.NoError(t, v.Unmarshal(cfg))
	err := ApplyPlugins(v, []byte(yaml), cfg)
	return cfg.Plugins, err
}

func ptr[T any](v T) *T { return &v }

func TestApplyPluginsReadsEveryKey(t *testing.T) {
	plugins, err := loadPlugins(t, `
plugins:
  - name: acme-naming
  - name: acme-script
    path: /opt/acme/runner
    args: [--script, /opt/acme/a.lua, --port, 8080]
    seed: -9223372036854775808
    rate: 250ms
    priority: -2147483648
    datagen: [naming.hostname, seed.users]
    config:
      Site: north
  - Name: acme-empty
    path:
    args:
    seed:
    rate:
    priority:
    datagen:
    config:
`)
	require.NoError(t, err)
	require.Len(t, plugins, 3)
	require.Equal(t, Plugin{Name: "acme-naming"}, plugins[0])
	require.Equal(t, Plugin{Name: "acme-empty"}, plugins[2], "a key without a value counts as left out")

	full := plugins[1]
	require.JSONEq(t, `{"Site":"north"}`, protojson.Format(full.Settings.Struct()))
	full.Settings = PluginSettings{}
	require.Equal(t, Plugin{
		Name:     "acme-script",
		Path:     "/opt/acme/runner",
		Args:     []string{"--script", "/opt/acme/a.lua", "--port", "8080"},
		Seed:     ptr(int64(-9223372036854775808)),
		Rate:     ptr(250 * time.Millisecond),
		Priority: ptr(int32(-2147483648)),
		Datagen:  []string{"naming.hostname", "seed.users"},
	}, full)
}

func TestApplyPluginsWithoutPlugins(t *testing.T) {
	for _, yaml := range []string{"", "output:\n  type: nop\n", "plugins:\n", "plugins: []\n"} {
		plugins, err := loadPlugins(t, yaml)
		require.NoError(t, err, yaml)
		require.Empty(t, plugins, yaml)
	}
}

// TestPluginSettingsArriveUnchanged pins that a plugin's own configuration keeps
// its keys and its types, which viper would not do.
func TestPluginSettingsArriveUnchanged(t *testing.T) {
	plugins, err := loadPlugins(t, `
defaults: &defaults
  Region: eu
  Retries: 1
plugins:
  - name: acme
    config:
      <<: *defaults
      Retries: 2
      Backup: *defaults
      APIKey: AbC
      api_key: other
      Dotted.Key: 1
      8080: port
      Nested: {HostName: [One, {TwoB: 2}]}
      whole: 9007199254740992
      negative: -9007199254740992
      hex: 0x10
      huge float: 12345678901234567890.0
      tagged: !!float 5
      exponent: 1e300
      fraction: 0.1
      yes: true
      quoted number: "00123"
      quoted large: "9007199254740993"
      word: yes
      date: 2024-01-02
      moment: 2024-01-02T03:04:05Z
      nothing: null
      nothing written:
      empty text: ""
      empty list: []
      empty map: {}
`)
	require.NoError(t, err)
	require.Len(t, plugins, 1)
	require.JSONEq(t, `{
		"Region": "eu", "Retries": 2, "Backup": {"Region": "eu", "Retries": 1}, "APIKey": "AbC", "api_key": "other", "Dotted.Key": 1, "8080": "port",
		"Nested": {"HostName": ["One", {"TwoB": 2}]},
		"whole": 9007199254740992, "negative": -9007199254740992, "hex": 16,
		"huge float": 12345678901234567890, "tagged": 5.0, "exponent": 1e300, "fraction": 0.1, "yes": true,
		"quoted number": "00123", "quoted large": "9007199254740993", "word": "yes",
		"date": "2024-01-02", "moment": "2024-01-02T03:04:05Z",
		"nothing": null, "nothing written": null, "empty text": "", "empty list": [], "empty map": {}
	}`, protojson.Format(plugins[0].Settings.Struct()))
}

func TestPluginSettingsAreCopies(t *testing.T) {
	values := &structpb.Struct{Fields: map[string]*structpb.Value{"a": structpb.NewStringValue("b")}}
	s := NewPluginSettings(values)
	values.Fields["a"] = structpb.NewStringValue("changed")
	got := s.Struct()
	require.NotNil(t, got)
	got.Fields["a"] = structpb.NewStringValue("changed")
	require.Equal(t, "b", s.Struct().GetFields()["a"].GetStringValue())
	require.Nil(t, PluginSettings{}.Struct())
	require.Nil(t, NewPluginSettings(nil).Struct())
}

func TestApplyPluginsRefuses(t *testing.T) {
	entry := func(line string) string { return "plugins:\n  - name: acme\n    " + line + "\n" }
	setting := func(value string) string { return entry("config: {Outer: [{Key: " + value + "}]}") }
	const (
		tooLarge = "plugins[0].config.Outer[0].Key: this integer is too large"
		number   = "plugins[0].config.Outer[0].Key: not a number that a plugin can receive"
	)
	for name, tc := range map[string]struct{ yaml, want string }{
		"same list twice":       {"plugins: []\nPlugins: []\n", `configuration file: "plugins" is there twice`},
		"no list":               {"plugins: acme\n", "plugins must be a list of plugins"},
		"a map":                 {"plugins: {acme: {}}\n", "plugins must be a list of plugins"},
		"plain name":            {"plugins: [acme]\n", "plugins[0] must be a map of plugin settings"},
		"empty entry":           {"plugins:\n  -\n", "plugins[0] must be a map of plugin settings"},
		"misspelled key":        {entry("confg: {}"), `plugins[0]: unknown key "confg"`},
		"same key twice":        {entry("Path: /a\n    path: /b"), `plugins[0]: "path" is there twice`},
		"list for a name":       {"plugins:\n  - name: [a]\n", "plugins[0].name must be text"},
		"map for a path":        {entry("path: {a: b}"), "plugins[0].path must be text"},
		"text for args":         {entry("args: --verbose"), "plugins[0].args must be a list"},
		"map in args":           {entry("args: [{a: b}]"), "plugins[0].args[0] must be text"},
		"null in args":          {entry("args: [~]"), "plugins[0].args[0] must be text"},
		"text for a seed":       {entry("seed: random"), "plugins[0].seed must be an integer"},
		"fraction for a seed":   {entry("seed: 1.5"), "plugins[0].seed must be an integer"},
		"seed out of range":     {entry("seed: 9223372036854775808"), "plugins[0].seed must be an integer"},
		"rate without a unit":   {entry("rate: 5"), "plugins[0].rate must be a duration such as 500ms"},
		"rate that is no time":  {entry("rate: often"), "plugins[0].rate must be a duration such as 500ms"},
		"rate that is a list":   {entry("rate: [1s]"), "plugins[0].rate must be a duration such as 500ms"},
		"priority out of range": {entry("priority: 2147483648"), "plugins[0].priority must be an integer"},
		"text for datagen":      {entry("datagen: naming.hostname"), "plugins[0].datagen must be a list"},
		"list for config":       {entry("config: [a]"), "plugins[0].config must be a map"},
		"2^53 + 1":              {setting("9007199254740993"), tooLarge},
		"-(2^53 + 1)":           {setting("-9007199254740993"), tooLarge},
		"max uint64":            {setting("18446744073709551615"), tooLarge},
		"beyond uint64":         {setting("100000000000000000000000"), tooLarge},
		"infinity":              {setting(".inf"), number},
		"not a number":          {setting(".nan"), number},
		"null as a key":         {entry("config: {null: a}"), "plugins[0].config: a key is null, write it in quotes"},
		"custom tag":            {setting("!secret abc"), "plugins[0].config.Outer[0].Key: the YAML tag !secret is not supported"},
		"binary":                {setting("!!binary aGk="), "plugins[0].config.Outer[0].Key: the YAML tag !!binary is not supported"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadPlugins(t, tc.yaml)
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), "900719925474099", "a value can be a secret")
		})
	}
}

// TestPluginsVariableIsRefused pins that BLITZ_PLUGINS, which viper picks up like
// any other key, is not ignored.
func TestPluginsVariableIsRefused(t *testing.T) {
	t.Setenv("BLITZ_PLUGINS", "acme")
	v := viper.New()
	v.SetEnvPrefix("BLITZ")
	v.AutomaticEnv()
	require.ErrorContains(t, ApplyPlugins(v, nil, NewConfig()), "plugins must be a list of plugins")
}

func TestValidatePlugins(t *testing.T) {
	absolute, err := filepath.Abs("acme")
	require.NoError(t, err)
	require.NoError(t, validatePlugins([]Plugin{{Name: "acme"}, {Name: "a--b"}, {Name: "0-day", Path: absolute}}))

	for _, name := range []string{
		"", ".", "..", "../acme", "a/b", `a\b`, "/bin/sh", `C:\a`, "Acme", "acme.exe", "a b", "a\x00", "acme\n", "ácme",
	} {
		err := validatePlugins([]Plugin{{Name: name}})
		require.ErrorContains(t, err, fmt.Sprintf("plugins[0]: name %q", name))
	}
	for _, path := range []string{"acme", "./acme", "../acme", "~/acme", "$HOME/acme"} {
		require.ErrorContains(t, validatePlugins([]Plugin{{Name: "acme", Path: path}}), "has to be absolute")
	}

	for _, rate := range []time.Duration{0, -time.Second} {
		require.ErrorContains(t, validatePlugins([]Plugin{{Name: "acme"}, {Name: "b", Rate: &rate}}), "plugins[1]: rate must be positive, got "+rate.String())
	}
	require.NoError(t, validatePlugins([]Plugin{{Name: "acme", Rate: ptr(time.Nanosecond)}}))

	err = validatePlugins([]Plugin{{Name: "acme", Path: "x"}, {Name: "B"}, {Name: "acme"}, {Name: "acme"}})
	require.ErrorContains(t, err, `plugins[0]: path "x" has to be absolute`)
	require.ErrorContains(t, err, `plugins[1]: name "B"`)
	require.ErrorContains(t, err, `plugins[2]: name "acme" is already taken by plugins[0]`)
	require.ErrorContains(t, err, `plugins[3]: name "acme" is already taken by plugins[0]`)
	cfg := validConfig()
	require.NoError(t, cfg.Validate())
	cfg.Plugins = []Plugin{{Name: "acme"}, {Name: "acme"}}
	require.ErrorContains(t, cfg.Validate(), "already taken")
}

func validConfig() *Config {
	cfg := NewConfig()
	cfg.Logging.Type, cfg.Logging.Level = "stdout", "info"
	cfg.Generator.Type, cfg.Output.Type = GeneratorTypeNop, OutputTypeNop
	cfg.Metrics.Port = 9100
	return cfg
}

// TestPrintingAConfigHidesPluginSettings covers the ways a config ends up in a log
// by accident.
func TestPrintingAConfigHidesPluginSettings(t *testing.T) {
	plugins, err := loadPlugins(t, "plugins:\n  - name: acme\n    config: {token: hunter2}\n")
	require.NoError(t, err)
	require.Len(t, plugins, 1)
	require.Equal(t, "hunter2", plugins[0].Settings.Struct().GetFields()["token"].GetStringValue())
	cfg := &Config{Plugins: plugins}
	entry, err := zapcore.NewJSONEncoder(zapcore.EncoderConfig{}).EncodeEntry(zapcore.Entry{},
		[]zapcore.Field{zap.Any("config", cfg), zap.Any("plugin", plugins[0]), zap.Any("settings", plugins[0].Settings)})
	require.NoError(t, err)
	for _, text := range []string{
		entry.String(), fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg), fmt.Sprintf("%v %+v %#v", plugins[0], plugins[0], plugins[0]),
		fmt.Sprintf("%v %+v %#v", plugins[0].Settings, plugins[0].Settings, plugins[0].Settings),
	} {
		require.NotContains(t, text, "hunter2")
	}
}

func TestResolveSharedSeed(t *testing.T) {
	for _, configured := range []int64{0, 7, 1 << 40} {
		cfg := EnvironmentConfig{SeedConfig: EnvironmentSeedConfig{Shared: ptr(configured)}}
		require.Equal(t, configured, cfg.ResolveSharedSeed())
	}
	seen := map[int64]bool{}
	for _, configured := range []*int64{nil, nil, ptr(int64(-1)), ptr(int64(-5))} {
		cfg := EnvironmentConfig{SeedConfig: EnvironmentSeedConfig{Shared: configured}}
		seed := cfg.ResolveSharedSeed()
		require.GreaterOrEqual(t, seed, int64(0))
		require.Equal(t, configured, cfg.SeedConfig.Shared, "nobody takes it for one that the user set")
		require.Equal(t, seed, cfg.ResolveSharedSeed(), "a second call changes nothing")
		seen[seed] = true
	}
	require.Len(t, seen, 4, "random seeds differ")

	// The environment uses the same seed, and then others if that one will not do.
	var cfg EnvironmentConfig
	cfg.SeedConfig.Shared = ptr(int64(-1))
	first := cfg.ResolveSharedSeed()
	core, logs := observer.New(zap.InfoLevel)
	calls := 0
	_, err := cfg.BuildWith(t.Context(), zap.New(core), Needs{Bind: func(*datagen.Environment) error {
		if calls++; calls < 3 {
			return &datagen.SeedError{Err: errors.New("no host")}
		}
		return nil
	}}, nil)
	require.NoError(t, err)
	started := logs.FilterMessage("datagen seeds initialized").All()
	require.Len(t, started, 3)
	require.Equal(t, first, started[0].ContextMap()["shared"])
	require.NotEqual(t, first, started[1].ContextMap()["shared"])
	require.Equal(t, first, cfg.ResolveSharedSeed())
}

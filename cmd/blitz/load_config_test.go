package main

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/observiq/blitz/internal/config"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func writeConfig(t *testing.T, yaml string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "blitz.yaml")
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
	return path
}

// setFlag passes a CLI flag for the length of the test, as parsing it would.
func setFlag(t *testing.T, name, value string) {
	t.Helper()
	f := cliFlags.Lookup(name)
	require.NotNil(t, f, "--%s is not registered", name)
	def := f.Value.String()
	require.NoError(t, cliFlags.Set(name, value))
	t.Cleanup(func() {
		require.NoError(t, f.Value.Set(def))
		f.Changed = false
	})
}

// seedSources each set one environment.seed_config key from one config source
// and return the config file to load.
var seedSources = map[string]func(t *testing.T, key, value string) string{
	"flag": func(t *testing.T, key, value string) string {
		setFlag(t, seedFlag(key), value)
		return writeConfig(t, "generator:\n  type: json\n")
	},
	"env": func(t *testing.T, key, value string) string {
		t.Setenv(seedEnv(key), value)
		return writeConfig(t, "generator:\n  type: json\n")
	},
	"yaml": func(t *testing.T, key, value string) string {
		return writeConfig(t, "environment:\n  seed_config:\n    "+key+": "+value+"\n")
	},
}

func seedFlag(key string) string {
	return "environment-seed-config-" + strings.ReplaceAll(key, "_", "-")
}

func seedEnv(key string) string {
	return "BLITZ_ENVIRONMENT_SEED_CONFIG_" + strings.ToUpper(key)
}

// seedKeys returns every environment.seed_config YAML key with its value in
// cfg, so a key added later is covered without editing the tests.
func seedKeys(cfg config.EnvironmentSeedConfig) map[string]*int64 {
	keys := map[string]*int64{}
	v := reflect.ValueOf(cfg)
	for i := range v.NumField() {
		key, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("yaml"), ",")
		keys[key] = v.Field(i).Interface().(*int64)
	}
	return keys
}

// TestLoadConfigSeedPrecedence pins flag over environment variable over YAML
// for every seed key, and that a key no source sets stays omitted. It loads
// as run does, through the global viper the flags are bound to.
func TestLoadConfigSeedPrecedence(t *testing.T) {
	for key := range seedKeys(config.EnvironmentSeedConfig{}) {
		t.Run(key, func(t *testing.T) {
			path := writeConfig(t, "environment:\n  seed_config:\n    "+key+": 1\n")
			check := func(want int64, msg string) {
				t.Helper()
				cfg, err := loadConfig(viper.GetViper(), path)
				require.NoError(t, err)
				for k, got := range seedKeys(cfg.Environment.SeedConfig) {
					if k != key {
						require.Nil(t, got, "%s was not set", k)
						continue
					}
					require.NotNil(t, got, msg)
					require.Equal(t, want, *got, msg)
				}
			}
			check(1, "YAML alone")
			t.Setenv(seedEnv(key), "2")
			check(2, "the env var beats YAML")
			setFlag(t, seedFlag(key), "3")
			check(3, "the flag beats the env var and YAML")
		})
	}
}

// TestLoadConfigSeedValues pins the seed contract from each source, through to
// the built environment: 0 and a 64-bit value are used verbatim, and a
// negative or omitted value randomizes.
func TestLoadConfigSeedValues(t *testing.T) {
	const random = -1
	for source, set := range seedSources {
		for value, want := range map[string]int64{
			"0":                   0,
			"9223372036854775807": math.MaxInt64,
			"-5":                  random,
			"":                    random,
		} {
			t.Run(source+"/"+value, func(t *testing.T) {
				path := writeConfig(t, "generator:\n  type: json\n")
				if value != "" {
					path = set(t, "shared", value)
				}
				cfg, err := loadConfig(viper.GetViper(), path)
				require.NoError(t, err)
				core, logs := observer.New(zap.InfoLevel)
				_, err = cfg.Environment.Build(zap.New(core), nil, nil, 0)
				require.NoError(t, err)
				got := logs.FilterMessage("datagen seeds initialized").All()
				require.Len(t, got, 1)
				shared := got[0].ContextMap()["shared"]
				if want == random {
					require.Positive(t, shared, "a random seed, not 0 or the negative value")
					return
				}
				require.Equal(t, want, shared)
			})
		}
	}
}

// TestSeedFlagWithAnEmptySection has the YAML name the section and nothing in it, as with
// every seed commented out, or a value in its place.
func TestSeedFlagWithAnEmptySection(t *testing.T) {
	setFlag(t, seedFlag("shared"), "5")
	for _, yaml := range []string{"environment:\n", "environment:\n  seed_config:\n", "environment:\n  seed_config:\n    shared:\n"} {
		cfg, err := loadConfig(viper.GetViper(), writeConfig(t, yaml))
		require.NoError(t, err)
		require.NotNil(t, cfg.Environment.SeedConfig.Shared, yaml)
		require.Equal(t, int64(5), *cfg.Environment.SeedConfig.Shared)
	}
	_, err := loadConfig(viper.GetViper(), writeConfig(t, "environment:\n  seed_config: 5\n"))
	require.ErrorContains(t, err, "environment.seed_config has to be a section", "read by config.ReadConfig")
}

// TestSeedFlagRejectsANonNumber pins that a seed flag takes only a number, so
// a typo or an empty value cannot silently become a seed.
func TestSeedFlagRejectsANonNumber(t *testing.T) {
	for _, value := range []string{"abc", ""} {
		require.ErrorContains(t, cliFlags.Set("environment-seed-config-shared", value), "invalid argument", "%q", value)
	}
}

// TestLoadConfigKeeps64BitSeedFlags pins that an int64 flag reaches the config
// whole on 32-bit builds too, where viper's int conversion would zero it.
func TestLoadConfigKeeps64BitSeedFlags(t *testing.T) {
	setFlag(t, "generator-filegen-seed", "4294967297")
	cfg, err := loadConfig(viper.GetViper(), writeConfig(t, "generator:\n  type: json\n"))
	require.NoError(t, err)
	require.Equal(t, int64(4294967297), cfg.Generator.Filegen.Seed)
	// Holds on 64-bit test runners, where the truncation itself cannot show.
	require.IsType(t, "", viper.Get("generator.filegen.seed"), "viper converted the flag to int")
}

// TestLoadConfigDefaultsListSeeds pins that a list entry without a seed gets
// the random seed default rather than a deterministic 0.
func TestLoadConfigDefaultsListSeeds(t *testing.T) {
	cfg, err := loadConfig(viper.New(), writeConfig(t, "generators:\n  - type: hostmetrics\n"))
	require.NoError(t, err)
	require.Equal(t, int64(-1), cfg.Generators[0].HostMetrics.Seed)
}

// TestLoadConfigResolvesExpandedSeeds pins that a random seed on an entry
// expanding across OSes is resolved once at load.
func TestLoadConfigResolvesExpandedSeeds(t *testing.T) {
	cfg, err := loadConfig(viper.New(), writeConfig(t, "generators:\n  - type: hostmetrics\n    hostmetrics:\n      os: linux,windows\n"))
	require.NoError(t, err)
	require.GreaterOrEqual(t, cfg.Generators[0].HostMetrics.Seed, int64(0))
}

func TestLoadConfigReportsAnUnreadableFile(t *testing.T) {
	_, err := loadConfig(viper.New(), filepath.Join(t.TempDir(), "missing.yaml"))
	require.ErrorContains(t, err, "failed to read config file")
}

// TestLoadConfigChecksTheDomainName covers the ways in besides the file.
func TestLoadConfigChecksTheDomainName(t *testing.T) {
	path := writeConfig(t, "generator:\n  type: json\n")
	check := func(want string) {
		t.Helper()
		cfg, err := loadConfig(viper.GetViper(), path)
		if err == nil {
			err = cfg.Validate()
		}
		require.ErrorContains(t, err, want)
	}
	t.Setenv("BLITZ_ENVIRONMENT_DOMAIN_NAME", "a..b")
	check(`environment domain_name: domain name "a..b"`)
	setFlag(t, "environment-domain-name", "my corp.com")
	check(`environment domain_name: domain name "my corp.com"`)
}

package dispatch

import (
	"testing"

	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// A shared environment with an OS mix has the hosts that the listed systems can give for
// the generators of other instances. An instance that needs another one learns what is
// missing, and so does the provider.
func TestSharedEnvironmentWithAnOSMix(t *testing.T) {
	metrics := func(os string) config.Generator {
		return config.Generator{Type: config.GeneratorTypeHostMetrics, HostMetrics: config.HostMetricsGeneratorConfig{OS: os}}
	}
	json := []config.Generator{{Type: config.GeneratorTypeJSON}}
	for seed := range int64(20) {
		cfg := config.EnvironmentConfig{
			SeedConfig: config.EnvironmentSeedConfig{Shared: &seed},
			OSMix:      []config.EnvironmentOSShare{{OS: "rhel", Version: "9"}, {OS: "windows_server", Version: "2022"}},
		}
		env, err := buildSharedEnvironment(zap.NewNop(), cfg, json, nil)
		require.NoError(t, err)
		env = overTheWire(t, env)
		linux := 0
		for _, s := range env.Systems {
			if s.OSInfo.Name == "Red Hat Enterprise Linux" {
				linux++
			} else {
				require.Equal(t, "Microsoft Windows Server 2022", s.OSInfo.Name)
			}
		}
		require.Equal(t, 10, linux)
		require.Len(t, env.Systems, 20)
		for _, typ := range []config.GeneratorType{
			config.GeneratorTypeNginx, config.GeneratorTypeApache, config.GeneratorTypePostgres, config.GeneratorTypeKubernetes, config.GeneratorTypeWel,
		} {
			require.NoError(t, BindGenerators(env, []config.Generator{{Type: typ}}), typ)
		}
		require.NoError(t, BindGenerators(env, []config.Generator{metrics("linux"), metrics("windows"), metrics("openstack-kvm")}))
		require.EqualError(t, BindGenerators(env, []config.Generator{metrics("aix")}),
			"the environment has no host that a hostmetrics generator can describe, which needs an aix host: if the instance that provides the environment sets environment.os_mix, it has to list such a system and give it enough machines")

		env, err = buildSharedEnvironment(zap.NewNop(), cfg, json, nil, "a", "b")
		require.NoError(t, err)
		require.Len(t, env.Systems, 20)
		for _, instance := range []string{"a", "b"} {
			require.NoError(t, env.SpeakFor(instance))
			require.NoError(t, BindGenerators(env, append(json, metrics("windows"))))
		}

		_, err = buildSharedEnvironment(zap.NewNop(), cfg, append(json, metrics("aix")), nil)
		require.EqualError(t, err, "environment.os_mix lists no system for an aix host, which a generator needs")
		cfg.DomainType = string(datagen.DomainWindows)
		env, err = buildSharedEnvironment(zap.NewNop(), cfg, json, nil)
		require.NoError(t, err)
		require.NoError(t, BindGenerators(overTheWire(t, env), []config.Generator{{Type: config.GeneratorTypeWel, Wel: config.WelGeneratorConfig{Role: "dc"}}}))
	}
}

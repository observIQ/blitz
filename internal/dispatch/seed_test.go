package dispatch

import (
	"context"
	"testing"
	"time"

	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envshare"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const (
	seedsUsed    = "datagen seeds initialized"
	seedRejected = "impossible environment with this random seed"
)

// noMachine asks for a kind of machine that no environment has. Validation refuses it, so
// only a caller that skips that gets here.
func noMachine() []config.Generator {
	return []config.Generator{{Type: config.GeneratorTypeHardware, Hardware: config.HardwareGeneratorConfig{Kind: "abacus"}}}
}

// TestNoSeedIsRejected pins that Blitz takes every seed that it can draw.
func TestNoSeedIsRejected(t *testing.T) {
	build := func(seeds int64, domain string, gens []config.Generator, partitions ...string) {
		t.Helper()
		for seed := range seeds {
			cfg := config.EnvironmentConfig{DomainType: domain, SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}}
			var env *datagen.Environment
			var err error
			if len(partitions) == 0 {
				env, err = BuildEnvironment(zap.NewNop(), cfg, gens)
			} else {
				cfg.Failures.Enabled = true
				env, err = buildSharedEnvironment(zap.NewNop(), cfg, gens, nil, partitions...)
			}
			require.NoError(t, err, "seed %d", seed)
			for _, p := range partitions {
				mine := overTheWire(t, env)
				require.NoError(t, mine.SpeakFor(p))
				require.NoError(t, BindGenerators(mine, gens), "seed %d: partition %s", seed, p)
			}
		}
	}
	build(100, "", []config.Generator{{Type: config.GeneratorTypeJSON}})
	build(20, "windows", allGenerators())
	build(20, "samba", []config.Generator{{Type: config.GeneratorTypeHostMetrics}})
	build(5, "windows", allGenerators(), "a", "b", "c")
}

// TestAMachineThatAnotherSeedCanGive pins which errors another seed can help with.
func TestAMachineThatAnotherSeedCanGive(t *testing.T) {
	var seedError *datagen.SeedError
	for _, gens := range [][]config.Generator{
		noMachine(),
		{{Type: config.GeneratorTypePaloAlto}},
		{{Type: config.GeneratorTypeJSON}},
		{{Type: config.GeneratorTypeJSON, Machine: "m"}},
	} {
		require.ErrorAs(t, BindGenerators(&datagen.Environment{}, gens), &seedError)
	}

	dc := []config.Generator{{Type: config.GeneratorTypeWel, Wel: config.WelGeneratorConfig{Role: "dc"}}}
	for _, domain := range []*datagen.DomainIdentity{nil, {Type: datagen.DomainSamba}} {
		err := BindGenerators(&datagen.Environment{Domain: domain}, dc)
		require.Error(t, err)
		require.NotErrorAs(t, err, &seedError, "no seed gives a domain, or another type of it")
	}
}

func TestBuildEnvironmentGivesUp(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	_, err := BuildEnvironment(zap.New(core), config.EnvironmentConfig{}, noMachine())
	require.EqualError(t, err, "no valid environment with 25 random seeds, so the requested environment is likely impossible. "+
		"The last reason: the environment has no abacus whose hardware a hardware generator can report on")
	require.Equal(t, 25, logs.FilterMessage(seedRejected).Len())

	seed := int64(0)
	_, err = BuildEnvironment(zap.NewNop(), config.EnvironmentConfig{SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}}, noMachine())
	require.EqualError(t, err, "impossible environment with this seed (0): the environment has no abacus whose hardware a hardware generator can report on")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	core, logs = observer.New(zap.InfoLevel)
	_, err = BuildEnvironmentWith(ctx, zap.New(core), config.EnvironmentConfig{}, noMachine(), nil)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, logs.FilterMessage(seedRejected).Len())
	core, logs = observer.New(zap.InfoLevel)
	_, err = buildShared(ctx, zap.New(core), config.EnvironmentConfig{}, noMachine(), nil)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, logs.FilterMessage(seedRejected).Len())
}

// TestOnlyTheProviderTriesSeeds pins that an instance that gets the environment from
// another one draws no seed, also when its own generators do not fit.
func TestOnlyTheProviderTriesSeeds(t *testing.T) {
	srv := startNATS(t)
	share := func(simulation, instance string, gens []config.Generator, timeout time.Duration) (*datagen.Environment, *observer.ObservedLogs, error) {
		cfg := &config.Config{Generators: gens, Coordination: config.Coordination{
			Servers: []string{srv.ClientURL()}, Simulation: simulation, Instance: instance, EnvironmentProvider: "a",
			HeartbeatInterval: time.Second, MemberTimeout: 5 * time.Second, StartTimeout: timeout,
		}}
		nodeCfg, err := cfg.Coordination.NodeConfig()
		require.NoError(t, err)
		node, err := coordination.New(nodeCfg, coordination.Options{})
		require.NoError(t, err)
		require.NoError(t, node.Start(context.Background()))
		t.Cleanup(func() { require.NoError(t, node.Stop(context.Background())) })
		core, logs := observer.New(zap.InfoLevel)
		env, err := SharedEnvironment(context.Background(), zap.New(core), envshare.NewLoad(node), cfg, time.Now(), nil)
		return env, logs, err
	}
	json := []config.Generator{{Type: config.GeneratorTypeJSON}}

	a, logs, err := share("works", "a", json, 10*time.Second)
	require.NoError(t, err)
	require.Equal(t, 1, logs.FilterMessage(seedsUsed).Len())
	b, logs, err := share("works", "b", json, 10*time.Second)
	require.NoError(t, err)
	require.Zero(t, logs.FilterMessage(seedsUsed).Len())
	require.Equal(t, a.Systems[0].Hostname, b.Systems[0].Hostname)
	_, logs, err = share("works", "c", noMachine(), 10*time.Second)
	require.ErrorContains(t, err, `the environment of instance "a" does not suit this one: the environment has no abacus`)
	require.NotContains(t, err.Error(), "seed")
	require.Zero(t, logs.FilterMessage(seedsUsed).Len())

	_, logs, err = share("fails", "a", noMachine(), 10*time.Second)
	require.ErrorContains(t, err, "the requested environment is likely impossible")
	require.Equal(t, 25, logs.FilterMessage(seedRejected).Len())
	_, logs, err = share("fails", "b", json, time.Millisecond)
	require.ErrorContains(t, err, "no simulated environment", "the provider shares none that it rejected")
	require.Zero(t, logs.FilterMessage(seedsUsed).Len())
}

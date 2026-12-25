package dispatch

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envshare"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// boundMachines lists the IDs of the machines that have a generator.
func boundMachines(env *datagen.Environment) []string {
	var ids []string
	for _, m := range env.Machines() {
		if len(env.GeneratorsOn(m)) > 0 {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

// TestEveryInstanceDescribesMachinesOfItsPartition runs every kind of generator
// on every instance. The provider cannot know what the others run.
func TestEveryInstanceDescribesMachinesOfItsPartition(t *testing.T) {
	for seed := range int64(5) {
		for n := 1; n <= 4; n++ {
			var instances []string
			for i := range n {
				instances = append(instances, fmt.Sprint("blitz-", i))
			}
			envCfg := config.EnvironmentConfig{DomainName: "corp.example.com", SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}, Counts: config.EnvironmentCounts{Systems: 1, NetworkSystems: 1}}
			sent, err := buildSharedEnvironment(zap.NewNop(), envCfg, []config.Generator{{Type: config.GeneratorTypeJSON}}, instances...)
			require.NoError(t, err)
			describedBy := map[string]string{}
			for _, instance := range instances {
				env := overTheWire(t, sent)
				require.NoError(t, env.SpeakFor(instance))
				require.NoError(t, BindGenerators(env, allGenerators()), "seed %d: %s of %d", seed, instance, n)
				owner, err := datagen.NewPartitionMap(env)
				require.NoError(t, err)
				for _, id := range boundMachines(env) {
					require.Empty(t, describedBy[id], "%s is described twice", id)
					describedBy[id] = instance
					require.Equal(t, instance, owner.Owner(id))
				}
			}
			require.NotEmpty(t, describedBy)
		}
	}
}

// Several hardware entries of one kind describe as many machines on each instance.
func TestEachHardwareEntryGetsItsOwnMachine(t *testing.T) {
	instances := []string{"a", "b", "c", "d"}
	for _, kind := range datagen.MachineKinds() {
		t.Run(string(kind), func(t *testing.T) {
			for seed := range int64(4) {
				var gens []config.Generator
				for i := range 4 {
					placed := hardwareOn(datagen.KindSystem)
					placed.Machine = fmt.Sprint("placed-", i)
					gens = append(gens, placed)
				}
				for range 24 {
					gens = append(gens, hardwareOn(kind))
				}
				sent, err := buildSharedEnvironment(zap.NewNop(), config.EnvironmentConfig{SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}}, gens, instances...)
				require.NoError(t, err)
				for _, instance := range instances {
					env := overTheWire(t, sent)
					require.NoError(t, env.SpeakFor(instance))
					require.NoError(t, BindGenerators(env, gens))
					require.Len(t, boundMachines(env), len(gens), "seed %d, %s", seed, instance)
				}
			}
		})
	}
}

// TestInstancesFollowOneTimeline gives two instances the same environment. Each
// follows the machines that it describes itself, and both know the same events.
func TestInstancesFollowOneTimeline(t *testing.T) {
	seed := int64(3)
	envCfg := config.EnvironmentConfig{SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}, ChangeEvents: config.EnvironmentChangeEvents{Enabled: true}, Failures: config.EnvironmentFailures{Enabled: true}}
	gens := []config.Generator{
		{Type: config.GeneratorTypeHostMetrics, Machine: "m", HostMetrics: config.HostMetricsGeneratorConfig{OS: "linux", Scrapers: []string{"process"}}},
		{Type: config.GeneratorTypeNginx, Machine: "m", Nginx: config.NginxGeneratorConfig{Workers: 1, Rate: time.Second}},
		{Type: config.GeneratorTypeFlow},
	}
	sent, err := buildSharedEnvironment(zap.NewNop(), envCfg, gens, "a", "b")
	require.NoError(t, err)
	require.NotEmpty(t, sent.ChangeEvents)
	require.NotEmpty(t, sent.Failures)

	envs := map[string]*datagen.Environment{}
	for i, instance := range []string{"a", "b"} {
		env := overTheWire(t, sent)
		core, logs := observer.New(zap.DebugLevel)
		require.NoError(t, describePartition(zap.New(core), env, config.Coordination{Instance: instance, EnvironmentProvider: "a", Partitions: []string{"a", "b"}}, gens))
		fields := logs.FilterMessageSnippet("describes only the machines").All()[0].ContextMap()
		require.Equal(t, int64(len(env.Partitions[i].MachineIDs)-2), fields["without_generator"], "the process scraper shares its host with nginx, and the device has the flows")
		envs[instance] = env
	}
	require.Equal(t, envs["a"].ChangeEvents, envs["b"].ChangeEvents)
	require.Equal(t, envs["a"].Failures, envs["b"].Failures)
	require.Equal(t, EffectsOf(envs["a"]), EffectsOf(envs["b"]))
	first, err := datagen.Consequences(envs["a"])
	require.NoError(t, err)
	second, err := datagen.Consequences(envs["b"])
	require.NoError(t, err)
	require.Equal(t, first, second)

	clock := clockwork.NewFakeClock()
	for _, g := range gens {
		target := endpointOf(t, envs["b"], g)
		require.NotEqual(t, target, endpointOf(t, envs["a"], g))
		for instance, env := range envs {
			conds, err := NewConditions(zap.NewNop(), clock, env, []condition.Effect{{Target: target, Absent: true}})
			require.NoError(t, err)
			hook := conds.host(g, 0)
			if describesDevice(g) {
				hook = conds.device(g, 0)
			}
			down := hook.Now()
			require.Equal(t, instance == "b", down != nil && down.Absent, "%s on %s", g.Type, instance)
		}
	}
}

func TestSharedEnvironmentWithPartitions(t *testing.T) {
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true})
	require.NoError(t, err)
	srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	require.True(t, srv.ReadyForConnections(10*time.Second))
	seed := int64(3)
	load := func(t *testing.T, simulation, instance string, partitions []string, gens ...config.Generator) (*datagen.Environment, *observer.ObservedLogs, error) {
		cfg := &config.Config{
			Generators: gens,
			Coordination: config.Coordination{
				Servers: []string{srv.ClientURL()}, Simulation: simulation, Instance: instance, EnvironmentProvider: "a", Partitions: partitions,
				HeartbeatInterval: time.Second, MemberTimeout: 5 * time.Second, StartTimeout: 10 * time.Second,
			}}
		if instance == "a" {
			cfg.Environment = config.EnvironmentConfig{DomainName: "corp.example.com", SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}}
		}
		nodeCfg, err := cfg.Coordination.NodeConfig()
		require.NoError(t, err)
		node, err := coordination.New(nodeCfg, coordination.Options{})
		require.NoError(t, err)
		require.NoError(t, node.Start(context.Background()))
		t.Cleanup(func() { require.NoError(t, node.Stop(context.Background())) })
		core, logs := observer.New(zap.DebugLevel)
		env, err := SharedEnvironment(context.Background(), zap.New(core), envshare.NewLoad(node), cfg, time.Now())
		return env, logs, err
	}
	json := config.Generator{Type: config.GeneratorTypeJSON}

	t.Run("divided", func(t *testing.T) {
		both := []string{"a", "b"}
		a, logs, err := load(t, "divided", "a", both, json, json)
		require.NoError(t, err)
		b, _, err := load(t, "divided", "b", both, json, json)
		require.NoError(t, err)
		require.Equal(t, a.Partitions, b.Partitions)
		require.Equal(t, len(a.Machines()), len(b.Machines()), "each knows every machine")
		require.Len(t, boundMachines(a), 2)
		require.Len(t, boundMachines(b), 2)
		require.NotSubset(t, boundMachines(a), boundMachines(b))
		for _, id := range boundMachines(b) {
			require.NotContains(t, boundMachines(a), id)
		}

		entries := logs.FilterMessageSnippet("describes only the machines of its partition").All()
		require.Len(t, entries, 1)
		require.Equal(t, zap.InfoLevel, entries[0].Level)
		fields := entries[0].ContextMap()
		own := len(a.Partitions[0].MachineIDs)
		require.Equal(t, int64(own), fields["machines"])
		require.Equal(t, int64(own-2), fields["without_generator"])
		require.Equal(t, []any{"datacenter-01"}, fields["datacenters"])
		silent := logs.FilterMessageSnippet("no generator describes").All()
		require.Len(t, silent, 1)
		require.Equal(t, zap.DebugLevel, silent[0].Level)
		require.Len(t, silent[0].ContextMap()["machines"], own-2)
	})

	t.Run("not divided", func(t *testing.T) {
		a, logs, err := load(t, "shared", "a", nil, json)
		require.NoError(t, err)
		require.Empty(t, a.Partitions)
		b, _, err := load(t, "shared", "b", nil, json)
		require.NoError(t, err)
		require.Equal(t, boundMachines(a), boundMachines(b), "the same generator describes the same host")
		entries := logs.FilterMessageSnippet("may describe every machine").All()
		require.Len(t, entries, 1)
		require.Equal(t, zap.InfoLevel, entries[0].Level)

		_, _, err = load(t, "shared", "c", []string{"a", "c"}, json)
		require.ErrorContains(t, err, `coordination.partitions is [a c] here, but the running simulation was started with []`)
	})

	t.Run("another list", func(t *testing.T) {
		_, _, err := load(t, "changed", "a", []string{"a", "b"}, json)
		require.NoError(t, err)
		for instance, list := range map[string][]string{"b": {"b", "a"}, "c": {"a", "b", "c"}, "d": nil} {
			_, _, err = load(t, "changed", instance, list, json)
			require.ErrorContains(t, err, "the running simulation was started with [a b]")
			require.ErrorContains(t, err, "restart every instance")
		}
	})

	t.Run("nothing to describe", func(t *testing.T) {
		both := []string{"a", "b"}
		dc := func(machine string) config.Generator {
			return config.Generator{Type: config.GeneratorTypeWel, Machine: machine, Wel: config.WelGeneratorConfig{Role: "dc"}}
		}
		_, _, err := load(t, "lacking", "a", both, json)
		require.NoError(t, err)
		var many []config.Generator
		for i := range 40 {
			many = append(many, dc(fmt.Sprint("dc", i)))
		}
		_, _, err = load(t, "lacking", "b", both, many...)
		require.ErrorContains(t, err, `the partition of instance "b"`)
		require.ErrorContains(t, err, `machine "dc`)
		require.ErrorContains(t, err, `for the generators of instance "a", so list the same ones there, and restart every instance`)
	})
}

package dispatch

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envwire"
)

// overTheWire returns env as another process decodes it.
func overTheWire(t *testing.T, env *datagen.Environment) *datagen.Environment {
	t.Helper()
	pb, err := envwire.ToProto(env)
	require.NoError(t, err)
	b, err := envwire.Marshal(pb)
	require.NoError(t, err)
	pb, err = envwire.Unmarshal(b)
	require.NoError(t, err)
	decoded, err := envwire.FromProto(pb)
	require.NoError(t, err)
	return decoded
}

// boundTo lists the generators on every machine, by its position in the
// environment.
func boundTo(env *datagen.Environment) (hosts, devices [][]datagen.GeneratorBinding) {
	for _, s := range env.Systems {
		hosts = append(hosts, env.GeneratorsOn(datagen.Machine{Identity: s}))
	}
	for _, n := range env.NetworkSystems {
		devices = append(devices, env.GeneratorsOn(datagen.Machine{Identity: n}))
	}
	return hosts, devices
}

// TestDecodedEnvironmentGivesTheSameMachines pins that a reader binding the
// sender's generators to a decoded environment puts every one on the machine
// the sender has it on: placed, tied to an application, or neither.
func TestDecodedEnvironmentGivesTheSameMachines(t *testing.T) {
	gens := []config.Generator{
		{Type: config.GeneratorTypeJSON},
		{Type: config.GeneratorTypePostgres},
		{Type: config.GeneratorTypePostgres, Machine: "db"},
		{Type: config.GeneratorTypeTraces, Machine: "db"},
		{Type: config.GeneratorTypeHostMetrics},
		{Type: config.GeneratorTypeNginx},
		{Type: config.GeneratorTypeF5},
		{Type: config.GeneratorTypeFile},
		{Type: config.GeneratorTypeFlow},
		{Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{ExporterVendor: "cisco"}},
	}
	built := 0
	for seed := int64(0); seed < 50; seed++ {
		env := seededEnv(t, seed, 3, gens)
		for _, s := range env.Systems {
			if s.BuiltForApps {
				built++
			}
		}
		decoded := overTheWire(t, env)
		for _, s := range decoded.Systems {
			require.Empty(t, decoded.GeneratorsOn(datagen.Machine{Identity: s}), "the sender's generators do not travel")
		}
		require.NoError(t, BindGenerators(decoded, gens))
		wantHosts, wantDevices := boundTo(env)
		gotHosts, gotDevices := boundTo(decoded)
		require.Equal(t, wantHosts, gotHosts, "seed %d", seed)
		require.Equal(t, wantDevices, gotDevices, "seed %d", seed)
	}
	require.Positive(t, built, "some seed must hold a host built for an application")
}

// TestBindGeneratorsNeedsAMachineForEveryPlacement pins that binding to an
// environment built for another config fails when no host in it can hold a
// placement, rather than splitting its generators.
func TestBindGeneratorsNeedsAMachineForEveryPlacement(t *testing.T) {
	env := &datagen.Environment{Systems: []*datagen.SystemIdentity{{Hostname: "a", Role: datagen.RoleServer, OSInfo: datagen.OSInfo{Type: datagen.OSLinux}}}}
	err := BindGenerators(env, []config.Generator{
		{Type: config.GeneratorTypePostgres, Machine: "db"}, {Type: config.GeneratorTypeJSON, Machine: "db"},
	})
	require.EqualError(t, err, `the environment has no host free for the generators placed on machine "db", which need a server that runs PostgreSQL`)

	// Two placements also need two hosts.
	err = BindGenerators(env, []config.Generator{
		{Type: config.GeneratorTypeJSON, Machine: "x"}, {Type: config.GeneratorTypeJSON, Machine: "y"},
	})
	require.EqualError(t, err, `the environment has no host free for the generators placed on machine "y", which need a server that runs applications`)
}

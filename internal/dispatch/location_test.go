package dispatch

import (
	"slices"
	"testing"

	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// locationsOf returns where each machine of env is, by its ID, after checking
// that all the places are possible.
func locationsOf(t *testing.T, env *datagen.Environment) map[string]datagen.PhysicalLocation {
	t.Helper()
	_, err := datagen.NewPhysicalLayout(env)
	require.NoError(t, err)
	at := map[string]datagen.PhysicalLocation{}
	for _, m := range env.Machines() {
		l := m.Location()
		require.NotNil(t, l, m.ID)
		require.NotEmpty(t, l.Site, m.ID)
		at[m.ID] = *l
	}
	return at
}

// TestSharedEnvironmentPlacesEveryMachine pins that the hosts and devices a
// provider adds for other instances have a location, an account and
// relationships, and that those instances get the same answers about them.
func TestSharedEnvironmentPlacesEveryMachine(t *testing.T) {
	roles := map[datagen.SystemRole]bool{}
	oses := map[datagen.OSType]bool{}
	for seed := range int64(30) {
		for _, systems := range []int{1, 20} {
			env, err := buildSharedEnvironment(zap.NewNop(), config.EnvironmentConfig{
				DomainName: "corp.example.com",
				SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}, Counts: config.EnvironmentCounts{Systems: systems, NetworkSystems: 1},
			}, []config.Generator{{Type: config.GeneratorTypeJSON}}, nil)
			require.NoError(t, err)
			decoded := overTheWire(t, env)
			require.Equal(t, locationsOf(t, env), locationsOf(t, decoded))

			require.NoError(t, datagen.ValidateSecurity(env))
			require.Len(t, env.Directory.ComputerAccounts, len(env.Systems))
			require.NotEmpty(t, env.Directory.DomainControllers)
			require.Equal(t, env.Directory, decoded.Directory)
			require.Equal(t, env.ServiceAccounts, decoded.ServiceAccounts)

			sent, err := datagen.NewRelationshipGraph(env)
			require.NoError(t, err)
			got, err := datagen.NewRelationshipGraph(decoded)
			require.NoError(t, err)
			require.NotEmpty(t, env.Relationships)
			require.Equal(t, slices.Collect(sent.All()), slices.Collect(got.All()))
			for _, m := range env.Machines() {
				failed := datagen.Endpoint{MachineID: m.ID}
				require.Equal(t, sent.Affected(failed), got.Affected(failed))
			}

			for _, s := range env.Systems {
				roles[s.Role], oses[s.OSInfo.Type] = true, true
				if s.Role == datagen.RoleWorkstation {
					require.Empty(t, s.Location.Room, "seed %d: %s is at a desk", seed, s.Hostname)
				} else {
					require.Positive(t, s.Location.Unit, "seed %d: %s has a slot in a rack", seed, s.Hostname)
				}
			}
			for _, n := range env.NetworkSystems {
				require.Positive(t, n.Location.Unit, "seed %d: %s has a slot in a rack", seed, n.Hostname)
			}

			there, err := datagen.NewPhysicalLayout(env)
			require.NoError(t, err)
			here, err := datagen.NewPhysicalLayout(decoded)
			require.NoError(t, err)
			ids := func(machines []datagen.Machine) []string {
				var out []string
				for _, m := range machines {
					out = append(out, m.ID)
				}
				return out
			}
			machines, received := env.Machines(), decoded.Machines()
			for i, m := range machines {
				at := *m.Location()
				require.Equal(t, ids(there.MachinesIn(at)), ids(here.MachinesIn(at)))
				require.Equal(t, there.PowerFeeds(at), here.PowerFeeds(at))
				for _, feed := range there.PowerFeeds(at) {
					require.Equal(t, ids(there.MachinesPoweredBy(feed)), ids(here.MachinesPoweredBy(feed)))
				}
				require.Equal(t, machines[0].Location().ProximityTo(m.Location()), received[0].Location().ProximityTo(received[i].Location()))
			}
		}
	}
	for _, os := range datagen.OSTypes() {
		require.True(t, oses[datagen.OSType(os)], "no environment has a host with %s", os)
	}
	require.Len(t, roles, 4)
}

// TestApplicationGeneratorsMoveNoMachine pins that the hosts and devices added
// for application generators leave every other machine where it was.
func TestApplicationGeneratorsMoveNoMachine(t *testing.T) {
	added := 0
	for seed := range int64(60) {
		for _, counts := range []config.EnvironmentCounts{{}, {Systems: 1}, {Systems: 5, NetworkSystems: 20}, {Systems: 60, NetworkSystems: 20}} {
			build := func(gens ...config.Generator) map[string]datagen.PhysicalLocation {
				env, err := BuildEnvironment(zap.NewNop(), config.EnvironmentConfig{
					SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}, Counts: counts,
				}, gens)
				require.NoError(t, err)
				return locationsOf(t, env)
			}
			json := config.Generator{Type: config.GeneratorTypeJSON}
			gens := []config.Generator{json}
			before := build(json)
			for _, app := range []config.GeneratorType{
				config.GeneratorTypeNginx, config.GeneratorTypeApache, config.GeneratorTypePostgres, config.GeneratorTypeF5,
			} {
				for _, machine := range []string{"a", "b", "c"} {
					gens = append(gens, config.Generator{Type: app, Machine: string(app) + machine})
				}
			}
			after := build(gens...)
			added += len(after) - len(before)
			for id, at := range before {
				require.Equal(t, at, after[id], "seed %d, %+v: %s moved", seed, counts, id)
			}
		}
	}
	require.Positive(t, added)
}

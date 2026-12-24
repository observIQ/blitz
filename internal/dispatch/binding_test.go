package dispatch

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/observiq/blitz/generator/f5/catalog"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
)

func seededEnv(t *testing.T, seed int64, systems int, gens []config.Generator) *datagen.Environment {
	t.Helper()
	env, err := BuildEnvironment(zap.NewNop(), config.EnvironmentConfig{
		SeedConfig: config.EnvironmentSeedConfig{Shared: &seed},
		Counts:     config.EnvironmentCounts{Systems: systems},
	}, gens)
	require.NoError(t, err)
	return env
}

func runsApp(s *datagen.SystemIdentity, app string) bool {
	for _, a := range s.Applications {
		if a.Name == app {
			return true
		}
	}
	return false
}

// TestApplicationGeneratorsLandOnTheirApplication pins that every
// application-backed generator resolves to a machine running its application
// on every seed, and that same-type entries still get their own machines.
func TestApplicationGeneratorsLandOnTheirApplication(t *testing.T) {
	apps := map[config.GeneratorType]string{
		config.GeneratorTypePostgres: datagen.AppPostgreSQL, config.GeneratorTypeNginx: datagen.AppNginx,
		config.GeneratorTypeF5: datagen.AppNginx, config.GeneratorTypeApache: datagen.AppApacheHTTPServer,
		config.GeneratorTypeApacheCombined: datagen.AppApacheHTTPServer, config.GeneratorTypeApacheError: datagen.AppApacheHTTPServer,
	}
	var gens []config.Generator
	for _, typ := range []config.GeneratorType{
		config.GeneratorTypePostgres, config.GeneratorTypeNginx, config.GeneratorTypeF5,
		config.GeneratorTypeApache, config.GeneratorTypeApacheCombined, config.GeneratorTypeApacheError,
	} {
		gens = append(gens, config.Generator{Type: typ}, config.Generator{Type: typ})
	}
	for _, systems := range []int{1, 20} {
		for seed := int64(0); seed < 50; seed++ {
			env := seededEnv(t, seed, systems, gens)
			for i := 0; i < len(gens); i += 2 {
				a, b := hostIdentity(env, gens[i], 0), hostIdentity(env, gens[i+1], 1)
				require.True(t, runsApp(a, apps[gens[i].Type]), "seed %d %s", seed, gens[i].Type)
				require.True(t, runsApp(b, apps[gens[i].Type]), "seed %d %s", seed, gens[i].Type)
				require.NotSame(t, a, b, "seed %d %s", seed, gens[i].Type)
			}
		}
	}
}

// TestPlacedGeneratorsShareAMachine pins that placed entries share one machine
// that meets every member's requirement, wherever they sit in the list, and
// that unplaced entries of the same types get machines of their own.
func TestPlacedGeneratorsShareAMachine(t *testing.T) {
	gens := []config.Generator{
		{Type: config.GeneratorTypePostgres},
		{Type: config.GeneratorTypePostgres, Machine: "db"},
		{Type: config.GeneratorTypeHostMetrics},
		{Type: config.GeneratorTypeNginx, Machine: "web"},
		{Type: config.GeneratorTypeJSON, Machine: "db"},
		{Type: config.GeneratorTypeHostMetrics, Machine: "db"},
		{Type: config.GeneratorTypeF5, Machine: "web"},
	}
	for _, systems := range []int{1, 20} {
		for seed := int64(0); seed < 100; seed++ {
			env := seededEnv(t, seed, systems, gens)
			db, web := hostIdentity(env, gens[1], 1), hostIdentity(env, gens[3], 0)
			require.True(t, runsApp(db, datagen.AppPostgreSQL), "seed %d", seed)
			require.True(t, runsApp(web, datagen.AppNginx), "seed %d", seed)
			require.NotSame(t, db, web, "seed %d", seed)
			require.Same(t, db, hostIdentity(env, gens[4], 0), "seed %d", seed)
			require.Same(t, db, hostIdentity(env, gens[5], 1), "seed %d", seed)
			// Construction resolves the F5 device first, as here.
			require.NotNil(t, applianceIdentity(env, gens[6], 0))
			require.Same(t, web, hostIdentity(env, gens[6], 0), "seed %d", seed)
			require.NotSame(t, db, hostIdentity(env, gens[0], 0), "seed %d", seed)
			require.NotSame(t, db, hostIdentity(env, gens[2], 0), "seed %d", seed)
		}
	}
}

// TestMachinesReportTheirGenerators pins that a built environment already
// lists every generator on the machine it describes, in config order, with its
// configured load; that generators describing a device are listed on the
// device; and that one describing neither is listed nowhere.
func TestMachinesReportTheirGenerators(t *testing.T) {
	gens := []config.Generator{
		{Type: config.GeneratorTypeNop},
		{Type: config.GeneratorTypeWinevt},
		{Type: config.GeneratorTypeJSON, Machine: "m", JSON: config.JSONGeneratorConfig{Workers: 2, Rate: time.Second}},
		{Type: config.GeneratorTypeHostMetrics, Machine: "m", HostMetrics: config.HostMetricsGeneratorConfig{Rate: time.Minute}},
		{Type: config.GeneratorTypePostgres, Machine: "m", Postgres: config.PostgresGeneratorConfig{Workers: 4, Rate: time.Millisecond}},
		{Type: config.GeneratorTypeF5, Machine: "m", F5: config.F5GeneratorConfig{Workers: 1, Rate: time.Second}},
		{Type: config.GeneratorTypeF5, F5: config.F5GeneratorConfig{Workers: 5, Rate: time.Second, EnabledProducts: []string{"asm"}}},
		{Type: config.GeneratorTypeF5, F5: config.F5GeneratorConfig{Workers: 6, Rate: time.Second, EnabledProducts: []string{"nginx-plus"}}},
		{Type: config.GeneratorTypePaloAlto, PaloAlto: config.PaloAltoGeneratorConfig{Workers: 1, Rate: time.Second}},
		{Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{Workers: 1, Rate: time.Second}},
		{Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{Workers: 3, Rate: time.Second, ExporterVendor: "palo-alto"}},
	}
	env := seededEnv(t, 7, 20, gens)

	var placed []datagen.GeneratorBinding
	for _, b := range env.GeneratorsOn(datagen.Machine{Identity: hostIdentity(env, gens[2], 0)}) {
		if b.Ordinal == 0 {
			placed = append(placed, b)
		}
	}
	require.Equal(t, []datagen.GeneratorBinding{
		{Type: "json", Program: hostIdentity(env, gens[2], 0).Program(), ShowsErrors: true, ShowsLatency: true, Workers: 2, Rate: time.Second},
		{Type: "hostmetrics", ShowsLatency: true, Workers: 1, Rate: time.Minute},
		{Type: "postgres", Application: datagen.AppPostgreSQL, Program: datagen.AppPostgreSQL, ShowsErrors: true, Workers: 4, Rate: time.Millisecond},
		{Type: "f5", Application: datagen.AppNginx, Program: datagen.AppNginx, Workers: 1, Rate: time.Second, Share: gens[5].F5.ShareFrom(catalog.HostNGINX)},
	}, placed)
	require.NotZero(t, placed[3].Share, "the entry also logs from a BIG-IP device")

	require.Contains(t, env.GeneratorsOn(datagen.Machine{Identity: applianceIdentity(env, gens[5], 0)}), datagen.GeneratorBinding{Type: "f5", Workers: 1, Rate: time.Second, Share: gens[5].F5.ShareFrom(catalog.HostBIGIP)})
	require.Contains(t, env.GeneratorsOn(datagen.Machine{Identity: applianceIdentity(env, gens[6], 1)}), datagen.GeneratorBinding{Type: "f5", Ordinal: 1, Workers: 5, Rate: time.Second})
	require.Contains(t, env.GeneratorsOn(datagen.Machine{Identity: hostIdentity(env, gens[7], 2)}), datagen.GeneratorBinding{Type: "f5", Ordinal: 2, Application: datagen.AppNginx, Program: datagen.AppNginx, Workers: 6, Rate: time.Second})
	require.Contains(t, env.GeneratorsOn(datagen.Machine{Identity: applianceIdentity(env, gens[8], 0)}), datagen.GeneratorBinding{Type: "palo-alto", Workers: 1, Rate: time.Second})
	require.Contains(t, env.GeneratorsOn(datagen.Machine{Identity: flowExporter(env, gens[9], 0)}), datagen.GeneratorBinding{Type: "flow", Workers: 1, Rate: time.Second})
	require.Contains(t, env.GeneratorsOn(datagen.Machine{Identity: flowExporter(env, gens[10], 1)}), datagen.GeneratorBinding{Type: "flow", Ordinal: 1, Workers: 3, Rate: time.Second})

	onHosts, onDevices := 0, 0
	for _, s := range env.Systems {
		onHosts += len(env.GeneratorsOn(datagen.Machine{Identity: s}))
	}
	for _, n := range env.NetworkSystems {
		onDevices += len(env.GeneratorsOn(datagen.Machine{Identity: n}))
	}
	require.Equal(t, 5, onHosts, "json, hostmetrics, postgres, and the two f5 entries with an nginx product")
	require.Equal(t, 5, onDevices, "the two f5 entries with a BIG-IP product, palo-alto, and both flows")
}

// TestBindingsAreReproducible pins that one seed and config give every machine
// the same generators on every build.
func TestBindingsAreReproducible(t *testing.T) {
	gens := []config.Generator{
		{Type: config.GeneratorTypePostgres}, {Type: config.GeneratorTypeNginx, Machine: "a"}, {Type: config.GeneratorTypeApache},
		{Type: config.GeneratorTypeJSON, Machine: "a"}, {Type: config.GeneratorTypeF5}, {Type: config.GeneratorTypeFlow}, {Type: config.GeneratorTypeWel},
	}
	build := func() map[string][]datagen.GeneratorBinding {
		env := seededEnv(t, 42, 5, gens)
		out := map[string][]datagen.GeneratorBinding{}
		for _, s := range env.Systems {
			out[s.Hostname] = env.GeneratorsOn(datagen.Machine{Identity: s})
		}
		for _, n := range env.NetworkSystems {
			out[n.Hostname] = env.GeneratorsOn(datagen.Machine{Identity: n})
		}
		return out
	}
	first := build()
	for range 5 {
		require.Equal(t, first, build())
	}
}

// TestBuildEnvironmentRejectsAnImpossiblePlacement pins that a caller that
// skipped config validation still gets an error, not a split machine.
func TestBuildEnvironmentRejectsAnImpossiblePlacement(t *testing.T) {
	_, err := BuildEnvironment(zap.NewNop(), config.EnvironmentConfig{}, []config.Generator{
		{Type: config.GeneratorTypeWel, Machine: "m"}, {Type: config.GeneratorTypeKubernetes, Machine: "m"},
	})
	require.ErrorContains(t, err, `machine "m" cannot run both generators[0] (wel) and generators[1] (kubernetes)`)
}

// TestPlacementNeedsOneHost pins that a placement asks the environment for one
// host, not one per member, and that every placement gets a machine of its own
// even when its members accept any host in a fleet of one.
func TestPlacementNeedsOneHost(t *testing.T) {
	gens := []config.Generator{
		{Type: config.GeneratorTypeFile, Machine: "a"}, {Type: config.GeneratorTypeJSON, Machine: "b"},
		{Type: config.GeneratorTypeOkta, Machine: "a"}, {Type: config.GeneratorTypePostgres, Machine: "b"},
		{Type: config.GeneratorTypeOkta, Machine: "c"},
	}
	placements, err := config.Placements(gens)
	require.NoError(t, err)
	require.Len(t, RequiredHosts(gens, placements), 3)
	for seed := int64(0); seed < 100; seed++ {
		env := seededEnv(t, seed, 1, gens)
		a, b, c := hostIdentity(env, gens[0], 0), hostIdentity(env, gens[1], 0), hostIdentity(env, gens[4], 1)
		require.NotSame(t, a, b, "seed %d", seed)
		require.NotSame(t, a, c, "seed %d", seed)
		require.NotSame(t, b, c, "seed %d", seed)
	}
}

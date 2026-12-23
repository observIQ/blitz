package dispatch

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envshare"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// allGenerators holds one entry per generator type and per variant that needs
// a host or device of its own kind.
func allGenerators() []config.Generator {
	var gens []config.Generator
	for _, typ := range []config.GeneratorType{
		config.GeneratorTypeJSON, config.GeneratorTypePaloAlto, config.GeneratorTypeApache, config.GeneratorTypeApacheCombined,
		config.GeneratorTypeApacheError, config.GeneratorTypeNginx, config.GeneratorTypePostgres, config.GeneratorTypeKubernetes,
		config.GeneratorTypeFile, config.GeneratorTypeOkta, config.GeneratorTypeTraces, config.GeneratorTypeFIX,
		config.GeneratorTypeF5, config.GeneratorTypeWel, config.GeneratorTypeHostMetrics, config.GeneratorTypeFlow,
		config.GeneratorTypeNop, config.GeneratorTypeWinevt,
	} {
		gens = append(gens, config.Generator{Type: typ})
	}
	for _, role := range []string{"dc", "member", "workstation"} {
		gens = append(gens, config.Generator{Type: config.GeneratorTypeWel, Wel: config.WelGeneratorConfig{Role: role}})
	}
	for _, os := range []string{"linux", "windows", "macos", "esxi", "xen-dom0", "nutanix-ahv", "openstack-kvm", "aix", "solaris", "freebsd", "openbsd"} {
		gens = append(gens, config.Generator{Type: config.GeneratorTypeHostMetrics, HostMetrics: config.HostMetricsGeneratorConfig{OS: os}})
	}
	for _, kind := range datagen.MachineKinds() {
		gens = append(gens, config.Generator{Type: config.GeneratorTypeHardware, Hardware: config.HardwareGeneratorConfig{Kind: string(kind)}})
	}
	for _, products := range [][]string{{"asm"}, {"nginx-plus"}, {"f5os"}} {
		gens = append(gens, config.Generator{Type: config.GeneratorTypeF5, F5: config.F5GeneratorConfig{EnabledProducts: products}})
	}
	for _, vendor := range []string{"cisco", "arista", "juniper", "f5", "palo-alto", "fortinet"} {
		gens = append(gens, config.Generator{Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{ExporterVendor: vendor}})
	}
	return gens
}

func buildSharedEnvironment(logger *zap.Logger, envCfg config.EnvironmentConfig, gens []config.Generator, contributor datagen.Contributor, partitions ...string) (*datagen.Environment, error) {
	return buildShared(context.Background(), logger, envCfg, gens, contributor, partitions...)
}

// TestSharedEnvironmentSuitsAnyInstance pins that the provider's environment
// has a host or device for each kind of generator another instance may run,
// however small the configured fleet and whatever the provider itself runs.
func TestSharedEnvironmentSuitsAnyInstance(t *testing.T) {
	for seed := range int64(5) {
		envCfg := config.EnvironmentConfig{DomainName: "corp.example.com", SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}, Counts: config.EnvironmentCounts{Systems: 1, NetworkSystems: 1}}
		env, err := buildSharedEnvironment(zap.NewNop(), envCfg, []config.Generator{{Type: config.GeneratorTypeJSON}}, nil)
		require.NoError(t, err)
		env = overTheWire(t, env)
		gens := allGenerators()
		require.NoError(t, BindGenerators(env, gens))
		ordinals := map[config.GeneratorType]int{}
		for _, g := range gens {
			if g.DescribesHost() {
				host := hostIdentity(env, g, ordinals[g.Type])
				require.NotNil(t, host)
				if app := g.Application(); app != "" {
					require.True(t, runsApp(host, app), "seed %d: %s describes %s, which does not run %s", seed, g.Type, host.Hostname, app)
				}
			}
			ordinals[g.Type]++
		}
	}
}

// TestSharingKeepsTheDistribution pins that a seed has the same Linux distribution in a
// shared environment as in any other, whatever the instances run, and that the hypervisor
// hosts for another instance run it too.
func TestSharingKeepsTheDistribution(t *testing.T) {
	json := []config.Generator{{Type: config.GeneratorTypeJSON}}
	kvm := config.Generator{Type: config.GeneratorTypeHostMetrics, HostMetrics: config.HostMetricsGeneratorConfig{OS: "openstack-kvm"}}
	linux := func(env *datagen.Environment) string {
		found := map[string]bool{}
		for _, s := range env.Systems {
			if s.OSInfo.Type == datagen.OSLinux || s.OSInfo.Type == datagen.OSOpenStackKVM {
				found[s.OSInfo.Name] = true
			}
		}
		require.Len(t, found, 1)
		return slices.Collect(maps.Keys(found))[0]
	}
	chosen := map[string]map[string]bool{}
	for seed := range int64(40) {
		cfg := config.EnvironmentConfig{SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}, Counts: config.EnvironmentCounts{Systems: 10}}
		samba := cfg
		samba.DomainName, samba.DomainType = "corp.example.com", "samba"
		alone, err := BuildEnvironment(zap.NewNop(), cfg, []config.Generator{{Type: config.GeneratorTypeHostMetrics}})
		require.NoError(t, err)
		want := linux(alone)
		for name, tc := range map[string]struct {
			cfg        config.EnvironmentConfig
			gens       []config.Generator
			partitions []string
		}{
			"shared":            {cfg, json, nil},
			"shared, openstack": {cfg, []config.Generator{kvm}, nil},
			"shared, samba":     {samba, json, nil},
			"partitions":        {cfg, json, []string{"a", "b"}},
		} {
			env, err := buildSharedEnvironment(zap.NewNop(), tc.cfg, tc.gens, nil, tc.partitions...)
			require.NoError(t, err)
			require.Equal(t, want, linux(env), "seed %d, %s", seed, name)
			if chosen[name] == nil {
				chosen[name] = map[string]bool{}
			}
			chosen[name][want] = true
			for _, instance := range append(tc.partitions, "c")[:max(1, len(tc.partitions))] {
				env := overTheWire(t, env)
				if tc.partitions != nil {
					require.NoError(t, env.SpeakFor(instance))
				}
				require.NoError(t, BindGenerators(env, []config.Generator{kvm}))
				require.Equal(t, want, hostIdentity(env, kvm, 0).OSInfo.Name)
			}
		}
	}
	for name, distributions := range chosen {
		require.Len(t, distributions, 6, name)
	}
}

// sharedWith returns the environment another instance gets from a provider
// that runs only a json generator on a fleet of one system in a domain.
func sharedWith(t *testing.T, seed int64) *datagen.Environment {
	t.Helper()
	env, err := buildSharedEnvironment(zap.NewNop(), config.EnvironmentConfig{
		DomainName: "corp.example.com",
		SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}, Counts: config.EnvironmentCounts{Systems: 1},
	}, []config.Generator{{Type: config.GeneratorTypeJSON}}, nil)
	require.NoError(t, err)
	return overTheWire(t, env)
}

// TestPlacementInASharedEnvironment pins that an instance other than the
// provider can place the generators of one application with those of its host,
// and that a group no single shared host suits stops it from starting.
func TestPlacementInASharedEnvironment(t *testing.T) {
	for seed := range int64(200) {
		for _, app := range []config.GeneratorType{
			config.GeneratorTypeNginx, config.GeneratorTypeApache, config.GeneratorTypeApacheCombined,
			config.GeneratorTypeApacheError, config.GeneratorTypePostgres, config.GeneratorTypeF5,
		} {
			env := sharedWith(t, seed)
			gens := []config.Generator{
				{Type: config.GeneratorTypeHostMetrics},
				{Type: app, Machine: "m"},
				{Type: config.GeneratorTypeHostMetrics, Machine: "m"},
				{Type: config.GeneratorTypeJSON, Machine: "m"},
				{Type: config.GeneratorTypeKubernetes, Machine: "m"},
			}
			require.NoError(t, BindGenerators(env, gens), "seed %d: %s", seed, app)
			host := hostIdentity(env, gens[1], 0)
			require.Same(t, host, hostIdentity(env, gens[2], 1))
			require.Same(t, host, hostIdentity(env, gens[3], 0))
			require.Same(t, host, hostIdentity(env, gens[4], 0))
		}
	}

	// Few seeds lack such hosts by chance, so check what is asked for too.
	others := otherGenerators()
	placements, err := config.Placements(others)
	require.NoError(t, err)
	for _, app := range []string{datagen.AppNginx, datagen.AppApacheHTTPServer, datagen.AppPostgreSQL} {
		require.Contains(t, RequiredHosts(others, placements), datagen.HostRequirement{
			OS: datagen.OSLinux, Roles: []datagen.SystemRole{datagen.RoleServer}, Apps: true, Applications: []string{app},
		})
	}

	dc := config.Generator{Type: config.GeneratorTypeWel, Wel: config.WelGeneratorConfig{Role: "dc"}}
	first, second := dc, dc
	first.Machine, second.Machine = "dc1", "dc2"
	gens := []config.Generator{first, second}
	require.ErrorContains(t, BindGenerators(sharedWith(t, 1), gens), `machine "dc2"`)

	// The provider's own placements always fit.
	env, err := buildSharedEnvironment(zap.NewNop(), config.EnvironmentConfig{Counts: config.EnvironmentCounts{Systems: 1}}, gens, nil)
	require.NoError(t, err)
	require.NoError(t, BindGenerators(overTheWire(t, env), gens))
	_, err = buildSharedEnvironment(zap.NewNop(), config.EnvironmentConfig{}, append(gens, config.Generator{Type: config.GeneratorTypeNop, Machine: "x"}), nil)
	require.ErrorContains(t, err, "does not describe a host")
}

// TestPlacementsLeaveScarceHosts pins that a placement any host suits does not
// take the only host another placement can use, whichever it would pick first.
func TestPlacementsLeaveScarceHosts(t *testing.T) {
	linux := &datagen.SystemIdentity{Hostname: "linux", Role: datagen.RoleServer, OSInfo: datagen.OSInfo{Type: datagen.OSLinux}}
	aix := &datagen.SystemIdentity{Hostname: "aix", Role: datagen.RoleServer, OSInfo: datagen.OSInfo{Type: datagen.OSAIX}}
	gens := []config.Generator{
		{Type: config.GeneratorTypeFile, Machine: "any"},
		{Type: config.GeneratorTypeHostMetrics, Machine: "aix", HostMetrics: config.HostMetricsGeneratorConfig{OS: "aix"}},
	}
	for _, systems := range [][]*datagen.SystemIdentity{{linux, aix}, {aix, linux}} {
		env := &datagen.Environment{Systems: systems}
		require.NoError(t, BindGenerators(env, gens))
		require.Same(t, linux, hostIdentity(env, gens[0], 0))
		require.Same(t, aix, hostIdentity(env, gens[1], 0))
	}
}

func TestSharedEnvironmentHoldsTheProvidersOwnNeeds(t *testing.T) {
	dc := config.Generator{Type: config.GeneratorTypeWel, Wel: config.WelGeneratorConfig{Role: "dc"}}
	env, err := buildSharedEnvironment(zap.NewNop(), config.EnvironmentConfig{Counts: config.EnvironmentCounts{Systems: 1}}, []config.Generator{dc, dc, dc}, nil)
	require.NoError(t, err)
	hosts := map[*datagen.SystemIdentity]bool{}
	for i := range 3 {
		hosts[hostIdentity(env, dc, i)] = true
	}
	require.Len(t, hosts, 3, "one host per entry")
}

func TestBindGeneratorsNamesWhatIsMissing(t *testing.T) {
	empty := &datagen.Environment{}
	for _, tc := range []struct {
		gen  config.Generator
		want string
	}{
		{config.Generator{Type: config.GeneratorTypeWel}, "wel"},
		{config.Generator{Type: config.GeneratorTypeFile}, "filegen"},
		{config.Generator{Type: config.GeneratorTypePaloAlto}, "palo-alto"},
		{config.Generator{Type: config.GeneratorTypeFlow}, "flow"},
		{config.Generator{Type: config.GeneratorTypeF5}, "f5"},
	} {
		require.ErrorContains(t, BindGenerators(empty, []config.Generator{tc.gen}), tc.want)
	}
	require.NoError(t, BindGenerators(empty, []config.Generator{{Type: config.GeneratorTypeNop}, {Type: config.GeneratorTypeWinevt}}))
}

func startNATS(t *testing.T) *server.Server {
	t.Helper()
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true})
	require.NoError(t, err)
	srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	require.True(t, srv.ReadyForConnections(10*time.Second))
	return srv
}

func TestSharedEnvironment(t *testing.T) {
	srv := startNATS(t)
	load := func(instance string, envCfg config.EnvironmentConfig, gens []config.Generator, logger *zap.Logger) (*datagen.Environment, error) {
		cfg := &config.Config{Environment: envCfg, Generators: gens, Coordination: config.Coordination{
			Servers: []string{srv.ClientURL()}, Simulation: "sim", Instance: instance, EnvironmentProvider: "a",
			HeartbeatInterval: time.Second, MemberTimeout: 5 * time.Second, StartTimeout: 10 * time.Second,
		}}
		nodeCfg, err := cfg.Coordination.NodeConfig()
		require.NoError(t, err)
		node, err := coordination.New(nodeCfg, coordination.Options{})
		require.NoError(t, err)
		require.NoError(t, node.Start(context.Background()))
		t.Cleanup(func() { require.NoError(t, node.Stop(context.Background())) })
		return SharedEnvironment(context.Background(), logger, envshare.NewLoad(node), cfg, time.Now(), nil)
	}

	core, logs := observer.New(zap.InfoLevel)
	var pinned []config.Generator
	for _, vendor := range []string{"arista", "cisco", "juniper"} {
		pinned = append(pinned, config.Generator{Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{ExporterVendor: vendor}})
	}
	seed := int64(2) // its unpinned entries would take the Juniper device
	a, err := load("a", config.EnvironmentConfig{DomainName: "a.example", SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}}, []config.Generator{{Type: config.GeneratorTypeJSON}}, zap.New(core))
	require.NoError(t, err)
	require.Empty(t, logs.FilterMessageSnippet("environment settings").All())
	unpinned := config.Generator{Type: config.GeneratorTypeFlow}
	b, err := load("b", config.EnvironmentConfig{DomainName: "b.example"}, append(pinned, unpinned), zap.New(core))
	require.NoError(t, err)
	require.Equal(t, "a.example", b.Domain.Name)
	require.Equal(t, 1, logs.FilterMessageSnippet("environment settings").Len(), "b's own settings have no effect, so say so")
	require.Equal(t, a.Systems[0].Hostname, b.Systems[0].Hostname)

	// An instance's own placement can ask for more than the environment has.
	_, err = load("c", config.EnvironmentConfig{}, []config.Generator{
		{Type: config.GeneratorTypeWel, Machine: "one", Wel: config.WelGeneratorConfig{Role: "workstation"}},
		{Type: config.GeneratorTypeHostMetrics, HostMetrics: config.HostMetricsGeneratorConfig{OS: "windows"}, Machine: "one"},
	}, zap.New(core))
	require.NoError(t, err)
	dcs := make([]config.Generator, len(a.Systems)+1)
	for i := range dcs {
		dcs[i] = config.Generator{Type: config.GeneratorTypeWel, Machine: fmt.Sprint("dc", i), Wel: config.WelGeneratorConfig{Role: "dc"}}
	}
	_, err = load("d", config.EnvironmentConfig{}, dcs, zap.New(core))
	require.ErrorContains(t, err, `the environment of instance "a" does not suit this one: the environment has no host free for the generators placed on machine`)
	_, err = load("e", config.EnvironmentConfig{}, append(dcs, config.Generator{Type: config.GeneratorTypeNop, Machine: "x"}), zap.New(core))
	require.ErrorContains(t, err, "does not describe a host")

	// As in an environment of its own, the pinned entries' devices are set
	// aside, even when the other entries pick first and take all the rest.
	routers := 0
	for _, n := range b.NetworkSystems {
		if n.L3Routing != nil {
			routers++
		}
	}
	devices := map[*datagen.NetworkSystemIdentity]bool{}
	for ordinal := len(pinned); ordinal < routers; ordinal++ {
		devices[flowExporter(b, unpinned, ordinal)] = true
	}
	for ordinal, g := range pinned {
		devices[flowExporter(b, g, ordinal)] = true
	}
	require.Len(t, devices, routers)
}

func TestNewCoordination(t *testing.T) {
	node, err := NewCoordination(zap.NewNop(), config.Coordination{}, embed.TelemetrySettings{})
	require.NoError(t, err)
	require.Nil(t, node)

	cfg := config.Coordination{
		Servers: []string{"nats://x"}, Simulation: "sim", Instance: "a", EnvironmentProvider: "a",
		HeartbeatInterval: time.Second, MemberTimeout: 5 * time.Second, StartTimeout: time.Second,
	}
	node, err = NewCoordination(zap.NewNop(), cfg, embed.TelemetrySettings{})
	require.NoError(t, err)
	require.NotNil(t, node)
	_, err = SharedEnvironment(context.Background(), zap.NewNop(), envshare.NewLoad(node), &config.Config{Coordination: cfg}, time.Now(), nil)
	require.ErrorIs(t, err, coordination.ErrNotRunning)

	cfg.EnableTLS, cfg.TLS.CertificateAuthority = true, []string{"/does/not/exist"}
	_, err = NewCoordination(zap.NewNop(), cfg, embed.TelemetrySettings{})
	require.ErrorContains(t, err, "coordination TLS")
}

// TestNeedsOfNamesWhatNeedsThem pins that each requirement and its name are at the same
// position.
func TestNeedsOfNamesWhatNeedsThem(t *testing.T) {
	gens := []config.Generator{
		{Type: config.GeneratorTypeJSON},
		{Type: config.GeneratorTypeWel, Wel: config.WelGeneratorConfig{Role: "dc"}},
		{Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{ExporterVendor: "cisco"}},
		{Type: config.GeneratorTypeWel, Machine: "one", Wel: config.WelGeneratorConfig{Role: "workstation"}},
	}
	placements, err := config.Placements(gens)
	require.NoError(t, err)
	needs := needsOf(gens, placements)
	require.Len(t, needs.HostsFor, len(needs.Hosts))
	require.Len(t, needs.VendorsFor, len(needs.Vendors))
	require.Equal(t, []string{"the flow generator"}, needs.VendorsFor)
	require.Equal(t, `machine "one" of the generators`, needs.HostsFor[0])
	require.Contains(t, needs.Hosts[0].Roles, datagen.RoleWorkstation)
	at := slices.Index(needs.HostsFor, "the wel generator")
	require.Positive(t, at)
	require.Contains(t, needs.Hosts[at].Roles, datagen.RoleDC)
	require.Equal(t, needs.Routers, needs.OwnRouters)
}

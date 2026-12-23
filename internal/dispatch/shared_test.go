package dispatch

import (
	"context"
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
	for _, vendor := range []string{"cisco", "arista", "juniper", "f5", "palo-alto", "fortinet"} {
		gens = append(gens, config.Generator{Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{ExporterVendor: vendor}})
	}
	return gens
}

// TestSharedEnvironmentSuitsAnyInstance pins that the provider's environment
// has a host or device for each kind of generator another instance may run,
// however small the configured fleet and whatever the provider itself runs.
func TestSharedEnvironmentSuitsAnyInstance(t *testing.T) {
	for seed := range int64(5) {
		envCfg := config.EnvironmentConfig{SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}, Counts: config.EnvironmentCounts{Systems: 1, NetworkSystems: 1}}
		env, err := buildSharedEnvironment(zap.NewNop(), envCfg, []config.Generator{{Type: config.GeneratorTypeJSON}})
		require.NoError(t, err)
		require.NoError(t, checkEnvironment(env, allGenerators()))
	}
}

func TestSharedEnvironmentHoldsTheProvidersOwnNeeds(t *testing.T) {
	dc := config.Generator{Type: config.GeneratorTypeWel, Wel: config.WelGeneratorConfig{Role: "dc"}}
	env, err := buildSharedEnvironment(zap.NewNop(), config.EnvironmentConfig{Counts: config.EnvironmentCounts{Systems: 1}}, []config.Generator{dc, dc, dc})
	require.NoError(t, err)
	hosts := map[*datagen.SystemIdentity]bool{}
	for i := range 3 {
		hosts[hostIdentity(env, dc, i)] = true
	}
	require.Len(t, hosts, 3, "one host per entry")
}

func TestCheckEnvironmentNamesWhatIsMissing(t *testing.T) {
	empty := &datagen.Environment{}
	for _, tc := range []struct {
		gen  config.Generator
		want string
	}{
		{config.Generator{Type: config.GeneratorTypeWel}, "wel"},
		{config.Generator{Type: config.GeneratorTypeFile}, "filegen"},
		{config.Generator{Type: config.GeneratorTypePaloAlto}, "palo-alto"},
		{config.Generator{Type: config.GeneratorTypeFlow}, "flow"},
	} {
		require.ErrorContains(t, checkEnvironment(empty, []config.Generator{tc.gen}), tc.want)
	}
	require.NoError(t, checkEnvironment(empty, []config.Generator{{Type: config.GeneratorTypeNop}, {Type: config.GeneratorTypeWinevt}}))
}

func TestSharedEnvironment(t *testing.T) {
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true})
	require.NoError(t, err)
	srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	require.True(t, srv.ReadyForConnections(10*time.Second))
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
		return SharedEnvironment(context.Background(), logger, envshare.NewLoad(node), cfg)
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
	_, err = SharedEnvironment(context.Background(), zap.NewNop(), envshare.NewLoad(node), &config.Config{Coordination: cfg})
	require.ErrorIs(t, err, coordination.ErrNotRunning)

	cfg.EnableTLS, cfg.TLS.CertificateAuthority = true, []string{"/does/not/exist"}
	_, err = NewCoordination(zap.NewNop(), cfg, embed.TelemetrySettings{})
	require.ErrorContains(t, err, "coordination TLS")
}

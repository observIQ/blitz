package dispatch

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/embed"
	welcatalog "github.com/observiq/blitz/generator/wel/catalog"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envshare"
	"go.uber.org/zap"
)

// NewCoordination returns the node for cfg, not started yet, or nil when
// coordination is off.
func NewCoordination(logger *zap.Logger, cfg config.Coordination, tel embed.TelemetrySettings) (*coordination.Node, error) {
	if !cfg.Enabled() {
		return nil, nil
	}
	nodeCfg, err := cfg.NodeConfig()
	if err != nil {
		return nil, err
	}
	return coordination.New(nodeCfg, coordination.Options{Logger: logger, MeterProvider: tel.MeterProvider})
}

// SharedEnvironment returns the simulated environment that every instance of
// the simulation of load's node uses. cfg's environment settings apply only on the
// configured provider. It takes the place of BuildEnvironment when Blitz is
// coordinated, and the node must be running.
func SharedEnvironment(ctx context.Context, logger *zap.Logger, load *envshare.Load, cfg *config.Config) (*datagen.Environment, error) {
	coord, gens := cfg.Coordination, cfg.EffectiveGenerators()
	if coord.Instance != coord.EnvironmentProvider && cfg.Environment != (config.EnvironmentConfig{}) {
		logger.Warn("this instance's environment settings are not used, those of the provider are",
			zap.String("provider", coord.EnvironmentProvider))
	}
	env, err := envshare.Share(ctx, load, envshare.Options{
		Instance: coord.Instance,
		Provider: coord.EnvironmentProvider,
		Timeout:  coord.StartTimeout,
		Build: func() (*datagen.Environment, error) {
			return buildSharedEnvironment(logger, cfg.Environment, gens)
		},
		Logger: logger,
	})
	if err != nil {
		return nil, err
	}
	if err := checkEnvironment(env, gens); err != nil {
		// Safety net: this build's provider covers every generator, so it takes
		// one that ran another version.
		return nil, err
	}
	claimPinnedExporters(env, gens)
	return env, nil
}

// buildSharedEnvironment builds an environment for gens and for whatever the
// other instances run, which the provider cannot know: on top of what gens
// need, it has one host or device for each kind a generator can require.
func buildSharedEnvironment(logger *zap.Logger, envCfg config.EnvironmentConfig, gens []config.Generator) (*datagen.Environment, error) {
	vendors, hosts, others := RequiredAppliances(gens), RequiredHosts(gens), otherGenerators()
	for _, v := range RequiredAppliances(others) {
		if !slices.Contains(vendors, v) {
			vendors = append(vendors, v)
		}
	}
	for _, h := range RequiredHosts(others) {
		if !slices.ContainsFunc(hosts, func(have datagen.HostRequirement) bool { return reflect.DeepEqual(have, h) }) {
			hosts = append(hosts, h)
		}
	}
	return envCfg.Build(logger, vendors, hosts, max(RequiredRouters(gens), 1))
}

// otherGenerators holds one generator for each distinct requirement that
// hostRequirement, applianceVendor and exporterVendor can return.
func otherGenerators() []config.Generator {
	gens := []config.Generator{
		{Type: config.GeneratorTypePaloAlto},
		{Type: config.GeneratorTypeF5},
		{Type: config.GeneratorTypeJSON},
		{Type: config.GeneratorTypeKubernetes},
	}
	for _, role := range []welcatalog.MachineRole{welcatalog.RoleDC, welcatalog.RoleMember, welcatalog.RoleWorkstation} {
		gens = append(gens, config.Generator{Type: config.GeneratorTypeWel, Wel: config.WelGeneratorConfig{Role: string(role)}})
	}
	for _, os := range datagen.OSTypes() {
		gens = append(gens, config.Generator{Type: config.GeneratorTypeHostMetrics, HostMetrics: config.HostMetricsGeneratorConfig{OS: string(os)}})
	}
	for _, vendor := range datagen.ExporterVendors() {
		gens = append(gens, config.Generator{Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{ExporterVendor: vendor}})
	}
	return gens
}

// checkEnvironment reports a generator that env has no host or device for. It
// would otherwise describe the machine Blitz runs on, which is in no shared
// environment.
func checkEnvironment(env *datagen.Environment, gens []config.Generator) error {
	// A selection is remembered, so select from a copy.
	probe := &datagen.Environment{Systems: env.Systems, NetworkSystems: env.NetworkSystems}
	for i, g := range gens {
		var found bool
		switch g.Type {
		case config.GeneratorTypeNop, config.GeneratorTypeWinevt:
			found = true // they describe no simulated host
		case config.GeneratorTypePaloAlto:
			found = applianceIdentity(probe, g, i) != nil
		case config.GeneratorTypeFlow:
			found = flowExporter(probe, g, i) != nil
		case config.GeneratorTypeF5:
			found = applianceIdentity(probe, g, i) != nil && hostIdentity(probe, g, i) != nil
		default:
			found = hostIdentity(probe, g, i) != nil
		}
		if !found {
			return fmt.Errorf("the shared environment has no host or device that a %s generator can describe, run the same Blitz version everywhere", g.Type)
		}
	}
	return nil
}

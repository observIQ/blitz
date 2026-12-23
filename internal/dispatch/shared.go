package dispatch

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"time"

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
// coordinated, and the node must be running. launched is when this instance was launched.
// The simulation starts then if this instance builds the environment, and the others
// learn it from that.
func SharedEnvironment(ctx context.Context, logger *zap.Logger, load *envshare.Load, cfg *config.Config, launched time.Time) (*datagen.Environment, error) {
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
			built, err := buildSharedEnvironment(logger, cfg.Environment, gens)
			built.SetLaunched(launched)
			return built, err
		},
		Logger: logger,
	})
	if err != nil {
		return nil, err
	}
	if err := BindGenerators(env, gens); err != nil {
		return nil, fmt.Errorf("the environment of instance %q does not suit this one: %w", coord.EnvironmentProvider, err)
	}
	return env, nil
}

// buildSharedEnvironment builds an environment for gens and for whatever the
// other instances run, which the provider cannot know: on top of what gens
// need, it has one host or device for each kind a generator can require.
func buildSharedEnvironment(logger *zap.Logger, envCfg config.EnvironmentConfig, gens []config.Generator) (*datagen.Environment, error) {
	placements, err := config.Placements(gens)
	if err != nil {
		return nil, err
	}
	others := otherGenerators()
	otherPlacements, err := config.Placements(others)
	if err != nil {
		return nil, err // safety net: otherGenerators places only what fits together
	}
	vendors, hosts, otherHosts := RequiredAppliances(gens), RequiredHosts(gens, placements), RequiredHosts(others, otherPlacements)
	for _, v := range RequiredAppliances(others) {
		if !slices.Contains(vendors, v) {
			vendors = append(vendors, v)
		}
	}
	for _, h := range otherHosts {
		if !slices.ContainsFunc(hosts, func(have datagen.HostRequirement) bool { return reflect.DeepEqual(have, h) }) {
			hosts = append(hosts, h)
		}
	}
	return envCfg.Build(logger, vendors, hosts, max(RequiredRouters(gens), 1))
}

// otherGenerators holds one generator for each distinct requirement that
// config.Generator.HostRequirement, applianceVendor and exporterVendor can
// return. Each application is placed with Linux host metrics, so another instance
// can put the two on one machine as well.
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
	for _, app := range []config.GeneratorType{config.GeneratorTypeNginx, config.GeneratorTypeApache, config.GeneratorTypePostgres} {
		gens = append(gens, config.Generator{Type: app, Machine: string(app)},
			config.Generator{Type: config.GeneratorTypeHostMetrics, Machine: string(app)})
	}
	for _, os := range datagen.OSTypes() {
		gens = append(gens, config.Generator{Type: config.GeneratorTypeHostMetrics, HostMetrics: config.HostMetricsGeneratorConfig{OS: string(os)}})
	}
	for _, vendor := range datagen.ExporterVendors() {
		gens = append(gens, config.Generator{Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{ExporterVendor: vendor}})
	}
	return gens
}

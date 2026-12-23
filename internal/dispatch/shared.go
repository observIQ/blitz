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
	return coordination.New(nodeCfg, coordination.Options{Logger: logger, MeterProvider: tel.MeterProvider, TracerProvider: tel.TracerProvider})
}

// SharedEnvironment returns the simulated environment that every instance of
// the simulation of load's node uses. cfg's environment settings apply only on the
// configured provider. It takes the place of BuildEnvironment when Blitz is
// coordinated, and the node must be running. launched is when this instance was launched.
// The simulation starts then if this instance builds the environment, and the others
// learn it from that. contributor may be nil. It takes part when this instance builds the
// environment. All of it is one span of the node, with the steps below it.
func SharedEnvironment(ctx context.Context, logger *zap.Logger, load *envshare.Load, cfg *config.Config, launched time.Time, contributor datagen.Contributor) (env *datagen.Environment, err error) {
	node := load.Node()
	ctx, span := node.StartSpan(ctx, "blitz.environment.share")
	defer func() { coordination.EndSpan(span, err) }()
	coord, gens := cfg.Coordination, cfg.EffectiveGenerators()
	if coord.Instance != coord.EnvironmentProvider && !reflect.ValueOf(cfg.Environment).IsZero() {
		logger.Warn("this instance's environment settings are not used, those of the provider are",
			zap.String("provider", coord.EnvironmentProvider))
	}
	env, err = envshare.Share(ctx, load, envshare.Options{
		Instance: coord.Instance,
		Provider: coord.EnvironmentProvider,
		Timeout:  coord.StartTimeout,
		Build: func() (*datagen.Environment, error) {
			built, err := buildShared(ctx, logger, cfg.Environment, gens, contributor, coord.Partitions...)
			if err != nil {
				return nil, err
			}
			SetLaunched(built, false, launched)
			return built, nil
		},
		Logger: logger,
	})
	if err != nil {
		return nil, err
	}
	var instances []string
	for _, p := range env.Partitions {
		instances = append(instances, p.Instance)
	}
	if !slices.Equal(instances, coord.Partitions) {
		return nil, coordination.WithErrorType(fmt.Errorf("coordination.partitions is %v here, but the running simulation was started with %v: use the same list everywhere, and restart every instance to change it",
			coord.Partitions, instances), "partitions_differ")
	}
	_, bindSpan := node.StartSpan(ctx, "blitz.environment.bind")
	defer func() { coordination.EndSpan(bindSpan, err) }()
	if len(instances) > 0 {
		if err := describePartition(logger, env, coord, gens); err != nil {
			return nil, err
		}
		if err := traceTimeline(ctx, load, env); err != nil {
			return nil, err // safety net: the graph was checked when env was decoded
		}
		return env, nil
	}
	logger.Info("this instance may describe every machine of the simulation, and so may the others: run different generators on each, or set coordination.partitions",
		zap.String("instance", coord.Instance))
	if err := BindGenerators(env, gens); err != nil {
		return nil, fmt.Errorf("the environment of instance %q does not suit this one: %w", coord.EnvironmentProvider, err)
	}
	return env, nil
}

// describePartition binds gens to machines of this instance's partition, and
// logs what the partition is.
func describePartition(logger *zap.Logger, env *datagen.Environment, coord config.Coordination, gens []config.Generator) error {
	if err := env.SpeakFor(coord.Instance); err != nil {
		return err // safety net: the partitions were checked when env was decoded
	}
	if err := BindGenerators(env, gens); err != nil {
		return fmt.Errorf("the partition of instance %q does not suit it: %w; list the same generators on instance %q as well, so that every partition is built with enough machines",
			coord.Instance, err, coord.EnvironmentProvider)
	}
	partitions, err := datagen.NewPartitionMap(env)
	if err != nil {
		return err // safety net, as above
	}
	machines := partitions.Machines(coord.Instance)
	var datacenters, silent []string
	for _, m := range machines {
		if at := m.Location(); at != nil && at.Datacenter != "" && !slices.Contains(datacenters, at.Datacenter) {
			datacenters = append(datacenters, at.Datacenter)
		}
		if len(env.GeneratorsOn(m)) == 0 {
			silent = append(silent, m.ID)
		}
	}
	slices.Sort(datacenters)
	logger.Info("this instance describes only the machines of its partition",
		zap.String("instance", coord.Instance), zap.Strings("partitions", coord.Partitions), zap.Strings("datacenters", datacenters),
		zap.Int("machines", len(machines)), zap.Int("without_generator", len(silent)))
	if len(silent) > 0 {
		logger.Debug("no generator describes these machines of the partition", zap.Strings("machines", silent))
	}
	return nil
}

// buildShared builds an environment for gens and for whatever the
// other instances run, which the provider cannot know: on top of what gens
// need, it has one host or device for each kind a generator can require. With
// partitions, each of them has all of these. A Windows domain controller is
// among them only when this instance asks for a domain that has those. With an OS mix, only
// what gens need has to be there.
func buildShared(ctx context.Context, logger *zap.Logger, envCfg config.EnvironmentConfig, gens []config.Generator, contributor datagen.Contributor, partitions ...string) (*datagen.Environment, error) {
	placements, err := config.Placements(gens)
	if err != nil {
		return nil, err
	}
	others := otherGenerators()
	otherPlacements, err := config.Placements(others)
	if err != nil {
		return nil, err // safety net: otherGenerators places only what fits together
	}
	// Only the needs of gens are certain, so only those have a name in it. A plugin that
	// replaces the machines need not have one of every other kind. An instance that
	// then lacks one says so.
	needs := needsOf(gens, placements)
	for _, v := range RequiredAppliances(others) {
		if !slices.Contains(needs.Vendors, v) {
			needs.Vendors = append(needs.Vendors, v)
		}
	}
	domain, err := envCfg.RequestedDomain(needs.Hosts)
	if err != nil {
		return nil, err // safety net: the configuration was validated
	}
	own := len(needs.Hosts)
	for _, h := range RequiredHosts(others, otherPlacements) {
		if domain != datagen.DomainWindows && h.NeedsController() {
			continue // what another instance might run asks for no domain, nor for another type
		}
		if !slices.ContainsFunc(needs.Hosts, func(have datagen.HostRequirement) bool { return reflect.DeepEqual(have, h) }) {
			needs.Hosts = append(needs.Hosts, h)
		}
	}
	// With an OS mix, the environment has only what the listed systems can give.
	for i := range needs.Hosts[own:] {
		needs.Hosts[own+i].Optional = true
	}
	needs.Routers = max(needs.Routers, 1)
	needs.Partitions = partitions
	// So that a failure reaches what they describe, on every instance that runs the same
	// ones. Nobody knows here what the others run.
	needs.Bind = func(env *datagen.Environment) error { return BindGenerators(env, gens) }
	return envCfg.BuildWith(ctx, logger, needs, contributor)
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

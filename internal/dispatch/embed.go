// Package dispatch maps blitz generator configuration to constructed
// generator instances. The functions here are the canonical mapping
// from `config.Generator.Type` to the corresponding generator package's
// constructor — used both by the standalone CLI (cmd/blitz) and by the
// public embed entry point (github.com/observiq/blitz/config).
package dispatch

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator"
	apachegen "github.com/observiq/blitz/generator/apache"
	apachecombinedgen "github.com/observiq/blitz/generator/apache_combined"
	apacheerrorgen "github.com/observiq/blitz/generator/apache_error"
	f5gen "github.com/observiq/blitz/generator/f5"
	f5catalog "github.com/observiq/blitz/generator/f5/catalog"
	"github.com/observiq/blitz/generator/filegen"
	fixgen "github.com/observiq/blitz/generator/fix"
	"github.com/observiq/blitz/generator/fix/catalog"
	flowgen "github.com/observiq/blitz/generator/flow"
	"github.com/observiq/blitz/generator/hardware"
	"github.com/observiq/blitz/generator/hostmetrics"
	jsongen "github.com/observiq/blitz/generator/json"
	"github.com/observiq/blitz/generator/kubernetes"
	"github.com/observiq/blitz/generator/nginx"
	"github.com/observiq/blitz/generator/okta"
	"github.com/observiq/blitz/generator/paloalto"
	"github.com/observiq/blitz/generator/postgres"
	tracesgen "github.com/observiq/blitz/generator/traces"
	"github.com/observiq/blitz/generator/wel"
	welcatalog "github.com/observiq/blitz/generator/wel/catalog"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"go.uber.org/zap"
)

// EmbedConsumers bundles the per-signal consumers an embedding host can
// supply. LogConsumer is required for any log-yielding generator;
// MetricConsumer is required for metric-yielding generators
// (hostmetrics, hardware); TraceConsumer is required for trace-yielding
// generators (traces). ForEmbed only consults the field that matches
// the requested generator type — pass nil for the others when their
// signal isn't needed.
type EmbedConsumers struct {
	LogConsumer    embed.LogConsumer
	MetricConsumer embed.MetricConsumer
	TraceConsumer  embed.TraceConsumer
	FlowConsumer   embed.FlowConsumer
}

func (c EmbedConsumers) requireLog(typ config.GeneratorType) error {
	if c.LogConsumer == nil {
		return fmt.Errorf("generator type %q requires EmbedConsumers.LogConsumer", typ)
	}
	return nil
}

func (c EmbedConsumers) requireMetric(typ config.GeneratorType) error {
	if c.MetricConsumer == nil {
		return fmt.Errorf("generator type %q requires EmbedConsumers.MetricConsumer", typ)
	}
	return nil
}

func (c EmbedConsumers) requireTrace(typ config.GeneratorType) error {
	if c.TraceConsumer == nil {
		return fmt.Errorf("generator type %q requires EmbedConsumers.TraceConsumer", typ)
	}
	return nil
}

func (c EmbedConsumers) requireFlow(typ config.GeneratorType) error {
	if c.FlowConsumer == nil {
		return fmt.Errorf("generator type %q requires EmbedConsumers.FlowConsumer", typ)
	}
	return nil
}

// ForEmbed constructs an embed.ProducerModule for the given generator
// config wired to the relevant consumer in `consumers`. fileGenLibrary
// is optional and only consulted by the filegen generator: pass
// embeddedlibrary.FS() (with the `embed_library` build tag set) to use
// the snapshot shipped in the blitz module, or nil to fall back to
// reading ./data_library/ from the process cwd.
//
// env is the simulated identity environment. When non-nil, the
// generator's host identity is resolved from it (see hostIdentity) so emitted
// records carry the simulated host's host.* / os.* / deployment.* attributes;
// when nil, generators fall back to the running process's hostname.
//
// Returns an error when the configured generator type requires a
// consumer that is nil in `consumers` (e.g. hostmetrics without a
// MetricConsumer, traces without a TraceConsumer), and for generator
// types that are not embed-eligible at all (nop, winevt).
func ForEmbed(logger *zap.Logger, genCfg config.Generator, consumers EmbedConsumers, fileGenLibrary fs.FS, env *datagen.Environment, tel embed.TelemetrySettings) (embed.ProducerModule, error) {
	return ForEmbedAt(logger, genCfg, 0, consumers, fileGenLibrary, env, nil, tel)
}

// ForEmbedAt is ForEmbed for the entry at ordinal among the configured
// generators of its type (0 for the first), so same-type entries in a
// generators: list describe distinct hosts. conds tells what happens to those
// hosts while Blitz runs, and may be nil.
func ForEmbedAt(logger *zap.Logger, genCfg config.Generator, ordinal int, consumers EmbedConsumers, fileGenLibrary fs.FS, env *datagen.Environment, conds *Conditions, tel embed.TelemetrySettings) (embed.ProducerModule, error) {
	if logger == nil {
		return nil, fmt.Errorf("logger cannot be nil")
	}
	switch genCfg.Type {
	case config.GeneratorTypeJSON:
		if err := consumers.requireLog(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := jsongen.New(logger, genCfg.JSON.Workers, genCfg.JSON.Rate, genCfg.JSON.Type, consumers.LogConsumer, tel, generator.WithIdentity(hostIdentity(env, genCfg, ordinal)), generator.WithHook(conds.host(genCfg, ordinal)))
		return module(mod, err)
	case config.GeneratorTypePaloAlto:
		if err := consumers.requireLog(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := paloalto.New(logger, genCfg.PaloAlto.Workers, genCfg.PaloAlto.Rate, consumers.LogConsumer, tel, generator.WithAppliance(applianceIdentity(env, genCfg, ordinal)), generator.WithApplianceHook(conds.device(genCfg, ordinal)), generator.WithLaunched(env.Booted()), generator.WithLocalUsers(env != nil && env.Domain == nil))
		return module(mod, err)
	case config.GeneratorTypeApache:
		if err := consumers.requireLog(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := apachegen.New(logger, genCfg.Apache.Workers, genCfg.Apache.Rate, consumers.LogConsumer, tel, generator.WithIdentity(hostIdentity(env, genCfg, ordinal)), generator.WithHook(conds.host(genCfg, ordinal)), generator.WithRequests(conds.requests(genCfg, ordinal)))
		return module(mod, err)
	case config.GeneratorTypeApacheCombined:
		if err := consumers.requireLog(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := apachecombinedgen.New(logger, genCfg.ApacheCombined.Workers, genCfg.ApacheCombined.Rate, consumers.LogConsumer, tel, generator.WithIdentity(hostIdentity(env, genCfg, ordinal)), generator.WithHook(conds.host(genCfg, ordinal)), generator.WithRequests(conds.requests(genCfg, ordinal)))
		return module(mod, err)
	case config.GeneratorTypeApacheError:
		if err := consumers.requireLog(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := apacheerrorgen.New(logger, genCfg.ApacheError.Workers, genCfg.ApacheError.Rate, consumers.LogConsumer, tel, generator.WithIdentity(hostIdentity(env, genCfg, ordinal)), generator.WithHook(conds.host(genCfg, ordinal)))
		return module(mod, err)
	case config.GeneratorTypeNginx:
		if err := consumers.requireLog(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := nginx.New(logger, genCfg.Nginx.Workers, genCfg.Nginx.Rate, consumers.LogConsumer, tel, generator.WithIdentity(hostIdentity(env, genCfg, ordinal)), generator.WithHook(conds.host(genCfg, ordinal)), generator.WithRequests(conds.requests(genCfg, ordinal)))
		return module(mod, err)
	case config.GeneratorTypePostgres:
		if err := consumers.requireLog(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := postgres.New(logger, genCfg.Postgres.Workers, genCfg.Postgres.Rate, consumers.LogConsumer, tel, generator.WithIdentity(hostIdentity(env, genCfg, ordinal)), generator.WithHook(conds.host(genCfg, ordinal)), generator.WithSessions(conds.sessions(genCfg, ordinal)), generator.WithLaunched(env.Booted()))
		return module(mod, err)
	case config.GeneratorTypeKubernetes:
		if err := consumers.requireLog(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := kubernetes.New(logger, genCfg.Kubernetes.Workers, genCfg.Kubernetes.Rate, genCfg.Kubernetes.Format, consumers.LogConsumer, tel, generator.WithIdentity(hostIdentity(env, genCfg, ordinal)), generator.WithHook(conds.host(genCfg, ordinal)))
		return module(mod, err)
	case config.GeneratorTypeFile:
		if err := consumers.requireLog(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := filegen.New(logger, genCfg.Filegen.Workers, genCfg.Filegen.Rate, genCfg.Filegen.Source, genCfg.Filegen.CacheEnabled, genCfg.Filegen.CacheTTL, consumers.LogConsumer, fileGenLibrary, tel, generator.WithIdentity(hostIdentity(env, genCfg, ordinal)), generator.WithHook(conds.host(genCfg, ordinal)))
		if err == nil {
			mod.SetSeed(genCfg.Filegen.Seed)
			if genCfg.Filegen.Mode == config.FileModeReplay {
				err = mod.SetReplay()
			}
		}
		return module(mod, err)
	case config.GeneratorTypeOkta:
		if err := consumers.requireLog(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := okta.New(logger, genCfg.Okta.Workers, genCfg.Okta.Rate, consumers.LogConsumer, tel, generator.WithIdentity(hostIdentity(env, genCfg, ordinal)), generator.WithHook(conds.host(genCfg, ordinal)))
		return module(mod, err)
	case config.GeneratorTypeWel:
		if err := consumers.requireLog(genCfg.Type); err != nil {
			return nil, err
		}
		// An unset role follows the resolved host (wel.New).
		role := welcatalog.MachineRole(genCfg.Wel.Role)
		mod, err := wel.New(wel.Config{
			Logger:    logger,
			Workers:   genCfg.Wel.Workers,
			Rate:      genCfg.Wel.Rate,
			Computer:  genCfg.Wel.Computer,
			Domain:    genCfg.Wel.Domain,
			Role:      role,
			Channels:  genCfg.Wel.Channels,
			Consumer:  consumers.LogConsumer,
			Identity:  hostIdentity(env, genCfg, ordinal),
			Hook:      conds.host(genCfg, ordinal),
			Launched:  env.Booted(),
			Telemetry: tel,
		})
		return module(mod, err)
	case config.GeneratorTypeFIX:
		if err := consumers.requireLog(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := newFIX(logger, genCfg.FIX, consumers.LogConsumer, hostIdentity(env, genCfg, ordinal), conds.host(genCfg, ordinal), tel)
		return module(mod, err)
	case config.GeneratorTypeFlow:
		if err := consumers.requireFlow(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := flowgen.New(logger, genCfg.Flow.Workers, genCfg.Flow.Rate, flowgen.Scenario(genCfg.Flow.Scenario), genCfg.Flow.Seed, consumers.FlowConsumer, tel,
			generator.WithAppliance(flowExporter(env, genCfg, ordinal)), generator.WithApplianceHook(conds.device(genCfg, ordinal)), generator.WithFlows(conds.flows(genCfg, ordinal)), generator.WithLaunched(env.Booted()))
		return module(mod, err)
	case config.GeneratorTypeF5:
		if err := consumers.requireLog(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := f5gen.New(logger, f5gen.Config{
			Workers:         genCfg.F5.Workers,
			Rate:            genCfg.F5.Rate,
			Hostname:        genCfg.F5.Hostname,
			EnabledProducts: genCfg.F5.EnabledProducts,
			Weights:         genCfg.F5.Weights,
			Seed:            genCfg.F5.Seed,
		}, consumers.LogConsumer, tel,
			// BIG-IP modules describe the F5 appliance; NGINX Plus and App
			// Protect describe the server host.
			generator.WithAppliance(applianceIdentity(env, genCfg, ordinal)), generator.WithApplianceHook(conds.device(genCfg, ordinal)),
			generator.WithIdentity(hostIdentity(env, genCfg, ordinal)), generator.WithHook(conds.host(genCfg, ordinal)), generator.WithLaunched(env.Booted()))
		return module(mod, err)
	case config.GeneratorTypeHostMetrics:
		if err := consumers.requireMetric(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := hostmetrics.New(hostmetrics.Config{
			Logger:       logger,
			Rate:         genCfg.HostMetrics.Rate,
			OS:           genCfg.HostMetrics.OS,
			Hostname:     genCfg.HostMetrics.Hostname,
			ScraperNames: genCfg.HostMetrics.Scrapers,
			Consumer:     consumers.MetricConsumer,
			Seed:         genCfg.HostMetrics.Seed,
			Identity:     hostIdentity(env, genCfg, ordinal),
			Environment:  env,
			Hook:         conds.host(genCfg, ordinal),
			Launched:     env.Booted(),
			Traffic:      conds.hostTraffic(genCfg, ordinal),
			Telemetry:    tel,
		})
		return module(mod, err)
	case config.GeneratorTypeHardware:
		if err := consumers.requireMetric(genCfg.Type); err != nil {
			return nil, err
		}
		m, ok := hardwareMachine(env, genCfg, ordinal)
		if !ok {
			return nil, noHardware(genCfg)
		}
		mod, err := hardware.New(hardware.Config{
			Logger:    logger,
			Rate:      genCfg.Hardware.Rate,
			Machine:   m,
			Hook:      conds.hardware(genCfg, ordinal).Hook,
			Launched:  env.Booted(),
			Consumer:  consumers.MetricConsumer,
			Telemetry: tel,
		})
		return module(mod, err)
	case config.GeneratorTypeTraces:
		if err := consumers.requireTrace(genCfg.Type); err != nil {
			return nil, err
		}
		mod, err := tracesgen.New(tracesgen.Config{
			Logger:    logger,
			Workers:   genCfg.Traces.Workers,
			Rate:      genCfg.Traces.Rate,
			Hostname:  genCfg.Traces.Hostname,
			Consumer:  consumers.TraceConsumer,
			Seed:      genCfg.Traces.Seed,
			Identity:  hostIdentity(env, genCfg, ordinal),
			Hook:      conds.host(genCfg, ordinal),
			Database:  conds.peers(genCfg, ordinal, datagen.RequirementDatabase),
			Cache:     conds.peers(genCfg, ordinal, datagen.RequirementCache),
			Traffic:   conds.programTraffic(genCfg, ordinal),
			Telemetry: tel,
		})
		return module(mod, err)
	case config.GeneratorTypeNop:
		return nil, fmt.Errorf("generator type %q does not produce records; not embed-eligible", genCfg.Type)
	case config.GeneratorTypeWinevt:
		return nil, fmt.Errorf("generator type %q is DEPRECATED and is not available via embed; the legacy single-template Windows Event XML generator has been superseded by the multi-channel `wel` generator (see docs/generator/wel.md). The standalone blitz CLI still accepts `winevt` with a deprecation warning", genCfg.Type)
	default:
		return nil, fmt.Errorf("unknown generator type %q", genCfg.Type)
	}
}

// module returns a just-constructed generator as a ProducerModule, or a nil
// module on error, so a typed-nil pointer never escapes as a non-nil interface.
func module[T embed.ProducerModule](mod T, err error) (embed.ProducerModule, error) {
	if err != nil {
		return nil, err
	}
	return mod, nil
}

// hostIdentity resolves the simulated host a generator's records describe: the
// environment's deterministic SystemFor selection keyed by the generator type,
// so the same component always maps to the same host and distinct components
// spread across the fleet. The selection honors the generator's
// HostRequirement, so an OS-limited generator only ever gets a host of its OS
// and an application's generator a host running it. A generator placed on a
// machine gets that machine, assigned when the environment was built.
// Returns nil only without an environment: an environment built with
// RequiredHosts always holds a host that meets the requirement.
//
// Keying by component gives one host per generator (the default granularity).
// Finer per-worker granularity — one host per worker — is a future opt-in that
// would key SystemFor by component plus worker index.
func hostIdentity(env *datagen.Environment, genCfg config.Generator, ordinal int) *datagen.SystemIdentity {
	if env == nil {
		return nil
	}
	return env.SystemFor(string(genCfg.Type), ordinal, genCfg.HostRequirement())
}

// applianceVendor is the network appliance a generator describes, or "" for a
// generator that describes a host.
func applianceVendor(t config.GeneratorType) datagen.ApplianceVendor {
	switch t {
	case config.GeneratorTypePaloAlto:
		return datagen.VendorPaloAlto
	case config.GeneratorTypeF5:
		return datagen.VendorF5
	default:
		return ""
	}
}

// applianceIdentity resolves the environment appliance an appliance generator
// describes, or nil without an environment.
func applianceIdentity(env *datagen.Environment, genCfg config.Generator, ordinal int) *datagen.NetworkSystemIdentity {
	if env == nil {
		return nil
	}
	return env.ApplianceFor(string(genCfg.Type), ordinal, applianceVendor(genCfg.Type))
}

// RequiredAppliances lists the appliance vendor of each configured generator
// entry that describes one, once per entry, so the environment holds a
// separate device for every entry.
func RequiredAppliances(gens []config.Generator) []datagen.ApplianceVendor {
	var out []datagen.ApplianceVendor
	for _, g := range gens {
		if v := applianceVendor(g.Type); v != "" {
			out = append(out, v)
		}
		if v := exporterVendor(g); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// RequiredRouters counts the flow generators, so the environment holds a
// routing device for each, pinned or not, and every entry gets its own.
func RequiredRouters(gens []config.Generator) int {
	n := 0
	for _, g := range gens {
		if g.Type == config.GeneratorTypeFlow {
			n++
		}
	}
	return n
}

// exporterVendor is a flow generator's configured exporter vendor, or "" for
// any vendor (and for every other generator type). Validate has already
// rejected an unknown spelling.
func exporterVendor(g config.Generator) datagen.ApplianceVendor {
	if g.Type != config.GeneratorTypeFlow {
		return ""
	}
	v, _ := datagen.ParseExporterVendor(g.Flow.ExporterVendor)
	return v
}

// flowExporter resolves the environment routing device a flow generator's
// records come from, or nil without an environment.
func flowExporter(env *datagen.Environment, genCfg config.Generator, ordinal int) *datagen.NetworkSystemIdentity {
	if env == nil {
		return nil
	}
	return env.FlowExporterFor(string(genCfg.Type), ordinal, exporterVendor(genCfg))
}

// BuildEnvironment builds the simulated environment for gens: envCfg's fleet,
// plus a device for every appliance and a system for every host requirement
// the generators need, with every generator bound to its machine (see
// datagen.Environment.GeneratorsOn). Both loaders build through it so they
// cannot drift.
func BuildEnvironment(logger *zap.Logger, envCfg config.EnvironmentConfig, gens []config.Generator) (*datagen.Environment, error) {
	return BuildEnvironmentWith(context.Background(), logger, envCfg, gens, nil)
}

// BuildEnvironmentWith is BuildEnvironment with a contributor, which may be nil. It
// tries no further random seed once ctx is done.
func BuildEnvironmentWith(ctx context.Context, logger *zap.Logger, envCfg config.EnvironmentConfig, gens []config.Generator, contributor datagen.Contributor) (*datagen.Environment, error) {
	placements, err := config.Placements(gens)
	if err != nil {
		return nil, err
	}
	needs := needsOf(gens, placements)
	needs.Bind = func(env *datagen.Environment) error { return BindGenerators(env, gens) }
	return envCfg.BuildWith(ctx, logger, needs, contributor)
}

// needsOf lists what gens need of an environment, and which of them needs it.
func needsOf(gens []config.Generator, placements []config.Placement) config.Needs {
	n := config.Needs{
		Vendors: RequiredAppliances(gens), Hosts: RequiredHosts(gens, placements), Routers: RequiredRouters(gens),
	}
	n.OwnRouters = n.Routers
	for _, g := range gens {
		if len(RequiredAppliances([]config.Generator{g})) > 0 {
			n.VendorsFor = append(n.VendorsFor, neededBy(g, describesDevice(g)))
		}
	}
	// In the order of RequiredHosts.
	for _, p := range placements {
		n.HostsFor = append(n.HostsFor, fmt.Sprintf("machine %q of the generators", p.Machine))
	}
	for _, g := range gens {
		if len(RequiredHosts([]config.Generator{g}, nil)) > 0 {
			n.HostsFor = append(n.HostsFor, neededBy(g, g.DescribesHost()))
		}
	}
	return n
}

// neededBy names g in an error, or is "" when no record of g describes the machine. An
// F5 generator gets a device and a server whatever products it has, so that they do not
// change the seeded environment.
func neededBy(g config.Generator, describes bool) string {
	if !describes {
		return ""
	}
	return fmt.Sprintf("the %s generator", g.Type)
}

// BindGenerators resolves every generator's machine in env and records the
// generator on it, in config order. The loaders' later calls return these same
// machines. It runs before any generator is constructed, so each can read what
// else runs on its machine.
//
// BuildEnvironment calls it. A process that decoded an environment another one
// sent calls it once with its own generators, before any other lookup: the
// same generators then get the same machines as in the sender. It errors when
// env, built for other generators, has no machine that one of gens can
// describe, or no separate host for a placement. That is a datagen.SeedError, since the
// seed decides which machines there are.
func BindGenerators(env *datagen.Environment, gens []config.Generator) error {
	placements, err := config.Placements(gens)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(RequiredHosts(gens, placements), datagen.HostRequirement.NeedsController) {
		switch {
		case env.Domain == nil:
			return errors.New("the environment has no domain, so a wel generator with the role dc has no domain controller to describe: set environment.domain_name on the instance that provides the environment")
		case env.Domain.Type == datagen.DomainSamba:
			return errors.New("the domain controllers of the environment run Samba on Linux, so a wel generator with the role dc has none to describe: set environment.domain_type to windows on the instance that provides the environment")
		}
	}
	claimPinnedExporters(env, gens)
	refs := make([]datagen.GeneratorRef, len(gens))
	ordinals := map[config.GeneratorType]int{}
	for i, g := range gens {
		refs[i] = datagen.GeneratorRef{Key: string(g.Type), Ordinal: ordinals[g.Type]}
		ordinals[g.Type]++
	}
	// Placements first, so no other entry of a member's type takes its machine.
	groups := make([]datagen.Placement, len(placements))
	for i, p := range placements {
		groups[i].Requirement = p.Requirement
		for _, m := range p.Members {
			groups[i].Members = append(groups[i].Members, refs[m])
		}
	}
	if i := env.Place(groups); i >= 0 {
		return &datagen.SeedError{Err: fmt.Errorf("the environment has no host free for the generators placed on machine %q, which need %s", placements[i].Machine, placements[i].Requirement.Describe())}
	}
	for i, g := range gens {
		workers, rate := g.Load()
		b := datagen.GeneratorBinding{Type: refs[i].Key, Ordinal: refs[i].Ordinal, Workers: workers, Rate: rate}
		if describesDevice(g) {
			d := deviceFor(env, g, b.Ordinal)
			if d == nil {
				return &datagen.SeedError{Err: fmt.Errorf("the environment has no device that a %s generator can describe", g.Type)}
			}
			env.Bind(datagen.Machine{Identity: d}, shared(g, b, f5catalog.HostBIGIP))
		}
		if g.Type == config.GeneratorTypeHardware {
			m, ok := hardwareMachine(env, g, b.Ordinal)
			if !ok {
				return noHardware(g)
			}
			b.ShowsComponents = true
			env.Bind(m, b)
			continue
		}
		if g.DescribesHost() {
			h := hostIdentity(env, g, b.Ordinal)
			if h == nil {
				return &datagen.SeedError{Err: fmt.Errorf("the environment has no host that a %s generator can describe, which needs %s: if the instance that provides the environment sets environment.os_mix, it has to list such a system and give it enough machines", g.Type, g.HostRequirement().Describe())}
			}
			b.Application, b.Program, b.ShowsErrors = g.Application(), programOf(g, h), g.ShowsErrors()
			env.Bind(datagen.Machine{Identity: h}, shared(g, b, f5catalog.HostNGINX))
		}
	}
	return nil
}

// shared returns the binding of g to its machine of kind h. An F5 generator can
// log from a device and from an NGINX server, so each has a part of the load.
func shared(g config.Generator, b datagen.GeneratorBinding, h f5catalog.Host) datagen.GeneratorBinding {
	if g.Type == config.GeneratorTypeF5 {
		if share := g.F5.ShareFrom(h); share < 1 {
			b.Share = share
		}
	}
	return b
}

// hardwareMachine is the machine whose hardware g reports. It reports false when
// env has none of its kind.
func hardwareMachine(env *datagen.Environment, g config.Generator, ordinal int) (datagen.Machine, bool) {
	kind := g.Hardware.MachineKind()
	switch {
	case env == nil:
		return datagen.Machine{}, false
	case kind != datagen.KindSystem:
		return env.MachineFor(string(g.Type), ordinal, kind)
	}
	m, ok := env.MachineOf(hostIdentity(env, g, ordinal))
	return m, ok && len(m.Hardware()) > 0
}

func noHardware(g config.Generator) error {
	return &datagen.SeedError{Err: fmt.Errorf("the environment has no %s whose hardware a %s generator can report on", g.Hardware.MachineKind(), g.Type)}
}

// describesDevice reports whether a generator's records describe one of the
// environment's network devices.
func describesDevice(g config.Generator) bool {
	switch g.Type {
	case config.GeneratorTypeFlow, config.GeneratorTypePaloAlto:
		return true
	case config.GeneratorTypeF5:
		return g.F5.LogsFrom(f5catalog.HostBIGIP)
	default:
		return false
	}
}

// deviceFor is the environment device that the records of g, which describes
// one, come from. It is nil when env has none that fits.
func deviceFor(env *datagen.Environment, g config.Generator, ordinal int) *datagen.NetworkSystemIdentity {
	if g.Type == config.GeneratorTypeFlow {
		return flowExporter(env, g, ordinal)
	}
	return applianceIdentity(env, g, ordinal)
}

// claimPinnedExporters resolves the vendor-pinned flow entries' exporters
// before any other, so an entry that takes any routing device can never take
// the device a pinned entry needs. The loaders' later calls return these same
// devices.
func claimPinnedExporters(env *datagen.Environment, gens []config.Generator) {
	ordinal := 0
	for _, g := range gens {
		if g.Type != config.GeneratorTypeFlow {
			continue
		}
		if exporterVendor(g) != "" {
			flowExporter(env, g, ordinal)
		}
		ordinal++
	}
}

// RequiredHosts lists the hosts the configured generators need, so the
// environment can be built to hold them: one per placement, since each is a
// machine of its own, then one per other generator. A generator outside a
// placement that accepts any system (and an appliance-only one) adds nothing.
// Placements come first to match the order their machines are taken in.
func RequiredHosts(gens []config.Generator, placements []config.Placement) []datagen.HostRequirement {
	var out []datagen.HostRequirement
	for _, p := range placements {
		out = append(out, p.Requirement)
	}
	for _, g := range gens {
		if g.Machine != "" {
			continue
		}
		if req := g.HostRequirement(); req.OS != "" || len(req.Roles) > 0 {
			out = append(out, req)
		}
	}
	return out
}

// newFIX translates the YAML-shaped FIXGeneratorConfig into the
// catalog-typed fix.Config and constructs a FIX generator. Version and
// EnabledCategories strings are validated; an empty version defaults to
// FIX 4.4 and an empty EnabledCategories means "all 10 categories".
func newFIX(logger *zap.Logger, cfg config.FIXGeneratorConfig, consumer embed.LogConsumer, id *datagen.SystemIdentity, hook *condition.Hook, tel embed.TelemetrySettings) (embed.ProducerModule, error) {
	fc := fixgen.Config{
		Workers:      cfg.Workers,
		Rate:         cfg.Rate,
		SenderCompID: cfg.SenderCompID,
		TargetCompID: cfg.TargetCompID,
		Seed:         cfg.Seed,
		Identity:     id,
		Hook:         hook,
	}
	if cfg.Version != "" {
		v, err := catalog.VersionFromString(cfg.Version)
		if err != nil {
			return nil, fmt.Errorf("fix: %w", err)
		}
		fc.Version = v
	}
	for _, s := range cfg.EnabledCategories {
		c, err := catalog.AssetCategoryFromString(s)
		if err != nil {
			return nil, fmt.Errorf("fix: %w", err)
		}
		fc.EnabledCategories = append(fc.EnabledCategories, c)
	}
	return fixgen.New(logger, fc, consumer, tel)
}

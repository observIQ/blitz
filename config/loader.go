// Package config is the public entry point for embedding hosts that want
// to consume blitz programmatically. It parses blitz YAML configuration
// bytes (the same shape the standalone CLI accepts via --config) and
// either returns the parsed *Config for hosts that want to do their own
// module construction (Load), or constructs the corresponding
// embed.ProducerModule slice directly (LoadModules).
//
// The latter is the recommended path: it avoids the embedding host
// having to re-implement the generator-type dispatch and keeps the
// per-generator construction details in blitz where they belong.
//
// Standalone blitz CLI users do NOT use this package — they go through
// cmd/blitz directly. This package exists for hosts that import blitz
// as a library (e.g., the OTel telemetrygeneratorreceiver).
package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/embed"
	internalconfig "github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/dispatch"
	"github.com/observiq/blitz/internal/envshare"
	"github.com/spf13/viper"
	"go.uber.org/zap"
)

// Config is the parsed blitz configuration. Re-exported from
// internal/config so embedding hosts can inspect the parsed YAML
// without crossing Go's internal/ visibility boundary.
type Config = internalconfig.Config

// LoadOpts configures Load. The zero value loads pure YAML with no
// overlay.
type LoadOpts struct {
	// EnvOverrides is an optional map of YAML-key → value overlays the
	// host supplies on top of the parsed YAML, mirroring the override
	// path the standalone blitz CLI uses for BLITZ_* environment
	// variables. Keys use the dotted YAML path (e.g. "generator.type"
	// overrides cfg.Generator.Type; "output.otlp-grpc.host" overrides
	// cfg.Output.OTLPGrpc.Host).
	//
	// Hosts populate this from their own environment-loading mechanism
	// — typically by scanning their process env for BLITZ_*-prefixed
	// variables, stripping the prefix, and mapping each to its YAML
	// path before passing them in. blitz does NOT read os.Environ()
	// directly in embedded mode; that remains the host's responsibility
	// so the host's env-loading, secret-resolution, and prefix
	// conventions are not bypassed.
	//
	// CLI flag bindings are out of scope for embedded mode and are not
	// honored via this map. Hosts that need flag-like overrides should
	// translate them into YAML paths themselves.
	EnvOverrides map[string]string
}

// Load parses blitz YAML bytes into a *Config and optionally overlays
// host-supplied env-style overrides on top of the YAML. The returned
// config has been validated.
//
// Use this when the embedding host wants to inspect the parsed config
// (or do its own module construction) rather than going through the
// LoadModules pipeline.
//
// Load resolves and checks the config exactly as the standalone CLI does:
// unset keys get the same declared defaults, for the singular forms and for
// every `outputs:`/`generators:` entry alike, and a config that sets both the
// singular and plural form of a key is rejected. The only differences from
// the CLI loader are where overrides come from:
// (1) blitz does not read os.Environ() directly; see LoadOpts.EnvOverrides
// for the host-driven equivalent; (2) cobra/CLI flag bindings are not
// applied, since embedded hosts have no flags to bind.
//
// A plugins: list is decoded and checked, but nothing in embedded mode runs it. A
// host that builds its own modules has to refuse it, as LoadModules does.
func Load(yamlBytes []byte, opts LoadOpts) (*Config, error) {
	v := viper.New()
	internalconfig.SetDefaults(v)
	v.SetConfigType("yaml")
	if err := v.ReadConfig(bytes.NewReader(yamlBytes)); err != nil {
		return nil, fmt.Errorf("parse blitz YAML: %w", err)
	}
	internalconfig.MigrateDeprecatedKeys(v)
	for k, val := range opts.EnvOverrides {
		v.Set(k, val)
	}
	// After the overrides, so an overridden singular form counts as set.
	explicit := func(o *internalconfig.Override) bool {
		for k := range opts.EnvOverrides {
			if strings.EqualFold(k, o.Field) {
				return true
			}
		}
		return false
	}
	if err := internalconfig.ValidateExclusiveOutputConfig(v, explicit); err != nil {
		return nil, fmt.Errorf("validate blitz config: %w", err)
	}
	if err := internalconfig.ValidateExclusiveGeneratorConfig(v, explicit); err != nil {
		return nil, fmt.Errorf("validate blitz config: %w", err)
	}
	cfg := internalconfig.NewConfig()
	if err := v.Unmarshal(cfg); err != nil {
		return nil, fmt.Errorf("unmarshal blitz config: %w", err)
	}
	if err := internalconfig.ApplyListDefaults(v, cfg); err != nil {
		return nil, fmt.Errorf("apply blitz list defaults: %w", err)
	}
	if err := internalconfig.ApplyPlugins(v, yamlBytes, cfg); err != nil {
		return nil, fmt.Errorf("decode blitz plugins: %w", err)
	}
	cfg.ResolveExpandedSeeds()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate blitz config: %w", err)
	}
	return cfg, nil
}

// ErrPluginsNotEmbeddable is returned by LoadModules for a config that lists
// plugins. The programs would start here, before the environment is built, but the
// modules that LoadModules returns give it no way to learn that the host has
// dropped them, so the programs could outlive their use. They would also run with
// the rights of the host, which may take its configuration from elsewhere and not
// expect that to start programs.
var ErrPluginsNotEmbeddable = errors.New("an embedded Blitz does not run plugins: " +
	"remove plugins: from its configuration, or run the plugins with the blitz command")

// EmbedOpts configures the modules built by LoadModules.
type EmbedOpts struct {
	// Logger is the zap logger handed to each constructed generator.
	// Nil yields a no-op logger.
	Logger *zap.Logger

	// LogConsumer is the destination for every record any constructed
	// log generator produces. Required when a log-yielding generator is
	// configured.
	LogConsumer embed.LogConsumer

	// MetricConsumer is the destination for every metric point any
	// constructed metric generator (e.g. hostmetrics) produces. Required
	// when a metric-yielding generator is configured.
	MetricConsumer embed.MetricConsumer

	// TraceConsumer is the destination for every span any constructed
	// trace generator (e.g. traces) produces. Required when a
	// trace-yielding generator is configured.
	TraceConsumer embed.TraceConsumer

	// FlowConsumer is the destination for every flow record the flow
	// generator produces. Required when a flow generator is configured.
	FlowConsumer embed.FlowConsumer

	// FileGenLibrary is the optional filesystem the filegen generator
	// consults for `package:`-prefixed source references and bare-name
	// library fallbacks. Pass embeddedlibrary.FS() (with the
	// `embed_library` build tag set) to use the data_library snapshot
	// shipped in the blitz module. Nil falls back to reading
	// ./data_library/ from the process cwd, matching what the
	// standalone CLI does.
	FileGenLibrary fs.FS

	// EnvOverrides is forwarded to Load (see LoadOpts.EnvOverrides).
	// Use it when the embedding host wants YAML overlays equivalent to
	// the CLI's BLITZ_* env-var path; blitz never reads os.Environ()
	// itself in embedded mode.
	EnvOverrides map[string]string

	// Telemetry carries the OTel providers blitz routes its own
	// self-telemetry through, forwarded to every constructed generator. The
	// zero value falls back to the process-global providers.
	Telemetry embed.TelemetrySettings

	// Coordination is the running node from NewCoordination. Required when the
	// config turns coordination on, and nil otherwise.
	Coordination *coordination.Node
}

// NewCoordination returns the node that connects a coordinated config to the
// other instances of its simulation, or nil when the config leaves
// coordination off. It uses opts' Logger, Telemetry and EnvOverrides.
//
// The host starts the node, passes it to LoadModules in EmbedOpts, and stops it
// after the modules have stopped. It may use the node itself in between.
func NewCoordination(yamlBytes []byte, opts EmbedOpts) (*coordination.Node, error) {
	cfg, err := Load(yamlBytes, LoadOpts{EnvOverrides: opts.EnvOverrides})
	if err != nil {
		return nil, err
	}
	return dispatch.NewCoordination(opts.logger(), cfg.Coordination, opts.Telemetry)
}

// logger returns the logger every component shares, bridged to the host's
// LoggerProvider. Components do not re-bridge: a bridged zap logger propagates
// to the child loggers they derive. A nil LoggerProvider leaves it zap-only.
func (o EmbedOpts) logger() *zap.Logger {
	logger := o.Logger
	if logger == nil {
		logger = zap.NewNop()
	}
	return o.Telemetry.BridgedLogger(logger)
}

// LoadModules parses blitz YAML bytes, constructs the corresponding
// embed.ProducerModule instances wired to the host's LogConsumer, and
// returns them ready to be passed to embed.New as
// `embed.Config{Modules: ...}`.
//
// Every generator that produces logs, metrics, traces or flow records is
// supported, and needs the matching consumer in opts. Two types return an
// error: nop, which produces no records, and the deprecated winevt, which wel
// replaces.
//
// Returns a non-nil error if any generator in the parsed config is not
// embed-eligible; partial results are NOT returned, so callers don't
// silently lose generators they thought would be wired up.
//
// With coordination, a further call for the same node takes over from the one
// before it once it succeeds. An error leaves the earlier one in place.
func LoadModules(yamlBytes []byte, opts EmbedOpts) ([]embed.ProducerModule, error) {
	launched := time.Now() // when the simulated machines boot
	logger := opts.logger()
	cfg, err := Load(yamlBytes, LoadOpts{EnvOverrides: opts.EnvOverrides})
	if err != nil {
		return nil, err
	}
	if len(cfg.Plugins) > 0 {
		return nil, ErrPluginsNotEmbeddable
	}
	internalconfig.LogRemovedSettings(logger, cfg)
	gens := cfg.EffectiveGenerators()

	// Resolve the simulated identity environment once for the whole config, so
	// every generator draws its host identity from the same fleet.
	var env *datagen.Environment
	load := envshare.NewLoad(opts.Coordination) // nil without coordination
	switch on := cfg.Coordination.Enabled(); {
	case on && opts.Coordination == nil:
		return nil, errors.New("the config turns coordination on, so EmbedOpts.Coordination must hold the node from NewCoordination")
	case !on && opts.Coordination != nil:
		return nil, errors.New("EmbedOpts.Coordination is set, but the config does not turn coordination on")
	case on:
		// startTimeout bounds this, and so does stopping the node.
		env, err = dispatch.SharedEnvironment(context.Background(), logger, load, cfg, launched, nil)
	default:
		env, err = dispatch.BuildEnvironment(logger, cfg.Environment, gens)
	}
	if err != nil {
		return nil, fmt.Errorf("build environment: %w", err)
	}
	dispatch.SetLaunched(env, opts.Coordination != nil, launched)

	conds, err := dispatch.ConditionsOf(logger, clockwork.NewRealClock(), env)
	if err != nil { // safety net: building the environment checks the same
		return nil, fmt.Errorf("follow the machines: %w", err)
	}
	if load != nil {
		// Those of every generator in the config, since the host can start a module
		// at any time. It waits a moment for the other instances, or until the node
		// stops.
		conds.ShareRates(context.Background(), logger, load, cfg.Coordination.Instance)
	}

	// This counts the errors of the consumers. Those that the host has wired itself
	// stay as they are.
	host := embed.Host{
		Logs:      opts.LogConsumer,
		Metrics:   opts.MetricConsumer,
		Traces:    opts.TraceConsumer,
		Flows:     opts.FlowConsumer,
		Telemetry: opts.Telemetry,
	}
	if err := (embed.Config{}).Wire(&host); err != nil {
		return nil, fmt.Errorf("wire the consumers: %w", err)
	}
	consumers := dispatch.EmbedConsumers{
		LogConsumer:    host.Logs,
		MetricConsumer: host.Metrics,
		TraceConsumer:  host.Traces,
		FlowConsumer:   host.Flows,
	}
	modules := make([]embed.ProducerModule, 0, len(gens))
	ordinals := map[internalconfig.GeneratorType]int{}
	for i, gen := range gens {
		// Same-type entries take successive ordinals so each describes its own host.
		mod, err := dispatch.ForEmbedAt(logger, gen, ordinals[gen.Type], consumers, opts.FileGenLibrary, env, conds, opts.Telemetry)
		ordinals[gen.Type]++
		if err != nil {
			return nil, fmt.Errorf("generator[%d] type=%q: %w", i, gen.Type, err)
		}
		modules = append(modules, mod)
	}
	if err := load.TakeOver(); err != nil {
		return nil, fmt.Errorf("take part in the simulation: %w", err)
	}
	return modules, nil
}

package config

import (
	"github.com/spf13/viper"
	"go.uber.org/zap"
)

// MigrateDeprecatedKeys rewrites legacy YAML key names to their current
// canonical equivalents in the supplied viper instance, so old configs
// continue to load after a key rename.
//
// Viper aliases (`viper.RegisterAlias`) are not used here because they
// are consulted only by Get / IsSet; Unmarshal traverses the underlying
// settings tree directly and ignores aliases. The only way to make a
// renamed key honored by Unmarshal is to physically move the value
// before decoding.
//
// Currently migrated keys (all forms case-insensitive in viper):
//   - generator.paloAlto → generator.palo-alto
//   - output.otlpGrpc    → output.otlp-grpc
//   - outputs[].otlpGrpc → outputs[].otlp-grpc
//   - generators[].paloAlto → generators[].palo-alto
//
// Behavior:
//   - If only the legacy key is set in the config file, its value
//     moves to the canonical key.
//   - If only the canonical key is set in the config file, nothing
//     changes.
//   - If both are set in the config file, the canonical key wins and
//     the legacy key is left in place (no-op, since Unmarshal will
//     read the canonical).
//
// The "is set in the config file" check uses `v.InConfig`, not
// `v.IsSet`. The CLI path binds defaults for every override via
// `Override.Bind` (e.g. `v.SetDefault("output.otlp-grpc.host", "")`)
// before the YAML is read, which makes `v.IsSet("output.otlp-grpc")`
// return true even when the user only wrote the legacy `otlpGrpc:`
// sub-tree — causing the migration guard to skip and silently drop
// the user's values. `v.InConfig` ignores defaults / env / flags and
// reflects only what the parsed config sources contain, which is the
// semantic this migration actually wants.
//
// Values move in place inside the config viper just read, never through
// v.Set: a Set override would outlive the next config read and shadow it.
//
// These deprecated keys will be removed in a future release; users
// should update their configs to the canonical form.
func MigrateDeprecatedKeys(v *viper.Viper) {
	for _, r := range deprecatedSections {
		if v.InConfig(r.parent+"."+r.from) && !v.InConfig(r.parent+"."+r.to) {
			if m, ok := v.Get(r.parent).(map[string]any); ok {
				m[r.to] = m[r.from]
				delete(m, r.from)
			}
		}
	}
	// List entries carry the same sub-keys, so rename them per entry. viper
	// lowercases these keys too.
	for _, r := range listRenames {
		entries, ok := v.Get(r.list).([]any)
		if !ok {
			continue
		}
		for _, e := range entries {
			m, ok := e.(map[string]any)
			if !ok {
				continue
			}
			if _, done := m[r.to]; done {
				continue
			}
			if val, found := m[r.from]; found {
				m[r.to] = val
				delete(m, r.from)
			}
		}
	}
}

// deprecatedSections are the legacy names of sections. viper lowercases keys
// when storing, so these are lower-case to match what is in the settings map.
var deprecatedSections = []struct{ parent, from, to string }{
	{"generator", "paloalto", "palo-alto"},
	{"output", "otlpgrpc", "otlp-grpc"},
}

// listRenames are the legacy sub-keys renamed inside each entry of a list.
var listRenames = []struct{ list, from, to string }{
	{"outputs", "otlpgrpc", "otlp-grpc"},
	{"generators", "paloalto", "palo-alto"},
}

// LogGeneratorDeprecations emits a Warn-level banner once per startup
// for every configured generator type that has been deprecated. The
// generator itself continues to function — this is a migration nudge,
// not a refusal. Embed users get a hard refusal at construction time
// in dispatch.ForEmbed; this function exists for the standalone CLI
// path where backward compatibility is preserved.
//
// Currently emits warnings for:
//   - generator.type: winevt → replaced by the multi-channel `wel` generator
func LogGeneratorDeprecations(logger *zap.Logger, cfg *Config) {
	if logger == nil || cfg == nil {
		return
	}
	for _, g := range cfg.EffectiveGenerators() {
		if g.Type == GeneratorTypeWinevt {
			logger.Warn(
				"DEPRECATED: the `winevt` generator is deprecated and not available via embed; " +
					"migrate to the `wel` generator (multi-channel, embed-friendly Windows Event Log). " +
					"See docs/generator/wel.md. The `winevt` generator continues to function in standalone " +
					"CLI mode for now.",
			)
		}
	}
}

// LogRemovedSettings emits a Warn once per startup for every configured
// setting that has been removed. A removed setting is ignored rather than
// rejected during a deprecation window, so existing configs keep loading.
//
// Currently emits warnings for:
//   - generator.hostmetrics.workers: one simulated host runs one worker, and
//     rate is the load knob. Parallel workers only duplicated the same host's
//     series.
//
// TODO: hostmetrics `workers` was removed (rate is the load knob). Expected in
// v0.25.0: turn this warning into a config validation error and drop the
// deprecated --generator-hostmetrics-workers flag.
func LogRemovedSettings(logger *zap.Logger, cfg *Config) {
	if logger == nil || cfg == nil {
		return
	}
	// The configured entries, not EffectiveGenerators: an entry with several
	// OSes is one setting, so it warns once.
	gens := cfg.Generators
	if len(gens) == 0 {
		gens = []Generator{cfg.Generator}
	}
	for _, g := range gens {
		if g.Type == GeneratorTypeHostMetrics && g.HostMetrics.Workers != 0 {
			logger.Warn(HostMetricsWorkersRemoved)
		}
	}
}

// HostMetricsWorkersRemoved is the warning for the removed
// generator.hostmetrics.workers setting, shared by the startup log and the
// deprecated CLI flag.
const HostMetricsWorkersRemoved = "`generator.hostmetrics.workers` is no longer supported and is ignored; " +
	"use `rate` for more frequent writes. Setting it is expected to fail config validation as of v0.25.0."

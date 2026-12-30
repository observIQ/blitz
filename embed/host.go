package embed

import (
	"github.com/observiq/blitz/internal/datagen"
)

// Host is the bundle of consumers and ambient resources a host process
// supplies to an embedded blitz runner.
//
// Each consumer field is optional: nil means the host does not want
// records of that signal type. Modules that produce a signal the host
// does not consume are still permitted; their output is dropped. Only when
// Resource has entries is that an error, see there.
type Host struct {
	// Logs is the destination for log records. Nil means logs are dropped.
	Logs LogConsumer

	// Metrics is the destination for metric points. Nil means metrics are dropped.
	Metrics MetricConsumer

	// Traces is the destination for spans. Nil means spans are dropped.
	Traces TraceConsumer

	// Flows is the destination for flow records. Nil means flows are dropped.
	Flows FlowConsumer

	// Resource has attributes that every record gets in Metadata.Resource, such
	// as a deployment ID. When a module sets the same key, its value stays.
	//
	// It needs Config.Wire before the modules are constructed. Runner.Start
	// returns an error if Resource has entries and a consumer above does not add
	// them, or if a module yields a signal that has no consumer above. Wire copies
	// the attributes, so the program can change its own map afterwards. Leave the
	// copy that Wire puts here as it is.
	Resource map[string]any

	// Telemetry carries the OTel providers and logger blitz routes its own
	// self-telemetry through: the zap Logger for internal diagnostics, and the
	// Meter, Tracer, and Logger providers blitz builds its metrics, spans, and
	// log bridge from. It is the single source for all three signals.
	//
	// The host builds one bundle and supplies the same value here (used by the
	// runner for the session-level runtime) and as EmbedOpts.Telemetry (used at
	// generator construction). Every field is optional with a nil-safe
	// fallback, so a zero-value bundle behaves as blitz did before providers
	// were injectable. See TelemetrySettings.
	Telemetry TelemetrySettings

	// Environment has no effect: neither the runner nor the modules read it. A
	// module gets its simulated host when it is constructed, from
	// config.LoadModules or from its own constructor.
	Environment *datagen.Environment
}

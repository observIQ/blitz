# Embedding blitz as a library

Blitz can run as a library inside a host process that wants to consume the telemetry blitz produces, without giving up the standalone CLI. The `embed` package exposes a small contract any host can implement.

The first concrete consumer is the [bindplane-otel-contrib telemetrygeneratorreceiver](https://github.com/observIQ/bindplane-otel-contrib/tree/main/receiver/telemetrygeneratorreceiver), but the contract is generic, designed to serve any host equally well.

## Module classification: Producer vs Effector

Every blitz module falls into one of two disjoint classes based on where its effect lands:

- **Producer**: yields structured telemetry records the host can consume in-process. Embed-eligible.
- **Effector**: side-effects outside blitz's process (operating-system event log, listening sockets that external clients poll). Not embed-eligible: the host can't observe these effects.

The split is a fact about the module, not a config knob. Classes are declared at compile time:

```go
type Module interface {
    Name() string
    Start(ctx context.Context) error
    Stop(ctx context.Context) error
}

type ProducerModule interface {
    Module
    isProducer()   // unexported marker
}

type EffectorModule interface {
    Module
    isEffector()
}
```

A module declares its class by embedding `embed.ProducerMarker` or `embed.EffectorMarker` in its struct. `embed.Config.Modules` is typed `[]ProducerModule`, so passing an Effector is a compile error. The type system enforces the embed contract.

## Records and consumers

Blitz emits four signal types, defined in `embed`:

- `LogRecord`: a single log entry (message, optional parser callback, metadata)
- `MetricPoint`: a single metric data point (gauge / sum / counter / histogram)
- `Span`: a single trace span
- `FlowRecord`: a single network flow (one direction of a connection)

Records are blitz-owned, wire-format-agnostic. OTLP encoding only happens at the OTLP-output boundary or in an OTel-pdata adapter; the embed contract itself does not pull `pdata`.

A host implements one or more consumer interfaces:

```go
type LogConsumer    interface { ConsumeLogs(ctx, []LogRecord) error }
type MetricConsumer interface { ConsumeMetrics(ctx, []MetricPoint) error }
type TraceConsumer  interface { ConsumeTraces(ctx, []Span) error }
type FlowConsumer   interface { ConsumeFlows(ctx, []FlowRecord) error }
```

Consumers receive batches. Most Producer modules push size-1 batches; the framework allows larger batches if a module wants to coalesce. The `traces` Producer is intentionally size-1 per call. Each span is scheduled at its own `EndTime` via `time.AfterFunc`. The consumer therefore observes spans arriving at staggered wall-clock moments, the way a real distributed system delivers them.

### Generators by signal type

Generator names are the `generator.type` values the config accepts.

| Signal  | Generators                                                                                                                                  | Consumer interface | Host field     |
|---------|---------------------------------------------------------------------------------------------------------------------------------------------|--------------------|----------------|
| Logs    | `apache-common`, `apache-combined`, `apache-error`, `f5`, `filegen`, `fix`, `json`, `kubernetes`, `nginx`, `okta`, `palo-alto`, `postgres`, `wel` | `LogConsumer`      | `Host.Logs`    |
| Metrics | `hardware`, `hostmetrics`                                                                                                                   | `MetricConsumer`   | `Host.Metrics` |
| Traces  | `traces`                                                                                                                                    | `TraceConsumer`    | `Host.Traces`  |
| Flows   | `flow`                                                                                                                                      | `FlowConsumer`     | `Host.Flows`   |

`nop` and `winevt` are excluded, and `LoadModules` rejects both with an explicit error. See "Not yet in the embed contract" and "Not embed-eligible at all" below.

A host populates `embed.Host` with whichever consumers correspond to the generators in its `Modules` slice. Embedded hosts that load configuration via `config.LoadModules` must populate the matching consumer field on `EmbedOpts` for each signal type their generators yield. Missing consumers surface as a clear construction-time error instead of a runtime no-op.

## Constructing an embedded runner

```go
import (
    "context"

    "github.com/observiq/blitz/embed"
    "github.com/observiq/blitz/generator/apache"
    "github.com/observiq/blitz/generator/traces"
)

func main() {
    logger := zap.NewNop()

    // 1. Build ONE self-telemetry bundle. Every field is optional and nil-safe.
    //    blitz builds its own metrics, spans, and log bridge from these. See
    //    "Self-telemetry" below.
    tel := embed.TelemetrySettings{
        Logger:         logger,           // blitz's internal zap logger (nil -> nop)
        MeterProvider:  myMeterProvider,  // nil -> process-global provider
        TracerProvider: myTracerProvider, // nil -> process-global provider
        LoggerProvider: myLoggerProvider, // nil -> logs stay zap-only (no bridge)
    }

    // 2. Host owns the consumers, ambient resources, and the SAME bundle.
    //    Wire makes the consumers add the attributes in Resource and follow the
    //    settings in cfg. Call it before you construct modules, and give them the
    //    consumers of host from then on. See "Resource attributes" and
    //    "Backpressure" below.
    host := embed.Host{
        Logs:      myLogConsumer,
        Metrics:   myMetricConsumer, // optional, required when a metric generator is wired
        Traces:    myTraceConsumer,  // optional, required when a trace generator is wired
        Flows:     myFlowConsumer,   // optional, required when the flow generator is wired
        Resource:  map[string]any{"deployment.id": "d-1"}, // optional
        Telemetry: tel,
    }
    var cfg embed.Config
    if err := cfg.Wire(&host); err != nil { /* ... */ }

    // 3. Bridge the logger once, then construct modules. Components do NOT
    //    re-bridge: a bridged zap logger propagates to the child loggers they
    //    derive, so one bridge here covers them all. config.LoadModules does
    //    this for you on the YAML path. Each component builds its metrics and
    //    tracer from tel.
    logger = tel.BridgedLogger(logger)
    apacheGen, _ := apache.New(logger, /*workers*/ 1, /*rate*/ time.Second, host.Logs, tel)
    hmGen, _ := hostmetrics.New(hostmetrics.Config{
        Logger:    logger,
        Rate:      10 * time.Second,
        OS:        "linux",
        Consumer:  host.Metrics,
        Telemetry: tel,
    })
    tracesGen, _ := traces.New(traces.Config{
        Logger:    logger,
        Workers:   1,
        Rate:      time.Second,
        Consumer:  host.Traces,
        Telemetry: tel,
    })

    // 4. Build the runner.
    cfg.Modules = []embed.ProducerModule{apacheGen, hmGen, tracesGen}
    runner, err := embed.New(cfg)
    if err != nil { /* ... */ }

    // 5. Start, run, stop.
    ctx := context.Background()
    if err := runner.Start(ctx, host); err != nil { /* ... */ }

    // ... host process runs, records flow through host.Logs.ConsumeLogs ...

    runner.Stop(ctx)
}
```

A generator's simulated host is fixed at construction. `config.LoadModules`
resolves it from the configured environment for you. Direct constructors take it
as `generator.WithIdentity(id)` on the positional log generators, or as the
`Identity` field on a `Config` struct (`wel`, `fix`, `hostmetrics`, `traces`).
A network-appliance generator (`palo-alto`) describes a device, not a host, so
it takes `generator.WithAppliance(n)` instead and ignores `WithIdentity`.
`f5` takes both: `WithAppliance` names its BIG-IP unit and `WithIdentity` its
NGINX hosts. `hardware` takes the whole machine, as the `Machine` field of its
`Config`, and needs a simulated environment.
The former `SetHostIdentity` setter was removed. Omit the identity to describe
the running process's host.

`embed.Host.Environment` does not change a generator's simulated host. Nothing
reads that field.

## Lifecycle

- **Start** launches every configured module. If any module's Start fails, modules already started are rolled back (Stop'd in reverse order) before Start returns the failure.
- **Stop** terminates modules in reverse start order. Stop continues on errors and returns the first error encountered.

`Start` may only be called once per runner; double-Start returns an error. Construct a fresh runner for a fresh lifecycle.

## Backpressure

Each signal (logs, metrics, traces, flows) has its own setting for what happens when its consumer is slow:

- `BackpressureBlock` (default): the module waits until the consumer has taken the batch.
- `BackpressureDrop`: a batch is dropped while the consumer is still busy with an earlier one. The module goes on without an error.
- `BackpressureBuffer`: up to `BufferSize` batches wait in memory. When the buffer is full, the module waits for room as with `BackpressureBlock`.

Modules get their consumer when they are constructed, so a setting other than the default has to be put in place before that. `Config.Wire` does it. It replaces each consumer in the `Host` with one that follows the setting, and that adds the [attributes in `Host.Resource`](#resource-attributes):

```go
cfg := embed.Config{
    Logs:    embed.ConsumerBackpressure{Mode: embed.BackpressureBuffer, BufferSize: 1024},
    Metrics: embed.ConsumerBackpressure{Mode: embed.BackpressureDrop},
    // Traces and Flows keep the zero value, which is BackpressureBlock.
}
host := embed.Host{Logs: myLogConsumer, Metrics: myMetricConsumer, Telemetry: tel}
if err := cfg.Wire(&host); err != nil { /* ... */ }

// From here on, use the consumers of host and not the original ones.
modules, err := blitzconfig.LoadModules(yamlBytes, blitzconfig.EmbedOpts{
    LogConsumer:    host.Logs,
    MetricConsumer: host.Metrics,
    Telemetry:      tel,
})
if err != nil { /* ... */ }
cfg.Modules = modules

runner, err := embed.New(cfg)
if err != nil { /* ... */ }
if err := runner.Start(ctx, host); err != nil { /* ... */ }
```

Modules that you construct yourself take `host.Logs` and the others in the same way. A program needs `Wire` for a setting other than the default, for attributes in `Host.Resource`, and for the counter `blitz.embed.consumer_errors`. For the counter alone it does not need `Wire` if `LoadModules` made its modules.

A setting that cannot work is an error:

- `New` and `Wire` refuse an unknown mode, `BackpressureBuffer` without a `BufferSize` of 1 or more, and a `BufferSize` with another mode.
- `Wire` refuses a setting for a signal that has no consumer in the `Host`.
- `Start` refuses a `Host` whose consumers do not follow the settings of the `Config`, because `Wire` was not called, or was called with other settings. A consumer with drop or buffer is for one `Start`. Call `Wire` again for the next runner, with the original consumers.

The runner cannot see which consumer a module was constructed with. If a module got the original one, it blocks. `Stop` logs a warning when no batch has gone through a setting although a module yields that signal.

With drop and buffer:

- Blitz calls the consumer from one goroutine for each signal, one batch at a time and in order. With block, every worker of a module calls it, so calls can overlap. A consumer that spends its time waiting, such as on a network, can therefore take less with a buffer than with block and many workers.
- With several workers, batches can come at the same moment. Drop then discards some of them even if the consumer is fast. Use a buffer to keep them.
- The context of a call has the values that the module gave it, and as much time as the module allows for a call. The time in the buffer does not count. The log generators and `flow` allow 5 seconds, the others set no limit.
- A module that waits for room in a full buffer gives up after the same time. It reports that in `blitz.generator.write_errors`, as with block.

`Stop` stops the modules first. Then it waits until the consumers have taken what is in the buffers, or until its context ends. In that case it drops the rest, cancels the context of the calls that still run, and returns an error with the number of records that were lost. So give `Stop` a deadline that fits the size of the buffer.

A [finite count](finite-generation.md) that you set on a generator with `SetCountTracker` includes only records that the consumer took without an error. The generator replaces a record that was dropped or refused. A replay by `filegen` sends the line again, up to three times.

| Metric | Counts |
|--------|--------|
| `blitz.embed.records_dropped` | Records, not batches, that were dropped because the consumer was busy, or that were left in the buffer when `Stop` ran out of time |
| `blitz.embed.consumer_errors` | Calls that a consumer answered with an error, in every mode |

Both have the signal in the attribute `telemetry_type`.

## Error semantics

Consumer errors are best-effort: Blitz logs the error, increments the `blitz.embed.consumer_errors` counter, and continues producing. A consumer that wants stricter semantics can return errors and observe them on the metric.

With block, the module gets the error and also counts it in `blitz.generator.write_errors`. With drop and buffer the module has already gone on, so only the first counter has it.

The counter needs a consumer that Blitz has wrapped. `LoadModules` does that for every host. A program that constructs its modules itself calls `Config.Wire`, also when it keeps the default for every signal.

## Self-telemetry (logs, metrics, traces)

Blitz emits its **own** operational telemetry (distinct from the data it generates), and an embedding host can route all three signals through host-supplied OTel providers. This is separate from the consumers above: consumers receive the generated data; the providers below receive blitz's internal observability.

One `embed.TelemetrySettings` bundle carries everything:

```go
type TelemetrySettings struct {
    Logger         *zap.Logger          // blitz's internal diagnostic logger
    MeterProvider  metric.MeterProvider // source of blitz's metric instruments
    TracerProvider trace.TracerProvider // source of blitz's spans
    LoggerProvider log.LoggerProvider   // receives blitz's logs as OTel records
    PerBatchSpans  bool                 // per-emit-cycle spans, only from Blitz's own outputs
}
```

`PerBatchSpans` has no effect in `embed.Host.Telemetry` or `EmbedOpts.Telemetry`, and
`LoadModules` does not read `telemetry.traces.perBatchSpans` from the YAML. Only Blitz's own
outputs and the adapters in the `output` package, such as `output.WriterAsLogConsumer`,
create these spans. They use the bundle they are constructed with. To trace batches that go to
your own consumer, start a span in its `Consume*` method.

**One bundle, three signals.** The host builds a single bundle and supplies the *same value* in two places: as `embed.Host.Telemetry` (used by the runner for the session-level runtime) and at generator construction (the `Telemetry` field on config-struct constructors, or the trailing `tel` argument on positional ones, and `EmbedOpts.Telemetry` when using `config.LoadModules`). Metrics and traces are built per component from that bundle at construction; the logger is bridged once and shared:

- **Metrics**: `output.NewMetrics(tel.MeterProvider)` / `generator.NewMetrics(...)`, per component.
- **Traces**: `tel.Tracer(scope)`, per component (plus the runtime's session spans).
- **Logs**: `tel.BridgedLogger(logger)` tees zap logging into `tel.LoggerProvider` as OTel records, done **once** at the entry point (`main` for standalone; `config.LoadModules` and the runner for embed) and shared. Components receive the already-bridged logger and do not re-bridge, since a bridged zap logger propagates to the child loggers they derive. A caller constructing a generator directly, bypassing `config.LoadModules`, bridges the logger itself. This is the OTel-idiomatic path: zap stays the logging API, the OTel Logs SDK is the bridge backend.

**Nil-safe fallbacks.** Every field is optional. A nil `MeterProvider` or `TracerProvider` falls back to the process-global provider; a nil `LoggerProvider` leaves logs zap-only (no bridge). A zero-value bundle therefore behaves exactly as blitz did before providers were injectable, and `embed.NopTelemetry()` returns an all-no-op bundle for hosts that route nothing.

**What blitz emits:** a `blitz.session` root span covering Start to Stop with a `blitz.generator.run` child span per module; for a coordinated instance, [spans of its work with the others](coordination.md#traces); per-generator and per-output metric instruments (`blitz.generator.entries`, and the rest); the [metrics of the consumers](#backpressure); and blitz's internal zap logs, bridged to OTel when a `LoggerProvider` is set.

## Resource attributes

Every blitz record carries a per-record `Metadata.Resource` map describing the entity that emitted it (host, module, format, version). The four signal types are structured identically:

- `LogRecord.Metadata.Resource`: `map[string]any`
- `MetricPoint.Metadata.Resource`: `map[string]any`
- `Span.Metadata.Resource`: `map[string]any`
- `FlowRecord.Metadata.Resource`: `map[string]any`

Resource values are `any` so an attribute can be a scalar (`host.name`) or a list
(`host.ip`, `host.mac` are `[]string`). What Blitz's own outputs do with it differs:

- `otlp-grpc` sends all of it as the OTLP resource, and
  [adds a `service.name`](output/otlp-grpc.md#resources) when there is none.
- `stdout` writes all of it for metrics and traces, but of a log only the message.
- `prometheus-remote-write` and `prometheus-scrape` make the labels `job` and
  `instance` from it, and put the other attributes in `target_info`.
- `syslog` takes the hostname of the header from `host.name`, unless one is configured.
- The other outputs do not send it.

Similarly for `Metadata.Attributes`:

- `LogRecord.Metadata.Attributes`: `map[string]any` (logs and spans allow richly-typed values)
- `MetricPoint.Metadata.Attributes`: `map[string]string` (OTel metric-attribute convention is string-typed)
- `Span.Metadata.Attributes`: `map[string]any`

### Host base vs per-record Resource: merge semantics

A record that reaches a consumer has the attributes of two layers:

1. **`embed.Host.Resource`**: host-wide ambient values that no individual module should hardcode (deployment ID, environment name, cluster identifier, etc.).
2. **`Metadata.Resource`**: per-record values the generator knows internally at emit time (the hostname the log line semantically describes, the module identifier, format flavor, protocol version, etc.).

When both have a key, the value of the generator stays. So `host.name` and `telemetry.source` in `embed.Host.Resource` never replace [those of the built-in generators](#resource-conventions-populated-by-built-in-producers).

Modules get their consumer when they are constructed, so the attributes have to be in place before that. `Config.Wire` does it, in the same call that puts the [backpressure settings](#backpressure) in place. Set `Resource` before it:

```go
host := embed.Host{
    Logs:     myLogConsumer,
    Metrics:  myMetricConsumer,
    Resource: map[string]any{"deployment.id": "d-1"},
}
if err := cfg.Wire(&host); err != nil { /* ... */ }
```

From here on, use the consumers of `host` and not the original ones, as in the example under [Backpressure](#backpressure). The attributes reach the records with every setting.

- `Wire` copies the attributes, with the lists and maps in them. A change to your own map afterwards has no effect on the records. `host.Resource` is a copy too, which you should leave as it is. Emptying it does not take the attributes out of the consumers.
- A second `Wire` on the same `Host` changes only consumers that you have set since. To change the attributes, start again with a new `Host` and the original consumers.
- Several runners can use the same wired `Host` if every signal keeps `BackpressureBlock`. Consumers with drop or buffer are for one runner.
- Records of a batch that share a resource map share the merged one too. Do not write to it, or to a list in it, in a consumer.

Attributes that would not reach the records are an error:

- `Wire` and `Start` refuse a `Host` that has `Resource` and no consumer.
- `Wire` refuses a consumer that an earlier call wired with other attributes or with none, and a value that does not equal its copy, such as NaN or a function.
- `Start` refuses a `Host` with `Resource` if one of its consumers does not come from `Wire` or adds other attributes, or if a module yields a signal for which the `Host` has no consumer.

The runner cannot see which consumer a module was constructed with. If a module got the original one, its records miss the attributes. `Stop` warns of that [in the same way](#backpressure) as for a setting.

### Resource conventions populated by built-in Producers

Every shipped Producer populates at least:

- `host.name`: the hostname the record semantically describes (defaults to `os.Hostname()`, falls back to `blitz`).
- `telemetry.source`: the module identifier (`apache`, `nginx`, `paloalto`, `fix`, `f5`, `wel`, …).

When a simulated identity environment is configured, every Producer additionally
projects the resolved host's identity onto each record: `host.id`, `host.arch`,
the `os.*` set (`os.type`, `os.name`, `os.version`, `os.build_id`,
`os.description`), `host.ip`/`host.mac` (from the host's interfaces), and
`deployment.environment.name`. See [environment.md](environment.md) for how the
environment is configured and how each generator is mapped to a simulated host.

Some Producers populate additional dimensions:

| Source                | Extra Resource keys                                                  |
|-----------------------|----------------------------------------------------------------------|
| `apache` (all 3)      | `apache.format`: `common` / `combined` / `error`                     |
| `json`                | `json.type`: `default` / `pii`                                       |
| `kubernetes`          | `kubernetes.format`: currently `cri-o` (only supported format today) |
| `filegen`             | `filegen.source`: the file / package / glob the line came from       |
| `wel`                 | `wel.channel`, `wel.computer`, `wel.domain`, `wel.role`              |
| `fix`                 | `fix.version`: `FIX.4.2` / `FIX.4.4` / `FIX.5.0SP2`                  |

Generators MUST NOT carry secret or per-deployment-specific values they don't already legitimately know. That remains the host's concern via `embed.Host.Resource`.

### Building a Resource for a new Producer

Use the helper in `github.com/observiq/blitz/generator/resource`:

```go
import "github.com/observiq/blitz/generator/resource"

// In your emit path:
Metadata: embed.LogRecordMetadata{
    Severity: "INFO",
    Resource: resource.Default("my-module",
        "my-module.format", formatName,
        "my-module.version", versionString,
    ),
},
```

`resource.Default(source, extras...)` returns a fresh map per call (so consumers can mutate safely without affecting subsequent emissions) and memoizes `os.Hostname()` once per process.

To describe a **simulated** host rather than the running process, build the
resource once at worker construction from a resolved `datagen.SystemIdentity`:

```go
// At construction — projects host.* / os.* / deployment.* from the identity,
// stamps telemetry.source, and appends any per-generator constants:
g.static = resource.FromIdentity(identity, "my-module", "my-module.format", formatName)

// Per record — the shared static set, plus any per-record dynamic pairs:
Resource: g.static.Record("my-module.channel", channel)
```

`FromIdentity(nil, source, extras...)` falls back to the process hostname, so a
generator has one uniform construction path whether or not an environment is
wired. `Record()` with no dynamic pairs returns a shared, read-only map
(zero-allocation) that callers MUST NOT mutate; with dynamic pairs it returns a
fresh merged map. See [environment.md](environment.md).

`Under(hook)` ties the static set to the state of the simulated machine. After a
change, `Record()` returns a new shared map with what changed. Earlier maps stay
as they were. `LoadModules` wires this for embedded use as the CLI does. See
[Machine State](architecture.md#machine-state).

## Configuration

Two supported paths:

- **Programmatic Go**: host populates `embed.Config` directly, constructs each generator with the appropriate `embed.LogConsumer`, passes the slice to `embed.New`. This is the lowest-level entry point and is shown in the "Constructing an embedded runner" example above.
- **Blitz YAML via the public `config` package**: for hosts whose users supply a blitz YAML config, letting blitz construct the modules. The config uses the same format the standalone CLI accepts. Import `github.com/observiq/blitz/config`:

  ```go
  import (
      blitzconfig "github.com/observiq/blitz/config"
      "github.com/observiq/blitz/embed"
  )

  // Parse + construct in one call. Populate whichever consumers correspond
  // to the generators in the parsed YAML; unused consumers may be left nil.
  modules, err := blitzconfig.LoadModules(yamlBytes, blitzconfig.EmbedOpts{
      Logger:        logger,
      LogConsumer:   myLogConsumer,
      TraceConsumer: myTraceConsumer,
      Telemetry:     tel, // same bundle as embed.Host.Telemetry; see "Self-telemetry"
      // MetricConsumer and FlowConsumer also available.
      // With embed.Host.Resource, pass the consumers of the Host after
      // Config.Wire here; see "Resource attributes".
      // FileGenLibrary: embeddedlibrary.FS(), // optional; nil = ./data_library/ on disk
  })
  if err != nil { /* ... */ }

  runner, err := embed.New(embed.Config{Modules: modules})
  ```

  Or use the lower-level `blitzconfig.Load(yamlBytes, blitzconfig.LoadOpts{})` if the host wants the parsed `*Config` to do its own module construction (e.g., a host that only wants to expose a subset of generators).

  Keys the YAML leaves unset resolve to the same defaults the standalone CLI uses (for example, `workers: 1`), for the singular `generator`/`output` forms and for every `generators:`/`outputs:` entry.

  `count` (on `generator`, a `generators:` entry, or an override) is accepted but not honored in embedded mode: modules run until the host stops them, and only the standalone CLI stops a run at its count. Validation still applies the count-dependent output rule, so a `prometheus-remote-write` output with `batchTimeout: 0` is rejected when a count is set. A filegen replay (`filegen.mode: replay`) stops emitting after one pass through its input but keeps running until the host stops it.

  A `Config` built in Go whose `Generator.Filegen` (or a `Generators` entry's `Filegen`) leaves `Seed` unset gets seed 0, which repeats the same random-mode line picks on every run. Set `Seed: -1` to randomize, as the YAML and CLI defaults do (see the [seed value contract](datagen.md#seed-value-contract)).

### Coordinating embedded instances

A config with a [`coordination`](coordination.md) block needs a running node, and
`LoadModules` returns an error without one. The host owns the node, since it
outlives the modules:

```go
opts := blitzconfig.EmbedOpts{Logger: logger, LogConsumer: myLogConsumer, Telemetry: tel}

// nil when the config leaves coordination off.
node, err := blitzconfig.NewCoordination(yamlBytes, opts)
if err != nil { /* ... */ }
if node != nil {
    if err := node.Start(ctx); err != nil { /* ... */ }
    defer node.Stop(context.Background()) // after the runner has stopped
}
opts.Coordination = node

// Waits for the shared environment, up to coordination.startTimeout.
modules, err := blitzconfig.LoadModules(yamlBytes, opts)
```

`Start` returns `coordination.ErrDuplicateInstance` when a live process has the
instance name. After a network split, a node can also find out later that an
earlier process has it. It then closes `Done`, and `Err` returns that error. Stop
the runner when that happens, since both would generate the same data. Blitz never
ends the host's process:

```go
go func() {
    <-node.Done() // also closed by node.Stop
    if err := node.Err(); err != nil {
        logger.Error("another process has this instance's name", zap.Error(err))
        stopRunner()
    }
}()
```

With [`partitions`](coordination.md#partitions), the generators of a session
describe only machines of its own instance. To run several instances in one
process, give each its own node and its own `LoadModules` call.

With [traffic](traffic.md#several-instances) on, `LoadModules` also tells the other
instances the rates of the generators, and waits up to 2 seconds for theirs. The rates
of every generator in the config count from the start, also when the host starts its
module later or never. So leave a generator out of the config when its module is not
going to run.

The host can call `LoadModules` again with the same node, for example with a changed
config. The new modules get the same simulated environment. Once the call has
succeeded, the rates of the new config take over, and what Blitz does in the background
for the node goes on for the new modules only: passing on the rates of the other
instances, tracing failures and changes, and reporting an instance that uses another
environment. So stop the earlier modules then. A call that fails leaves them as they were.

One thing stays also when a call fails. Once the provider has built the simulated
environment, its node offers it, since other instances can already have it. The next call
with that node gets the same one, even with other `environment` settings. For a new one,
stop the nodes of all instances of the simulation and start new ones.

### Environment overlay (host-driven)

The embedded loader does **not** read `os.Environ()` directly. The standalone CLI binds `BLITZ_*` env vars automatically via viper. Embedded mode requires the host to do its own env-variable scanning, then pass the resolved values to blitz as a YAML-path → value map. That keeps the host's prefix conventions, secret resolution, and env-loading order from being bypassed.

```go
// Host scans its process env for BLITZ_*-prefixed vars and translates each
// to its YAML-dotted-path form. For example BLITZ_GENERATOR_APACHE-COMMON_WORKERS=4
// becomes the entry "generator.apache-common.workers": "4". The host applies
// whatever prefix/normalization conventions its framework expects.
envOverrides := host.CollectEnvOverridesForBlitz(os.Environ())

modules, err := blitzconfig.LoadModules(yamlBytes, blitzconfig.EmbedOpts{
    Logger:       logger,
    LogConsumer:  myLogConsumer,
    EnvOverrides: envOverrides,
})
```

`EnvOverrides` overlays on top of the parsed YAML, matching the precedence the CLI gives `BLITZ_*` env vars over YAML values.

CLI cobra-flag bindings (`--generator-type`, `--output-otlp-grpc-host`, etc.) are **out of scope for embedded mode** and are NOT honored via this map. Embedded hosts have no flags to bind, since they're a library being called by another program. Hosts that want flag-like overrides translate them into YAML paths themselves.

### Plugins

[Plugins](plugins.md) run only with the `blitz` command. `LoadModules` returns
`ErrPluginsNotEmbeddable` for a config with a `plugins:` list, for two reasons:

- Plugins have to start before the environment is built, which is inside
  `LoadModules`. A host that then drops the modules without starting and stopping
  them would leave the programs running.
- The programs would run with the rights of the host, which may receive its
  configuration over a network.

`Load` accepts the list, so a host that builds its own modules from the parsed
`*Config` has to refuse it too.

For the `blitz` command, plugins are how to add what is not built in. See
[Writing Plugins](PLUGIN_AUTHORING.md).

### Distributing the `data_library/` files for embedding

The `filegen` generator references files under `data_library/` for the `package:`-prefixed source syntax and bare-name library fallback. The canonical location is `generator/filegen/embeddedlibrary/data_library/`, and there is exactly one copy in the repo. Embedding hosts have two options for getting the files to the running process:

- **Disk**: leave `FileGenLibrary` nil in `EmbedOpts`. The generator probes a fixed sequence of disk locations, in order:
  1. `$BLITZ_DATA_LIBRARY_DIR` (host-supplied override)
  2. `./data_library/` (cwd-relative, where release tarballs unpack)
  3. `./generator/filegen/embeddedlibrary/data_library/` (in-repo canonical for `./blitz` from a fresh clone)
  4. `/usr/share/blitz/data_library/` (the nfpm `deb`/`rpm` install path)

  First match wins. The env override is the recommended path for containers and custom install prefixes.
- **Embedded snapshot**: import `github.com/observiq/blitz/generator/filegen/embeddedlibrary` and pass `embeddedlibrary.FS()` as `FileGenLibrary`. The blitz module ships the `data_library/` files inside the embeddedlibrary package, so `go get github.com/observiq/blitz/generator/filegen/embeddedlibrary` fetches them as part of the module cache. The host stages no files separately. The package is gated by the `//go:build embed_library` tag, so default builds skip the embed and tagged builds get the files baked into the binary.

`LoadModules` constructs every Producer-class generator that has been migrated to the embed contract (logs, metrics, traces, and flows). Each is wired to whichever consumer on `EmbedOpts` corresponds to the generator's signal. Generator types not yet migrated return an explicit error instead of being silently dropped, so the host's parsed config can't lose generators the user expected.

### Not yet in the embed contract

- **`winevt`**: the legacy single-template Windows Event XML generator. Deprecated in favor of the new multi-channel `wel` generator; rejected by `LoadModules` with a pointer at `wel`.

### Not embed-eligible at all (by design)

- **`nop`**: does nothing; never produces records. Excluded from `LoadModules` because there's no Consumer for it to push to. An embedded host has no reason to instantiate a generator that yields nothing.
- **WEL Windows-API mode (future)**: writes to the actual Windows Event Log via the OS API. Effector-class. The whole point of Effectors is that their side effects land outside blitz's process, so an embedded host can't observe them. Excluded by design.
- **REST simulators (future)**: HTTP servers external clients poll. Effector-class for the same reason.

## Consuming via OTel pdata

For OTel hosts that want `pdata` rather than blitz records, the adapter lives in the receiver itself (e.g., the [telemetrygeneratorreceiver](https://github.com/observIQ/bindplane-otel-contrib/tree/main/receiver/telemetrygeneratorreceiver)). Implementing `LogConsumer` / `MetricConsumer` / `TraceConsumer` and converting to `plog.Logs` / `pmetric.Metrics` / `ptrace.Traces` inside `Consume*` is the recommended pattern. Keeping the converter on the receiver side avoids pulling the heavy `go.opentelemetry.io/collector/pdata` module into blitz core.

Flows follow the same pattern through `FlowConsumer`. For hosts that want flows as OTLP logs, `embed/otelpdata.FlowToLogRecord` converts a `FlowRecord` into the log record the collector's `netflowreceiver` emits for the same flow. It builds raw OTLP protobuf, so it adds no `pdata` dependency either.

## Module classes

| Module                                       | Class    | Notes                                                                                                            |
|----------------------------------------------|----------|------------------------------------------------------------------------------------------------------------------|
| apache-common, apache-combined, apache-error | Producer | Common / Combined / Error log formats                                                                            |
| f5                                           | Producer | Weighted mix of F5 product logs (BIG-IP modules, NGINX, F5OS); see [generator/f5.md](generator/f5.md)           |
| filegen                                      | Producer | Lines from files, picked at random or replayed in order; supports glob and directories                           |
| flow                                         | Producer | Network flow records (5-tuple plus counters); the flow output picks the wire format                              |
| fix                                          | Producer | FIX protocol messages (4.2, 4.4, 5.0SP2)                                                                         |
| json                                         | Producer | Structured JSON logs; `default` and `pii` log types                                                              |
| kubernetes                                   | Producer | CRI-O container log format                                                                                       |
| nginx                                        | Producer | NGINX Combined log format                                                                                        |
| nop                                          | Producer | No-op generator (testing helper). Not embed-eligible: `LoadModules` rejects it.                                  |
| okta                                         | Producer | Okta System Log format                                                                                           |
| palo-alto                                    | Producer | Palo Alto syslog                                                                                                 |
| postgres                                     | Producer | PostgreSQL log format                                                                                            |
| hostmetrics                                  | Producer | Host metric scrapers (CPU, disk, memory, etc.)                                                                   |
| hardware                                     | Producer | Hardware health of a machine (power supplies, fans, temperatures, disks, etc.)                                   |
| traces                                       | Producer | Synthetic distributed traces                                                                                     |
| wel                                          | Producer | Windows Event Log XML across many channels, driven by a machine role                                             |
| winevt                                       | Producer | Windows Event XML. Deprecated and not available via embed (use `wel`); `LoadModules` rejects it.                 |
| Future: WEL Windows-API mode                 | Effector | Writes to actual Windows event log. Cannot be embedded.                                                          |
| Future: REST simulators                      | Effector | HTTP servers external clients poll. Cannot be embedded.                                                          |

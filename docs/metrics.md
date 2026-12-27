# Metrics Documentation

This document describes the metrics exposed by the Blitz application.

## Overview

Blitz exposes OpenTelemetry-compatible metrics via a Prometheus HTTP endpoint. The metrics provide insights into the application's performance, including telemetry generation rates, output throughput, error rates, worker activity, and channel utilization.

All metrics are defined declaratively in YAML registry files and code is generated using [OTel Weaver](https://github.com/open-telemetry/weaver). This ensures consistent naming, descriptions, units, and type-safe wrappers across all components.

## Metrics Endpoint

The metrics are exposed on the following endpoint:

```
http://localhost:9100/metrics
```

The port is 9100 unless you set [`metrics.port`](configuration.md#run-configuration). If
another program uses it, Blitz logs an error and exits before it generates anything. So
give each Blitz on one computer a port of its own. The Prometheus node exporter also has
9100 as its default.

### Example: Fetching Metrics with curl

```bash
curl http://localhost:9100/metrics
```

## Naming Convention

Blitz uses a normalized metric naming scheme:

```
blitz.<component>.<metric_name>
```

- **Generator metrics**: `blitz.generator.*` with a required `generator_type` attribute (e.g., `json`, `apache`, `kubernetes`)
- **Output metrics**: `blitz.output.*` with a required `output_type` attribute (e.g., `tcp`, `udp`, `file`, `otlp-grpc`, `hec`)
- **HEC-specific metrics**: `blitz.output.hec.*` for metrics unique to the Splunk HEC output
- **Push metrics**: `blitz.push.*` with a required `output_type` attribute, for outputs that clients connect to
- **Plugin metrics**: `blitz.plugin.*` with a required `plugin_name` attribute
- **Routing metrics**: `blitz.routing.*` with a required `producer` attribute, for the records of plugins
- **Embedding metrics**: `blitz.embed.*` with a required `telemetry_type` attribute, for the consumers of a program that embeds Blitz

This approach uses a single set of metric instruments per component type, differentiated by attributes, rather than per-output metric names (e.g., `blitz.output.entries_received{output_type="tcp"}` instead of the old `blitz.tcp.logs.received`).

## Generator Metrics

| Metric | Type | Unit | Description |
|--------|------|------|-------------|
| `blitz.generator.entries` | Counter | `{entry}` | Total number of telemetry entries generated |
| `blitz.generator.active_workers` | Gauge | `{worker}` | Number of active worker goroutines |
| `blitz.generator.write_errors` | Counter | `{error}` | Total number of write errors |

All generator metrics include a required `generator_type` attribute. The `write_errors` metric also supports an optional `error_type` enum attribute with values `unknown` and `timeout`.

For detailed generator metric documentation, see [`generator/monitoring.md`](../generator/monitoring.md).

## Output Metrics

| Metric | Type | Unit | Description |
|--------|------|------|-------------|
| `blitz.output.entries_received` | Counter | `{entry}` | Total number of telemetry entries received by the output |
| `blitz.output.active_workers` | Gauge | `{worker}` | Number of active output worker goroutines |
| `blitz.output.entry_rate` | Float64 Counter | `{entry}/s` | Rate of telemetry entries processed per second |
| `blitz.output.request_size` | Histogram | `By` | Size of output requests in bytes |
| `blitz.output.request_latency` | Float64 Histogram | `ms` | Latency of output requests |
| `blitz.output.send_errors` | Counter | `{error}` | Total number of send errors. The `hec` output adds an [`error_type`](output/hec.md#metrics) |
| `blitz.output.queue_size` | Observable Gauge | `{entry}` | Current number of entries in the output queue |
| `blitz.output.fanout_dropped` | Counter | `{entry}` | Entries dropped for one fan-out output because its forwarding queue was full. Also carries `telemetry_type` and `output` (the list position, e.g. `outputs[1]`) |
| `blitz.output.fanout_write_errors` | Counter | `{entry}` | Entries a fan-out output accepted into its queue but then failed to write (the error is also logged at Warn). Also carries `telemetry_type` and `output` |

In fan-out, each output's own `blitz.output.*` metrics carry its list position
(`outputs[0]`, `outputs[1]`, ...) as the `output` instrumentation scope
attribute, so two outputs of one type stay distinguishable. The Prometheus
endpoint exposes it as the `otel_scope_output` label.

An output [plugin](plugins.md#telemetry-to-plugins) has the `output_type` `plugin`, and its
name as `output`. Its `telemetry_type` is that of a native signal, or the name of the
message for other types, such as `acme.medical.v1.Alarm`. A request with records of
several types has `mixed`. A plugin that
[translates](plugins.md#translating-telemetry) has these metrics as well, for the records
that go in. The `output_type` is `translator`, and `output` has its name and the message,
such as `pumps-to-logs acme.medical.v1.InfusionPump`. What comes out of it is in the
[routing metrics](#routing-metrics), with the plugin as the `producer`.

All output metrics include a required `output_type` attribute with values such as `tcp`, `udp`, `file`, `otlp-grpc`, `hec`, `sse`, or `stdout`.

For detailed output metric documentation, see [`output/monitoring.md`](../output/monitoring.md).

## HEC-Specific Metrics

The Splunk HEC output exposes additional metrics for batch and ACK tracking:

| Metric | Type | Unit | Description |
|--------|------|------|-------------|
| `blitz.output.hec.batch_size` | Histogram | `{entry}` | Number of entries per HEC batch |
| `blitz.output.hec.ack_pending` | Gauge | `{ack}` | Number of ACKs currently pending confirmation |
| `blitz.output.hec.ack_confirmed` | Counter | `{ack}` | Total number of ACKs confirmed by the server |
| `blitz.output.hec.ack_expired` | Counter | `{ack}` | Total number of ACKs that expired without confirmation |
| `blitz.output.hec.ack_retried` | Counter | `{ack}` | Total number of batches retried due to ACK failure |
| `blitz.output.hec.ack_dropped` | Counter | `{ack}` | Total number of batches dropped after max retries |
| `blitz.output.hec.ack_poll_latency` | Float64 Histogram | `ms` | Latency of ACK polling requests |

These metrics are in addition to the shared output metrics (which use `output_type="hec"`).

## Push Metrics

An output that clients connect to, such as `sse`, has these metrics in addition to the shared
output metrics:

| Metric | Type | Unit | Description |
|--------|------|------|-------------|
| `blitz.push.connections` | Observable Gauge | `{connection}` | Current number of clients that are connected to the output |
| `blitz.push.entries_dropped` | Counter | `{entry}` | Total number of entries that a client did not get, counted for each client. Also carries `telemetry_type` and `drop_reason` |

| `drop_reason` | Meaning |
|---------------|---------|
| `full` | The queue of the client was full, and its protocol drops new entries |
| `evicted` | Newer entries took its place in the queue |
| `timeout` | The client was not ready before the generator gave up on the write |
| `closed` | The connection ended first |

In the shared metrics, `entries_received` counts an entry once. `entry_rate`, `request_size`,
`request_latency` and `send_errors` count it for each client it was written to. An entry that
nobody was connected for is only in `entries_received`.

For details, see [`internal/push/monitoring.md`](../internal/push/monitoring.md).

## Coordination Metrics

Exposed only when [coordination](coordination.md) is on.

| Metric | Type | Unit | Description |
|--------|------|------|-------------|
| `blitz.coordination.members` | Gauge | `{instance}` | Number of live instances in the simulation, including this one |
| `blitz.coordination.messages` | Counter | `{message}` | Messages exchanged with other instances, by `direction` and `kind` |
| `blitz.coordination.messages_rejected` | Counter | `{message}` | Received messages that were ignored, by `reason`: `malformed` or `protocol_version` |
| `blitz.coordination.events_missed` | Counter | `{event}` | Events a subscription did not receive |

For details, see [`coordination/monitoring.md`](../coordination/monitoring.md).

## Plugin Metrics

Blitz reports on each [plugin](plugin-interface.md) it runs:

| Metric | Type | Unit | Description |
|--------|------|------|-------------|
| `blitz.plugin.state` | Gauge | `1` | 1 for the state the plugin is in, 0 for the others it has been in. The attribute `plugin_state` is `starting`, `running`, `restarting`, `failed`, or `stopped` |
| `blitz.plugin.restarts` | Counter | `{restart}` | Total number of attempts to start a plugin again after it failed |
| `blitz.plugin.ticks` | Counter | `{tick}` | Total number of times a plugin was asked for the records of a [tick](plugin-interface.md#ticks). The attribute `tick_result` is `completed` or `failed` |
| `blitz.plugin.tick_overruns` | Counter | `{tick}` | Total number of ticks that were not done when the next one was due. The plugin or an output is too slow for the rate |

A plugin in the state `failed` was given up on, and stays that way until Blitz is
restarted.

For detailed plugin metric documentation, see [`internal/pluginhost/monitoring.md`](../internal/pluginhost/monitoring.md) and [`internal/routing/monitoring.md`](../internal/routing/monitoring.md).

## Routing Metrics

Blitz routes the records of plugins to the outputs by their type. The attribute
`producer` is the name of the plugin. Telemetry of a built-in generator goes to the
built-in outputs directly. It is routed, and counted here under the type of the
generator, only when a plugin takes that signal.

| Metric | Type | Unit | Description |
|--------|------|------|-------------|
| `blitz.routing.records` | Counter | `{record}` | Total number of records a producer handed over |
| `blitz.routing.records_dropped` | Counter | `{record}` | Total number of records that did not reach every output that should have had them. Also carries `drop_reason` |

| `drop_reason` | Meaning |
|---------------|---------|
| `undeclared` | The plugin did not declare this type |
| `unconsumed` | No output takes this type |
| `unusable` | The outputs of this type cannot handle the record, such as a malformed one |
| `failed` | An output refused the record or was not ready in time |

The log names the type the first time a record is dropped for one of the first
three reasons.

For detailed routing metric documentation, see [`internal/routing/monitoring.md`](../internal/routing/monitoring.md).

## Embedding Metrics

A program that [embeds Blitz](embed.md#backpressure) gets these metrics for its consumers:

| Metric | Type | Unit | Description |
|--------|------|------|-------------|
| `blitz.embed.records_dropped` | Counter | `{record}` | Total number of records that the consumer did not get, because it was busy or Blitz stopped |
| `blitz.embed.consumer_errors` | Counter | `{error}` | Total number of calls that the consumer answered with an error |

Both include a required `telemetry_type` attribute.

For details, see [`internal/runtime/monitoring.md`](../internal/runtime/monitoring.md).

## Adding New Metrics

Metrics are defined in YAML registry files and generated using OTel Weaver. To add new metrics:

1. **Define the metric** in the appropriate registry YAML file:
   - Generator metrics: `generator/monitoring/metric.yaml`
   - Output metrics: `output/monitoring/metric.yaml`
   - HEC-specific metrics: `output/hec/monitoring/metric.yaml`
   - Push metrics: `internal/push/monitoring/metric.yaml`
   - Coordination metrics: `coordination/monitoring/metric.yaml`
   - Plugin metrics: `internal/pluginhost/monitoring/metric.yaml`
   - Routing and plugin tick metrics: `internal/routing/monitoring/metric.yaml`
   - Embedding and startup metrics: `internal/runtime/monitoring/metric.yaml`

2. **Run code generation**:
   ```bash
   make generate-o11y
   ```
   This generates both Go code (`monitoring.go`) and Markdown documentation (`monitoring.md`) for each registry.

3. **Use the generated wrappers** in your code. For example:
   ```go
   // Output metrics use type-safe wrappers with required attributes
   output.BlitzOutputEntriesReceivedCounter.Add(ctx, 1, "tcp")
   output.BlitzOutputRequestLatencyHistogram.Record(ctx, latency, "tcp")

   // Generator metrics
   generator.BlitzGeneratorEntriesCounter.Add(ctx, 1, "json")
   ```

4. **Verify generation is up to date** (CI runs this automatically):
   ```bash
   make generate-o11y-check
   ```

### Registry YAML Format

Each metric is defined in the `metric.yaml` file within the component's `monitoring/` directory. One
group defines one metric. The instrument, unit, and brief sit directly on the group. This is the
`blitz.output.entries_received` definition from `output/monitoring/metric.yaml`:

```yaml
groups:
- id: output.entries_received
  type: metric
  metric_name: "blitz.output.entries_received"
  stability: stable
  brief: "total number of telemetry entries received by the output"
  instrument: counter
  unit: "{entry}"
  annotations:
    exported: true
  attributes:
    - id: output_type
      type: string
      stability: stable
      requirement_level: required
      brief: "type of output"
      examples: ["tcp", "udp", "file", "otlp-grpc", "hec"]
    - id: telemetry_type
      type: string
      stability: stable
      requirement_level: required
      brief: "telemetry signal type"
      examples: ["logs", "metrics", "traces"]
```

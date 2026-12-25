# OTLP gRPC Output

The OTLP gRPC output sends telemetry to an OpenTelemetry collector via gRPC using the OTLP protocol. Logs, metrics, traces, and flows are batched and sent with the [resource](#resources) of their generator. Flows go out as OTLP logs shaped like the collector's `netflowreceiver` output; see [the flow generator's OTLP output](../generator/flow.md#otlp-output).

## Data Mutation

The OTLP gRPC output transforms log records into OTLP format. Each log record is converted to an OTLP LogRecord with:
- Timestamp from the log record metadata
- Severity level mapped to OTLP severity levels
- Body containing the log message
- The attributes that the generator gave the record, if any

OTLP text has to be UTF-8. A body or an attribute value that is not, such as a line in
Latin-1, is sent unchanged as `bytes_value`, as the
[OpenTelemetry specification](https://opentelemetry.io/docs/specs/otel/common/attribute-type-mapping/#string-values)
says. In fields that hold only text (names, descriptions, units, severity text, status
messages and attribute keys), the invalid bytes become U+FFFD.

Logs are batched together and sent in ExportLogsServiceRequest messages per the OTLP specification.

### Resources

Every log record, metric, span and flow goes out under the resource that its generator
attached, with attributes such as `host.name` and `telemetry.source`. A batch with records
of several resources is one request, with one `ResourceLogs`, `ResourceMetrics` or
`ResourceSpans` for each distinct resource. `maxExportBatchSize` counts records, not
resources.

A resource without a `service.name` gets `service.name: blitz`. One that a generator sets
stays as it is.

## Configuration

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `output.type` | `--output-type` | `BLITZ_OUTPUT_TYPE` | `nop` | Output type. Set to `otlp-grpc` to use this output. |
| `output.otlp-grpc.host` | `--output-otlp-grpc-host` | `BLITZ_OUTPUT_OTLP_GRPC_HOST` | `localhost` | OTLP gRPC target host (IP address or hostname) |
| `output.otlp-grpc.port` | `--output-otlp-grpc-port` | `BLITZ_OUTPUT_OTLP_GRPC_PORT` | `4317` | OTLP gRPC target port (1-65535) |
| `output.otlp-grpc.workers` | `--output-otlp-grpc-workers` | `BLITZ_OUTPUT_OTLP_GRPC_WORKERS` | `1` | Number of OTLP gRPC output workers (must be ≥ 0) |
| `output.otlp-grpc.batchTimeout` | `--output-otlp-grpc-batchtimeout` | `BLITZ_OUTPUT_OTLP_GRPC_BATCHTIMEOUT` | `1s` | How long to wait for a batch to fill before sending (duration format, must be > 0) |
| `output.otlp-grpc.requestTimeout` | `--output-otlp-grpc-requesttimeout` | `BLITZ_OUTPUT_OTLP_GRPC_REQUESTTIMEOUT` | `10s` | Timeout for each individual gRPC export call. If exceeded the request is cancelled and counted as a send error. Independent of `batchTimeout`. |
| `output.otlp-grpc.maxQueueSize` | `--output-otlp-grpc-maxqueuesize` | `BLITZ_OUTPUT_OTLP_GRPC_MAXQUEUESIZE` | `100` | Maximum queue size for batching logs (must be ≥ 0) |
| `output.otlp-grpc.maxExportBatchSize` | `--output-otlp-grpc-maxexportbatchsize` | `BLITZ_OUTPUT_OTLP_GRPC_MAXEXPORTBATCHSIZE` | `200` | Maximum number of logs per export batch (must be ≥ 0) |

### TLS Configuration

By default, the output sends plain text. Set `enableTLS: true` to use TLS. The output then checks the certificate of the server against the root CAs of the host, or against `tls.ca` when that is set. `tls.cert` and `tls.key` are needed only when the server asks for a client certificate.

`tls.insecure` turns TLS off, so a config that sets both `enableTLS` and `tls.insecure` to `true` is rejected. To use TLS but skip the check of the server certificate, set `tls.skipVerify` instead. Without `enableTLS`, the output sends plain text whatever `tls.insecure` says.

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `output.otlp-grpc.enableTLS` | `--output-otlp-grpc-enable-tls` | `BLITZ_OUTPUT_OTLP_GRPC_ENABLE_TLS` | `false` | Enable TLS for OTLP gRPC connections |
| `output.otlp-grpc.tls.insecure` | `--otlp-grpc-tls-insecure` | `BLITZ_OUTPUT_OTLP_GRPC_TLS_INSECURE` | `false` | Turns TLS off. An error together with `enableTLS: true` |
| `output.otlp-grpc.tls.cert` | `--otlp-grpc-tls-cert` | `BLITZ_OUTPUT_OTLP_GRPC_TLS_CERT` | `""` | Path to the TLS certificate file (PEM format) |
| `output.otlp-grpc.tls.key` | `--otlp-grpc-tls-key` | `BLITZ_OUTPUT_OTLP_GRPC_TLS_KEY` | `""` | Path to the TLS private key file (PEM format) |
| `output.otlp-grpc.tls.ca` | `--otlp-grpc-tls-ca` | `BLITZ_OUTPUT_OTLP_GRPC_TLS_CA` | `[]` | Paths to TLS CA certificate files (PEM format). Optional, if not provided the host's root CA set will be used |
| `output.otlp-grpc.tls.skipVerify` | `--otlp-grpc-tls-skip-verify` | `BLITZ_OUTPUT_OTLP_GRPC_TLS_SKIP_VERIFY` | `false` | Whether to skip TLS certificate verification (not recommended for production) |
| `output.otlp-grpc.tls.minVersion` | `--otlp-grpc-tls-min-version` | `BLITZ_OUTPUT_OTLP_GRPC_TLS_MIN_VERSION` | `1.2` | Minimum TLS version. Valid values: `1.2`, `1.3` |

## When Blitz Stops

The output sends what is still queued, until 30 seconds after Blitz began to stop. Then it cancels the requests that still run, and the records that the endpoint has not confirmed count as not delivered.

## How Much an Endpoint Takes

`blitz capacity` measures how much an OTLP endpoint takes, and recommends a number of workers and a request size for the collector. See [Measuring What a Target Takes](../capacity.md).

## Example Configuration

### Basic OTLP gRPC Output

```yaml
output:
  type: otlp-grpc
  otlp-grpc:
    host: collector.example.com
    port: 4317
    workers: 3
    batchTimeout: 5s
    requestTimeout: 10s
    maxQueueSize: 2048
    maxExportBatchSize: 512
```

### OTLP gRPC Output with TLS

```yaml
output:
  type: otlp-grpc
  otlp-grpc:
    host: collector.example.com
    port: 4317
    workers: 3
    batchTimeout: 5s
    requestTimeout: 10s
    maxQueueSize: 2048
    maxExportBatchSize: 512
    enableTLS: true
    tls:
      cert: /path/to/cert.pem
      key: /path/to/key.pem
      ca:
        - /path/to/ca.pem
      skipVerify: false
      minVersion: "1.2"
```

## Metrics

The OTLP gRPC output records the shared output metrics:

- **`blitz.output.entries_received`** (Counter): Entries received by the output
- **`blitz.output.active_workers`** (Gauge): Number of active worker goroutines
- **`blitz.output.entry_rate`** (Float64 Counter): Rate at which entries are sent
- **`blitz.output.request_size`** (Histogram): Size of requests in bytes
- **`blitz.output.request_latency`** (Float64 Histogram): Request latency in milliseconds
- **`blitz.output.send_errors`** (Counter): Total number of send errors, by `telemetry_type`
- **`blitz.output.queue_size`** (Observable Gauge): Current number of log records in the log queue. Metrics and spans wait in their own queues, which this gauge does not count

All metrics carry an `output_type` attribute set to `otlp-grpc`. See [Metrics](../metrics.md) for the exported names.


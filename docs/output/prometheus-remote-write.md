# Prometheus Remote-Write Output

The prometheus-remote-write output is a metrics-only push client. It POSTs snappy-compressed remote-write payloads to a configured endpoint, so blitz can load a Prometheus server or any remote-write receiver directly. Remote-write 1.0 and 2.0 are both supported.

## Metric Mapping

Generated metric points map to Prometheus series before encoding:

- Gauge and non-monotonic Sum become a gauge.
- Counter becomes a counter with a `_total` suffix.
- Histogram becomes cumulative `_bucket` series with `le` labels, including `+Inf`, plus `_sum` and `_count`. One without buckets gets the `+Inf` bucket only.

Metric names follow the OpenTelemetry Collector's prometheusremotewrite exporter default (OpenTelemetry-to-Prometheus naming with suffixes): the unit becomes a suffix (`s` to `_seconds`, `By` to `_bytes`), counters end in `_total`, and gauges with unit `1` end in `_ratio`, so `system.memory.usage` (unit `By`) becomes `system_memory_usage_bytes` and a counter `http.requests` becomes `http_requests_total`. Labels follow the exporter too: names are sanitized to the Prometheus grammar (a leading digit or single underscore gets a `key` prefix), attributes whose names collide are joined with `;` in key order, and empty values are dropped. Each series carries its `__name__` plus the metric's attributes as labels, with the value and millisecond timestamp from the point. Remote-write 2.0 de-duplicates label strings into a symbol table.

Resource attributes follow the OpenTelemetry-to-Prometheus convention. A series gets a `job` label from `service.namespace`/`service.name`, or from `telemetry.source` when `service.name` is absent, and an `instance` label from `service.instance.id`, or from `host.name` when `service.instance.id` is absent. As in the collector, a present but empty `service.name` or `service.instance.id` sets no label and no fallback, and a label is left off when its source is missing. A `target_info` series carries the remaining resource attributes, sent once per target per batch, and is skipped when the resource has no attributes beyond `service.*` or the point has no timestamp.

## Delivery

A single sender makes every request, so each series' samples arrive in order. It sends when `batchSize` series are buffered or when `batchTimeout` passes, whichever comes first. Network errors, `429`, and `5xx` responses are retried with exponential backoff (30ms to 5s, or the server's `Retry-After`) for up to 10 attempts. Other `4xx` responses drop the batch. On shutdown, the buffered series are sent with the same retries until the shutdown deadline ends.

Generation never waits on the endpoint. While the sender retries, new series keep buffering up to `maxBufferedSeries`; past that, the oldest buffered series are dropped to make room, as Prometheus loses its oldest unsent samples when its WAL is truncated. Each drop is logged at Warn (sampled) and counted in `blitz.output.prometheus_remote_write.series_dropped`. The cap must be at least `batchSize`, or a batch could never fill. In a count run a record counts only once all its series are sent, so keep the cap above the series in one record (one hostmetrics scrape is many series). A smaller cap can drop a record's own earlier series on every attempt, and the run never ends.

## Configuration

| YAML Path                                          | Flag                                                 | Environment Variable                                     | Default | Description                                          |
|----------------------------------------------------|------------------------------------------------------|----------------------------------------------------------|---------|------------------------------------------------------|
| `output.type`                                      | `--output-type`                                      | `BLITZ_OUTPUT_TYPE`                                      | `nop`   | Set to `prometheus-remote-write` to use this output. |
| `output.prometheus-remote-write.endpoint`          | `--output-prometheus-remote-write-endpoint`          | `BLITZ_OUTPUT_PROMETHEUS_REMOTE_WRITE_ENDPOINT`          | `""`    | Remote-write endpoint URL. Required, http or https.  |
| `output.prometheus-remote-write.version`           | `--output-prometheus-remote-write-version`           | `BLITZ_OUTPUT_PROMETHEUS_REMOTE_WRITE_VERSION`           | `1.0`   | Protocol version: `1.0` or `2.0`.                    |
| `output.prometheus-remote-write.batchSize`         | `--output-prometheus-remote-write-batchsize`         | `BLITZ_OUTPUT_PROMETHEUS_REMOTE_WRITE_BATCHSIZE`         | `500`   | Series buffered before a send.                       |
| `output.prometheus-remote-write.batchTimeout`      | `--output-prometheus-remote-write-batchtimeout`      | `BLITZ_OUTPUT_PROMETHEUS_REMOTE_WRITE_BATCHTIMEOUT`      | `5s`    | Maximum wait before sending a partial batch. `0` sends partial batches only on shutdown, so it is rejected when `generator.count` or any `generators:` entry `count` is set. |
| `output.prometheus-remote-write.maxBufferedSeries` | `--output-prometheus-remote-write-maxbufferedseries` | `BLITZ_OUTPUT_PROMETHEUS_REMOTE_WRITE_MAXBUFFEREDSERIES` | `10000` | Series buffered before the oldest are dropped.       |
| `output.prometheus-remote-write.timeout`           | `--output-prometheus-remote-write-timeout`           | `BLITZ_OUTPUT_PROMETHEUS_REMOTE_WRITE_TIMEOUT`           | `30s`   | Per-request HTTP timeout.                            |
| `output.prometheus-remote-write.headers`           | n/a                                                  | n/a                                                      | `{}`    | Extra HTTP headers sent on every request. YAML only. |

## How Much an Endpoint Takes

`blitz capacity` measures how many samples the endpoint takes from one sender in a second. See [Measuring What a Target Takes](../capacity.md).

## Example Configuration

### Remote-Write 1.0

```yaml
output:
  type: prometheus-remote-write
  prometheus-remote-write:
    endpoint: http://prometheus.example.com:9090/api/v1/write
    version: "1.0"
    batchSize: 500
    batchTimeout: 5s
    timeout: 30s
```

### Remote-Write 2.0 with an authorization header

```yaml
output:
  type: prometheus-remote-write
  prometheus-remote-write:
    endpoint: https://prometheus.example.com/api/v1/write
    version: "2.0"
    headers:
      Authorization: "Bearer <token>"
```

## Self-Telemetry

blitz records these instruments about the output's own operation and exports them through its telemetry pipeline. They are not the metrics the output writes to the remote-write endpoint.

- **`blitz.output.prometheus_remote_write.batch_size`** (Histogram): series per remote-write batch.
- **`blitz.output.prometheus_remote_write.series_sent`** (Counter): series successfully posted.
- **`blitz.output.prometheus_remote_write.posts_failed`** (Counter): remote-write POSTs that failed, counting each retried attempt, plus each batch that could not be encoded.
- **`blitz.output.prometheus_remote_write.series_dropped`** (Counter): buffered series dropped, oldest first, when the buffer was full.
- **`blitz.output.prometheus_remote_write.series_failed`** (Counter): series lost in a batch that could not be encoded or that the endpoint still rejected after any retries.
- **`blitz.output.prometheus_remote_write.post_latency`** (Histogram, ms): latency of each POST attempt, not counting retry waits.

The shared `blitz.output.entries_received` counter also records each point the output receives, tagged `output_type=prometheus-remote-write`.

# HEC Output

The HEC output sends telemetry to Splunk via the HTTP Event Collector (HEC) protocol. It supports batching, TLS encryption, and Splunk's indexer acknowledgement (ACK) paradigm for at-least-once delivery.

## Data Mutation

Each log record is wrapped in a HEC JSON envelope with metadata fields (`time`, `host`, `source`, `sourcetype`, `index`). The event body can be sent as the raw message string or as a parsed JSON object, controlled by the `eventFormat` configuration.

## Configuration

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `output.type` | `--output-type` | `BLITZ_OUTPUT_TYPE` | `nop` | Output type. Set to `hec` to use this output. |
| `output.hec.host` | `--output-hec-host` | `BLITZ_OUTPUT_HEC_HOST` | `""` | HEC target host (IP address or hostname) |
| `output.hec.port` | `--output-hec-port` | `BLITZ_OUTPUT_HEC_PORT` | `8088` | HEC target port |
| `output.hec.token` | `--output-hec-token` | `BLITZ_OUTPUT_HEC_TOKEN` | `""` | HEC authentication token |
| `output.hec.workers` | `--output-hec-workers` | `BLITZ_OUTPUT_HEC_WORKERS` | `1` | Number of HEC output workers. Each worker has its own HEC channel. |
| `output.hec.batchSize` | `--output-hec-batchsize` | `BLITZ_OUTPUT_HEC_BATCHSIZE` | `100` | Maximum events per batch |
| `output.hec.batchTimeout` | `--output-hec-batchtimeout` | `BLITZ_OUTPUT_HEC_BATCHTIMEOUT` | `5s` | Maximum time before flushing a partial batch. Must be > 0 |
| `output.hec.eventFormat` | `--output-hec-eventformat` | `BLITZ_OUTPUT_HEC_EVENTFORMAT` | `raw` | Event body format: `raw` (message string) or `parsed` (structured JSON via ParseFunc) |

### Request Size and Compression

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `output.hec.compression` | `--output-hec-compression` | `BLITZ_OUTPUT_HEC_COMPRESSION` | `none` | Request compression: `none` or `gzip` |
| `output.hec.maxContentLength` | `--output-hec-maxcontentlength` | `BLITZ_OUTPUT_HEC_MAXCONTENTLENGTH` | `0` | Maximum size of a request in bytes, after compression. `0` means no limit, and `838860800` is the maximum. |

A batch that would go over `maxContentLength` is sent in several requests, each as full as the limit allows. An event that is over the limit by itself is dropped: it is logged as an error, counted in `blitz.output.send_errors` with the `error_type` `event_too_large`, and does not count toward `generator.count`.

With both options at their defaults, requests are uncompressed and only `batchSize` limits them. The Splunk HEC exporter of the OpenTelemetry Collector has other defaults: it compresses with gzip and limits requests to 2 MiB after compression. To compare with it, set the same values, and `batchSize` to the size of its batches. See [HEC like the Collector's Exporter](#hec-like-the-collectors-exporter).

### Indexer Acknowledgement (ACK)

When enabled, the HEC output tracks each batch's acknowledgement status. Unacknowledged batches are resent after the ACK timeout, up to the configured retry limit. This includes batches whose ACK status cannot be queried: if the ACK endpoint keeps failing, those batches still time out, are resent, and are dropped after the last retry.

Splunk may index part of a request that it refuses with status 503, so sending the same events again can give duplicates (seen with Splunk 10.4.6).

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `output.hec.enableAck` | `--output-hec-enableack` | `BLITZ_OUTPUT_HEC_ENABLEACK` | `true` | Enable Splunk indexer acknowledgement |
| `output.hec.ackPollInterval` | `--output-hec-ackpollinterval` | `BLITZ_OUTPUT_HEC_ACKPOLLINTERVAL` | `10s` | How often to poll for ACK status. Must be > 0 when `enableAck` is true |
| `output.hec.ackTimeout` | `--output-hec-acktimeout` | `BLITZ_OUTPUT_HEC_ACKTIMEOUT` | `5m` | Time to wait for ACK before resending. Must be > 0 when `enableAck` is true |
| `output.hec.maxRetries` | `--output-hec-maxretries` | `BLITZ_OUTPUT_HEC_MAXRETRIES` | `3` | Maximum resend attempts per batch before dropping |

### How Much an Endpoint Takes

`blitz capacity` measures how much a HEC endpoint takes, and recommends a number of workers and a request size for the collector. See [Measuring a Splunk HEC Endpoint](../capacity.md).

### Event Metadata

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `output.hec.source` | `--output-hec-source` | `BLITZ_OUTPUT_HEC_SOURCE` | `blitz` | Source metadata for HEC events |
| `output.hec.sourceType` | `--output-hec-sourcetype` | `BLITZ_OUTPUT_HEC_SOURCETYPE` | `""` | Sourcetype of every event (empty = each event gets that of its log, see [Sourcetypes](#sourcetypes)) |
| `output.hec.index` | `--output-hec-index` | `BLITZ_OUTPUT_HEC_INDEX` | `""` | Target index (empty = token's default index) |

### Sourcetypes

Each event has the sourcetype that Splunk deployments use for its log. It is the one that a sender sets. Some add-ons replace it with a more specific one when they index the event.

| Generator | Sourcetype | Install in Splunk |
|-----------|------------|-------------------|
| `apache-common` | `access_common` | nothing |
| `apache-combined` | `access_combined` | nothing |
| `apache-error` | `apache_error` | nothing |
| `nginx` | `access_combined` | nothing |
| `json` | `_json` | nothing |
| `okta` | `OktaIM2:log` | [Splunk Add-on for Okta Identity Cloud](https://splunk.github.io/splunk-add-on-for-okta-identity-cloud/) |
| `palo-alto` | `pan:firewall`, which the add-on turns into `pan:traffic`, `pan:threat` and so on | [Splunk Add-on for Palo Alto Networks](https://splunk.github.io/splunk-add-on-for-palo-alto-networks/) |
| `wel` (every channel), `winevt` | `XmlWinEventLog` | [Splunk Add-on for Microsoft Windows](https://splunk.github.io/splunk-add-on-for-microsoft-windows/) |
| `f5`: `afm`, `apm`, `audit`, `dns`, `irules` | `f5:bigip:syslog`, which the add-on turns into `f5:bigip:apm:syslog` and others | [Splunk Add-on for F5 BIG-IP](https://splunk.github.io/splunk-add-on-for-f5-big-ip/) |
| `f5`: `asm` | `f5:bigip:asm:syslog` | Splunk Add-on for F5 BIG-IP |
| `f5`: `nginx-plus` | `nginx:plus:access`, `nginx:plus:error` for lines of the error log | [Splunk Add-on for NGINX](https://splunk.github.io/splunk-add-on-for-nginx/) |
| `f5`: `nginx-app-protect` | `nginx:app:protect` | Splunk Add-on for NGINX |
| `f5`: `f5os` | none | |
| `fix`, `kubernetes`, `postgres` | none | |
| `filegen` | `_json` for a line that is a JSON object, otherwise none | |
| [Plugins](../plugins.md) | the one that the record names, otherwise as for `filegen` | |

- **Without the add-on**, Splunk does not know the sourcetype and extracts fewer fields.
- **An event with none** is sent without a sourcetype. Splunk then uses the sourcetype of the HEC token or, if the token has none, `httpevent`.
- **`kubernetes`** has none because Splunk's collector names the sourcetype after the container, as in `kube:container:<name>`, and these logs do not name one.
- **With `eventFormat: parsed`**, an event that is sent as an object gets `_json`, because the sourcetype of its line does not fit an object. Okta events are JSON in both formats and keep theirs.

A `sourceType` in the configuration replaces the sourcetype of every event. Earlier versions sent every event as `_json`. To get that back, set `sourceType: _json`. Splunk accepts and acknowledges events that are not JSON under that sourcetype, but does not index them.

### TLS Configuration

TLS is enabled by default for HEC connections. To disable TLS (e.g., for local development), set `enableTLS` to `false`.

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `output.hec.enableTLS` | `--output-hec-enable-tls` | `BLITZ_OUTPUT_HEC_ENABLE_TLS` | `true` | Enable TLS for HEC connections |
| `output.hec.tls.cert` | `--output-hec-tls-cert` | `BLITZ_OUTPUT_HEC_TLS_CERT` | `""` | Path to the TLS certificate file (PEM format) |
| `output.hec.tls.key` | `--output-hec-tls-key` | `BLITZ_OUTPUT_HEC_TLS_KEY` | `""` | Path to the TLS private key file (PEM format) |
| `output.hec.tls.ca` | `--output-hec-tls-ca` | `BLITZ_OUTPUT_HEC_TLS_CA` | `[]` | Paths to TLS CA certificate files (PEM format) |
| `output.hec.tls.skipVerify` | `--output-hec-tls-skip-verify` | `BLITZ_OUTPUT_HEC_TLS_SKIP_VERIFY` | `false` | Skip TLS certificate verification (not recommended for production) |
| `output.hec.tls.minVersion` | `--output-hec-tls-min-version` | `BLITZ_OUTPUT_HEC_TLS_MIN_VERSION` | `1.2` | Minimum TLS version: `1.2` or `1.3` |

## Example Configuration

### Basic HEC Output

```yaml
output:
  type: hec
  hec:
    host: splunk.example.com
    port: 8088
    token: your-hec-token
```

### HEC with ACK and Custom Metadata

```yaml
output:
  type: hec
  hec:
    host: splunk.example.com
    port: 8088
    token: your-hec-token
    workers: 4
    batchSize: 200
    batchTimeout: 3s
    eventFormat: parsed
    enableAck: true
    ackPollInterval: 10s
    ackTimeout: 5m
    maxRetries: 5
    source: my-application
    sourceType: app_logs
    index: main
```

### HEC without ACK (Splunk Cloud Platform)

```yaml
output:
  type: hec
  hec:
    host: inputs.splunkcloud.com
    port: 443
    token: your-hec-token
    enableAck: false
```

### HEC like the Collector's Exporter

```yaml
output:
  type: hec
  hec:
    host: splunk.example.com
    port: 8088
    token: your-hec-token
    batchSize: 10000
    compression: gzip
    maxContentLength: 2097152
generator:
  type: json
```

### Environment Variable Configuration

```bash
blitz \
  --output-type hec \
  --output-hec-host splunk.example.com \
  --output-hec-port 8088 \
  --output-hec-token your-hec-token \
  --generator-type json
```

Or via environment variables:

```bash
export BLITZ_OUTPUT_TYPE=hec
export BLITZ_OUTPUT_HEC_HOST=splunk.example.com
export BLITZ_OUTPUT_HEC_PORT=8088
export BLITZ_OUTPUT_HEC_TOKEN=your-hec-token
export BLITZ_GENERATOR_TYPE=json
blitz
```

## Metrics

| Metric | Type | Description |
|--------|------|-------------|
| `blitz.output.entries_received` | Counter | Entries received by the output |
| `blitz.output.active_workers` | Gauge | Active worker goroutines |
| `blitz.output.entry_rate` | Float64 Counter | Successfully sent events |
| `blitz.output.request_size` | Histogram | HTTP request body size, after compression |
| `blitz.output.request_latency` | Float64 Histogram | HTTP POST latency (ms) |
| `blitz.output.send_errors` | Counter | Send errors, by `telemetry_type` and `error_type` |
| `blitz.output.hec.batch_size` | Histogram | Events per batch |
| `blitz.output.hec.ack_pending` | Gauge | ackIds awaiting confirmation |
| `blitz.output.hec.ack_confirmed` | Counter | ackIds confirmed by Splunk |
| `blitz.output.hec.ack_expired` | Counter | ackIds that timed out (triggered resend) |
| `blitz.output.hec.ack_retried` | Counter | Batches resent after ACK timeout |
| `blitz.output.hec.ack_dropped` | Counter | Batches dropped after max retries |
| `blitz.output.hec.ack_poll_latency` | Float64 Histogram | ACK poll request latency (ms) |

The `error_type` of `blitz.output.send_errors` says what went wrong:

| Value | Meaning |
|-------|---------|
| `hec_<code>` | Splunk refused the request with this HEC error code, e.g. `hec_4`. A code outside 1 to 99 is `hec_other`. |
| `http_<status>` | The response had this HTTP status and no HEC error code, as from a proxy, e.g. `http_502`. A status that is not a standard one is `http_other`. |
| `timeout` | No complete response within 30 seconds |
| `transport` | The connection failed |
| `invalid_response` | The status was a success, but the response was not from HEC |
| `encode` | A batch could not be encoded as JSON |
| `event_too_large` | An event was over `maxContentLength` by itself |
| `resend_queue_full` | A batch was not acknowledged in time and dropped, because too many batches already waited to be resent |

Splunk answers with the HEC codes 24 and 25 when it accepts a request while its queue or its ACK capacity is nearly full. With a success status, these are not errors.

The shared `blitz.output.*` metrics carry an `output_type` attribute set to `hec`. See [Metrics](../metrics.md) for the exported names.

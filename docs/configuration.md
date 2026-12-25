# Blitz Configuration

## Table of Contents

- [Configuration Methods](#configuration-methods)
  - [Command-line Flags](#command-line-flags)
  - [Environment Variables](#environment-variables)
  - [Configuration File](#configuration-file)
  - [Linux packages and systemd](#linux-packages-and-systemd)
- [Configuration Options](#configuration-options)
  - [Logging Configuration](#logging-configuration)
    - [Default Logging Behavior](#default-logging-behavior)
    - [File Logging Configuration](#file-logging-configuration)
  - [Generator Configuration](#generator-configuration)
  - [Output Configuration](#output-configuration)
    - [Multiple Outputs (Fan-Out)](#multiple-outputs-fan-out)
  - [Environment Domain Configuration](#environment-domain-configuration)
  - [Environment Operating Systems](#environment-operating-systems)
  - [Environment Seed Configuration](#environment-seed-configuration)
  - [Environment Change Events](#environment-change-events)
  - [Environment Failures](#environment-failures)
  - [Environment Traffic](#environment-traffic)
  - [Plugins](#plugins)
  - [Run Configuration](#run-configuration)
  - [Coordination Configuration](#coordination-configuration)
  - [Controller Configuration](#controller-configuration)
- [Example Configurations](#example-configurations)
  - [Basic TCP Output Configuration](#basic-tcp-output-configuration)
  - [High-Performance UDP Configuration](#high-performance-udp-configuration)
  - [Syslog over UDP](#syslog-over-udp)
  - [Debug Configuration](#debug-configuration)
  - [Minimal Configuration (NOP)](#minimal-configuration-nop)
  - [Stdout Output Configuration](#stdout-output-configuration)
  - [Minimal Configuration (JSON + TCP)](#minimal-configuration-json--tcp)
  - [OTLP gRPC Output Configuration](#otlp-grpc-output-configuration)
  - [Palo Alto Generator Configuration](#palo-alto-generator-configuration)
- [Duration Format](#duration-format)
- [Validation Rules](#validation-rules)
  - [Required Fields](#required-fields)
  - [Validation Constraints](#validation-constraints)
- [Error Handling](#error-handling)
- [Usage Examples](#usage-examples)
  - [Using Configuration File Only](#using-configuration-file-only)
  - [Overriding Configuration File with Flags](#overriding-configuration-file-with-flags)
  - [Using Palo Alto Generator](#using-palo-alto-generator)
  - [Using Environment Variables](#using-environment-variables)
  - [Using OTLP gRPC Output](#using-otlp-grpc-output)
  - [Mixed Configuration Methods](#mixed-configuration-methods)
  - [Using TLS with TCP Output](#using-tls-with-tcp-output)
  - [Syslog over TCP with TLS](#syslog-over-tcp-with-tls)
  - [Syslog over DTLS](#syslog-over-dtls)
  - [Using TLS with OTLP gRPC Output](#using-tls-with-otlp-grpc-output)

Blitz supports configuration through multiple methods with the following priority order (highest to lowest):

1. **Command-line flags** (highest priority)
2. **Environment variables**
3. **Configuration file** (when `--config` flag is provided)
4. **Default values** (lowest priority)

## Configuration Methods

### Command-line Flags

Use the `--config` flag to specify a configuration file:

```bash
./blitz --config /path/to/config.yaml
```

### Environment Variables

All configuration options can be set using environment variables with the `BLITZ_` prefix:

```bash
export BLITZ_LOGGING_LEVEL=debug
export BLITZ_OUTPUT_TYPE=tcp
./blitz
```

### Configuration File

Configuration files must be in YAML format and can be specified using the `--config` flag:

```bash
./blitz --config config.yaml
```

### Linux packages and systemd

When installed via the Linux packages (`.deb`/`.rpm`), Blitz provides:

- Configuration file at `/etc/blitz/config.yaml` (configured for file logging by default)
- A systemd service named `blitz`
- Log directory at `/var/log/blitz` (created by the package)

The packaged service runs:

```
/usr/bin/blitz --config /etc/blitz/config.yaml
```

Optionally, you can store many variables in `/etc/blitz/blitz.env` (loaded by the packaged systemd unit by default):

```
BLITZ_OUTPUT_TYPE=tcp
BLITZ_OUTPUT_TCP_HOST=127.0.0.1
BLITZ_OUTPUT_TCP_PORT=5000
```

## Configuration Options

### Logging Configuration

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `logging.type` | `--logging-type` | `BLITZ_LOGGING_TYPE` | `stdout` | Output destination for logs. Valid values: `stdout`, `file` |
| `logging.level` | `--logging-level` | `BLITZ_LOGGING_LEVEL` | `info` | Log level. Valid values: `debug`, `info`, `warn`, `error` |

#### Default Logging Behavior

The default logging behavior depends on how Blitz is deployed:

- **CLI (command-line)**: Logs to `stdout` by default. This is suitable for interactive use and when running Blitz directly.
- **Linux packages** (`.deb`/`.rpm`): Logs to a file at `/var/log/blitz/blitz.log` with automatic rotation. The package includes a configuration file at `/etc/blitz/config.yaml` that sets file logging.
- **Containers** (Docker): Logs to `stdout` by default. The container image sets `BLITZ_LOGGING_TYPE=stdout` as an environment variable.

You can override the default behavior by setting `logging.type` in your configuration file, via command-line flags, or environment variables.

#### File Logging Configuration

When `logging.type` is set to `file`, logs are written to a file with automatic rotation.

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `logging.file.path` | `--logging-file-path` | `BLITZ_LOGGING_FILE_PATH` | `/var/log/blitz/blitz.log` | File path for log output |
| `logging.file.rotation.maxSizeMB` | `--logging-file-rotation-maxsizemb` | `BLITZ_LOGGING_FILE_ROTATION_MAXSIZEMB` | `100` | Maximum size in MB before rotation |
| `logging.file.rotation.maxBackups` | `--logging-file-rotation-maxbackups` | `BLITZ_LOGGING_FILE_ROTATION_MAXBACKUPS` | `7` | Maximum number of backups to retain |
| `logging.file.rotation.maxAgeDays` | `--logging-file-rotation-maxagedays` | `BLITZ_LOGGING_FILE_ROTATION_MAXAGEDAYS` | `30` | Maximum age in days to retain backups |
| `logging.file.rotation.compress` | `--logging-file-rotation-compress` | `BLITZ_LOGGING_FILE_ROTATION_COMPRESS` | `true` | Compress rotated files |
| `logging.file.rotation.localTime` | `--logging-file-rotation-localtime` | `BLITZ_LOGGING_FILE_ROTATION_LOCALTIME` | `false` | Use local time for backup timestamps |

**Example File Logging Configuration:**

```yaml
logging:
  type: file
  level: info
  file:
    path: /var/log/blitz/blitz.log
    rotation:
      maxSizeMB: 100
      maxBackups: 7
      maxAgeDays: 30
      compress: true
      localTime: false
```

**Example Stdout Logging Configuration:**

```yaml
logging:
  type: stdout
  level: info
```

### Generator Configuration

To run several generators at once, use the `generators:` list instead of the
singular `generator:` block. `generator` and `generators` are one-or-the-other
by design: set one, not both. A config with both is rejected, including when
the singular value comes from a `BLITZ_GENERATOR_*` environment variable, a
`--generator-*` flag, or an embedded override next to a `generators:` list,
even one set to its default. A field a list entry leaves unset (workers, and so
on) gets that generator type's default. Any value you write on the entry is
kept as written, including `0` and `false`. Entries never take values from the
singular `generator` form. The one exception is `--generator-count`
(`BLITZ_GENERATOR_COUNT`): it limits the whole run, so it may be set next to a
`generators:` list, where it caps the total across all entries and takes
precedence over entry `count` values. Without it, each entry stops at its own
`count`, and the run ends when all of them have. See
[Several Generators](finite-generation.md#several-generators).

```yaml
generators:
  - type: json
  - type: filegen
    filegen:
      source: /var/log/app.log
      cache-enabled: false
```

Entries that set the same `machine` label describe one simulated host, such as
a database and the app beside it. `machine` is set in the list entry only and
has no flag or environment variable. See
[Placing generators on one machine](environment.md#placing-generators-on-one-machine).

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `generator.type` | `--generator-type` | `BLITZ_GENERATOR_TYPE` | `nop` | Generator type. Valid values: `nop`, `json`, `winevt`, `wel`, `palo-alto`, `apache-common`, `apache-combined`, `apache-error`, `nginx`, `postgres`, `kubernetes`, `filegen`, `okta`, `hostmetrics`, `hardware`, `traces`, `fix`, `flow`, `f5` |

For detailed configuration options for each generator, see the individual generator documentation:

- [NOP Generator](https://github.com/observiq/blitz/blob/main/docs/generator/nop.md)
- [JSON Generator](https://github.com/observiq/blitz/blob/main/docs/generator/json.md)
- [Windows Event (winevt) Generator](https://github.com/observiq/blitz/blob/main/docs/generator/winevt.md)
- [Palo Alto Generator](https://github.com/observiq/blitz/blob/main/docs/generator/palo-alto.md)
- [Apache Common Log Format Generator](https://github.com/observiq/blitz/blob/main/docs/generator/apache-common.md)
- [Apache Combined Log Format Generator](https://github.com/observiq/blitz/blob/main/docs/generator/apache-combined.md)
- [Apache Error Log Format Generator](https://github.com/observiq/blitz/blob/main/docs/generator/apache-error.md)
- [NGINX Combined Log Format Generator](https://github.com/observiq/blitz/blob/main/docs/generator/nginx.md)
- [PostgreSQL Log Format Generator](https://github.com/observiq/blitz/blob/main/docs/generator/postgres.md)
- [Kubernetes Container Log Generator](https://github.com/observiq/blitz/blob/main/docs/generator/kubernetes.md)
- [File Generator (filegen)](https://github.com/observiq/blitz/blob/main/docs/generator/filegen.md)
- [Okta System Log Generator](https://github.com/observiq/blitz/blob/main/docs/generator/okta.md)
- [Host Metrics Generator](https://github.com/observiq/blitz/blob/main/docs/generator/hostmetrics.md)
- [Hardware Generator](https://github.com/observiq/blitz/blob/main/docs/generator/hardware.md)
- [Traces Generator](https://github.com/observiq/blitz/blob/main/docs/generator/traces.md)
- [Windows Event Log (wel) Generator](https://github.com/observiq/blitz/blob/main/docs/generator/wel.md)
- [FIX Generator](https://github.com/observiq/blitz/blob/main/docs/generator/fix.md)
- [Flow Generator](https://github.com/observiq/blitz/blob/main/docs/generator/flow.md)
- [F5 Generator](https://github.com/observiq/blitz/blob/main/docs/generator/f5.md)

### Output Configuration

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `output.type` | `--output-type` | `BLITZ_OUTPUT_TYPE` | `nop` | Output type. Valid values: `nop`, `stdout`, `tcp`, `udp`, `syslog`, `otlp-grpc`, `file`, `hec`, `flow`, `prometheus-remote-write`, `prometheus-scrape`, `sse` |

For detailed configuration options for each output, see the individual output documentation:

- [NOP Output](https://github.com/observiq/blitz/blob/main/docs/output/nop.md)
- [Stdout Output](https://github.com/observiq/blitz/blob/main/docs/output/stdout.md)
- [TCP Output](https://github.com/observiq/blitz/blob/main/docs/output/tcp.md)
- [UDP Output](https://github.com/observiq/blitz/blob/main/docs/output/udp.md)
- [Syslog Output](https://github.com/observiq/blitz/blob/main/docs/output/syslog.md)
- [OTLP gRPC Output](https://github.com/observiq/blitz/blob/main/docs/output/otlp-grpc.md)
- [File Output](https://github.com/observiq/blitz/blob/main/docs/output/file.md)
- [HEC Output](https://github.com/observiq/blitz/blob/main/docs/output/hec.md)
- [Flow Output](https://github.com/observiq/blitz/blob/main/docs/output/flow.md)
- [Prometheus Remote-Write Output](https://github.com/observiq/blitz/blob/main/docs/output/prometheus-remote-write.md)
- [Prometheus Scrape Output](https://github.com/observiq/blitz/blob/main/docs/output/prometheus-scrape.md)
- [SSE Output](https://github.com/observiq/blitz/blob/main/docs/output/sse.md)

#### Multiple Outputs (Fan-Out)

To send one generated stream to several destinations at once, use the `outputs:`
list instead of the singular `output:` block. Every generated record is fanned
out to all listed outputs. Each entry takes the same fields as the singular
`output` block, including `type`.

```yaml
outputs:
  - type: stdout
  - type: otlp-grpc
    otlp-grpc:
      host: localhost
      port: 4317
```

Notes:

- `output` and `outputs` are one-or-the-other by design: set one, not both. A
  config with both is rejected, including when the singular value comes from a
  `BLITZ_OUTPUT_*` environment variable, an `--output-*` flag, or an embedded
  override next to an `outputs:` list, even one set to its default.
- Writes are best-effort: one slow or dead destination does not stop or slow
  the others, and each signal (logs, metrics, traces, flows) goes only to the
  outputs that support it. Each output has its own queue of 100 batches (a
  generator's batch, such as one hostmetrics scrape, takes one slot however many
  records it holds). When an output's queue is full, new batches are dropped for
  that output only. Each drop is logged at Warn right away (sampled during a
  flood) and counted in `blitz.output.fanout_dropped`. A drop is not a write
  error while another output accepted the record; a record is a generator write
  error only when every output dropped it. An output that accepts a record and
  then fails to send it is logged at Warn (same sampling) and counted in
  `blitz.output.fanout_write_errors`. With `generator.count`, a record counts
  only once every output delivered it; one that any output drops or fails is
  replaced and sent to all of them again (see
  [Finite Generation](finite-generation.md#delivery)).
- On shutdown, an output that will not stop writing is abandoned and logged
  at Error, so one bad output cannot hang blitz or use up the other outputs'
  time to flush. It is abandoned before the shutdown deadline, or at most
  250 ms after it when the deadline had already passed. Records still queued
  when shutdown cancels writes are logged once at Warn as abandoned, not
  counted as write errors.
- [Plugins](plugins.md#telemetry-to-plugins) can be outputs too, under the same rules.
  With one of those, a singular `output` that is left out or of type `nop` means that
  there is no built-in output.
- A field a list entry leaves unset (workers, and so on) gets that output
  type's default. Any value you write on the entry is kept as written,
  including `0` and `false`. Entries never take values from the singular
  `output` form.

### Environment Domain Configuration

A domain for the [simulated environment](environment.md#domain), which has none unless
a setting asks for it.

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `environment.domain_name` | `--environment-domain-name` | `BLITZ_ENVIRONMENT_DOMAIN_NAME` | (empty) | DNS name of the domain, which also asks for one. A domain without a name is `blitz.local` |
| `environment.domain_type` | `--environment-domain-type` | `BLITZ_ENVIRONMENT_DOMAIN_TYPE` | (empty) | Software of the domain controllers: `windows`, or `samba` for [Samba on Linux](environment.md#samba-domains). Setting it asks for a domain. Empty is `windows` when something else asks for one |

### Environment Operating Systems

Which operating systems the machines of the [simulated environment](environment.md) run,
and how many run each. Without it, Blitz decides. `os_mix` is a list, so it has no flag or
environment variable. See
[Choosing the operating systems](environment.md#choosing-the-operating-systems) for the
rules.

| YAML Path | Default | Description |
|-----------|---------|-------------|
| `environment.os_mix[].os` | (required) | System, such as `rhel`, `ubuntu` or `windows_server`. [Operating System Releases](os-releases.md#releases) has all names |
| `environment.os_mix[].version` | newest release | Release such as `"9.6"`, or a major version such as `"9"` for its newest minor release. Put it in quotes |
| `environment.os_mix[].percent` | equal shares | Share of `environment.counts.systems`. Give one to every entry, 100 in all, or to none |

This gives 14 machines with Red Hat Enterprise Linux 9 and 6 with Windows Server 2022:

```yaml
environment:
  counts:
    systems: 20
  os_mix:
    - {os: rhel, version: "9", percent: 70}
    - {os: windows_server, version: "2022", percent: 30}
```

### Environment Seed Configuration

Seeds make the [simulated environment](environment.md) reproducible. `0` or a
positive value is a deterministic seed. A negative or unset `shared` seed is
random per run, and a negative or unset per-type seed uses `shared`. Seeds are
deterministic only within the same Blitz version, see the
[seed value contract](datagen.md#seed-value-contract). When a random `shared` seed gives an
environment that cannot exist, Blitz tries up to 25 of them. It never replaces a seed that
you set, and stops with an error instead. See
[Seeds that give an impossible environment](datagen.md#seeds-that-give-an-impossible-environment).

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `environment.seed_config.shared` | `--environment-seed-config-shared` | `BLITZ_ENVIRONMENT_SEED_CONFIG_SHARED` | unset | Seed for every identity type that has none of its own |
| `environment.seed_config.systems` | `--environment-seed-config-systems` | `BLITZ_ENVIRONMENT_SEED_CONFIG_SYSTEMS` | unset | Seed for hosts |
| `environment.seed_config.users` | `--environment-seed-config-users` | `BLITZ_ENVIRONMENT_SEED_CONFIG_USERS` | unset | Seed for users |
| `environment.seed_config.groups` | `--environment-seed-config-groups` | `BLITZ_ENVIRONMENT_SEED_CONFIG_GROUPS` | unset | Seed for groups, which only a [domain](environment.md#domain) has |
| `environment.seed_config.services` | `--environment-seed-config-services` | `BLITZ_ENVIRONMENT_SEED_CONFIG_SERVICES` | unset | Seed for services |
| `environment.seed_config.applications` | `--environment-seed-config-applications` | `BLITZ_ENVIRONMENT_SEED_CONFIG_APPLICATIONS` | unset | Seed for applications |
| `environment.seed_config.networks` | `--environment-seed-config-networks` | `BLITZ_ENVIRONMENT_SEED_CONFIG_NETWORKS` | unset | Seed for networks |
| `environment.seed_config.domains` | `--environment-seed-config-domains` | `BLITZ_ENVIRONMENT_SEED_CONFIG_DOMAINS` | unset | Seed for the domain, if there is one |
| `environment.seed_config.storage_systems` | `--environment-seed-config-storage-systems` | `BLITZ_ENVIRONMENT_SEED_CONFIG_STORAGE_SYSTEMS` | unset | Seed for storage arrays |
| `environment.seed_config.network_systems` | `--environment-seed-config-network-systems` | `BLITZ_ENVIRONMENT_SEED_CONFIG_NETWORK_SYSTEMS` | unset | Seed for network devices |
| `environment.seed_config.machine_types` | `--environment-seed-config-machine-types` | `BLITZ_ENVIRONMENT_SEED_CONFIG_MACHINE_TYPES` | unset | Seed for object stores, backup appliances, hyperconverged nodes, mainframes and edge gateways |
| `environment.seed_config.time` | `--environment-seed-config-time` | `BLITZ_ENVIRONMENT_SEED_CONFIG_TIME` | unset | Seed for the NTP servers and every machine's clock |
| `environment.seed_config.physical_locations` | `--environment-seed-config-physical-locations` | `BLITZ_ENVIRONMENT_SEED_CONFIG_PHYSICAL_LOCATIONS` | unset | Seed for the rack or other place every machine is in |
| `environment.seed_config.security` | `--environment-seed-config-security` | `BLITZ_ENVIRONMENT_SEED_CONFIG_SECURITY` | unset | Seed for accounts, credentials, certificates and access rights |
| `environment.seed_config.relationships` | `--environment-seed-config-relationships` | `BLITZ_ENVIRONMENT_SEED_CONFIG_RELATIONSHIPS` | unset | Seed for which machines depend on, talk to, replicate to and back up to which |
| `environment.seed_config.change_events` | `--environment-seed-config-change-events` | `BLITZ_ENVIRONMENT_SEED_CONFIG_CHANGE_EVENTS` | unset | Seed for what changes during the run, and when |
| `environment.seed_config.hardware` | `--environment-seed-config-hardware` | `BLITZ_ENVIRONMENT_SEED_CONFIG_HARDWARE` | unset | Seed for how many power supplies a machine has, where its model leaves a choice, and which power feed a single one is on |
| `environment.seed_config.failures` | `--environment-seed-config-failures` | `BLITZ_ENVIRONMENT_SEED_CONFIG_FAILURES` | unset | Seed for what fails during the run, and when |
| `environment.seed_config.traffic` | `--environment-seed-config-traffic` | `BLITZ_ENVIRONMENT_SEED_CONFIG_TRAFFIC` | unset | Seed for the connections between the machines |

### Environment Change Events

Deploys, patches, incidents and other changes during the run. See
[Change events](environment.md#change-events).

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `environment.change_events.enabled` | `--environment-change-events-enabled` | `BLITZ_ENVIRONMENT_CHANGE_EVENTS_ENABLED` | `false` | Let the environment change during the run |
| `environment.change_events.duration` | `--environment-change-events-duration` | `BLITZ_ENVIRONMENT_CHANGE_EVENTS_DURATION` | `10m` | Time in which all of them happen, from the start on. At least `1s` |
| `environment.change_events.period` | `--environment-change-events-period` | `BLITZ_ENVIRONMENT_CHANGE_EVENTS_PERIOD` | `720h`, or `duration` when that is longer | Time that they would take in a real fleet. Not shorter than `duration` |

### Environment Failures

Failures of machines, programs, the network and the power during the run. See
[Failures](environment.md#failures).

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `environment.failures.enabled` | `--environment-failures-enabled` | `BLITZ_ENVIRONMENT_FAILURES_ENABLED` | `false` | Let machines and programs fail during the run |
| `environment.failures.count` | `--environment-failures-count` | `BLITZ_ENVIRONMENT_FAILURES_COUNT` | `4` | How many failures there are, without what fails in turn. At most `1000` |

The failures happen within `environment.change_events.duration`, also when
`environment.change_events.enabled` is `false`. Set `duration` and `period` there.
While both are off, setting either of the two is an error, and so is `failures.count`
without `failures.enabled`.

### Environment Traffic

Lets the generators show the same connections between the simulated machines. See
[Traffic Between Machines](traffic.md).

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `environment.traffic.enabled` | `--environment-traffic-enabled` | `BLITZ_ENVIRONMENT_TRAFFIC_ENABLED` | `false` | Let the generators show the traffic between the simulated machines |

### Plugins

The `plugins:` list names the plugins to run, which are separate programs that add to
Blitz. It has no flags or environment variables. Without `path`, Blitz looks for the
program in `$BLITZ_PLUGIN_DIR`, `./plugins/` and `/usr/share/blitz/plugins/`, in that
order. On Windows the last one is `plugins` next to `blitz.exe`.

```yaml
plugins:
  - name: door-badges
    path: /opt/acme/door-badges   # optional
    seed: 42                      # optional
    rate: 500ms                   # optional, for a plugin that makes telemetry
    config:                       # passed to the plugin as it is
      doors: [lobby, pharmacy]
```

A plugin runs with all the rights of Blitz. [Running Plugins](https://github.com/observiq/blitz/blob/main/docs/plugins.md)
describes every key and what to look out for.

### Run Configuration

These settings apply to the whole run rather than to one generator or output.

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `generator.count` | `--generator-count` | `BLITZ_GENERATOR_COUNT` | `0` | Total number of records to deliver (0 = unlimited). See [Finite Generation](finite-generation.md). |
| `onFinish` | `--onfinish` | `BLITZ_ONFINISH` | `exit` | What happens when the count is reached: `exit` or `idle`. See [Finite Generation](finite-generation.md). |
| `metrics.port` | `--metrics-port` | `BLITZ_METRICS_PORT` | `9100` | HTTP port for blitz's own Prometheus metrics endpoint. Blitz does not start if another program uses the port. See [Metrics](metrics.md). |
| `telemetry.traces.otlpEndpoint` | `--telemetry-traces-otlpendpoint` | `BLITZ_TELEMETRY_TRACES_OTLPENDPOINT` | `""` | OTLP gRPC endpoint (`host:port`) for exporting blitz's own spans. Empty disables it. |
| `telemetry.traces.insecure` | `--telemetry-traces-insecure` | `BLITZ_TELEMETRY_TRACES_INSECURE` | `false` | Send blitz's own spans over plaintext gRPC (no TLS). |
| `telemetry.traces.perBatchSpans` | `--telemetry-traces-perbatchspans` | `BLITZ_TELEMETRY_TRACES_PERBATCHSPANS` | `false` | Enable the higher-volume per-emit-cycle spans. |
| `telemetry.logs.otlpEndpoint` | `--telemetry-logs-otlpendpoint` | `BLITZ_TELEMETRY_LOGS_OTLPENDPOINT` | `""` | OTLP gRPC endpoint (`host:port`) for exporting blitz's own logs. Empty disables it. |
| `telemetry.logs.insecure` | `--telemetry-logs-insecure` | `BLITZ_TELEMETRY_LOGS_INSECURE` | `false` | Send blitz's own logs over plaintext gRPC (no TLS). |

### Coordination Configuration

Several Blitz instances can share one simulated environment over a NATS server.
This is off unless `coordination.servers` is set. See
[Coordinating Several Instances](coordination.md) for every option.

### Controller Configuration

The load of a running Blitz can change through a Unix socket, HTTP or HTTPS.
This is off unless `control.enabled` is `true`. On every system but Windows,
SIGUSR2 reloads the load settings of the configuration file without it. See
[Controlling a Running Blitz](control.md) for every option, and for what needs
a restart.

## Example Configurations

### Basic TCP Output Configuration

```yaml
logging:
  type: stdout
  level: info

generator:
  type: json
  json:
    workers: 2
    rate: 500ms

output:
  type: tcp
  tcp:
    host: 127.0.0.1
    port: 9090
    workers: 3
```

### High-Performance UDP Configuration

```yaml
logging:
  type: stdout
  level: warn

generator:
  type: json
  json:
    workers: 10
    rate: 100ms

output:
  type: udp
  udp:
    host: logs.example.com
    port: 514
    workers: 5
```

### Syslog over UDP

```yaml
logging:
  type: stdout
  level: info

generator:
  type: json
  json:
    workers: 2
    rate: 500ms

output:
  type: syslog
  syslog:
    host: logs.example.com
    port: 514
    transport: udp
    rfc: "5424"
    workers: 2
    facility: 1
    appName: blitz
```

### Debug Configuration

```yaml
logging:
  type: stdout
  level: debug

generator:
  type: json
  json:
    workers: 1
    rate: 1s

output:
  type: tcp
  tcp:
    host: localhost
    port: 8080
    workers: 1
```

### Minimal Configuration (NOP)

```yaml
# No configuration required - uses NOP generator and output by default
# This configuration performs no work and is useful for testing
```

### Stdout Output Configuration

```yaml
logging:
  type: stdout
  level: info

generator:
  type: json
  json:
    workers: 2
    rate: 500ms

output:
  type: stdout
```

### Minimal Configuration (JSON + TCP)

```yaml
generator:
  type: json

output:
  type: tcp
  tcp:
    host: 127.0.0.1
    port: 9090
```

### OTLP gRPC Output Configuration

```yaml
logging:
  type: stdout
  level: info

generator:
  type: json
  json:
    workers: 2
    rate: 500ms

output:
  type: otlp-grpc
  otlp-grpc:
    host: collector.example.com
    port: 4317
    workers: 3
    batchTimeout: 5s
    maxQueueSize: 2048
    maxExportBatchSize: 512
```

### Palo Alto Generator Configuration

```yaml
logging:
  type: stdout
  level: info

generator:
  type: palo-alto
  palo-alto:
    workers: 2
    rate: 500ms

output:
  type: tcp
  tcp:
    host: 127.0.0.1
    port: 514
    workers: 3
```

## Duration Format

Duration values (like `generator.json.rate`, `generator.winevt.rate`, or `generator.palo-alto.rate`) support the following formats:

- `500ms` - 500 milliseconds
- `1s` - 1 second
- `1m` - 1 minute
- `1h` - 1 hour
- `1h30m` - 1 hour 30 minutes

## Validation Rules

### Required Fields
- `generator.type` - Must be specified (defaults to `nop` if not provided)
- `output.type` - Must be specified (defaults to `nop` if not provided)
- `output.tcp.host` - Required when using TCP output
- `output.tcp.port` - Required when using TCP output
- `output.udp.host` - Required when using UDP output
- `output.udp.port` - Required when using UDP output
- `output.syslog.host` - Required when using Syslog output
- `output.syslog.port` - Required when using Syslog output
- `output.otlp-grpc.host` - Required when using OTLP gRPC output
- `output.otlp-grpc.port` - Required when using OTLP gRPC output
- `output.file.path` - Required when using File output

### Validation Constraints
- `generator.<type>.workers` - Must be ≥ 1 for every generator except `nop`, which has no settings, and `hostmetrics` and `hardware`, which run one worker per simulated machine
- `generator.<type>.rate` - Must be > 0 for every generator except `nop`
- `generator.hardware.kind` - Must be one of: `system`, `storage_system`, `network_system`, `object_store`, `backup_appliance`, `hci_node`, `mainframe`, `edge_gateway`
- `generator.filegen.mode` - Must be one of: `random`, `replay` (the old source-type values `file`, `directory` and `package` still load and run `random`; see the [filegen docs](generator/filegen.md))
- `generator.filegen.workers` - Must be exactly 1 when `generator.filegen.mode` is `replay`
- A `filegen` generator in `replay` mode must be the only generator
- `output.tcp.workers` - Must be ≥ 0
- `output.udp.workers` - Must be ≥ 0
- `output.syslog.workers` - Must be ≥ 0
- `output.otlp-grpc.workers` - Must be ≥ 0
- `output.tcp.port` - Must be between 1 and 65535
- `output.udp.port` - Must be between 1 and 65535
- `output.syslog.port` - Must be between 1 and 65535
- `output.syslog.tls.minVersion` - Must not be `1.3` when `output.syslog.enableTLS` is true and `output.syslog.transport` is `udp`
- `output.syslog.maxDatagramBytes` - Must be ≥ 128 when set together with `output.syslog.enableTLS` and transport `udp`
- `output.otlp-grpc.port` - Must be between 1 and 65535
- `output.otlp-grpc.maxQueueSize` - Must be ≥ 0
- `output.otlp-grpc.maxExportBatchSize` - Must be ≥ 0
- `output.otlp-grpc.batchTimeout` - Must be > 0 (duration format)
- `output.otlp-grpc.tls.insecure` - Must not be `true` when `output.otlp-grpc.enableTLS` is `true`
- `output.hec.batchTimeout` - Must be > 0 (duration format)
- `output.hec.ackPollInterval` - Must be > 0 when `output.hec.enableAck` is true
- `output.hec.ackTimeout` - Must be > 0 when `output.hec.enableAck` is true
- `output.hec.compression` - Must be one of: `none`, `gzip`
- `output.hec.maxContentLength` - Must be between 0 and 838860800
- `output.prometheus-remote-write.batchTimeout` - Must be > 0 when `generator.count` or any `generators:` entry `count` is set
- `plugins[].name` - Must consist of lowercase letters, digits and hyphens, and be there only once
- `plugins[].path` - Must be an absolute path
- `plugins[].rate` - Must be > 0
- `control.transport` - Must be one of: `socket`, `http`, `https`
- `control.address` - Must be `host:port`, and a loopback address with `control.transport: http`
- `control.tls.cert`, `control.tls.key` - Required when `control.transport` is `https`
- `logging.level` - Must be one of: `debug`, `info`, `warn`, `error`
- `logging.type` - Must be one of: `stdout`, `file`
- `logging.file.path` - Required when `logging.type` is `file`
- `generator.type` - Must be one of: `nop`, `json`, `winevt`, `wel`, `palo-alto`, `apache-common`, `apache-combined`, `apache-error`, `nginx`, `postgres`, `kubernetes`, `filegen`, `okta`, `hostmetrics`, `hardware`, `traces`, `fix`, `flow`, `f5`
- `generators[].machine` - Entries sharing a label must be able to run on one host (see [environment.md](environment.md#placing-generators-on-one-machine))
- `output.type` - Must be one of: `nop`, `stdout`, `tcp`, `udp`, `syslog`, `otlp-grpc`, `file`, `hec`, `flow`, `prometheus-remote-write`, `prometheus-scrape`, `sse`

## Error Handling

If a configuration file is specified with the `--config` flag but cannot be read, the application will:

1. Display an error message indicating the file path and specific error
2. Exit with code 1

Example error message:
```
Failed to read config file nonexistent.yaml: open nonexistent.yaml: no such file or directory
```

## Usage Examples

### Using Configuration File Only
```bash
./blitz --config production.yaml
```

### Overriding Configuration File with Flags
```bash
./blitz --config production.yaml --logging-level debug --generator-json-workers 5
```

### Using Palo Alto Generator
```bash
./blitz --generator-type palo-alto --generator-palo-alto-workers 3 --generator-palo-alto-rate 250ms
```

Or with environment variables:
```bash
export BLITZ_GENERATOR_TYPE=palo-alto
export BLITZ_GENERATOR_PALO_ALTO_WORKERS=3
export BLITZ_GENERATOR_PALO_ALTO_RATE=250ms
./blitz
```

### Using Environment Variables
```bash
export BLITZ_LOGGING_LEVEL=debug
export BLITZ_OUTPUT_TYPE=tcp
export BLITZ_OUTPUT_TCP_HOST=logs.example.com
export BLITZ_OUTPUT_TCP_PORT=9090
./blitz
```

### Using OTLP gRPC Output
```bash
./blitz --output-type otlp-grpc --output-otlp-grpc-host collector.example.com --output-otlp-grpc-port 4317
```

Or with environment variables:
```bash
export BLITZ_OUTPUT_TYPE=otlp-grpc
export BLITZ_OUTPUT_OTLP_GRPC_HOST=collector.example.com
export BLITZ_OUTPUT_OTLP_GRPC_PORT=4317
export BLITZ_OUTPUT_OTLP_GRPC_BATCHTIMEOUT=10s
./blitz
```

### Mixed Configuration Methods
```bash
export BLITZ_OUTPUT_TYPE=tcp
./blitz --config base.yaml --logging-level warn --generator-json-workers 3
```

### Using TLS with TCP Output

```yaml
output:
  type: tcp
  tcp:
    host: logs.example.com
    port: 9090
    workers: 3
    enableTLS: true
    tls:
      cert: /path/to/cert.pem
      key: /path/to/key.pem
      ca:
        - /path/to/ca.pem
      skipVerify: false
      minVersion: "1.2"
```

### Syslog over TCP with TLS

```yaml
output:
  type: syslog
  syslog:
    host: logs.example.com
    port: 6514
    transport: tcp
    rfc: "5424"
    enableTLS: true
    tls:
      cert: /path/to/cert.pem
      key: /path/to/key.pem
      ca:
        - /path/to/ca.pem
      skipVerify: false
      minVersion: "1.2"
```

Or with command-line flags:
```bash
./blitz --output-type tcp \
  --output-tcp-host logs.example.com \
  --output-tcp-port 9090 \
  --output-tcp-enable-tls \
  --output-tcp-tls-cert /path/to/cert.pem \
  --output-tcp-tls-key /path/to/key.pem \
  --output-tcp-tls-ca /path/to/ca.pem \
  --output-tcp-tls-min-version 1.2
```

### Syslog over DTLS

With `transport: udp`, `enableTLS` uses DTLS 1.2. See the [syslog output](output/syslog.md#syslog-over-dtls).

```yaml
output:
  type: syslog
  syslog:
    host: logs.example.com
    port: 6514
    transport: udp
    enableTLS: true
    tls:
      ca:
        - /path/to/ca.pem
```

### Using TLS with OTLP gRPC Output

```yaml
output:
  type: otlp-grpc
  otlp-grpc:
    host: collector.example.com
    port: 4317
    workers: 3
    enableTLS: true
    tls:
      cert: /path/to/cert.pem
      key: /path/to/key.pem
      ca:
        - /path/to/ca.pem
      skipVerify: false
      minVersion: "1.2"
```

Or with command-line flags:
```bash
./blitz --output-type otlp-grpc \
  --output-otlp-grpc-host collector.example.com \
  --output-otlp-grpc-port 4317 \
  --output-otlp-grpc-enable-tls \
  --otlp-grpc-tls-cert /path/to/cert.pem \
  --otlp-grpc-tls-key /path/to/key.pem \
  --otlp-grpc-tls-ca /path/to/ca.pem \
  --otlp-grpc-tls-min-version 1.2
```

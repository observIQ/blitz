<div align="center">
  <img src="docs/assets/blitz-logo-banner-neon-1.png" alt="Blitz">
</div>

# Blitz

The last, best, most magnificent telemetry generation/simulation tool anyone will ever need.

## Documentation

- [Roadmap](/ROADMAP.md) - Where blitz is headed and the direction of current work
- [Configuration Guide](/docs/configuration.md) - Complete guide to configuring blitz with YAML files, environment variables, and command-line flags
- [Architecture Overview](/docs/architecture.md) - Detailed explanation of the application architecture, components, and data flow
- [Coordinating Several Instances](/docs/coordination.md) - How several blitz instances share one simulated environment over NATS
- [Controlling a Running Blitz](/docs/control.md) - How to change the load, restart the count and reload the configuration while blitz runs
- [Measuring What a Target Takes](/docs/capacity.md) - How to find out how much the target of any output takes, and what to set in the collector
- [Running Plugins](/docs/plugins.md) - How to add plugins to blitz, and which ones are in this repository
- [Writing Plugins](/docs/PLUGIN_AUTHORING.md) - How to write a plugin in Go, Python, Lua, or any other language with gRPC
- [Plugin Interface](/docs/plugin-interface.md) - The contract between blitz and a plugin
- [Push Core](/docs/push.md) - The engine behind outputs that clients connect to, and how to add a protocol
- [Traffic Between Machines](/docs/traffic.md) - How the generators show the same connections between the simulated machines
- [Terminology](/docs/terminology.md) - The words blitz uses for its internal components: Generator, Output, Producer, Effector, and the rest
- [Metrics Documentation](/docs/metrics.md) - Comprehensive guide to monitoring and metrics exposed by blitz
- [Shell Completion](/docs/shell-completion.md) - Guide to installing and using shell autocompletion for bash, zsh, fish, and PowerShell
- [Development Guide](/docs/development.md) - Guidelines for contributing to the project
- [Contributing Guidelines](/docs/CONTRIBUTING.md) - How to contribute to the project

## Components

Blitz consists of generators that create telemetry data and outputs that send data to destinations. [Plugins](#plugins) add what is not built in.

### Generators

- **[nop](https://github.com/observiq/blitz/blob/main/docs/generator/nop.md)** - No operation generator for testing infrastructure without generating data
- **[apache-common](https://github.com/observiq/blitz/blob/main/docs/generator/apache-common.md)** - Generates Apache Common Log Format (CLF) entries
- **[apache-combined](https://github.com/observiq/blitz/blob/main/docs/generator/apache-combined.md)** - Generates Apache Combined Log Format entries with referer and user-agent
- **[apache-error](https://github.com/observiq/blitz/blob/main/docs/generator/apache-error.md)** - Generates Apache Error Log Format entries for server diagnostics
- **[filegen](https://github.com/observiq/blitz/blob/main/docs/generator/filegen.md)** - Emits lines from your own files or the built-in data library, either picked at random or replayed once in order
- **[json](https://github.com/observiq/blitz/blob/main/docs/generator/json.md)** - Generates structured JSON logs
- **[kubernetes](https://github.com/observiq/blitz/blob/main/docs/generator/kubernetes.md)** - Generates Kubernetes container log format entries in CRI-O format with various application log types
- **[nginx](https://github.com/observiq/blitz/blob/main/docs/generator/nginx.md)** - Generates NGINX Combined Log Format entries matching NGINX's default log format
- **[palo-alto](https://github.com/observiq/blitz/blob/main/docs/generator/palo-alto.md)** - Generates realistic Palo Alto firewall syslog entries
- **[postgres](https://github.com/observiq/blitz/blob/main/docs/generator/postgres.md)** - Generates PostgreSQL log format entries including query logs, connections, and database events
- **[winevt](https://github.com/observiq/blitz/blob/main/docs/generator/winevt.md)** - Deprecated: generates Windows Event logs in unparsed XML format. Use `wel` instead
- **[wel](https://github.com/observiq/blitz/blob/main/docs/generator/wel.md)** - Generates Windows Event Log entries across Security, System, Application, Sysmon, PowerShell, and other channels
- **[okta](https://github.com/observiq/blitz/blob/main/docs/generator/okta.md)** - Generates Okta System Log events in JSON format
- **[hostmetrics](https://github.com/observiq/blitz/blob/main/docs/generator/hostmetrics.md)** - Generates host metrics that mimic the OpenTelemetry Host Metrics receiver
- **[hardware](https://github.com/observiq/blitz/blob/main/docs/generator/hardware.md)** - Generates the hardware health of a server, storage array, network device or other appliance: power supplies, fans, temperatures, disks and more
- **[traces](https://github.com/observiq/blitz/blob/main/docs/generator/traces.md)** - Generates distributed traces with an HTTP server root span and 1 to 4 child spans (database, cache, processing, downstream HTTP, validation)
- **[fix](https://github.com/observiq/blitz/blob/main/docs/generator/fix.md)** - Generates FIX (Financial Information eXchange) protocol messages for trading telemetry pipelines
- **[flow](https://github.com/observiq/blitz/blob/main/docs/generator/flow.md)** - Generates network flow records, exported by the `flow` output (UDP wire formats) or `otlp-grpc` (as OTLP logs)
- **[f5](https://github.com/observiq/blitz/blob/main/docs/generator/f5.md)** - Generates a weighted mix of syslog log lines across the F5 product portfolio

### Outputs

- **[nop](https://github.com/observiq/blitz/blob/main/docs/output/nop.md)** - No operation output for testing infrastructure without sending data
- **[file](https://github.com/observiq/blitz/blob/main/docs/output/file.md)** - Writes telemetry to files with automatic rotation and compression
- **[otlp-grpc](https://github.com/observiq/blitz/blob/main/docs/output/otlp-grpc.md)** - Sends telemetry via OpenTelemetry Protocol (OTLP) over gRPC
- **[stdout](https://github.com/observiq/blitz/blob/main/docs/output/stdout.md)** - Writes telemetry to standard output for debugging and testing
- **[syslog](https://github.com/observiq/blitz/blob/main/docs/output/syslog.md)** - Formats and sends logs via syslog (RFC 3164 or 5424) over UDP, DTLS, TCP, or TLS
- **[tcp](https://github.com/observiq/blitz/blob/main/docs/output/tcp.md)** - Sends telemetry over TCP connections with optional TLS encryption
- **[udp](https://github.com/observiq/blitz/blob/main/docs/output/udp.md)** - Sends telemetry over UDP connections
- **[hec](https://github.com/observiq/blitz/blob/main/docs/output/hec.md)** - Sends logs to Splunk over the HTTP Event Collector, with batching, TLS, and indexer acknowledgement
- **[flow](https://github.com/observiq/blitz/blob/main/docs/output/flow.md)** - Exports flow records over UDP in NetFlow, sFlow, or IPFIX wire formats
- **[prometheus-remote-write](https://github.com/observiq/blitz/blob/main/docs/output/prometheus-remote-write.md)** - Pushes metrics to a Prometheus remote-write endpoint (1.0 or 2.0)
- **[prometheus-scrape](https://github.com/observiq/blitz/blob/main/docs/output/prometheus-scrape.md)** - Serves metrics on an HTTP `/metrics` endpoint for a Prometheus scraper
- **[sse](https://github.com/observiq/blitz/blob/main/docs/output/sse.md)** - Serves logs as Server-Sent Events to every HTTP client that connects

### Plugins

A plugin is a program of its own that blitz starts and calls. It can make telemetry, deliver it, translate it, run something such as a server, or change the machines and names that blitz simulates. It works next to the generators and outputs above, and needs no change to blitz.

[Running Plugins](/docs/plugins.md) shows how to use one, and [Writing Plugins](/docs/PLUGIN_AUTHORING.md) how to write one. There are SDKs for [Go](/sdk/go/README.md), [Python](/sdk/python/README.md), and [Lua](/sdk/lua/README.md).

## Installation

Blitz supports the following platforms:
- **Operating Systems**: Linux, macOS (Darwin), Windows, FreeBSD
- **CPU Architectures**: amd64 (x86_64), arm64

If your platform is not listed above, please [open an issue](https://github.com/observiq/blitz/issues)
and we'll do our best to add support for it.

### CLI

Download the binary for your platform from the [latest release](https://github.com/observiq/blitz/releases/latest):

Extract the archive and run the binary directly in a terminal:

```bash
tar -xzf blitz_*_linux_amd64.tar.gz
```

Run with default NOP configuration:

```bash
./blitz
```

Run with JSON generator and TCP output:

```bash
./blitz \
  --generator-type json \
  --generator-json-workers 2 \
  --generator-json-rate 500ms \
  --output-type tcp \
  --output-tcp-host logs.example.com \
  --output-tcp-port 9090 \
  --output-tcp-workers 3 \
  --logging-level info
```

### Linux Systemd Service

Download the appropriate package for your Linux distribution from the [latest release](https://github.com/observiq/blitz/releases/latest):

- **Debian/Ubuntu**: `blitz_amd64.deb` or `blitz_arm64.deb`
- **Red Hat/CentOS/Fedora**: `blitz_amd64.rpm` or `blitz_arm64.rpm`

Install the package with your package manager:

**Debian**

```bash
sudo apt-get install -f ./blitz_amd64.deb
```

**RHEL**

```bash
sudo dnf install ./blitz_amd64.rpm
```

Edit the configuration file:

```bash
sudo vi /etc/blitz/config.yaml
```

Example minimal configuration for JSON generator and TCP output:

```yaml
generator:
  type: json
  json:
    workers: 2
    rate: 500ms
output:
  type: tcp
  tcp:
    host: logs.example.com
    port: 9090
    workers: 3
logging:
  level: info
```

Enable and start the service

```bash
sudo systemctl enable blitz
sudo systemctl start blitz
sudo systemctl status blitz
```

View service logs:

```bash
sudo journalctl -u blitz -f
```

### Container

Pull the Docker image from GitHub Container Registry and run it with environment variables for configuration:

Run with default NOP configuration:

```bash
docker run --rm ghcr.io/observiq/blitz:latest
```

Run with JSON generator and TCP output:

```bash
docker run --rm \
  -e BLITZ_GENERATOR_TYPE=json \
  -e BLITZ_GENERATOR_JSON_WORKERS=2 \
  -e BLITZ_GENERATOR_JSON_RATE=500ms \
  -e BLITZ_OUTPUT_TYPE=tcp \
  -e BLITZ_OUTPUT_TCP_HOST=logs.example.com \
  -e BLITZ_OUTPUT_TCP_PORT=9090 \
  -e BLITZ_OUTPUT_TCP_WORKERS=3 \
  -e BLITZ_LOGGING_LEVEL=info \
  ghcr.io/observiq/blitz:latest
```

For detailed configuration options, see the [Configuration Guide](/docs/configuration.md).

## Community

The Blitz is an open source project. If you'd like to contribute, take a look at our [contribution guidelines](/docs/CONTRIBUTING.md) and [developer guide](/docs/development.md). We look forward to building with you.

## Similar Tools

- [flog](https://github.com/mingrammer/flog) - A fake log generator for common log formats

# Host Metrics Generator

**Class:** Producer (embed-eligible; see [docs/embed.md](../embed.md))

The Host Metrics generator produces synthetic host-level metric data that mimics the OpenTelemetry Host Metrics receiver. It generates metrics for CPU, memory, disk, network, filesystem, load, paging, processes, and single processes.

## Telemetry Type

This generator produces **metrics** (not logs). It must be paired with an output that supports metrics, such as `otlp-grpc` or `stdout`.

## Scrapers

The generator includes 9 scrapers, each producing metrics for a specific subsystem. All but `process` are on by default:

| Scraper      | Metrics Produced                                           |
|-------------|-----------------------------------------------------------|
| `cpu`        | `system.cpu.time`, `system.cpu.utilization`               |
| `memory`     | `system.memory.usage`, `system.memory.utilization`        |
| `disk`       | `system.disk.io`, `system.disk.operations`, `system.disk.operation_time`, `system.disk.io_time` |
| `network`    | `system.network.io`, `system.network.packets`, `system.network.errors`, `system.network.dropped` |
| `filesystem` | `system.filesystem.usage`, `system.filesystem.utilization` |
| `load`       | `system.cpu.load_average.1m`, `system.cpu.load_average.5m`, `system.cpu.load_average.15m` |
| `paging`     | `system.paging.usage`, `system.paging.utilization`, `system.paging.operations`, `system.paging.faults` |
| `processes`  | `system.processes.count`                                   |
| `process`    | `process.cpu.time`, `process.disk.io`, `process.memory.usage`, `process.memory.virtual`, `process.threads`, `process.open_file_descriptors`, for every process |

With [traffic](../traffic.md) on, the `network` scraper reports the counters of the
simulated host's own interface: the connections it has with other machines, and a
background. They start at zero when Blitz is launched, and only go up until the host
reboots. It also reports
`system.network.connections` by `state`, with the names that the collector's receiver
uses on that operating system.

With or without traffic, the descriptions and units of the `network` scraper are those
of the receiver in version 0.167.0 of the collector.

## Processes

The `process` scraper reports on every process of the simulated machine, as the collector's `process` scraper does. It is off unless `scrapers` names it, because a machine has dozens of processes and each adds up to nine points to every scrape. One scrape still takes one `generator.count` permit.

```yaml
generators:
  - type: postgres
    machine: db
    postgres: {workers: 4, rate: 100ms}
  - type: hostmetrics
    machine: db
    hostmetrics: {scrapers: [cpu, memory, processes, process]}
```

**What runs.** The table holds the operating system's own daemons, the machine's services and applications, and the programs behind the generators [placed on the machine](../environment.md). A program that is listed several times runs once. PostgreSQL has its backends, nginx its workers. Names, paths, command lines, owners and control groups are those of the real programs on that release. An attribute is left out when it is not documented, or when the operating system does not let the collector read it. Installed desktop programs are not running programs, since nobody is logged in.

**Uptime.** The machine boots when Blitz is launched, and all its programs start in the seconds after that. So `system.cpu.time` and the counters of the processes begin near zero, with that time as their start.

**What it uses.** Processor time, disk traffic, memory and descriptors follow the rate of the generators on the machine, whatever the scrape interval. Everything else holds a steady level. The load of `json`, `traces` and `fix` goes to the Java, Node.js or .NET runtime of a machine that has one, or to IIS on a Windows Server without one, and that of every generator also to the collector that would read its telemetry (Linux and Windows). A program that talks to another one in the environment has connections open to it, and a database a backend or thread for each, up to its default limit. The sizes are made up. They are meant to be plausible, not measured.

**One story per scrape.** With `process` on, the `cpu`, `memory` and `processes` scrapers of the same generator report the machine that the processes run on: its processors and memory, the time and memory that the processes used, and their number. Without it they draw random values, as before. The other scrapers always do, apart from `network` with traffic.

**With the [hardware](hardware.md#the-load) generator.** When one describes the same machine, `system.cpu.utilization` follows the load that its power draw shows, with or without `process`. With `process`, the CPU time and disk traffic of the processes and all that is derived from them follow too. All other values are as they are without the `hardware` generator.

**Resource attributes.** Each process has a resource of its own: the host's attributes and `process.pid`, `process.parent_pid`, `process.executable.name`, `process.executable.path`, `process.command`, `process.command_line`, `process.owner` and, on Linux releases with one control group hierarchy, `process.cgroup`. `process.command` is what the collector makes of the command line: the first argument on Linux, the same with its quotes on Windows, and the whole line on macOS, FreeBSD and AIX. There, `process.executable.path` is the first word of that line, such as `nginx:` for a worker. The start time of a point is that of its process.

**Off by default in the collector.** The collector's scraper sends `process.threads`, `process.open_file_descriptors` and the attribute `process.cgroup` only when its configuration enables them. Blitz sends them wherever the operating system has them.

**Operating systems.** `linux`, `openstack-kvm`, `xen-dom0`, `nutanix-ahv`, `windows`, `macos`, `freebsd` and `aix`. The collector's scraper does not start on `esxi`, `solaris` and `openbsd`, so naming `process` for one of them is an error. As in the collector, there is no `process.disk.io` on macOS, no `process.open_file_descriptors` on FreeBSD, and no `wait` state on Windows.

**Outputs.** Only the resource tells two processes of a host apart. The `stdout` output has it. The `otlp-grpc` output does not send the resource of metrics yet, and the Prometheus outputs label a series only with its host, as the collector does by default, so there the processes of a host cannot be told apart. `prometheus-scrape` also logs an error for every collision and exposes one of the processes.

## Configuration

| YAML Path                          | Flag Name                          | Environment Variable                    | Default   | Description                                                          |
|------------------------------------|------------------------------------|-----------------------------------------|-----------|----------------------------------------------------------------------|
| `generator.type`                   | `--generator-type`                 | `BLITZ_GENERATOR_TYPE`                  | `nop`     | Generator type. Set to `hostmetrics` to use this generator.          |
| `generator.hostmetrics.rate`       | `--generator-hostmetrics-rate`     | `BLITZ_GENERATOR_HOSTMETRICS_RATE`      | `1s`      | Scrape interval for host metrics.                                    |
| `generator.hostmetrics.os`         | `--generator-hostmetrics-os`       | `BLITZ_GENERATOR_HOSTMETRICS_OS`        | `linux`   | Simulated operating system. One of: `linux`, `windows`, `macos`, `esxi`, `xen-dom0`, `nutanix-ahv`, `openstack-kvm`, `aix`, `solaris`, `freebsd`, `openbsd` (aliases `darwin`, `vmware`, `vmware-esxi`, `xen`, `ahv`, `kvm`). `os.type` is the semantic-convention value: `darwin` for macOS, `linux` for the hypervisor-host Linux flavors, and `esxi`, which has no semantic-convention value, as is. |
| `generator.hostmetrics.hostname`   | `--generator-hostmetrics-hostname` | `BLITZ_GENERATOR_HOSTMETRICS_HOSTNAME`  | `""` | Simulated hostname. Empty uses the simulated host's hostname (see [environment.md](../environment.md)), or a generated name with no environment host. A set value replaces only the host's name. |
| `generator.hostmetrics.scrapers`   | `--generator-hostmetrics-scrapers` | `BLITZ_GENERATOR_HOSTMETRICS_SCRAPERS`  | (all but `process`) | Scrapers to enable. If empty, all scrapers but `process` are enabled. |
| `generator.hostmetrics.seed`       | `--generator-hostmetrics-seed`     | `BLITZ_GENERATOR_HOSTMETRICS_SEED`      | `-1`      | RNG seed for scrape values. Negative randomizes; `0`+ is deterministic. |

**Seed contract** (see [datagen](../datagen.md#seed-value-contract)): a negative seed randomizes each run, `0` or any positive value is a deterministic seed (`0` is a real seed, not "unset"), and an omitted seed defaults to `-1` (random). Host identity is not governed by this seed: the CLI and embedded loader always build the simulated environment, which picks the host from `environment.seed_config` (random unless set). The seed shapes the hostname only when the generator is constructed directly in Go with no `Identity`. A randomized run logs its resolved seed (the `seed` field of the start log line), so rerunning with that value reproduces it. When a `generators:` entry's `os` lists several systems (`linux,windows`; the singular `generator:` form takes one OS), each expanded host gets its own deterministic seed derived from the entry's seed, so the hosts never emit identical values. A random seed resolves once for the whole entry, so the seed the first host logs reproduces every host.

`generator.hostmetrics.workers` has been removed. One simulated host runs one worker, so use `rate` for more
frequent writes and add `generators:` entries for more hosts. A configured value is ignored with a warning, and is
expected to fail config validation as of v0.25.0.

## Example Configuration

```yaml
generator:
  type: hostmetrics
  hostmetrics:
    rate: 1s
    os: linux
    scrapers:
      - cpu
      - memory
      - disk
output:
  type: otlp-grpc
  otlp-grpc:
    host: localhost
    port: 4317
```

## Example CLI Usage

```bash
blitz --generator-type hostmetrics --output-type stdout --generator-hostmetrics-rate 1s
```

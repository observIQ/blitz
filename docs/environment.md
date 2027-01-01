# Simulated Identity Environment

Blitz can generate telemetry that describes a coherent, simulated fleet of hosts
rather than the single machine the process runs on. A `datagen.Environment` is a
cross-referenced graph of identities — a domain, networks, users, groups,
systems, appliances, and other machines — built deterministically from seeds.
When an environment is configured, every generator resolves a simulated host
from it and stamps that host's identity onto each emitted record.

This page covers the user-facing surface: how to configure the environment, how
generators are mapped to simulated hosts, and which resource attributes get
projected. For the low-level identity model (the identity hierarchy, seed
contract, hostname pools, appliance taxonomy), see
[datagen.md](datagen.md). For the protobuf form that carries an environment to
another process, see [environment-schema.md](environment-schema.md).

## Configuration

The environment is configured under the top-level `environment:` key. The whole
block is optional — an omitted `environment` yields a randomized default
environment, so records still carry a coherent simulated host without any
configuration.

```yaml
environment:
  # AD/DNS domain for the fleet. Default: blitz.local
  domain_name: corp.example.com

  # Per-identity-type determinism. Each field is optional. 0 or a positive value
  # is a deterministic seed. A type without one uses shared, and without shared it
  # is random per run. Changing one seed changes only that slice of the output.
  seed_config:
    shared: 42          # seed for every type that has none of its own
    systems: 100        # host identities (OS, hostname, interfaces, specs)
    users: 101
    groups: 102
    services: 103
    applications: 104
    networks: 105
    domains: 106
    storage_systems: 107
    network_systems: 108
    machine_types: 109  # the five machine types below network_systems in counts
    time: 110           # NTP servers and every machine's clock
    physical_locations: 111 # the rack or other place every machine is in
    security: 112       # accounts, credentials, certificates and access rights
    relationships: 113  # what depends on, talks to, replicates to and backs up to what
    change_events: 114  # what changes during the run, and when
    hardware: 115       # one power supply or two, and which feed one is on

  # Deploys, patches, incidents and other changes during the run. Off by default.
  change_events:
    enabled: false
    duration: 10m       # all of them happen in this time from the start (default 10m)
    period: 720h        # the time they would take in a real fleet (default 30 days)

  # How many of each identity type to generate. A zero (omitted) count uses the
  # datagen default shown below.
  counts:
    systems: 20         # machines (default 20)
    users: 50           # default 50, at most 98990
    groups: 10          # default 10, and three groups of computers
    networks: 4         # subnets (default 4, at most 57860)
    storage_systems: 2  # storage arrays (default 2)
    network_systems: 4  # network devices (default 4)
    object_stores: 1    # object storage clusters (default 1)
    backup_appliances: 1 # default 1
    hci_nodes: 3        # hyperconverged nodes (default 3, the smallest cluster)
    mainframes: 1       # default 1
    edge_gateways: 2    # edge and IoT gateways (default 2)
    domain_admins: 0    # exact Domain Admins membership; 0 = user-count-scaled default
```

Counts must not be negative, `networks` must not be above 57860, and `hci_nodes` must not be 1 or 2, since a cluster
has at least 3 nodes. The config is rejected at load time otherwise.

Only the [hardware](generator/hardware.md) generator describes an object store,
backup appliance, hyperconverged node, mainframe or edge gateway so far.

Every `seed_config` key can also be set by a CLI flag or an environment
variable, such as `--environment-seed-config-shared` or
`BLITZ_ENVIRONMENT_SEED_CONFIG_SHARED`. See
[Environment Seed Configuration](configuration.md#environment-seed-configuration).

Several instances can share one environment. See
[Coordinating Several Instances](coordination.md).

## How generators map to hosts

Each generator resolves exactly one host from the environment, keyed by the
generator's component name (`hostmetrics`, `traces`, `apache`, `nginx`, `wel`,
…). The mapping is deterministic — the same component always resolves to the
same host for a given environment — so a component attributes every record it
emits to one consistent machine, and distinct components spread across the
fleet. Several entries of one type in a `generators:` list take successive
hosts (entry 0, entry 1, ...), so two `hostmetrics` entries describe two
machines while the environment has enough eligible ones. To put several
generators on one host, see
[Placing generators on one machine](#placing-generators-on-one-machine).

### Host-limited generators

A generator is only ever handed a host that could emit its telemetry: the right
OS and the right role. Selection stays deterministic per environment seed: the
component name picks among the eligible hosts only.

| Generator      | Eligible hosts                  | Why                                             |
|----------------|---------------------------------|-------------------------------------------------|
| `wel`          | Windows; role per `role` (unset: DC, server, or workstation) | Windows Event Log exists only on Windows; the event pool follows the host's role |
| `kubernetes`   | Linux servers                   | CRI-O container logs come from Linux nodes      |
| `hostmetrics`  | the configured `os` (unset: linux), any role | it emits that OS's metric set       |
| `postgres`     | servers running PostgreSQL      | the logs come from that server's database       |
| `nginx`        | servers running nginx           | the logs come from that server's nginx          |
| `apache-common`, `apache-combined`, `apache-error` | servers running Apache HTTP Server | the logs come from that server's Apache |
| `json`, `fix`, `traces` | servers that run applications, any OS | server software never runs on a router, workstation, or DC, or on a server whose OS runs no applications |
| `okta`, `filegen` | any                          | the source is not host-bound                    |
| `palo-alto`    | a Palo Alto device from `network_systems` | it describes a firewall, not a host (see below) |
| `f5`           | an F5 device from `network_systems`, plus a Linux server running nginx when an NGINX product is enabled | BIG-IP modules describe the load balancer; NGINX runs on a server |
| `hardware`     | any host, or any other machine of the configured `kind` | every one has hardware |
| `flow`         | a routing device from `network_systems`, of `exporterVendor` when set | flows come from the device that forwards the traffic |

Entries of the same generator type get their own hosts, even when their
requirements differ (`wel` with any role and `wel` `role: dc`). When the random
fleet has fewer eligible hosts than the entries need (no domain controller for a `wel`
`role: dc` entry, one macOS host for two `hostmetrics` `os: macos` entries),
the environment adds the rest, deterministically per seed and after the drawn
hosts, so the drawn fleet is unchanged and every entry describes a real
environment host of its own. Every host's hostname is unique within the fleet.

The environment counts the entries of all types whose hosts could be the same
one. It can therefore add a host although a drawn one would do, most often in a
small fleet. `okta`, `filegen` and `hardware` entries accept any host and add none,
unless they have a [`machine`](#placing-generators-on-one-machine). When there are more
such entries of one type than hosts, some share a host.

A generator tied to an application works the same way: when too few hosts run
PostgreSQL, the environment adds a server with PostgreSQL installed. Generators
tied to no application pass over that server. Adding a `postgres` entry to a
config therefore does not move its `json` or `hostmetrics` entries while the
drawn fleet has enough hosts for all entries, as the default 20 usually are. In a
smaller fleet, the new entry can also make the environment add an ordinary host,
and the other entries can then get a different one.

> **Changed output.** Earlier versions put `postgres`, `nginx`, the `apache-*`
> generators, and the NGINX products of `f5` on any server that runs
> applications, whether or not it ran theirs. A seeded config with one of these
> can resolve them to a different host than before, so their `host.*`, `os.*`,
> and `deployment.environment.name` attributes shift once. Other generators
> keep their hosts.

### Placing generators on one machine

Set the same `machine` on several `generators:` entries to run them on one
simulated host. This config describes a server that runs a database, an app
beside it, and that server's own metrics:

```yaml
generators:
  - type: postgres
    machine: shop-db
  - type: json
    machine: shop-db
  - type: hostmetrics
    machine: shop-db
  - type: nginx       # no machine: the environment picks a host
```

`machine` is a label that groups entries, not a hostname. The environment picks
a host that meets every member's requirement, or adds one, and all members
carry its identity. Each label is a machine of its own. Entries without
`machine` still get hosts apart from the placed entries of their type, as
described above. The key is YAML only and has no flag or environment variable.
It is also accepted under `generator:`, where there is nothing to group.

In a [coordinated simulation](coordination.md#the-shared-environment), only the
instance that provides the environment can add a host for a placement.

A placement no machine can satisfy is rejected when the config loads, naming
the entries in conflict and the reason:

```
machine "m1" cannot run both generators[0] (wel) and generators[1] (postgres): no windows server runs PostgreSQL
```

These are rejected too:

- `machine` on a generator that describes no host: `palo-alto`, `flow`, `nop`,
  `winevt`, `hardware` of another `kind` than `system`, and `f5` with no NGINX
  product enabled. On an `f5` entry with one, `machine` places the NGINX server; the
  BIG-IP device is still its own.
- `machine` together with the entry's own host name (`hostmetrics` and `traces`
  `hostname`, `wel` `computer`), since it would split the machine's identity.

### Appliance generators

A generator that describes a network appliance (`palo-alto`, `f5`, and
`flow`'s exporter) takes a device from the environment's `network_systems` instead of a
host. `flow` takes any routing (L3) device, or only `exporterVendor`'s when
that is set, and its records name the device's management address as the
exporter. Every device has a
hostname in the form `<vendor>-<role>-NN` (`pa-fw-01`, `f5-lb-01`,
`cisco-sw-02`), unique within the fleet, and an FQDN in the environment's
domain (`pa-fw-01.blitz.local`) that a device's syslog header carries.
Entries of the same generator type get their own devices, even when `flow`
entries with no `exporterVendor` are mixed with entries pinned to a vendor.
Entries of different types can describe the same device, such as a `palo-alto`
entry and a `flow` entry pinned to `palo-alto`, since one device emits
several kinds of telemetry. When the random fleet holds fewer devices than the
entries need, the environment appends the rest, deterministically per seed and
without moving any drawn device, so every entry describes a real device. The
same seeds and configuration always attach every entry to the same device.
PAN-OS devices run an 11.0.x release,
matching the PAN-OS 11.0 log format the `palo-alto` generator emits.
The device's hostname is the generator's one name; its resource also carries
`device.manufacturer`, `device.model.name`, `os.name`/`os.version` (the
appliance OS, such as PAN-OS), and its management interface as `host.ip` and
`host.mac`.

A generator resolves one hostname at construction and uses it everywhere: in
`host.name` and in any hostname it writes inside the message (for example the
`wel` `<Computer>` element or the `json` `host` field), so they never disagree.

The hostname is resolved in this order:

1. An explicit hostname setting (`wel` `computer`, `hostmetrics` and `traces`
   `hostname`). It replaces only the resolved host's name; the host's OS, arch,
   tier and other identity attributes stay.
2. The environment host's hostname.
3. With no environment, the generator's own fallback (`BLITZ-WEL` for `wel`, a
   generated name for `hostmetrics` and `traces`), or the running process's
   `os.Hostname()` (or `blitz` if that fails) for generators with no hostname
   setting.

The hostname settings default to empty, so the environment host is used unless
you set one.

`wel` also follows the host's domain membership, as real Windows does. A
domain-joined host writes its FQDN in `<Computer>` (`DC01.contoso.local`) and
its NetBIOS domain as the account domain (`CONTOSO`), while payload fields keep
the short name. A workgroup host writes its bare name and `WORKGROUP`. A set
`domain` wins over the host's domain.

> Finer per-worker granularity — one distinct host per worker within a single
> generator — is a planned opt-in. Today the granularity is one host per
> generator component.

## Clocks

Every machine in the environment has its own clock, and each is slightly wrong,
as in a real fleet. The clocks form an NTP hierarchy:

| Machine | Synchronizes to | Stratum | Usual error |
|---------|-----------------|---------|-------------|
| `ntp-01`, `ntp-02` | a reference clock | 1 | microseconds |
| `ntp-03`, `ntp-04` | `ntp-01` or `ntp-02` | 2 | under 1 ms, up to 2 ms |
| The first domain controller (the PDC emulator) | `ntp-01` or `ntp-02` | 2 | about 1 ms, up to 10 ms |
| Other domain controllers | the first one | 3 | about 1 ms, up to 20 ms |
| Windows servers and workstations | a domain controller, or `ntp-03` or `ntp-04` when there is none | 3 or 4 | 5 ms, up to about 180 ms |
| Every other host, and hyperconverged nodes | `ntp-03` or `ntp-04` | 3 | under 1 ms, up to 4 ms |
| Appliances and mainframes | `ntp-03` or `ntp-04` | 3 | under 1 ms, up to 10 ms |

The four `ntp` servers are part of the environment, but no generator describes
them.

A machine synchronizes once per poll interval. That is 64 to 1,024 seconds for
most machines, and 17 minutes to 9 hours for Windows servers and workstations.
Each synchronization leaves a small error, part constant and part random, on top
of its upstream's own error. The clock then drifts at its own rate until the next
one: up to 1 ppm for a host that runs NTP, and up to 5 ppm for Windows and
appliances. A machine corrects its error gradually, so the clock never runs
backwards. It would jump only to correct an error above its step threshold, and
generated clocks stay below theirs.

The `time` seed drives the clocks and nothing else. What a clock reads depends
only on the environment and the true time, so instances that share an environment
agree on every machine's clock at every moment.

> Generators do not follow these clocks yet. The timestamps they emit come from
> the clock of the machine Blitz runs on.

In Go, a `datagen.TimeCoordinator` reads the clocks. See
[Machine clocks](datagen.md#machine-clocks).

## Physical locations

Every machine in the environment is somewhere: at a site, and as far as it
applies in a datacenter, a room, a row, a rack and the rack units it fills. No
two machines fill the same unit, and each fills as many as the real model does.

| Machine | Where it is |
|---------|-------------|
| Servers, domain controllers, software routers and hypervisor hosts | In the server racks. Domain controllers are spread over racks, and so are software routers. |
| Workstations, which include every macOS host | At the main site, `site-01`, with no room or rack. |
| Top-of-rack switches (Arista 7050SX3 and 7280SR3, Juniper EX4300) | At the top of a server rack, one to a rack. In a small fleet, some of these racks can be without servers, even while a rack beside them has servers and no switch. |
| Access switches (Catalyst 9300) | In a wiring closet at `site-01`, outside the datacenter, up to eight to a closet. |
| Other network devices | In the network racks. The devices of a model form redundant pairs in the order of the list: the first and second, the third and fourth. The two of a pair are in different racks. |
| Storage arrays and backup appliances | In racks for each kind, apart from each other. Each is as high as its capacity needs: an array fills the units of its drive shelves too. |
| Hyperconverged nodes and object store nodes | A cluster is in three neighboring racks, evenly spread. |
| Mainframes | A frame of their own, which counts as a rack with nothing else in it. |
| Edge gateways | At a field site of their own, `field-01` and up, on a wall or a DIN rail. |

Racks are 42 units high, and the top two are kept for switches. Datacenter racks
have two power feeds, and wiring closets one. All datacenter rooms have the same
floor plan: six rows of up to twelve racks. The default environment fits in the
first two rows of one room. A larger one fills more rows, then a second room,
then a datacenter at another site. Racks that would be empty are left out.

Some things are simpler than in a real fleet:

- The environment does not say which hosts are virtual, so each is a server of
  its own, one or two rack units high.
- A mainframe is one frame, although large ones have up to four.
- The four `ntp` servers have no location.

The sites are not the Active Directory sites of the domain. A domain controller
belongs to one of each: see [Security identities](#security-identities).

The `physical_locations` seed drives the locations and nothing else. Instances
that share an environment agree on them.

> Generators do not write locations into their records yet.

In Go, a `datagen.PhysicalLayout` tells which machines are in a place, which ones
a power feed supplies, and how close two are. See
[Machine locations](datagen.md#machine-locations).

## Hardware

Every machine has the parts that it monitors itself: power supplies and their
fans, chassis fans, temperature and voltage sensors, disks, storage controllers
and their batteries, memory modules, processors and network ports. They agree with
the rest of the environment. A server has at least the memory that its operating
system sees, and a switch has a port for each of its interfaces.

In a rack with two power feeds, half of a machine's supplies are on each feed. A
single supply is on one of them. In a rack with one feed, all of them are on it. No
machine is cabled wrongly. A workstation's supply is on no feed.

The numbers come from the vendors' data sheets and hardware guides. "Not known"
means that no public source with the number was found, or that the vendor's own
data sheet contradicts itself. A data sheet counts more than a guide: Cisco's guides for
the HyperFlex nodes allow air from 5 °C. A machine whose chassis fans are not known has no fan components
for them, which does not mean that its fans are healthy or that it has none. The
air is what the vendor allows at the inlet for normal operation.

| Model                | Power supplies                   | Needed | Chassis fans | Draw in W    | Air in °C | Management controller |
|----------------------|----------------------------------|--------|--------------|--------------|-----------|-----------------------|
| PowerEdge R660       | 2 x 800 W                        | 1      | 8            | not known    | 10 to 35  | iDRAC9                |
| PowerEdge R760       | 1 or 2 x 800 W                   | 1      | 6            | not known    | 10 to 35  | iDRAC9                |
| ProLiant RL300 Gen11 | 1 or 2 x 800 W                   | 1      | 7            | not known    | 10 to 35  | iLO 6                 |
| Power S1022          | 2 x 2000 W                       | 1      | not known    | up to 2000   | 5 to 40   | eBMC                  |
| Nimble HF20          | 2 x 1200 W                       | 1      | not known    | up to 750    | 10 to 35  | not known             |
| Nimble HF40          | 2 x 1200 W                       | 1      | not known    | up to 850    | 10 to 35  | not known             |
| Nimble AF40          | 2 x 1200 W                       | 1      | not known    | up to 800    | 10 to 35  | not known             |
| Nimble AF80          | 2 x 1200 W                       | 1      | not known    | up to 1200   | 10 to 35  | not known             |
| 3PAR 8200            | 2 x 764 W, each with a fan       | 1      | none         | not known    | 5 to 40   | not known             |
| 3PAR 8440            | 2 x 764 W, each with a fan       | 1      | none         | not known    | 5 to 40   | not known             |
| 3PAR 9450            | 2                                | 1      | not known    | not known    | 5 to 35   | not known             |
| Alletra 6010         | 4 x 800 W                        | 2      | not known    | up to 1118   | 10 to 35  | not known             |
| Alletra 6030         | 4 x 1600 W                       | 2      | not known    | up to 1478   | 10 to 35  | not known             |
| Alletra MP B10000    | 2 x 1600 W                       | 1      | not known    | not known    | 5 to 35   | not known             |
| Alletra MP X10000    | 4 x 1600 W                       | 2      | not known    | 1170 to 1608 | 5 to 35   | not known             |
| StoreOnce 3660       | 2                                | 1      | not known    | 270 to 804   | 10 to 35  | iLO                   |
| StoreOnce 5260       | 2                                | 1      | not known    | 500 to 1452  | 10 to 35  | iLO                   |
| Catalyst 9300-48P    | 1 or 2 x 715 W (PWR-C1-715WAC-P) | 1      | 3            | not known    | -5 to 45  | not known             |
| Catalyst 9500-48Y4C  | 1 or 2 x 650 W, each with a fan  | 1      | 4            | up to 544    | 0 to 40   | not known             |
| Nexus 9336C-FX2      | 2 x 1100 W                       | 1      | 6            | 337 to 719   | 0 to 40   | not known             |
| Catalyst 9800-40 WLC | 1 or 2                           | 1      | not known    | up to 381    | 0 to 40   | not known             |
| DCS-7050SX3-48YC8    | 2 x 500 W                        | 1      | 2            | 124 to 301   | 0 to 40   | not known             |
| DCS-7280SR3-48YC8    | 2 x 500 W (PWR-511)              | 1      | 2            | 154 to 324   | 0 to 40   | not known             |
| EX4300-48T           | 1 or 2 x 350 W, each with a fan  | 1      | 2            | not known    | 0 to 45   | not known             |
| SRX1500              | 1 or 2 x 400 W, each with a fan  | 1      | 4            | 150 to 180   | 0 to 40   | not known             |
| MX240                | 2 x 2050 W, each with a fan      | 1      | 3            | not known    | 0 to 40   | not known             |
| BIG-IP i5800         | 1 or 2 x 650 W                   | 1      | not known    | 265 to 330   | 0 to 40   | not known             |
| PA-3220              | 2 x 650 W                        | 1      | 3            | 195 to 240   | 0 to 50   | not known             |
| FortiGate 100F       | 2                                | 1      | 2            | 26.5 to 29.5 | 0 to 40   | not known             |
| Slicestor 2212A      | 2 x 750 W                        | 1      | not known    | up to 320    | 10 to 35  | BMC                   |
| HX220C-M5SX          | 1 or 2 x 770 W                   | 1      | 7            | not known    | 10 to 35  | CIMC                  |
| HX240C-M5SX          | 1 or 2 x 1050 W                  | 1      | 6            | not known    | 10 to 35  | CIMC                  |
| HXAF240C-M5SX        | 1 or 2 x 1050 W                  | 1      | 6            | not known    | 10 to 35  | CIMC                  |
| DXi4800              | 2                                | 1      | not known    | up to 457    | 10 to 35  | not known             |
| DXi9000              | 2 x 1500 W                       | 1      | not known    | up to 635    | 10 to 35  | iDRAC                 |
| DXi T10-60           | 2                                | 1      | not known    | up to 613    | 10 to 35  | not known             |
| DXi T10-120          | 2                                | 1      | not known    | up to 670    | 10 to 35  | not known             |
| DXi T10-240          | 2                                | 1      | not known    | up to 680    | 10 to 35  | not known             |
| DXi T10-480          | 2                                | 1      | not known    | up to 690    | 10 to 35  | not known             |
| z15 T01              | 4, each with a fan               | 2      | 5            | not known    | 5 to 40   | Support Element       |
| z16 A01              | 4, each with a fan               | 2      | 5            | not known    | 5 to 40   | Support Element       |
| z16 A02              | 4 x 2000 W, each with a fan      | 2      | 5            | not known    | 5 to 40   | Support Element       |
| IR1101-K9            | none                             | 0      | none         | 6.6 to 12    | -40 to 60 | not known             |

These are assumptions, because no vendor publishes them:

- One in five machines of a model that is sold with one supply or two has one.
- An Alletra 6010 or 6030 runs on two of its four supplies.
- A StoreOnce has two supplies.
- An enclosure of an Alletra MP X10000 with one controller draws half as much as one with
  two. HPE publishes only the latter, 780 to 1072 W, and an array here has one of each.
- A Power S1022 draws at most 2000 W, so that one supply is enough. IBM measures up to
  2240 W.
- A machine whose highest draw is not published takes 75% of what the supplies that
  it needs deliver. That is every PowerEdge and ProLiant, every HyperFlex, the 3PAR 8200
  and 8440, the Alletra MP B10000, the Catalyst 9300, the EX4300, the MX240 and the z16
  A02. A machine with neither number has no draw.
- An idle machine draws the lower number of the table. For some models that is what the
  vendor calls typical, such as the PA-3220, the BIG-IP i5800 and the Arista switches,
  since the draw without load is not published.
- A machine without a lower number takes a third of its highest draw when it is idle.
  The two StoreOnce models, whose idle draw is published, take about that much.
- The feeds deliver 230 V.
- A server has one processor up to 32 cores and two above. An Arm server is a ProLiant
  RL300, which has one socket, so it always has one. Every server has two mirrored
  disks. In a PowerEdge they are behind a PERC H755 with a battery.
- A server has 16 GB memory modules and a workstation 8 GB ones. Their number is the
  smallest power of two that holds the memory, so 40 GB in a server take four.
- A HyperFlex node has two processors with 6 memory modules each, or 12 when 6 would have
  to be larger than 64 GB. Cisco also sells 768 GB as 24 modules of 32 GB.
- Each node of an object store has one disk controller and, besides its data drives, two
  disks for the operating system, whose size is not known.
- A workstation has one supply, one processor and one disk. Nothing is known about its
  draw and its fans, and its only sensor is the one for the temperature of the processor.
- Every processor has a temperature sensor. Every machine except a workstation also has
  one at the inlet and one in the chassis, and a voltage sensor at the input of each
  supply.

The four supplies of an Alletra MP X10000 are in two enclosures. Each supply of a 3PAR
8200 or 8440 also has a battery. The numbers of a mainframe are those of one processor
drawer.

Some things are simpler than in a real machine. The environment has one management
interface for a whole object store, so its nodes have no network ports. An array has the
drives for data of all its shelves, but not those for the system, metadata or cache. Its
supplies, fans, draw and sensors are those of the main enclosure only. The draw of a
StoreOnce is the one that HPE gives for its base configuration, which for a 5260 is with
the first shelf. The supplies and fans of cards and of all but one drawer of a
mainframe are left out too. So are the drives of a DXi4800 or DXi9000 and the processors
and memory of storage arrays, network devices and mainframes, whose number or size is
not published, and the processors and memory of object stores, backup appliances and
edge gateways.

The PowerEdge, ProLiant, Power, StoreOnce, HyperFlex, Slicestor, DXi9000 and
mainframe models have a management controller, which watches the hardware while the
operating system is down.

The [hardware](generator/hardware.md) generator reports on all of this as metrics.
The `hardware` seed drives how many supplies a machine has and which feed a single
one is on. See [Machine hardware](datagen.md#machine-hardware) for the Go API.

## Security identities

The environment knows which accounts, credentials, certificates and access rights
its users, machines and software have. Each belongs to something that exists: a
service account is used by software that runs on its machines, a certificate names
a real host, and a role's members are users.

| Identity | What the environment holds |
|----------|----------------------------|
| Organizational units | Every OU that the distinguished names of users, groups and machines mention. |
| Domain controllers | Every host with that role. When none was drawn, the first Windows server takes the role. The first one holds all five operations master (FSMO) roles and runs the domain's certificate authority, which no other controller has. It is also the PDC emulator that the other clocks follow. Controllers at the main site are in the first Active Directory site, and those elsewhere in the last. |
| Computer accounts | One for each host, with a security identifier (SID) and service principal names (SPNs). The name is the hostname in capitals, cut to 15 characters as Windows does. |
| Groups of computers | `Domain Computers` lists every host but the domain controllers, `Domain Controllers` lists those, and `Cert Publishers` lists the host that runs the certificate authority. They come on top of `counts.groups`. `Domain Users` also has the service accounts that are domain users. |
| Service accounts | See the next table. |
| Credentials | When each password or access key was set, and when a password is due to be replaced. Access keys and the password of `krbtgt` have no such date. User passwords last 42 days, the default of a Windows domain. Computers and managed accounts change theirs every 30 days. |
| Certificates | One for HTTPS on each host with the application IIS, nginx or Apache and on each object store, and one for Kerberos on each domain controller. The last one also names the domain. All come from the domain's authority and are valid for a year around the time the environment was built, so about one in twelve expires in the next 30 days. |
| Object store roles and vaults | Which users hold the administrative roles of an IBM Cloud Object Storage system, and which accounts can read or write each vault, which is a bucket. |

| Service account | Kind | Used by |
|-----------------|------|---------|
| `krbtgt` | Domain user, disabled | The Kerberos service of every domain controller |
| `svc-iis-<tier>$` | Group managed service account (gMSA) | IIS, on all its hosts in the tier |
| `svc-sp-<tier>` | Domain user | SharePoint, on all its hosts in the tier |
| `NT SERVICE\MSSQLSERVER` | Virtual account of the host | SQL Server |
| `postgres`, `mysql`, `redis`, `www-data` and others | Local account of the host | The database, web server or daemon that runs as it |
| `svc-node-<tier>`, `svc-java-<tier>` | Account on an object store | Programs on the tier's hosts with Node.js or a Java runtime |

Some hosts have only the service of a web server (`nginx`, `httpd` or `W3SVC`), without
its application. Nothing in the environment uses that web server, so it has no certificate,
and no account in the domain.

**There are no secrets.** The environment describes a password or key but has no
value for it, and it holds no private keys. An access key ID is a random string
that no system accepts, and it does not have the form of an AWS one.

The object stores are the only systems in the environment with access management
of their own, so there are no identities of a cloud provider. A fleet without a
Windows server has no domain controller. It then has no `krbtgt` account, and nothing
in it runs the certificate authority.

The `security` seed drives what is random here: times, serial numbers, and which
users hold a role or look after an account. Instances that share an environment
agree on all of it.

> Generators do not use these identities yet.

In Go, see [Security identities](datagen.md#security-identities).

## Relationships

The environment knows how its machines relate. A relationship leads from one
machine, or software on it, to another:

| Type | Meaning |
|------|---------|
| `depends_on` | The first needs the second to work. |
| `talks_to` | The first, as the client, opens connections to the second. |
| `replicates_to` | The second keeps a copy of the first's data. |
| `backs_up_to` | The second stores the backups of the first. |

Only `depends_on` passes a failure on. Each one is about a requirement, such as
the database of a program. A requirement can have several targets, and says how
many of them have to work. When too few do, the machine or program with the
requirement is either `down`, and what depends on it loses it too, or `degraded`,
and still serves the others.

| Who | Needs | Enough | Otherwise |
|-----|-------|--------|-----------|
| Every host except domain controllers | A domain controller, for DNS and sign-in | One of two | Degraded |
| Exchange | A domain controller | One of two | Down |
| IIS, .NET and SharePoint | SQL Server | The primary or its standby | Down |
| Node.js | PostgreSQL or MySQL | The primary or its standby | Down |
| Java | PostgreSQL, MySQL or Oracle Database, or Db2 for IBM Java | The primary or its standby | Down |
| Node.js and Java | Redis | The primary or its standby | Degraded |
| nginx and Apache | A Node.js or Java program | One of up to two | Down |
| Each server pool of a load balancer | The web servers of one kind and tier | One | Degraded |
| Databases, and ESXi, Xen and OpenStack hosts | The storage array with their data | That one | Down |
| Node.js and Java programs with an object store account | The object store | That one | Degraded |
| Hosts | The switch at the top of their rack, or else a core switch. For workstations, an access switch. | That one, since a host has one network interface | Down |
| Appliances, mainframes and other switches | A core switch | One of two | Down |
| Hyperconverged nodes | The other nodes of the cluster | All but the number that [the type of the cluster](environment-schema.md#types-of-hyperconverged-clusters) can lose | Down, or degraded with vSAN |
| Edge gateways | A VPN gateway | One of two | Down |

Programs and their databases are in the same tier. A program uses a database on
its own host if there is one that is not a standby, and all SharePoint hosts of a tier
share theirs. A standby has the same product, tier, processor architecture and operating
system as its primary, and its data is on another array if there is one. Oracle Database
and Db2 have no standby. HPE 3PAR arrays also replicate in pairs. Domain controllers,
production servers and all database servers back up to a backup appliance or an HPE
StoreOnce, over SMB from Windows and NFS from the others. ESXi, Xen, AHV and OpenStack
hosts have no backup.

How many nodes a hyperconverged cluster can lose is what its vendor documents for a cluster
of that type and size with the default settings. The clusters that Blitz generates run
HyperFlex. One of three or four nodes goes on without one of them, and a larger one without
two. If it loses more, it shuts down. A vSAN cluster that loses more has some objects that
nobody can reach, but its hosts go on, so they are degraded.

A relationship that takes a conversation has its protocol and port, which is the
one the product uses by default or in its documentation. When two programs of a
machine have the same one, the second listens on another: Apache on 8443 beside
nginx, and Java on 8081 beside Node.js.

A fleet without a database, a domain controller or a switch has no relationship
that would need one. Some things are not covered:

- **Power.** [Physical locations](#physical-locations) tell which feeds supply a
  rack, and [hardware](#hardware) which one each power supply is on. A machine
  stops when too few of its supplies have power.
- **The four `ntp` servers.** They are not machines of the fleet, so no
  relationship leads to them.
- **The certificate authority.** Windows hosts talk to it, but nothing stops when
  it does.
- **What runs in a mainframe or a virtual machine**, and routing between network
  devices.
- **Ports between hyperconverged nodes**, so those nodes have no conversations
  with each other.
- **Which side connects when SQL Server replicates**, so that replication has no
  conversation.

The `relationships` seed decides who uses what where there is a choice. A machine
added to the fleet changes only the choices that now fall on it, with two exceptions.
When the primary of a database moves to a new array, its standby can move too. When a
new load balancer or web server changes which pools a load balancer has, workstations
can move to another one.
Instances that share an environment agree on all relationships.

> Only the `process` scraper of the [hostmetrics](generator/hostmetrics.md#processes)
> generator uses the relationships so far.

In Go, a `datagen.RelationshipGraph` answers who relates to whom and what a
failure affects. See [Machine relationships](datagen.md#machine-relationships).

## Change events

With `environment.change_events.enabled: true`, the environment changes while Blitz
runs. The telemetry of a machine is different from the time of the change on, so you
can test whether a dashboard, an alert or an analysis finds what happened.

```yaml
environment:
  seed_config: {shared: 42}
  change_events: {enabled: true, duration: 30m}
```

| Kind | What happens | What changes in the telemetry |
|------|--------------|-------------------------------|
| `deploy` | A new release of the user's own program, which runs in IIS, .NET, Node.js or Java. About once a week for each. | Nothing from the program while it restarts. Then a new `service.version`, and twice the latency until its caches are warm. |
| `config_change` | A new configuration of a program, a web server, PostgreSQL or a network device. | It sends 0.4, 2 or 3 times as many records, for good. |
| `patch` | A later release of the operating system. About once a month for each system. | Nothing from the whole machine while it reboots. Then a new `os.version` or `os.build_id`, and `os.description`. |
| `upgrade` | A later release of an installed product. About half of the products get one. | Nothing from the product while it restarts. Then a new `service.version`, or `process.runtime.version` for a language runtime. |
| `scale_in`, `scale_out` | A server leaves a load balancer's pool, and comes back. | Nothing from its web server in between. The others in the pool send more, as much as it is missing. |
| `incident` | A production machine or program is slow and failing for a while. One in three starts with a crash. | 20% to 50% more errors, and 3 to 8 times the latency. |
| `credential_rotation` | The password of a domain account that software runs as gets replaced on the day it is [due](#security-identities). | 30% more errors of that software for a short time, until every machine has the new one. No generator shows them yet: only SharePoint runs as such an account, and none speaks for it. |
| `certificate_renewal` | A web server gets a new certificate on the day the old one expires. | Nothing from it while it restarts. |

Which generators show errors and latency, and where, is in
[Machine State](architecture.md#machine-state). The others show the gaps, the rates
and the attributes. The `process` scraper of `hostmetrics` also shows a restart by
its new process IDs and start times, and a reboot by counters that begin again. The
`hardware` generator goes on during a reboot when the machine has a management
controller.
Of the runtimes on their host, `json`, `traces` and `fix` follow the one that is
installed first, or IIS on a server without one. What happens to another one
beside it, such as a deploy, shows in the `process` scraper only, and more errors of
it nowhere.

**What to compare with.** Blitz logs the whole plan at the start: one
`change event` line for each, with its time, kind, machine, software, versions and
effect. For a `scale_in` that includes the `peers`, which are the others in the pool,
and the `peer_rate`, by which they send more.

**Versions.** While the events are on, records of a program or product carry
`service.name` and `service.version` from the start, so there is a version before
the first change too. A `service.name` that a generator sets itself stays. The
names follow the OpenTelemetry semantic conventions. A product only ever gets a
version that its vendor has released. IIS, Db2, IBM Java and Oracle Database, and
Fedora Linux, get none, because this list has no later release for them.
`service.version` of a deploy belongs to a made-up program such as `order-service`.

> The `otlp-grpc` output does not send the generators' resource attributes yet, so
> the versions do not show there. Gaps, rates, errors and latency do.

**Time.** A fleet changes over weeks, and a run takes minutes. So `duration` stands
for `period`: with the defaults, 10 minutes stand for 30 days, and a certificate
that expires in 15 days gets renewed after 5 minutes. Set both to the same value for
real time. Only the time between events shrinks in this way. An outage lasts as long
as a real one, from seconds to minutes, but at most 1/40 of `duration`: 15 seconds
in 10 minutes. It takes at least 3 seconds, or a quarter of `duration` if that is
less, so that a generator at its default rate misses a record. With a longer
interval, choose a longer `duration`. Only a server that has left a pool is away for
longer, 5% to 15% of `duration` in a run that has room for it. Errors and latency last up to a tenth of
`duration`, and at least 6 seconds in a run that has room for it. After `duration`
nothing new happens.

A change that comes back does so at most 8 times, however long `period` is, spread over
all of it. In a year, a program gets at most 8 releases, not 52. It can be fewer, since
a release waits until the one before it is everywhere, and a system gets no patch after
the last one that Blitz knows.

Blitz sets the times when it builds the environment. An embedding program that starts
its modules much later misses the first events.

**Order.** A change reaches development and test first, then staging, then
production, and a quarter of a tier at a time. Standbys go before their primaries.
A machine has one outage at a time, and the two of a pair are never down
together, nor more than half of the servers that can replace each other. What does
not fit in `duration` any more does not happen, so a short run has fewer changes.

**Repeating a run.** The `change_events` seed decides what happens, and when,
counted from the start. Turning the events on changes nothing else about the
environment. [Instances that share an environment](coordination.md) agree on all of
them.

Some things do not happen:

- Computers and group managed service accounts replace their own passwords, and
  machines renew their own certificates, domain controllers too. Nothing notices, so
  there is no event.
- An object store takes a new certificate without a restart, so that is no event
  either.
- Access keys have no date on which they are due, and people's passwords are on no
  machine.
- An event does not spread to the machines that depend on its target. Only `traces`
  fail when the database or cache of their program is down.
- `json`, `traces` and `fix` speak for a program in a runtime. On a host without one
  they follow only what happens to the whole machine.

`generator.count` still delivers the full count, because a record that a machine
could not send does not count.

## Projected resource attributes

With an environment configured, every record's `Metadata.Resource` carries the
resolved host's identity, following OpenTelemetry semantic conventions:

| Attribute                     | Source                                                     |
|-------------------------------|------------------------------------------------------------|
| `host.name`                   | the system's hostname                                      |
| `host.id`                     | OS-appropriate machine id (machine-id / GUID / UUID)       |
| `host.arch`                   | CPU architecture (semconv `host.arch` value)               |
| `os.type`                     | semconv value — macOS is reported as `darwin`              |
| `os.name`                     | e.g. `Ubuntu`, `Microsoft Windows Server 2022`, `macOS`; a domain controller always runs Windows Server |
| `os.version`                  | e.g. `22.04.5`, `10.0.20348.2762`, `14.6.1`                |
| `os.build_id`                 | kernel release / Windows build number / macOS build        |
| `os.description`              | e.g. `Ubuntu 22.04.5 LTS`                                   |
| `host.ip`                     | `[]string` of the host's interface IPv4 + IPv6 addresses   |
| `host.mac`                    | `[]string` of the host's interface MAC addresses           |
| `deployment.environment.name` | deployment tier — `production` / `staging` / `test` / `development` |
| `telemetry.source`            | the generating module (`apache`, `nginx`, …)               |

Empty identity fields are omitted rather than emitted blank. Per-generator
constants (`apache.format`, `wel.channel`, `json.type`, …) are layered on top of
this set — see [embed.md](embed.md#resource-attributes).

`host.image.*` (VM/OS image provenance) is a reserved framework hook. It is not
emitted today; a future cloud-identity source will populate it.

## OS → hostname convention

Hostnames are drawn from mythology pools, chosen by OS and role so a hostname
hints at what the machine is:

| Pool     | Mythology | Convention                        |
|----------|-----------|-----------------------------------|
| Norse    | Norse     | Linux servers                     |
| Roman    | Roman     | Windows servers and workstations  |
| Greek    | Greek     | Domain Controllers                |
| Egyptian | Egyptian  | Network appliances / routers      |
| Celtic   | Celtic    | macOS / developer workstations    |

Windows and Domain Controller hostnames render in the uppercase NetBIOS style;
Linux and macOS hosts use the lowercase style.

## Determinism

Given the same `seed_config` (and a fixed time anchor for time-dependent fields
like certificate validity windows), the generated environment is reproducible
run to run. Omit the seeds for a fresh randomized fleet each run; pin them for
reproducible fixtures, demos, and snapshot tests. This holds only
[within the same Blitz version](datagen.md#seed-value-contract).

# Simulated Identity Environment

Blitz can generate telemetry that describes a coherent, simulated fleet of hosts
rather than the single machine the process runs on. A `datagen.Environment` is a
cross-referenced graph of identities — networks, users, systems, appliances,
other machines and, on request, a domain with its groups — built deterministically from seeds.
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
  # DNS name of the domain that the machines are in. Without one of the settings
  # below under "Domain", there is no domain.
  domain_name: corp.example.com
  # Software of the domain controllers: windows or samba. Default: windows
  domain_type: windows

  # Operating systems of the machines. Blitz decides without it. See "Choosing the
  # operating systems" below.
  os_mix:
    - {os: rhel, version: "9", percent: 70}
    - {os: windows_server, version: "2022", percent: 30}

  # Per-identity-type determinism. Each field is optional; an omitted field
  # randomizes that identity type, while an explicit value — including 0 — is a
  # deterministic seed. Changing one seed only re-randomizes that slice of the
  # output.
  seed_config:
    shared: 42          # base seed mixed into every type unless that type is set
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
    failures: 116       # what breaks during the run, and when
    traffic: 117        # the connections between the machines

  # Deploys, patches, incidents and other changes during the run. Off by default.
  change_events:
    enabled: false
    duration: 10m       # all of them happen in this time from the start (default 10m)
    period: 720h        # the time they would take in a real fleet (default 30 days)

  # Machines, programs, networks and power that fail during the run. Off by default.
  failures:
    enabled: false
    count: 4            # without what fails in turn (default 4)

  # Let the generators show the traffic between the machines. Off by default.
  traffic:
    enabled: false

  # How many of each identity type to generate. A zero (omitted) count uses the
  # datagen default shown below.
  counts:
    systems: 20         # machines (default 20)
    users: 50           # default 50, at most 98990
    groups: 10          # default 10, and three groups of computers; needs a domain
    networks: 4         # subnets (default 4, at most 57860); full ones get more, see Addresses
    storage_systems: 2  # storage arrays (default 2)
    network_systems: 4  # network devices (default 4)
    object_stores: 1    # object storage clusters (default 1)
    backup_appliances: 1 # default 1
    hci_nodes: 3        # hyperconverged nodes (default 3, the smallest cluster)
    mainframes: 1       # default 1
    edge_gateways: 2    # edge and IoT gateways (default 2)
    domain_admins: 0    # exact Domain Admins membership, which asks for a domain; 0 = user-count-scaled default
```

### Operating system releases

Machines run the newest real release of their operating system, and differ in their patch
level. All Linux machines of an environment run one distribution, which the seed chooses.
[Operating System Releases](os-releases.md) has the rules and lists the releases. To have
other systems, or decide how many machines run each, list them in
[`os_mix`](#choosing-the-operating-systems).

### Choosing the operating systems

`os_mix` lists the systems of the machines, and the percentage that runs each one:

```yaml
environment:
  counts:
    systems: 20
  os_mix:
    - {os: rhel, version: "9", percent: 70}
    - {os: windows_server, version: "2022", percent: 30}
```

This gives 14 machines with Red Hat Enterprise Linux 9 and 6 with Windows Server 2022.
Everything else about them stays random, such as names, hardware, roles and patch levels.
Only listed systems are there. The list can have several versions of a system and several
Linux distributions.

| Key | Meaning |
|-----|---------|
| `os` | The name in brackets above each table of the [releases](os-releases.md#releases), such as `ubuntu`, `centos` or `windows_client` |
| `version` | A release from that table, such as `"9.6"`. A major version, such as `"9"`, is its newest minor release. Without one, it is the newest release, by the [same rule](os-releases.md#how-a-machine-gets-its-release) as without `os_mix`. Put it in quotes, since YAML reads `9.10` as the number 9.1. A version with a decimal point and no quotes is an error |
| `percent` | The share of `counts.systems`. All of them add up to 100. Leave it out everywhere to split the machines evenly |

- **The numbers are exact.** Each system gets the whole part of its share. Machines that
  are left go to the largest fractions, and of equal ones to the first in the list.
- **What Blitz needs counts too.** A domain controller, the hosts that the generators
  describe and those of each [partition](coordination.md#partitions) are among these
  machines. Without `os_mix`, they can come on top of `counts.systems`. With it, there are
  never more machines, so a small environment can have too few for its generators.
- **Appliances are not affected**: storage, network devices, hyperconverged nodes and the
  other machine types.
- **An `openstack-kvm` host** is one of the listed Linux machines.
- **Roles follow the system.** `windows_client` and `macos` are workstations, and all
  others are servers. Some Linux machines are routers, and in a [domain](#domain), some
  are domain controllers.
- **Programs follow the release.** Ubuntu 22.04 has PostgreSQL 14, and CentOS Linux 8 has
  PostgreSQL 10. [Programs](programs.md) says where the versions come from.
- **CentOS Linux 8** is there only when it is listed. Its support ended in 2021, so every
  machine has its last kernel.
- **[Plugins](plugins.md#changing-the-simulated-environment) are not bound to the list.**
  Machines that a plugin adds come on top of `counts.systems`, and those that replace the
  built-in ones can run any system. The list still has to have what the generators need,
  even when a plugin brings such a machine.

`os_mix` is a list, so it has no flag or environment variable. Blitz does not start when:

- the percentages do not add up to 100, one is 0 or less, or only some entries have one,
- a system or version is unknown, or two entries come to the same release,
- a system would get no machine, such as 1% of 20,
- a generator needs a system that is not listed, or more machines than there are,
- a Windows domain has no `windows_server` in the list, or a
  [Samba domain](#samba-domains) no Linux release that can be its controller,
- the list is empty, or an entry has an unknown key.

### Limits and flags

Counts must not be negative, and `hci_nodes` must not be 1 or 2, since a cluster has at least 3 nodes. The config
is rejected at load time otherwise.

Only the [hardware](generator/hardware.md) generator describes an object store,
backup appliance, hyperconverged node, mainframe or edge gateway so far.

Every `seed_config` key can also be set by a CLI flag or an environment
variable, such as `--environment-seed-config-shared` or
`BLITZ_ENVIRONMENT_SEED_CONFIG_SHARED`. See
[Environment Seed Configuration](configuration.md#environment-seed-configuration).
When a random seed gives an environment that cannot exist, Blitz tries another one. With a
`shared` seed that you set, it stops. See
[Seeds that give an impossible environment](datagen.md#seeds-that-give-an-impossible-environment).

Several instances can share one environment, or divide its machines among them.
See [Coordinating Several Instances](coordination.md).

## Domain

The environment has a domain only when the configuration asks for one. Any of these
does:

| Setting | Why |
|---------|-----|
| `environment.domain_name` | It names the domain. |
| `environment.domain_type` | It says what the domain controllers run. |
| `environment.counts.domain_admins` above 0 | Its members are in a group of the domain. |
| A `wel` generator with `role: dc` | It describes a domain controller. |
| A [plugin](plugins.md#changing-the-simulated-environment) that replaces the domain | The domain is what it brings. |

Other settings do not: `counts.groups` and `seed_config.domains` have an effect only
in an environment with a domain, and `domain` of the `wel` generator only changes what
that generator writes.

**With a domain**, every machine is a member, and there is at least one domain
controller. When none was drawn, the first Windows server takes the role, and keeps
its hardware, address and host ID. A fleet without a Windows server gets one more
machine, on top of `counts.systems`. With [`os_mix`](#choosing-the-operating-systems), the
controller is always one of `counts.systems`. The name is `domain_name`, or `blitz.local`.
What the controllers run is up to `domain_type`: `windows`, which is the default, or
`samba` for [Samba on Linux](#samba-domains).

**Without a domain**, Windows machines are in a workgroup, and nothing in the
environment comes from a directory:

- There are no domain controllers, no groups and no organizational units. A machine
  that was drawn as a domain controller is a standalone Windows server.
- Users have a name, an email address and a department, but no SID, no user principal
  name (UPN) and no distinguished name.
- No account belongs to a domain. IIS runs as its virtual account,
  `IIS APPPOOL\DefaultAppPool`, and no host runs Exchange or SharePoint, which
  need a domain.
- There is no certificate authority, so the environment has no certificates.
- No machine depends on a domain controller or opens a connection to one.
- The names of machines still end in `blitz.local`, since a DNS name needs no domain.

The other machines keep their names, hardware and addresses either way. A shared environment
follows the settings and generators of the instance that
[provides it](coordination.md#the-shared-environment).

### Samba domains

With `domain_type: samba`, the domain controllers are Linux machines that run Samba as
an Active Directory domain controller. The other machines are the same as in a Windows
domain, and Windows and Linux machines can both be members.

A controller runs one of these [releases](os-releases.md), with the Samba version that
belongs to it:

| Release | Samba | Service |
|---------|-------|---------|
| Debian 11 | 4.13 | `samba-ad-dc` |
| Debian 12 | 4.17 | `samba-ad-dc` |
| Debian 13 | 4.22 | `samba-ad-dc` |
| Ubuntu 22.04 | 4.15 | `samba-ad-dc` |
| Ubuntu 26.04 | 4.23 | `samba-ad-dc` |
| Red Hat Enterprise Linux 9.4 | 4.19 | `samba` |
| Red Hat Enterprise Linux, Rocky Linux and AlmaLinux 9.9 | 4.24 | `samba` |
| Red Hat Enterprise Linux, Rocky Linux and AlmaLinux 10.3 | 4.24 | `samba` |
| Fedora 45 | 4.25 | `samba` |

The Samba packages of Red Hat Enterprise Linux, Rocky Linux and AlmaLinux leave out the
domain controller. A controller there stands for one whose administrators rebuilt the
source package with that role. The values come from Rocky Linux. Samba calls a build with
MIT Kerberos experimental. These three and Fedora have one.

The controllers run the [distribution](os-releases.md#how-a-machine-gets-its-release) of
all Linux machines. The newest release of each one is in the table. When no controller
was drawn, the first Linux server takes the role. With
[`os_mix`](#choosing-the-operating-systems), they run the listed releases that are in the
table.

These things differ from a Windows domain:

- One service has everything that is a service of its own on Windows: DNS, Kerberos,
  LDAP, SMB and replication. chrony serves the time. Every controller follows
  `ntp-03` or `ntp-04`, and Windows machines follow a controller.
- The functional level is 2008 R2.
- There is no certificate authority, so web servers and object stores have no
  certificate. Each controller makes its own at its first start. It is valid for 700
  days, and nobody looks after it. Up to Samba 4.22, it names the host in capitals and has
  no subject alternative name.
- IIS runs as a domain user, `svc-iis-<tier>`. Samba has group managed service accounts
  only since version 4.21, and we have not tested one with a Windows host.
- No host runs Exchange, which Microsoft supports only with controllers that run
  Windows. SharePoint can be there: we found nothing that Microsoft has published on
  SharePoint with Samba, for or against.
- A controller has no Windows event log. A `wel` generator with `role: dc` is an error,
  and one without a role describes a member.
- The `hostmetrics` generator reports the processes of Samba. Their number, names,
  sizes and use of the processor are those of a real controller of that release without
  clients. On Red Hat Enterprise Linux 9.4, they have no `process.disk.io` and no
  `process.open_file_descriptors`, since those were not measured.
- On Ubuntu 26.04, a controller has no `sshd` process, because systemd starts it for a
  connection.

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
| `wel`          | Windows; role per `role` (unset: DC if there is one, server, or workstation) | Windows Event Log exists only on Windows; the event pool follows the host's role |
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
environment host of its own. With [`os_mix`](#choosing-the-operating-systems), such hosts
take the place of drawn ones. Every host's hostname is unique within the fleet.

A generator tied to an application works the same way: when no host (or not
one for every entry) runs PostgreSQL, the environment adds a server with
PostgreSQL installed. Added application hosts follow every other host, and
generators tied to no application pass over them, so adding a `postgres` entry
to a config does not move its `json` or `hostmetrics` entries.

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
described above. The key belongs to a list entry, so like the rest of the
entry it has no flag or environment variable.

In a [coordinated simulation](coordination.md#the-shared-environment), only the
instance that provides the environment can add a host for a placement. With
[partitions](coordination.md#partitions), every host comes from the instance's own.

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
the short name. A host in no domain writes its bare name, `WORKGROUP` as the domain
of its own account, and its name as the domain of its users, who are local. A set
`domain` wins over the host's domain.

> Finer per-worker granularity — one distinct host per worker within a single
> generator — is a planned opt-in. Today the granularity is one host per
> generator component.

## Addresses

No two machines share an IPv4, IPv6 or MAC address, whatever their kind. An IPv4
address is always in the subnet that the machine is in, and never the subnet's
network, broadcast or gateway address. Every host also has an IPv6 address in the
IPv6 range of the same subnet, never one that is
[reserved](https://www.iana.org/assignments/ipv6-interface-ids).

| Subnet | IPv4 range | IPv6 range | Machines in it |
|--------|------------|------------|----------------|
| `Server-VLAN` | `10.10.1.0/24` | `fd00:10:10:1::/64` | Servers and domain controllers |
| `Workstation-LAN` | `10.10.10.0/24` | `fd00:10:10:10::/64` | Workstations, which include every macOS host |
| `DMZ` | `10.10.20.0/24` | `fd00:10:10:20::/64` | None |
| `Management` | `10.10.99.0/24` | `fd00:10:10:99::/64` | Software routers, and the management interfaces of all appliances |

With `counts.networks` above 4, there are more subnets, from `10.30.0.0/24` on, but
no machine is in them. With less than 4, machines whose subnet is missing are in
the others.

A subnet has room for 253 machines. When it is full, the environment adds another
one of its kind, on top of `counts.networks`: `Server-VLAN-02` and so on, in the
same zone and with a VLAN of its own. VLAN numbers are from 2 to 4094, and repeat
when there are more subnets than numbers. Added subnets start at `10.11.0.0/24`
and `fd00:10:11:0::/64`. A fleet of 5,000 systems has about 4,000 servers and domain
controllers in 16 server subnets, 750 workstations in 3, and the rest in 2 management
subnets.

A machine draws its IPv4 address from the seed. When another machine already has it, the
machine gets the next free one from a place that follows from its MAC address. The
machines of the fleet choose first, and then the ones added for generators or for
[partitions](coordination.md#partitions). So those never change the address of a
machine that was there before. Blitz exits with an error when it runs out of
subnets, which takes a fleet of more than a million machines.

> **Changed output.** In earlier versions, machines could share an address. With
> the same seed, the first of them keeps it. The others, and any that had the
> gateway's, now have another, and so another `host.ip`. In a fleet of 20 systems
> that is about one machine, and in one of 1,000 more than half. The same goes for
> shared MAC addresses, which are mostly those of network device ports that no
> record shows.
>
> The IPv6 address of every host changes once. It was random, and is now in the
> range of the host's subnet. Its lower 64 bits stay. Nothing else about a machine
> changes.

Some things are simpler than in a real network. The lower half of an IPv6 address is
random for every operating system, also for those that derive it from the MAC address
by default. Appliances have no IPv6 address. The `ntp` servers have no address. The
environment has no address that machines share on purpose, such as that of a
cluster. Subnets do not follow from [physical locations](#physical-locations), so
one can span sites. Generators make up the addresses of outside parties, such as
the clients in a firewall log or a flow record. A private one can by chance be that
of a machine.

## Clocks

Every machine in the environment has its own clock, and each is slightly wrong,
as in a real fleet. The clocks form an NTP hierarchy:

| Machine | Synchronizes to | Stratum | Usual error |
|---------|-----------------|---------|-------------|
| `ntp-01`, `ntp-02` | a reference clock | 1 | microseconds |
| `ntp-03`, `ntp-04` | `ntp-01` or `ntp-02` | 2 | under 1 ms, up to 2 ms |
| The first Windows domain controller (the PDC emulator) | `ntp-01` or `ntp-02` | 2 | about 1 ms, up to 10 ms |
| Other Windows domain controllers | the first one | 3 | about 1 ms, up to 20 ms |
| Windows servers and workstations | a domain controller, or `ntp-03` or `ntp-04` without a domain | 3 or 4 | 5 ms, up to about 180 ms |
| Every other host, Samba domain controllers, and hyperconverged nodes | `ntp-03` or `ntp-04` | 3 | under 1 ms, up to 4 ms |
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
| Top-of-rack switches (Arista 7050SX3 and 7280SR3, Juniper EX4300) | At the top of a server rack, one to a rack. When there are more switches than racks with servers, the rest are in racks that have no servers yet. |
| Access switches (Catalyst 9300) | In a wiring closet at `site-01`, outside the datacenter, up to eight to a closet. |
| Other network devices | In the network racks. Two of the same model, usually a redundant pair, are in different racks. |
| Storage arrays and backup appliances | In racks for each kind, apart from each other. A backup appliance is as high as its capacity needs. |
| Hyperconverged nodes and object store nodes | A cluster is in three neighboring racks, evenly spread. One from a plugin that does not fit there also fills others. |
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
- An array has one drive shelf, whatever its capacity.
- A mainframe is one frame, although large ones have up to four.
- The four `ntp` servers have no location.

When [several instances divide the environment](coordination.md#partitions), the
machines added for one of them are at the site of its own datacenter,
workstations and wiring closets included. A full datacenter gets another room for
them.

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

The counts come from the vendors' data sheets and hardware guides. "Not known"
means that no public source with the number was found. Such a machine has no fan
components, which does not mean that its fans are healthy or that it has none.

| Model | Power supplies | Needed | Chassis fans |
|-------|----------------|--------|--------------|
| PowerEdge R660 | 2 x 800 W | 1 | 8 |
| PowerEdge R760 | 1 or 2 x 800 W | 1 | 6 |
| ProLiant RL300 Gen11 | 1 or 2 x 800 W | 1 | 7 |
| Power S1022 | 2 x 2000 W | 1 | not known |
| Nimble HF20, HF40, AF40, AF80 | 2 x 1200 W | 1 | not known |
| 3PAR 8200, 8440 | 2 x 764 W, each with a fan and a battery | 1 | none besides |
| 3PAR 9450 | 2 | 1 | not known |
| Alletra 6010 / 6030 | 4 x 800 W / 1600 W | 2 (assumed) | not known |
| Alletra MP B10000 | 2 x 1600 W | 1 | not known |
| Alletra MP X10000 | 4 x 1600 W, in two enclosures | 2 | not known |
| StoreOnce 3660, 5260 | 2 (assumed) | 1 | not known |
| Catalyst 9300-48P | 1 or 2 x 715 W | 1 | 3 |
| Catalyst 9500-48Y4C | 1 or 2 x 650 W, each with a fan | 1 | 4 |
| Catalyst 9800-40 | 1 or 2 | 1 | not known |
| Nexus 9336C-FX2 | 2 x 1100 W | 1 | 6, in 3 trays |
| Arista 7050SX3-48YC8, 7280SR3-48YC8 | 2 x 500 W | 1 | 2 |
| EX4300-48T | 1 or 2 x 350 W, each with a fan | 1 | 2 |
| SRX1500 | 1 or 2 x 400 W, each with a fan | 1 | 4 |
| MX240 | 2 x 2050 W, each with a fan | 1 | 3 |
| BIG-IP i5800 | 1 or 2 x 650 W | 1 | not known |
| PA-3220 | 2 x 650 W | 1 | 3 |
| FortiGate 100F | 2 | 1 | 2 |
| Slicestor 2212A, each node | 2 x 750 W | 1 | not known |
| HyperFlex HX220C M5 | 1 or 2 | 1 | 7 |
| HyperFlex HX240C, HXAF240C M5 | 1 or 2 x 1050 W | 1 | 6 |
| DXi4800, DXi T10 | 2 | 1 | not known |
| DXi9000 | 2 x 1500 W | 1 | not known |
| z15 T01, z16 A01, one processor drawer | 4, each with a fan | 2 | 5 |
| z16 A02, one processor drawer | 4 x 2000 W, each with a fan | 2 | 5 |
| IR1101 | none, runs on direct current | | not known |

These are assumptions, because no vendor publishes them:

- One in five machines of a model that is sold with one supply or two has one.
- An Alletra 6010 or 6030 runs on two of its four supplies.
- A machine whose highest draw is not published takes 75% of what the supplies that
  it needs deliver. That is every PowerEdge and ProLiant, the HyperFlex HX240C and
  HXAF240C, the 3PAR 8200 and 8440, the Alletra MP B10000, the Catalyst 9300, the
  EX4300, the MX240 and the z16 A02. A machine with neither number has no draw.
- A machine without a published idle or typical draw takes a third of its highest
  when it is idle. Two StoreOnce models with published numbers do.
- The feeds deliver 230 V.
- A server has one processor up to 32 cores and two above. An Arm server is a ProLiant
  RL300, which has one socket, so it always has one. Every server has two mirrored
  disks. In a PowerEdge they are behind a PERC H755 with a battery.
- A server has 16 GB memory modules and a workstation 8 GB ones. Their number is the
  smallest power of two that holds the memory, so 40 GB in a server take four.
- A workstation has one supply, one processor and one disk. Nothing is known about its
  draw and its fans, and its only sensor is the one for the temperature of the processor.
- Every processor has a temperature sensor. Every machine except a workstation also has
  one at the inlet and one in the chassis, and a voltage sensor at the input of each
  supply.

Some things are simpler than in a real machine. The supplies and fans of drive
shelves, of cards and of all but one drawer of a mainframe are left out. So are the
drives of a DXi4800 or DXi9000 and the processors and memory of storage arrays,
network devices and mainframes, whose number or size is not published, and the
processors and memory of object stores, backup appliances and edge gateways.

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

This section describes an environment with a [domain](#domain). Without one, only the
accounts of a host, those on an object store with their access keys, and the roles and
vaults of the object stores are there. A [Samba domain](#samba-domains) has other
certificates and another account for IIS.

| Identity | What the environment holds |
|----------|----------------------------|
| Organizational units | Every OU that the distinguished names of users, groups and machines mention. |
| Domain controllers | Every host with that role. The first one holds all five operations master (FSMO) roles and runs the domain's certificate authority. It is also the PDC emulator that the other clocks follow. Controllers at the main site are in the first Active Directory site, and those elsewhere in the last. |
| Computer accounts | One for each host, with a security identifier (SID) and service principal names (SPNs). The name is the hostname in capitals, cut to 15 characters as Windows does. |
| Groups of computers | `Domain Computers` lists every host but the domain controllers, `Domain Controllers` lists those, and `Cert Publishers` lists the host that runs the certificate authority. They come on top of `counts.groups`. |
| Service accounts | See the next table. |
| Credentials | When each password or access key was set, and when a password is due to be replaced. Access keys and the password of `krbtgt` have no such date. User passwords last 42 days, the default of a Windows domain. Computers and managed accounts change theirs every 30 days. |
| Certificates | One for HTTPS on each IIS, nginx and Apache host and on each object store, and one for Kerberos on each domain controller. All come from the domain's authority and are valid for a year around the time the environment was built, so about one in twelve expires in the next 30 days. |
| Object store roles and vaults | Which users hold the administrative roles of an IBM Cloud Object Storage system, and which accounts can read or write each vault, which is a bucket. |

| Service account | Kind | Used by |
|-----------------|------|---------|
| `krbtgt` | Domain user, disabled | The Kerberos service of every domain controller |
| `svc-iis-<tier>$` | Group managed service account (gMSA) | IIS, on all its hosts in the tier |
| `svc-iis-<tier>` | Domain user | IIS, in a Samba domain |
| `IIS APPPOOL\DefaultAppPool` | Virtual account of the host | IIS, without a domain |
| `svc-sp-<tier>` | Domain user | SharePoint, on all its hosts in the tier |
| `NT SERVICE\MSSQLSERVER` | Virtual account of the host | SQL Server |
| `postgres`, `mysql`, `www-data` or `nginx`, and others | Local account of the host | The database, web server or daemon that runs as it |
| `svc-node-<tier>`, `svc-java-<tier>` | Account on an object store | Programs on the tier's hosts with Node.js or a Java runtime |

**There are no secrets.** The environment describes a password or key but has no
value for it, and it holds no private keys. An access key ID is a random string
that no system accepts, and it does not have the form of an AWS one.

The object stores are the only systems in the environment with access management
of their own, so there are no identities of a cloud provider.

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
| Every host except domain controllers, in a [domain](#domain) | A domain controller, for DNS and sign-in | One of two | Degraded |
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
its own host if there is one, and all SharePoint hosts of a tier share theirs. A
standby has the same product, tier, processor architecture and operating system
as its primary, and its data is on another array if there is one. HPE 3PAR arrays
also replicate in pairs. Domain controllers, production servers and all database
servers back up to a backup appliance or an HPE StoreOnce, over SMB from Windows
and NFS from the others.

How many nodes a hyperconverged cluster can lose is what its vendor documents for a cluster
of that type and size with the default settings. The clusters that Blitz generates run
HyperFlex. One of three or four nodes goes on without one of them, and a larger one without
two. If it loses more, it shuts down. A vSAN cluster that loses more has some objects that
nobody can reach, but its hosts go on, so they are degraded. A cluster of a type that Blitz
does not know, such as one from a plugin, says itself how many it can lose, and is down
after that.

A relationship that takes a conversation has its protocol and port, which is the
one the product uses by default or in its documentation. When two programs of a
machine have the same one, the second listens on another: Apache on 8443 beside
nginx, and Java on 8081 beside Node.js.

A fleet without a database, a domain controller or a switch has no relationship
that would need one. Some things are not covered:

- **Power.** [Physical locations](#physical-locations) tell which feeds supply a
  rack, and [hardware](#hardware) which one each power supply is on. A machine
  stops when too few of its supplies have power. The [failures](#failures) go by
  that.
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
added to the fleet changes only the choices that now fall on it. Instances that
share an environment agree on all relationships.

> The `process` scraper of the [hostmetrics](generator/hostmetrics.md#processes)
> generator uses the relationships, and so do the [failures](#failures). With
> [traffic](traffic.md) on, `flow`, `nginx`, `apache-common`, `apache-combined`, `postgres`,
> `traces` and the `network` scraper of `hostmetrics` use them too.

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
| `patch` | A later release of the operating system. About once a month for each system. | Nothing from the whole machine while it reboots. Then a new `os.version` or `os.build_id`, and `os.description`. The events of `wel` have the new version of Windows too. |
| `upgrade` | A later release of an installed product. About half of the products get one. | Nothing from the product while it restarts. Then a new `service.version`, or `process.runtime.version` for a language runtime. |
| `scale_in`, `scale_out` | A server leaves a load balancer's pool, and comes back. | Nothing from its web server in between. The others in the pool send more, as much as it is missing. |
| `incident` | A production machine or program is slow and failing for a while. One in three starts with a crash. | 20% to 50% more errors, and 3 to 8 times the latency. |
| `credential_rotation` | The password of a domain account that software runs as gets replaced on the day it is [due](#security-identities). | 30% more errors for a short time, until every machine has the new one. |
| `certificate_renewal` | A web server gets a new certificate on the day the old one expires. | Nothing from it while it restarts. |

Which generators show errors and latency, and where, is in
[Machine State](architecture.md#machine-state). The others show the gaps, the rates
and the attributes. The `process` scraper of `hostmetrics` also shows a restart by
its new process IDs and start times, and a reboot by counters that begin again. The
`hardware` generator goes on during a reboot when the machine has a management
controller.

**What to compare with.** Blitz logs the whole plan at the start: one
`change event` line for each, with its time, kind, machine, software, versions and
effect.

**Versions.** While the events are on, records of a program or product carry
`service.name` and `service.version` from the start, so there is a version before
the first change too. A `service.name` that a generator sets itself stays. The
names follow the OpenTelemetry semantic conventions. A product only ever gets a
version that its vendor has released, and on Linux, one that the distribution has. IIS
and the other parts of Windows, the Visual C++ Redistributable, Db2, IBM Java, Oracle
Database and Samba get none, because Blitz knows no later release of them. A system that
already runs the newest [build](os-releases.md) of its release gets none either.
`service.version` of a deploy belongs to a made-up program such as `order-service`.

> The versions are resource attributes, so they show only in the
> [outputs that send those](embed.md#resource-attributes), such as `otlp-grpc`. Gaps,
> rates, errors and latency show everywhere.

**Time.** A fleet changes over weeks, and a run takes minutes. So `duration` stands
for `period`: with the defaults, 10 minutes stand for 30 days, and a certificate
that expires in 15 days gets renewed after 5 minutes. Set both to the same value for
real time. Only the time between events shrinks in this way. An outage lasts as long
as a real one, from seconds to minutes, but at most 1/40 of `duration`: 15 seconds
in 10 minutes. It takes at least 3 seconds, or a quarter of `duration` if that is
less, so that a generator at its default rate misses a record. With a longer
interval, choose a longer `duration`. Errors and latency last up to a tenth of
`duration`, and at least 6 seconds in a run that has room for it. After `duration`
nothing new happens.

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
  fail when the database of their program is down. [Failures](#failures) do spread.
- `json`, `traces` and `fix` speak for a program in a runtime. On a host without one
  they follow only what happens to the whole machine.

`generator.count` still delivers the full count, because a record that a machine
could not send does not count.

## Failures

With `environment.failures.enabled: true`, machines and programs break while Blitz
runs, and what depends on them breaks in turn. The log tells the cause of every
effect, so you can test whether an analysis finds the root cause.

```yaml
environment:
  seed_config: {shared: 42}
  change_events: {duration: 30m} # the time scale of the failures too
  failures: {enabled: true, count: 6}
```

| Class | Kind | What fails | Its own telemetry |
|-------|------|------------|-------------------|
| Hardware | `disk` | A disk, whose mirror goes on without it | 3 times the latency on a server |
| | `memory` | A memory module, whose error halts the machine | Nothing, then a reboot |
| | `processor` | A processor, which halts the machine | Nothing, then a reboot |
| | `disk_controller`, `battery` | A disk controller, or its battery | [Depends](#components-and-power) |
| | `power_supply` | A power supply | [Depends](#components-and-power) |
| | `fan` | A fan of the chassis or of a power supply | None |
| | `machine` | Hardware of a server or storage array that is no component, such as the mainboard | Nothing, then a reboot |
| Service | `crash` | A program | Nothing, then a restart |
| | `hang` | A program, whose processes stay but do nothing | Nothing, then a restart |
| | `out_of_memory` | A program that first gets slow | 4 times the latency, then nothing, then a restart |
| Network | `network_port` | A network port of any machine | [Depends](#components-and-power) |
| | `network_device` | A switch, router, firewall or load balancer | Nothing, then a reboot |
| | `partition` | The uplink of a rack, or of a datacenter when there are several | Nothing. The machines run on and reach each other. |
| Power | `power_feed` | One power feed of a rack | [Depends](#components-and-power) |
| | `rack_power` | Both feeds of a rack at once, since what is behind them is often one and the same | Nothing, then a reboot |
| | `site_power` | Everything at a site with a datacenter | Nothing, then a reboot |
| Date | `expired_certificate` | A web server or object store with a certificate that nobody renewed | A tenth of the requests. Those to an object store fail as well. Its nodes run on. |
| | `expired_credential` | Software whose account's password was not replaced when it was due | Nothing. It cannot start again. |

`count` is how many failures of the first four classes there are. The classes take
turns, so the default of 4 gives one of each, unless two of them are a
[pair](#components-and-power). That is far more than in a real fleet. Within a class, what fails more often in reality is drawn more often. The two
date kinds come on top, at most `count` of them, and only while the
[change events](#change-events) are off. When those are on, they renew the
certificates and credentials in time.

### Components and power

A component fails in the [hardware](#hardware) of one machine, and only if the
machine has it. The [`hardware`](generator/hardware.md) generator reports it, on any
kind of machine. The components of workstations do not fail, apart from their network
ports.

Whether the machine goes on depends on what is left:

| It stops when | It then |
|---------------|---------|
| too few of its power supplies work and have power | is down. Without any power, its management controller is off too. |
| none of its disk controllers or none of its disks works | is down. The two disks of a server mirror each other. |
| a memory module or processor fails | is down until the repair, even when it has others |
| none of its network ports works | is cut off, and runs on |

So one failed supply of two, or one feed of a rack with two, stops nothing but the
machines with a single supply on it. An object store goes on while one of its nodes
does.

**Pairs.** After a failure that only takes away redundancy, the next one hits the rest
of it in one case out of three, if there is a way: the feed of the other supply, the
other feed, or the other disk. The machine is down as long as both hold, and the log
names both as `causes`. By chance alone nobody would ever see that.

**Before the failure.** A disk, memory module or network port announces its failure for
a fifth of `duration`, or a day if that is less. It counts errors in that time
(`hw.errors`), and a disk or memory module is in the state `predicted_failure`.
Afterwards the component is replaced, and a new one starts.

### What fails in turn

The [relationships](#relationships) decide. Something fails in turn when too few of
the machines or programs that meet one of its requirements are left. All failures of
one moment count together, so two that are harmless alone can add up.

| Requirement that is not met | What happens |
|-----------------------------|--------------|
| `network`, `wan` | The machine is cut off. It runs on, and sends nothing. |
| `storage` | A database stops. A hypervisor host reports only errors, at 8 times the latency. |
| `database`, `backend`, and `directory` for Exchange | The program reports only errors. |
| `cache` | 3 times the latency, and no errors |
| `directory` for others | 10% more errors: open sessions go on, new sign-ins fail |
| Object storage and others that are not essential | 30% more errors |
| `cluster` | The nodes that are left stop. Those of a vSAN cluster go on, with 30% more errors. |

What is only slow or degraded does not make anything else fail.

**Redundancy.** When another machine can stand in, there is a short time of errors
until everything has turned to it, and then all is normal. That takes 30 seconds, or
less in a short run, with the same limits as an [outage](#change-events). If a standby
takes over, all requests fail for that time. If several share the work, only the share
of the one that is gone fails.

**Power.** Racks in a datacenter have two feeds. When one fails, only the machines with
a single supply on that feed go down. In a wiring closet with one feed, everything
does.

**Cut off.** A machine that nobody reaches loses the records of that time. They do
not arrive late, as if the queue of its collector had given up. A partition has two
sides:

- Inside, what needs only machines inside works on. What needs one outside does a
  tenth of its work. Nobody sees this until the partition ends. Then the counters of
  the `process` scraper show it, since they went on all the time.
- Outside, what needs a machine inside fails, or turns to a standby.

**Hang or crash.** The logs, metrics and traces of the program are silent in both
cases. The `process` scraper of [hostmetrics](generator/hostmetrics.md#processes)
shows the difference. After a crash the processes are gone. In a hang they are
there with the same process IDs, and their processor time stands still.

### Time and limits

There is no time scale of their own: failures happen within
`environment.change_events.duration`, also when the change events are off. A repair
takes as long as in reality, but at most a tenth of `duration`, and at least 3
seconds, or a quarter of `duration` if that is less. Real repairs often take hours,
so in a short run nearly all take the longest time allowed. The `failures drawn` log
line has the `duration` and `period` in force.

- At most two failures hold at once, without what fails in turn.
- At most half of the hosts are silent at once, or one if there are fewer than four.
- No change event happens to a machine or program while it is silent, and none takes
  down what has to stand in for a failed one.
- Every failure shows on a host, a program that logs, a network device, or in the
  hardware of any machine.
- At least one failure shows in *your* telemetry, whatever the size of the fleet:
  something that a generator describes falls silent, or at least half of its requests
  fail. For a `hardware` generator, a component of its machine fails or loses its
  power, or nothing more comes from the machine. A crash that its management
  controller survives does not count. Where possible, something else failed that the
  described thing depends on. Otherwise it fails itself. The other failures can be
  anywhere, so a higher `count` or fewer hosts show more.

There are two exceptions to the last point:

- Nothing suitable can fail. For example, a `flow` generator describes a switch that
  more than half of the hosts need, so that switch has to stay up.
- [Instances share the environment](coordination.md), and one of them runs other
  generators than the provider, which plans the failures and knows only its own. With
  [partitions](coordination.md#failures-across-instances), there also have to be as many
  failures as instances. A program that builds the environment with `datagen` and does
  not set `Bind` gets failures that are not chosen either.

The `failures planned` log line has the number that show, as `reach_generators`. It
can be 0.

If not all of `count` fit, Blitz logs `fewer failures than asked for`, with the
reasons.

To see the large ones:

- `rack_power` or `power_feed` is in nearly every default run, whatever the size of
  the fleet. The rack can be one that holds only storage or network devices.
- For a component, use a `hardware` generator. Its machine then has a failed component
  or a lost power feed in nearly every run.
- `partition` needs a rack with at least two machines. In a fleet of 5 hosts
  about one run in five has one. Try other values of the `failures` seed, or a higher
  `count`.
- `site_power`, and the partition of a datacenter, need a second datacenter, because
  half of the hosts must stay up. The fleet gets one at around 3,000 hosts
  (`environment.counts.systems`).

### What never happens

- **One failed node of a cluster that has spares.** The redundancy works, so no
  telemetry changes.
- **A failed program that nobody misses**, such as a MySQL standby. No generator
  describes it, and nothing depends on it at the time.
- **Too much heat.** A machine gets warmer without some of its fans, and never stops
  for it. Sensors do not fail either, and logical disks only with their disks or
  controller.
- **Expired certificates of domain controllers**, which only sign-in with a smart card
  needs.
- **Clock drift.** [Clocks](#clocks) say how far each machine is off, but generators
  do not read them. All records have the right time.

### What to compare with

Blitz logs the whole plan at the start. These messages and fields stay as they are,
so a test can read them. Times are absolute, and `start` and `end` are when it
begins and ends.

| Message | Fields |
|---------|--------|
| `failures planned` | `failures` and `consequences` (how many), `reach_generators` (how many of the failures show clearly in the records of this instance's generators, see [Time and limits](#time-and-limits)), `first` (start of the first), `last_end` |
| `failure`, one for each | `id`, `kind`, `state`, `targets`, `start`, `end`. If they apply: `component` (what broke in the target), `feeds` (the power feeds that are off), `subject` (the rack, site, certificate or credential), `lead` (time after `start` in which it is only slow or about to fail, before `state` begins), `rate`, `error_share`, `latency` |
| `failure consequence`, one for each | `machine`, `software` (unless it is the whole machine), `state`, `start`, `end`, `requirement` (what it misses), `lost` (who should have met that), `causes`, `combined`, `failover`. If they apply: `parts` (the failed components and feeds that stop the machine itself), `power_lost` (no power reaches it), `rate`, `error_share`, `latency` |

- `targets` and `lost` are lists of `machine` and `software`.
- The `targets` of a `power_feed` are the machines with a supply on it. They are
  `degraded`, and those that stop have a `failure consequence` line.
- `state` is `down` (does not run), `unreachable` (runs, but cut off or hanging),
  `failing` (answers with errors) or `degraded` (works, but worse).
- `causes` has the `id` of each root failure. With `combined: true` it takes all of
  them together. Otherwise each would be enough. In a chain, `lost` leads to the next
  link, and `causes` always to its beginning.
- For a machine that its own parts stop, `requirement` is `power`, `components` or
  `port`, `lost` is empty and `parts` says what is missing. An object store stops when
  none of its nodes is left, and `parts` has what stops each of them. When they stop for
  different reasons, `requirement` is `port` if one of them still runs, else `power` if
  one lacks that.
- `failover: true` is the short time until another one takes over.
- `rate` and `latency` are factors, and `error_share` is a share from 0 to 1.

The `failures` seed decides what fails, and when, counted from the start. One of the
failures also depends on which generators are configured, so another set of generators
can change that one. With partitions, that is one for each instance. The same seed and
config always give the same plan. Turning the failures on changes nothing else, not
even the change events. [Instances that share an environment](coordination.md) agree
on all failures, and each derives the same consequences.

### Where the numbers come from

| Number | Value | Source |
|--------|-------|--------|
| Disk, failures in a year | 1.36% | Backblaze, [Hard Drive Reliability & Test Data](https://www.backblaze.com/cloud-storage/resources/hard-drive-test-data), annual rate for 2025 |
| Server with an uncorrectable memory error in a year | 1.3% | Schroeder, Pinheiro and Weber, [DRAM Errors in the Wild](https://www.ush.it/team/ascii/sigmetrics09.pdf), 2009, section 3.1 |
| Disk controller, all of a machine, in a year | 0.48% | Calculated: 8% of servers fail, and 6% of those by the RAID controller. The source is the next one |
| Other hardware of a server, in a year | 1.4% | Calculated: 8% of servers fail, and 18% of those by something other than disks, memory and the RAID controller. Vishwanath and Nagappan, Characterizing Cloud Computing Hardware Reliability, 2010, sections 3.1 and 3.2 |
| Power supplies, fans, processors, all of a machine, in a year | 1.2%, 0.26%, 0.26% | Calculated: 10.1, 2.2 and 2.2 of them were replaced for each 49.1 disks, with 39,039 disks in 9,232 servers, and the disk rate above. Schroeder and Gibson, [Disk failures in the real world](https://www.usenix.org/legacy/events/fast07/tech/schroeder/schroeder.pdf), 2007, tables 1 and 3, data set COM2 |
| Rack or access switch, other device, load balancer, in a year | 3.9%, 11.1%, 21.4% | Gill, Jain and Nagappan, [Understanding Network Failures in Data Centers](https://people.cs.umass.edu/~phillipa/papers/comm235-gill.pdf), 2011, figure 4. The figures include planned maintenance. |
| Uplink of a rack, of a datacenter, in a year | 5.4%, 2.8% | The same, figure 5 |
| Repair, median and mean minutes | hardware 64 and 342, software 33 and 369, network 70 and 247, power 269 and 572 | Schroeder and Gibson, [A large-scale study of failures in high-performance computing systems](https://www.cs.toronto.edu/~bianca/papers/dsn06.pdf), 2006, table 2. Power has the numbers of "environment", which is power and cooling. |

**Everything else is an assumption, not a measurement**: that the parts of other
machines fail as often as those of servers, a storage array as often as a server, a
battery as often as a disk controller, and the ports of a machine together as often as
a rack's uplink; that a second failure follows in one case out of three; how long a
part announces its failure; that crashes, hangs and lack of memory are equally frequent, as are the kinds of power failure; the 30
seconds for a failover and 5 minutes until memory runs out; and all latencies, error
shares and rates on this page.

## Traffic

With `environment.traffic.enabled: true`, the `flow`, `nginx`, `apache-common`,
`apache-combined`, `postgres`, `hostmetrics` and `traces` generators tell of the same
connections between the machines. See [Traffic Between Machines](traffic.md).

## Projected resource attributes

With an environment configured, every record's `Metadata.Resource` carries the
resolved host's identity, following OpenTelemetry semantic conventions:

| Attribute                     | Source                                                     |
|-------------------------------|------------------------------------------------------------|
| `host.name`                   | the system's hostname                                      |
| `host.id`                     | OS-appropriate machine id (machine-id / GUID / UUID)       |
| `host.arch`                   | CPU architecture (semconv `host.arch` value)               |
| `os.type`                     | semconv value — macOS is reported as `darwin`              |
| `os.name`                     | e.g. `Ubuntu`, `Microsoft Windows Server 2025`, `macOS`; a domain controller runs Windows Server, or Linux in a [Samba domain](#samba-domains) |
| `os.version`                  | e.g. `26.04.1`, `10.0.26100.34034`, `26.7.4`               |
| `os.build_id`                 | kernel release / Windows build number / macOS build        |
| `os.description`              | e.g. `Ubuntu 26.04.1 LTS`                                   |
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

[Plugins](plugins.md#changing-the-simulated-environment) can add to the environment and
replace parts of it. The same configuration still gives the same environment, as long as
the same versions of the plugins take part.

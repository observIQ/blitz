# Data Generation Package (`internal/datagen`)

The `datagen` package provides reusable, deterministic data generation for synthetic telemetry. It generates coherent identity hierarchies — domains, systems, users, groups, services, and applications — from configurable seeds, ensuring reproducible test environments.

## Overview

Rather than each generator maintaining its own embedded data pools (hostnames, IPs, HTTP methods, etc.), `datagen` provides shared pools and identity types that generators can import. This eliminates duplication and ensures consistency across generators.

## Identity Hierarchy

A single `Environment` is generated at startup and contains all identities with proper cross-references:

```
DomainIdentity (1 per run when one is requested)
├── CertAuthority (enterprise CA for the domain, unless that is a Samba domain)
├── NetworkIdentity[] (subnets/VLANs the domain spans)
├── GroupIdentity[] (AD groups, referencing UserIdentities as members)
├── UserIdentity[] (domain users, or only people without a domain)
├── Directory (OUs, domain controllers, computer accounts)
├── ServiceAccount[], Credential[], ServerCertificate[]
├── AccessRole[], AccessPolicy[] (object store administration and vaults)
├── Relationship[] (which machines depend on, talk to, replicate to and back up to which)
├── Partition[] (which Blitz instance speaks for which machines)
└── SystemIdentity[] (machines)
    ├── CertInfo (TLS cert issued by domain CA)
    ├── ServiceIdentity[] (services running on this system)
    ├── ApplicationIdentity[] (software installed on this system)
    └── NetworkInterface[] (NIC bound to a NetworkIdentity subnet)
```

`EnvironmentOpts.DomainType` requests the domain. Without it, `Environment.Domain` and
`Environment.Directory` are nil, `Groups` is empty, and so are `Domain`, `OUPath` and
`Cert` of a system and `SID`, `UPN`, `DN` and `GroupSIDs` of a user. Read the machines'
DNS domain from `Environment.DNSSuffix`, which is always set, and whether a machine is
in a domain from `SystemIdentity.Domain`. The domain is generated either way and then
left out, so the other identities of a seed are the same with and without it. What a
[domain changes](environment.md#domain) is in the user documentation.

`DomainIdentity.Type` tells what the domain controllers run: `DomainWindows`, or
`DomainSamba` for Samba on Linux. A [Samba domain](environment.md#samba-domains) has no
`DomainIdentity.CA`, and the only entries of `Certificates` are those that the
controllers made for themselves, whose issuer is their own subject. `SambaReleases`
lists the Linux releases that have a controller, and `SambaReleaseOf` gives the facts of
one. `ValidateDomain(env)` checks the type and the names. Call it after changing them by
hand.

## Seed Configuration

Deterministic generation is controlled by seeds. A shared seed applies to all identity types unless overridden per type.

### Seed value contract

- **Negative values (e.g. `-1`)** → the shared seed for a per-type seed, and a random one at startup for the shared seed. The randomized seed is logged so a run can still be reproduced after the fact.
- **`0` or any positive integer** → used verbatim as a deterministic seed. `0` is a legitimate seed value, not a sentinel.
- **Omitted YAML key** → the same as `-1`.

**Seeds are deterministic only within the same Blitz version.** Another version can give different output for the same seed. To repeat a run exactly, use the version that made it.

The Go API exposes `datagen.NewSeedConfig()` which returns a `*SeedConfig` with every field initialized to `-1`. Production code should obtain SeedConfig values via that constructor or via the config-loading path (which starts from that constructor). A bare `&datagen.SeedConfig{}` literal yields zero-valued fields, which the contract treats as deterministic seed 0 across the board — useful in tests, but not what you want for a randomized run.

In blitz configs the seeds live under `environment.seed_config`. Each
key is optional; an omitted key is unset (nil), which the loader treats
as `-1`:

```yaml
environment:
  seed_config:
    shared: 12345                # shared seed; omit or set -1 for random
    systems: 99999               # per-type overrides (optional)
    users: 88888
    # groups, services, applications, networks, domains, storage_systems,
    # network_systems, machine_types, time, physical_locations, security,
    # relationships, change_events, hardware, failures, and traffic fall back to shared
    # when omitted or set to -1; setting any of them to 0 or a positive int gives that type its
    # own deterministic seed.
```

Each key also has a CLI flag and an environment variable named after its YAML
path. `environment.seed_config.storage_systems` is
`--environment-seed-config-storage-systems` and
`BLITZ_ENVIRONMENT_SEED_CONFIG_STORAGE_SYSTEMS`. A flag overrides the variable,
which overrides the YAML. The full list is in
[configuration.md](configuration.md#environment-seed-configuration).

```bash
blitz --config blitz.yaml --environment-seed-config-shared 12345
```

Embedded hosts have no flags and set the keys through `LoadOpts.EnvOverrides`
(e.g. `environment.seed_config.shared`).

On startup, `Init()` logs all effective seeds for reproducibility:

```
INFO  datagen seeds initialized  {"shared": 12345, "systems": 99999, "users": 88888, ...}
```

### Adding a seed type

1. In `internal/datagen/seed.go`, add the `IdentityType` constant, the
   `SeedConfig` field, its `-1` in `NewSeedConfig`, its `ResolveSeed` case, and
   its field in the `Init` log line, named after the YAML key.
2. In `internal/config/environment.go`, add a `*int64` field to
   `EnvironmentSeedConfig` with matching `yaml` and `mapstructure` tags, and copy
   it in `Build`. The field alone creates the flag and environment variable.
3. Generate the new identities from their own RNG, after the existing stages,
   so seeded output for the other types does not change.
4. Add the flag and variable to the argument lists and expected configs in
   `internal/config/override_test.go`.
5. Add the key to the examples here and in [environment.md](environment.md), and
   to the table in [configuration.md](configuration.md#environment-seed-configuration).
6. Run `make completion` and `make man`.

## Pool[T] Type

The core building block is `Pool[T]`, a generic, read-only collection for random selection:

```go
p := datagen.NewPool("a", "b", "c")
item := p.Random(r)           // random single item
items := p.RandomN(r, 2)      // 2 unique random items
all := p.All()                 // copy of all items
merged := datagen.Merge(p1, p2) // combine pools
```

## Mythology Hostnames

Five mythology pools provide thematic hostname generation:

| OS / Role | Pantheon | Example |
|-----------|----------|---------|
| Linux servers | Norse | `thor-web-01` |
| Windows servers | Roman | `MARS-WEB01` |
| Domain Controllers | Greek | `ZEUS-DC01` |
| macOS / dev workstations | Celtic | `brigid-app-03` |
| Network appliances | Egyptian | `ra-proxy-01` |

This mapping is a convention, not enforced. Each caller explicitly passes the pool(s) it wants.

### Hostname Styles

- **StyleLinux**: `{myth}-{role}-{nn}` (lowercase)
- **StyleWindows**: `{MYTH}-{ROLE}{NN}` (uppercase)
- **StyleDC**: `{MYTH}-DC{NN}` (uppercase)

Within an environment every system's hostname is unique: a drawn name that is
already taken gets the next free number instead (`PAX-CI13` becomes
`PAX-CI14`), before the FQDN and certificate are built from it.
`GenerateHostname` on its own does not check.

## Shared Data Pools

### HTTP (`http.go`)

- `Methods` — GET, POST, PUT, DELETE, PATCH, HEAD, OPTIONS
- `Protocols` — HTTP/1.0, HTTP/1.1, HTTP/2.0
- `Status2xx`, `Status3xx`, `Status4xx`, `Status5xx` — status code pools by class
- `RandomStatusCode(r)` — weighted random (70% 2xx, 5% 3xx, 15% 4xx, 10% 5xx)
- `APIPaths` — common API and web paths
- `RefererDomains` — common referer domains

### Networks (`networks.go`)

- `RandomIPv4(r)`, `RandomPrivateIPv4(r)`, `RandomPublicIPv4(r)`, `RandomIPv6(r)`, `RandomPublicIPv6(r)`
- `RandomMAC(r)`, `RandomIPInCIDR(r, cidr)`, `RandomIPInCIDRv6(r, cidr)`
- `CommonPorts` — common network ports (22, 80, 443, 3306, etc.)
- `TCPUDPProtocols` — tcp, udp, icmp
- `ValidateCIDR(cidr) error`, `ValidateIPv6CIDR(cidr) error`, `(*NetworkIdentity).Validate() error` — CIDR validation; see "NetworkIdentity CIDR contract" below.

#### NetworkIdentity CIDR contract

Blitz networks model "subnets with hosts" — broadcast domains where simulated systems live. The `CIDR` field on `NetworkIdentity` carries this constraint:

- **Dual-stack.** `NetworkIdentity` carries an IPv4 `CIDR` and an optional `IPv6CIDR`; an empty `IPv6CIDR` denotes an IPv4-only subnet. `GenerateDefaultNetworks()` emits dual-stack defaults, one ULA `fd00::/64` per subnet.
- **IPv4 prefix length must be /29 or shorter** (numerically smaller, so the subnet holds at least 8 total addresses / 6 usable hosts). `/30`, `/31`, and `/32` are explicitly **invalid** because they describe point-to-point router links (`/30` and `/31`) or single-host routes (`/32`), neither of which represents a host-bearing subnet in blitz's simulation.
- **IPv6 prefix length must be /64 or shorter.** `ValidateIPv6CIDR` rejects prefixes longer than /64 (e.g. /127 point-to-point links, /128 host routes), mirroring the IPv4 host-bearing-subnet rule.
- **Validation is the gate, not a runtime fallback.** Config-loading code that accepts user-supplied CIDRs MUST call `ValidateCIDR(cidr)` (or `NetworkIdentity.Validate()`) and **fail the entire config load** on error — blitz refuses to start rather than silently substituting a default. `EnvironmentConfig.Build` already runs this check on every generated network.
- **`RandomIPInCIDR` has a soft fallback as defense in depth.** If reached with an invalid CIDR (unparseable, non-IPv4, or prefix > /29), it returns a `RandomIPv4(r)` value rather than panicking. Reaching that fallback indicates a missing validation call upstream, not a behavior to depend on.

#### `RandomPublicIPv4` reserved-block coverage

`RandomPublicIPv4` rejects any candidate that lands in a known IETF-reserved IPv4 block, attributed by RFC for traceability:

| RFC | Range(s) | Purpose |
|-----|----------|---------|
| [RFC 1112](https://datatracker.ietf.org/doc/html/rfc1112) | 240.0.0.0/4 | Class E reserved (also excluded by the first-octet cap of 224). |
| [RFC 1122](https://datatracker.ietf.org/doc/html/rfc1122) | 0.0.0.0/8, 127.0.0.0/8 | "this network" + loopback. |
| [RFC 1918](https://datatracker.ietf.org/doc/html/rfc1918) | 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 | Private-use IPv4. |
| [RFC 2544](https://datatracker.ietf.org/doc/html/rfc2544) | 198.18.0.0/15 | Benchmark testing. |
| [RFC 3927](https://datatracker.ietf.org/doc/html/rfc3927) | 169.254.0.0/16 | Link-local IPv4. |
| [RFC 5736](https://datatracker.ietf.org/doc/html/rfc5736) | 192.0.0.0/24 | IETF protocol assignments. |
| [RFC 5737](https://datatracker.ietf.org/doc/html/rfc5737) | 192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24 | Documentation TEST-NET-1/2/3. |
| [RFC 6598](https://datatracker.ietf.org/doc/html/rfc6598) | 100.64.0.0/10 | CGNAT shared address space. |

[RFC 6890](https://datatracker.ietf.org/doc/html/rfc6890) is the umbrella special-purpose-address registry; the table above cites originating RFCs rather than 6890 directly. New reserved blocks are added by appending entries to `reservedIPv4Blocks` in `internal/datagen/networks.go`.

#### `RandomPublicIPv6` reserved-block coverage

`RandomPublicIPv6` generates a random global-unicast (`2000::/3`) address and rejects any candidate in a known IETF-reserved IPv6 block, attributed by RFC:

| RFC | Range(s) | Purpose |
|-----|----------|---------|
| [RFC 4291](https://datatracker.ietf.org/doc/html/rfc4291) | ::/128, ::1/128, ::ffff:0:0/96, fe80::/10, ff00::/8 | Unspecified, loopback, IPv4-mapped, link-local, multicast. |
| [RFC 4193](https://datatracker.ietf.org/doc/html/rfc4193) | fc00::/7 | Unique local addresses. |
| [RFC 3849](https://datatracker.ietf.org/doc/html/rfc3849) | 2001:db8::/32 | Documentation. |
| [RFC 5180](https://datatracker.ietf.org/doc/html/rfc5180) | 2001:2::/48 | Benchmarking. |
| [RFC 6052](https://datatracker.ietf.org/doc/html/rfc6052) | 64:ff9b::/96 | IPv4/IPv6 translation. |
| [RFC 6666](https://datatracker.ietf.org/doc/html/rfc6666) | 100::/64 | Discard-only prefix. |

New reserved blocks are added by appending entries to `reservedIPv6Blocks`.

### Windows (`windows.go`)

- `WindowsServices` — real Windows service names (wuauserv, BITS, NTDS, etc.)
- `WindowsServiceDisplayNames` — display names matching service names
- `WindowsProcessPaths` — common process paths (svchost.exe, lsass.exe, etc.)
- `WindowsRegistryPaths` — common registry paths for object access events
- `WindowsTaskPaths` — common scheduled task paths

### Names (`usernames.go`)

- `FirstNames` — 50 common first names
- `Surnames` — 50 common surnames
- `Departments` — Engineering, Sales, IT, etc.
- `Titles` — job titles

## Usage Example

```go
import "github.com/observiq/blitz/internal/datagen"

// Generate a full environment
seeds := datagen.NewSeedConfig() // all fields default to -1 (randomize)
seeds.Shared = 12345             // override with a deterministic shared seed
env, err := datagen.GenerateEnvironment(seeds, &datagen.EnvironmentOpts{
    DomainType:  datagen.DomainWindows,
    DomainName:  "contoso.com",
    SystemCount: 20,
    UserCount:   50,
})
if err != nil {
    return err
}

// Use shared pools directly
r := rand.New(rand.NewSource(42))
method := datagen.Methods.Random(r)
ip := datagen.RandomIPv4(r)
status := datagen.RandomStatusCode(r)
hostname := datagen.GenerateHostname(r, datagen.StyleLinux, datagen.NorseNames)
```

## How Generators Consume datagen

Generators replace their inline `[]string{...}` pool literals with `datagen` pool calls:

```go
// Before (embedded in generator)
methods := []string{"GET", "POST", "PUT", "DELETE"}
method := methods[r.Intn(len(methods))]

// After (using datagen)
method := datagen.Methods.Random(r)
```

For generators that need the full identity hierarchy (e.g., Windows Event Log generator), they receive the `*Environment` and draw from it directly:

```go
user := env.Users[r.Intn(len(env.Users))]
system := env.Systems[r.Intn(len(env.Systems))]
```

### Which generators run on a machine

The environment records every configured generator on the machine it describes:
a system, or a network device for `palo-alto`, `flow`, and the BIG-IP side of
`f5`. The bindings are complete before any generator is constructed.
`GeneratorsOn` returns them in config order and is safe for concurrent use:

```go
for _, m := range env.Machines() {
    for _, b := range env.GeneratorsOn(m) {
        fmt.Println(m.ID, b.Type, b.Application, b.Workers, b.Rate) // "system/ceres-db-15 postgres PostgreSQL 1 1s"
    }
}
```

With only a pointer to a machine, pass `datagen.Machine{Identity: system}`. It has
to be the environment's own pointer, not a copy such as the one `WithHostname`
returns.

Bindings do not travel with an environment sent to another process. The reader
[makes them again](environment-schema.md#generators-and-their-machines).

## OS Types (`OSType`)

A `SystemIdentity` carries an `OSType`: the operating system of a real OS host,
as opposed to the embedded `ApplianceOS` a purpose-built appliance runs (see
below).

### Real vs appliance boundary

The test is **installability, not openness**. A real OS installs on supported
hardware you choose; it belongs in `OSType` even when it is closed (Windows,
macOS, and ESXi all qualify). An appliance OS ships preinstalled on dedicated
hardware and is not separately installable, so it lives in `ApplianceOS`
(NimbleOS, PAN-OS, NX-OS, and the rest). ESXi is the boundary case that makes the
rule concrete: closed like an appliance, but you install it on hardware you pick,
so it is a real OS.

### The `OSType` set

`ParseOSType` gates the user-facing `os:` knob against this set; each value has a
coherent release pool, an OS-appropriate `host.id`, and a bespoke server-role
service roster.

| `OSType` | `os.type` | Notes |
|----------|-----------|-------|
| `linux` | `linux` | general-purpose Linux distros |
| `windows` | `windows` | |
| `macos` | `darwin` | |
| `esxi` | `esxi` | VMware ESXi, a real OS (closed, but installable); custom value, semconv has none |
| `xen-dom0` | `linux` | Xen dom0 (XCP-ng / Citrix Hypervisor) |
| `nutanix-ahv` | `linux` | Nutanix AHV host |
| `openstack-kvm` | `linux` | OpenStack/KVM compute host |
| `aix` | `aix` | |
| `solaris` | `solaris` | Oracle Solaris |
| `freebsd` | `freebsd` | |
| `openbsd` | `openbsd` | |

The three hypervisor-host Linux flavors are distinct simulate-as selectors that
carry their real distro in `os.name`/`os.version` while reporting `os.type=linux`
(they are Linux under the hood). The Unix families are already valid semconv
`os.type` values, so they pass through unchanged. Every `os.type` here is a
semconv value except `esxi`, which semconv does not define. Random environment population
draws Linux and Windows hosts; the expanded OSes are selected by explicit
configuration.

Each expanded OS also names its primary interface the way the platform does:
`vmk0` (ESXi's management VMkernel adapter), `en0` (AIX), `net0` (Solaris 11),
`xenbr0` (XCP-ng's management bridge), `br0` (AHV), `eth0` (OpenStack/KVM), and
`em0` on the BSDs, whose interfaces carry their driver's name. AIX, Solaris, and
the BSD servers get their platform's application stack. ESXi and the
hypervisor-host Linux flavors get no applications, since the hypervisor
platform is the only software they run.

## Appliance Identities

Alongside the general-purpose `SystemIdentity`, datagen models purpose-built
appliances that run an embedded `ApplianceOS` rather than a general-purpose OS.
The classes modeled so far are storage arrays (`StorageSystemIdentity`),
network hardware (`NetworkSystemIdentity`), and the
[machine types](#machine-types) below; further classes follow the same pattern (identity struct, vendor pools, `Validate()`, and Environment
composition).

### `ApplianceOS` taxonomy (`appliance.go`)

Appliances ship closed-source embedded OSes (NimbleOS, PAN-OS, NX-OS, …) that
are not "Linux" from any consumer's perspective — different kernel, management
plane, lifecycle, and telemetry. They are tracked separately from the
general-purpose `OSType` enum via an `ApplianceOS{Vendor, Family, Version}`
triple.

The family and version strings, and the OS self-report rendered by
`ApplianceOS.String()`, are the **real forms a device reports**, so generated
records parse the way genuine device output does:

| Family | `String()` self-report |
|--------|------------------------|
| NimbleOS | `NimbleOS 6.1.2.0` |
| HPE 3PAR OS | `HPE 3PAR OS 3.3.1.410` |
| BIG-IP | `BIG-IP 17.1.0.3` |
| Cisco IOS XE | `Cisco IOS XE Software, Version 17.12.3` |
| Cisco NX-OS | `Cisco Nexus Operating System (NX-OS) Software, Version 10.3(4a)` |
| Arista EOS | `Arista EOS 4.31.2F` |
| Junos | `Junos: 23.4R1` |
| PAN-OS | `PAN-OS 11.0.4` |
| FortiOS | `FortiOS v7.4.3` |
| Others | `<family> <version>`, such as `DXi 5.3.1` or `z/OS 3.1` |

Each family maps to exactly one vendor, so vendor/family coherence is
structural: a NimbleOS is always HPE and can never carry another vendor's
family.

### `StorageSystemIdentity` (`storage.go`)

A first-class storage array: vendor/model/serial, an `ApplianceOS`, storage
fabric identifiers (`WWN`, `WWPN[]`, `NAA`, `IQN`), a capacity model
(raw/usable/effective plus data-reduction ratio), and hardware inventory
(controllers, shelves, drives). The first vendor pool covers HPE Nimble, 3PAR,
Alletra, and StoreOnce. An array has the drives that its raw capacity takes, so a
small one has 8 and a large one 288. Their sizes and numbers, also in each shelf,
are ones that HPE sells for the model, but not all that it sells: all drives of
an array have one size, and no more shelves are there than they need. Drives for
the cache or the system are not listed. The first shelf is the array itself if it
has bays of its own. An array has two controllers, except that an Alletra MP
X10000 has three, the fewest HPE sells, and a StoreOnce is a single server. One of
the two is a standby in a Nimble and an Alletra 6000. All others are active.

The usable capacity is the one that HPE publishes for the raw capacity. Between two
published ones, it is on a straight line. Below the smallest and above the largest, it
is the same share of raw as there. For the 3PAR, HPE publishes only rules, so it is
that of RAID 6 in sets of 6+2 after the spares.

The fabric identifiers have the form that HPE documents for the family. Some are
empty: an X10000 has none, since it has only Ethernet and serves objects and files.
Nimble, Alletra 6000 and StoreOnce have no `NAA`.

`Validate()` checks the formats of the fabric identifiers that are there, and
capacity sanity.

### `NetworkSystemIdentity` (`network_appliance.go`)

A first-class network device composed from capability facets — any of
`L2SwitchingCapability`, `L3RoutingCapability`, `FirewallCapability`,
`LoadBalancingCapability`, `WirelessCapability`, `VPNTerminationCapability`,
`WANOptimizationCapability`, `ProxyCapability`, `DPICapability` (a nil facet
means the device lacks that capability). Real products compose facets: a
Catalyst 9300 is L2 + L3, a BIG-IP is load-balancing + firewall + L3, a PA-3220
is firewall + L3. The last four facets are:

| Facet | Devices that have it |
|-------|----------------------|
| VPN termination | Firewalls and BIG-IPs whose `Firewall.VPNTermination` is true, and some MX240s (it needs a services card). Tunnel and user counts stay within the vendor's limit for the model, and are 0 where it publishes none (BIG-IP, MX240). |
| WAN optimization | Some BIG-IPs on version 15, the last with the module for it. |
| Proxy | Firewalls and BIG-IPs. The PA-3220 only proxies forward, and a BIG-IP always proxies in reverse and sometimes forward. |
| DPI | Firewalls, the Catalyst 9800, and some Catalyst 9300s, MX240s and BIG-IPs, where it needs a license or card. |

What is drawn for them comes from the device's serial number, so they follow
the `network_systems` seed without changing any other value it produces. The
first vendor pool spans F5, Cisco (IOS-XE and NX-OS), Arista, Juniper, Palo
Alto, and Fortinet. `Validate()` requires vendor/OS coherence, at least one
facet, and a VPN facet that agrees with the firewall.

### Machine types

Five more kinds of machine share the `machine_types` seed. Each kind has its own
random stream, so the count of one never changes another.

| Type | File | Models | What sets it apart |
|------|------|--------|--------------------|
| `ObjectStoreIdentity` | `object_store.go` | IBM Cloud Object Storage (Slicestor 2212A) | Twelve storage nodes behind one S3 endpoint. No serial number, since IBM does not publish its form. |
| `BackupApplianceIdentity` | `backup_appliance.go` | Quantum DXi4800, DXi9000, DXi T10 | Backup protocols and a high data reduction ratio. The raw capacity is 0 on the DXi4800 and DXi9000, where Quantum publishes only the usable one. HPE StoreOnce stays with the storage arrays. |
| `HCINodeIdentity` | `hci.go` | Cisco HyperFlex HX220c and HX240c M5 | Nodes with the same `ClusterName` form a cluster of 3 to 32, with the same hardware and software, on a hypervisor release that the software supports. |
| `MainframeIdentity` | `mainframe.go` | IBM z15, z16 | Processors by type, and partitions that each run z/OS or z/VM. |
| `EdgeGatewayIdentity` | `edge_gateway.go` | Cisco IR1101 | The protocols it speaks to field devices, and its uplink. |

Hostnames are `<vendor>-<role>-NN`, such as `ibm-obj-01`, `cisco-hci-03` or
`ibm-mf-01`.

Parsers are tested against these values, so every one follows the vendor's
documentation: a model only gets sizes the vendor offers for it. Quantities that
a site decides, such as partitions or buckets, stay within the vendor's limit.
Where the vendor documents nothing, the field stays empty or 0, or is left out of
the type. Keep to that when you add a model.

### Appliance hostnames

`StyleAppliance` produces hostnames like `nimble-core-east-01`, combining a
vendor short-code with a role (`ApplianceRoles`) and site (`ApplianceSites`).

### Environment composition

`GenerateEnvironment` composes `StorageSystems` and `NetworkSystems` alongside
the general-purpose `Systems`, each driven by its own seed
(`SeedConfig.StorageSystems` / `SeedConfig.NetworkSystems`, both falling back to
`Shared` when negative). Counts come from `EnvironmentOpts.StorageSystemCount`
(default 2) and `NetworkSystemCount` (default 4). Each appliance's management
interface is bound to the environment's management subnet, or to one added when
that is full. The machine types have counts too: `ObjectStoreCount` (default 1), `BackupApplianceCount` (1),
`HCINodeCount` (3), `MainframeCount` (1) and `EdgeGatewayCount` (2).

```go
env, err := datagen.GenerateEnvironment(seeds, &datagen.EnvironmentOpts{
    StorageSystemCount: 3,
    NetworkSystemCount: 5,
})
if err != nil {
    return err
}
for _, array := range env.AllStorageSystems() {
    fmt.Println(array.Model, array.OS) // e.g. "Nimble AF40 NimbleOS 6.1.2.0"
}
```

### Every machine at once

`Environment.Machines()` lists the machines of every kind, general-purpose
systems included. Each has a `Kind`, a pointer to its identity, and an `ID` such
as `system/thor-web-01` or `storage_system/HPE-1A2B3C4D5E`. The ID is unique in
the environment and the same on every run with the same seeds. Use it to refer to
a machine from another one.

```go
for _, m := range env.Machines() {
    if mf, ok := m.Identity.(*datagen.MainframeIdentity); ok {
        fmt.Println(m.ID, mf.MachineType) // "mainframe/ibm-mf-01 3931"
    }
}
```

A new kind of machine needs a line in `Machines()`. It also needs a `Clock`, a
`Location` and a `Hardware` field, a case in `Machine.clock()`,
`Machine.location()`, `Machine.hardware()` and `Machine.interfaces()`, and a place in
`placer.place` and `assignHardware`. A new model of an existing kind needs its height in
`modelMounts` (`rack_units.go`) and its parts in `modelHardware`
(`hardware_models.go`). An array with a new kind of shelf also needs the height of that
shelf in `shelfUnits`. A test fails until it has them. Decide too what
the kind [relates to](#machine-relationships). `network` connects it to a switch
without further work.

## Machine addresses

The stages that build machines draw addresses without a look at what is taken. Then
an `addressBook` (`addresses.go`) gives another one to each machine that drew one it
cannot have, and adds subnets where they are needed. It is the only place that knows
which addresses are taken. A stage that adds machines later has to pass them to
`assign`. Copy an address only after that.

- It draws from no RNG, so a repaired address shifts no other value of the
  environment.
- It keeps the lower 64 bits of a drawn IPv6 address, and takes the upper ones from
  the machine's final subnet. A machine in a subnet without `IPv6CIDR` gets no IPv6
  address.
- A stage that draws a network has to draw it from `addressBook.planned`. An added
  subnet in `Environment.Networks` would shift the draw.
- [environment.md](environment.md#addresses) says who keeps a contested address and
  which subnets are added.

`ValidateAddresses(env)` reports an address that two machines have, or that does not
fit its subnet. A generated or decoded environment always passes. Call it after
changing one by hand.

## Machine clocks

Near its end, `GenerateEnvironment` creates the environment's `TimeServers`
and gives every machine a `Clock`: its upstream, stratum, poll interval, offset,
jitter and drift. [environment.md](environment.md#clocks) describes the
hierarchy. A `TimeCoordinator` tells what a clock reads:

```go
times, err := datagen.NewTimeCoordinator(env)
if err != nil {
    return err // a clock with an impossible value or an unknown upstream
}
at := time.Now()
times.Now(system.Clock, at)    // what system believes the time is at that instant
times.Offset(system.Clock, at) // how far ahead of the true time that is
```

A reading is computed from the clock's values and the instant alone. There is no
running state, so calls can come in any order and from any goroutine, and another
process with the same environment gets the same result to the nanosecond. The
arithmetic uses integers only, because floating-point results can differ between
architectures.

Each machine's values come from its own RNG, seeded from the `time` seed and the
machine's ID, so adding an appliance or a host that is not a domain controller
leaves the other clocks as they were.

## Machine locations

Next, `GenerateEnvironment` gives every machine a `Location`, and the
environment the `Sites` those refer to: a tree of sites, datacenters, rooms, rows
and racks. [environment.md](environment.md#physical-locations) describes what
goes where. A `PhysicalLayout` answers questions about them:

```go
layout, err := datagen.NewPhysicalLayout(env)
if err != nil {
    return err // an unknown place, or two machines in one rack unit
}
at := *server.Location
layout.MachinesIn(at) // everything in the server's rack
layout.MachinesIn(datagen.PhysicalLocation{Site: at.Site, Datacenter: at.Datacenter})

for _, feed := range layout.PowerFeeds(at) { // "site-01/datacenter-01/room-01/row-02/rack-07/pdu-a"
    layout.MachinesPoweredBy(feed)
}

if server.Location.ProximityTo(array.Location) >= datagen.SameRow {
    // the same row or rack
}
```

`MachinesPoweredBy` lists every machine in the feed's rack. Which of them stop
without the feed depends on their power supplies: see
[Machine hardware](#machine-hardware).

A location goes only as deep as is known. What an empty field means:

| Location | Meaning |
|----------|---------|
| `nil` | Nothing is known, as for a virtual machine in a hand-built environment. Its proximity to anything is `ProximityUnknown`. |
| Only `Site` | At the site, but in no known room, such as a workstation. |
| `Room` without `Datacenter` | In a room outside any datacenter, such as a wiring closet. |
| `Rack` with `Unit` 0 | In the rack, but not in one slot of it, such as a mainframe. |

Generated machines always have a location. The nodes of an `ObjectStoreIdentity`
have their own, and the store's is the smallest place that holds them all. It is
`nil` for a store with nodes in several datacenters, since each of those is a
site. A store is in every place that holds one of its nodes.

Each machine's draws come from its own RNG, seeded from the `physical_locations`
seed and the machine's ID, and each kind has racks of its own. A machine added at
the end of its list therefore leaves the others where they were. That includes
the hosts and devices added for the configured generators. Hyperconverged nodes
are the exception: a cluster is placed as a whole, so one more node can move its
cluster to other racks, and with it other clusters.

## Machine hardware

At its end, `GenerateEnvironment` gives every machine its `Hardware`: the parts
that the machine monitors itself, how many power supplies it needs, what it draws
and which air temperature it allows. [environment.md](environment.md#hardware)
describes the parts of each model and where the numbers come from.

```go
for _, m := range env.Machines() {
    for _, h := range m.Hardware() { // one, or one for each node of an object store
        for _, fan := range h.OfType(datagen.ComponentFan) {
            fmt.Println(m.ID, fan.ID, fan.Parent) // "psu-1-fan psu-1" for the fan of a supply
        }
        feedFailed := func(feed string) bool { return feed == dark }
        partFailed := func(id string) bool { return id == "psu-2" }
        h.Runs(feedFailed, partFailed)    // whether its operating system can run
        h.Powered(feedFailed, partFailed) // whether its management controller can
    }
}
```

- `Component.Type` is a value of `hw.type` in the OpenTelemetry hardware
  conventions.
- A component does not repeat what the machine already says. `Name` is the slot of
  a `StorageDrive`, the ID of a `StorageController` or a WWPN, and the ID of a
  network port is the name of its interface.
- A `Watts`, `Bytes`, `Model` or limit of `0` or `""` is not known. Do not
  read it as "none". An `InletMinCelsius` of 0 next to a maximum is a real temperature. `Parent` and
  `Feed` are empty when there is none.
- The `hardware` seed only decides how many power supplies a machine has where its
  model leaves a choice, and which feed a single one is on. The rest follows from
  the model, and the feeds from where the machine is.

## Security identities

Near its end, `GenerateEnvironment` gives the environment its `Directory`,
`ServiceAccounts`, `Credentials`, `Certificates`, `AccessRoles` and
`AccessPolicies`. [environment.md](environment.md#security-identities) describes
what they hold. They are plain lists that refer to the other identities by name:

| Field | Refers to |
|-------|-----------|
| `ServiceAccount.Hosts`, `ComputerAccount.Hostname`, `DomainController.Hostname`, `Directory.CAHost` | `SystemIdentity.Hostname` |
| `ServiceAccount.Services`, `ServiceAccount.Applications` | The services and applications of each of those systems |
| `ServerCertificate.MachineID` | `Machine.ID`, since an object store has one too |
| `Owner`, `AccessRole.Members` | `UserIdentity.Username` |
| `ServerCertificate.Service`, `ServerCertificate.Application` | The services and applications of that machine |
| `GroupIdentity.MemberSIDs` | `UserIdentity.SID`, `ServiceAccount.SID` in `Domain Users`, or `ComputerAccount.SID` in `Domain Computers`, `Domain Controllers` and `Cert Publishers`, which are added here |
| `Credential.Account` | A user, a computer account or a service account, according to `Kind` |
| `ObjectStore` | `ObjectStoreIdentity.Hostname` |
| `AccessGrant.Account` | `ServiceAccount.Name` of an account on the same object store |

```go
for _, c := range env.Credentials {
    if !c.DueAt.IsZero() && c.DueAt.Before(deadline) {
        fmt.Println(c.Kind, c.Account, c.DueAt) // "service_account_password svc-iis-prod$ 2026-03-20 ..."
    }
}
```

`ValidateSecurity(env)` reports a reference to something missing. A generated or
decoded environment always passes. Call it after changing one by hand.

Two things to keep in mind:

- A `ServiceIdentity.Account` that every machine has, such as `LocalSystem` or
  `root`, is not in `ServiceAccounts`. The others are, once per machine, so look
  one up by its name and host together.
- `WithHostname` renames a copy of a system. Its accounts and certificates keep
  the name that the environment knows.

Every user, group, machine and service account of the domain has a SID of its own.
The RIDs of machines and service accounts start at 100000, above those of users and
groups. Only `krbtgt` has its well-known one, 502. A virtual account has the SID that
Windows computes from the service's name, so it is the same on every host. Accounts of
a Unix host or an object store have none.

Each identity has its own RNG, seeded from the `security` seed and its name, and
SIDs follow list order. A host added at the end therefore leaves the identities of the
others as they were. It joins the lists it belongs to, such as the hosts of its tier's
accounts and the members of `Domain Computers`. An account that comes with it can also
get access to an existing vault: to read one of its tier, or to write to the last one when
the store has no vault left.

Never add a field for a secret value, a simulated one included. Snapshots of the
environment reach other processes, and a value that looks like a leaked secret
sets off scanners.

## Machine relationships

A late stage of `GenerateEnvironment` fills `Relationships`.
[environment.md](environment.md#relationships) describes what they are. The list
holds only the ones that were drawn. Do not read it directly:
`NewRelationshipGraph` adds the ones that the environment tells in another way.
`Environment.RelationshipGraph` builds that graph once and shares it.

| Drawn, in `Environment.Relationships` | Derived by the graph, from |
|---------------------------------------|----------------------------|
| Programs to databases, caches and other programs | Object store use, from `ServiceAccounts` and `AccessPolicies` |
| Load balancers to web servers, users to either | Domain controller replication, from `Directory` |
| Hosts to domain controllers | DNS, Kerberos, LDAP and SMB to the domain controller in use, from those |
| Database and array replication, and which array holds what | Hyperconverged clusters, from `ClusterName` |
| Backups | Time synchronization, from `Clock.Upstream`, and certificate enrollment, from `CAHost` |
| Core and access switches, and VPN gateways | Top-of-rack switches, from `Location` |
| | A `TalksTo` for every other relationship with a protocol, except to a standby |

```go
graph, err := datagen.NewRelationshipGraph(env)
if err != nil {
    return err
}
for r := range graph.From("system/thor-web-01", datagen.DependsOn) {
    fmt.Println(r.From.Software, r.Requirement, r.To.MachineID) // "Node.js database system/odin-db-02"
}
for _, impact := range graph.Affected(datagen.Endpoint{MachineID: "storage_system/HPE-B9E1CE56E9"}) {
    fmt.Println(impact.On, impact.Requirement, impact.Effect)
}
```

A graph does not change, and any number of goroutines can use it. Build it once
and keep it: on 1,000 hosts that takes tens of milliseconds, while a lookup takes
well under a microsecond and `Affected` a few microseconds for most machines.

- **Direction.** `From` lists what a machine depends on or talks to, and `To`
  what depends on it or talks to it. In a `TalksTo`, `From` is always the client.
  In the others, `OpenedByTarget` tells when the target connects to the source,
  as a PostgreSQL standby does to its primary.
- **Traffic.** `TalksTo` is complete, so a consumer of conversations needs no
  other type. Both ends can be on one machine, and then nothing crosses the
  network. A standby gets no traffic from those that would fall back on it. When
  the target in use fails, take the `DependsOn` with `Standby` from the same
  `From` and `Requirement`.
- **Alternatives.** `DependsOn` relationships with the same `From` and
  `Requirement` are alternatives, and `Needed` of them have to work. Different
  requirements must each be met. Do not follow single relationships to find out
  what fails. Use `Affected`, which counts.
- **Failures.** `Affected` takes everything that has failed at once, so it knows
  when both of a pair are gone. It returns every requirement that is unmet as a
  result, including those of machines further along. A failed machine takes its
  software along. Failed software leaves the machine working.
- **Circles.** Two machines can depend on each other, as can hyperconverged
  nodes. Domain controllers replicate both ways. `Affected` handles circles. A
  walk of your own needs to remember where it was.
- **Power.** A power feed is not a machine. Get the machines from
  `PhysicalLayout`, leave out those that `Hardware.Runs` without the feed, and pass
  the rest to `Affected`. One with a single power supply stops, also when its rack
  has another feed.

`NewRelationshipGraph` fails when a relationship breaks one of
[the rules](environment-schema.md#rules-for-relationships), such as one that names a
machine or software that is not there. It also fails on more than 100 top-of-rack
switches in one rack, and on a hyperconverged cluster that is larger than
[its type](environment-schema.md#types-of-hyperconverged-clusters) or the
[model of its HyperFlex nodes](environment-schema.md#hyperflex-models) allows, that mixes
nodes which cannot be together, or whose type or HyperFlex model Blitz does not know. A
generated or decoded environment always passes. It keeps a type it does not know,
so a later build can add one.

To add a relationship, first check whether the environment already implies it. If
so, derive it in `relationship_graph.go`. Otherwise draw it in
`relationship_assign.go` with `choose`, which keeps the other choices when a
machine is added. Give it a port only from the vendor's documentation or the IANA
registry.

## Change events

With `EnvironmentOpts.Changes` set, a late stage of `GenerateEnvironment` fills
`ChangeEvents`, in order of time. [environment.md](environment.md#change-events)
describes what they are. The rest of the environment stays as it was before the
first event, so a consumer that wants to know the present version of something has
to go through the events up to now.

```go
for _, c := range env.ChangeEvents {
    fmt.Println(c.Time, c.Kind, c.Target.MachineID, c.Target.Software, c.From, c.To) // "... upgrade system/thor-web-01 nginx 1.24.0 1.26.1"
}
```

- `Outage` is how long the target is down from `Time` on, and `End` when that is
  over. `Rate`, `ErrorShare` and `Latency` hold from then on, for `Lasts` or for
  good. A consumer can apply an event of a kind it does not know.
- `UserPrograms` has the program in each runtime with its version before the first
  event, also when no release of it fits into the run.
- `internal/dispatch` turns the events into the effects that generators follow (see
  [Machine State](architecture.md#machine-state)).
- `releases.go` has the later releases of each product and operating system, with
  the vendor's page for each. Add only releases that a vendor has published. When you
  change a version in the application templates or the operating system pools,
  update the list as well. `TestReleaseListsAreInOrder` checks that they fit.
- `ValidateChangeEvents` refuses an event that is out of order, that happens to a
  machine or software that is not there, or that has a value outside its range. A
  generated or decoded environment always passes.

## Failures

With `EnvironmentOpts.Failures` set, the last stage of `GenerateEnvironment` fills
`Failures`, in order of time. [environment.md](environment.md#failures) describes
them. The list holds only the root failures. `Consequences` derives what fails in
turn from the relationships and the machines, so every instance that has the
environment gets the same result:

```go
consequences, err := datagen.Consequences(env)
if err != nil {
    return err
}
for _, c := range consequences {
    fmt.Println(c.From, c.Until, c.On.MachineID, c.On.Software, c.State, c.Causes) // "... system/thor-web-01 nginx failing [failure-2]"
}
```

- `Failure.Begin` and `End` limit the time in which `State` holds. Before `Begin` the
  targets are only degraded, for `Lead`. A `Component` still works then, and counts
  errors.
- `FailureState.Silent` tells whether telemetry comes from something in the state.
- `Consequence.Causes` are the IDs of the failures behind it.
- `Failure.Component` is what broke in the one target, and `Feeds` are the power feeds
  that are off. Such a failure is `degraded`, or `down` when it always stops its targets:
  a processor, a memory module, both feeds of a rack, or a site. For the others,
  `Consequences` finds the machines that stop or are cut off, alone or with another
  failure (`Combined`), and says in `Parts` what they lack (`failure_hardware.go`). The
  `Hardware` decides that. For the network ports the kind of machine does too, the model of
  an array and the `Uplink` of an edge gateway: `hasOtherPorts` names the machines with
  ports that are not simulated. A new kind of machine with such ports needs a case there.
- `internal/dispatch` turns both into the effects that generators follow (see
  [Machine State](architecture.md#machine-state)). No generator has failure logic of
  its own.
- To add a kind, add a candidate to its class in `failures.go`, with a yearly rate and
  a repair time. Name the source, or say that it is an assumption, there and in
  environment.md. If it needs a new requirement, `symptomOf` in `failure_cascade.go`
  decides what missing that one does.
- `EnvironmentOpts.Bind` binds the generators just before the failures are planned, so
  that one of those shows in what a generator describes (`failure_reach.go`). Without
  it the plan depends on the seed alone. `FailuresOnGenerators` returns the ones that
  show. With `EnvironmentOpts.Partitions`, `Bind` runs once for each instance, and
  the plan tries to have one failure show on each (`failure_partitions.go`). Nothing stays bound then.
  `FailuresOnGenerators` needs `GeneratorBinding.Program`, `ShowsComponents` and
  `ShowsErrors`, so a new generator whose records can report errors goes into
  `ShowsErrors` in `internal/config/placement.go`. One that tells of a program's calls
  to a database goes into `ShowsCalls` there, and one that tells how long things take
  into `ShowsLatency`.
- `ValidateFailures` refuses a failure that is out of order, that happens to a machine
  or software that is not there, or that has a value outside its range. A generated or
  decoded environment always passes.

## Traffic

With `EnvironmentOpts.Traffic` set, `Environment.Traffic` has the origin in time and
the seed of the connections between the machines. The origin is
`EnvironmentOpts.Now`, as for the change events. `internal/traffic` works the
connections out from that and the relationship graph. [traffic.md](traffic.md)
describes what they are.

## Partitions

With `EnvironmentOpts.Partitions`, `GenerateEnvironment` divides the machines among
the Blitz instances it names. [coordination.md](coordination.md#partitions) says
how. `NewPartitionMap` answers who speaks for a machine:

```go
partitions, err := datagen.NewPartitionMap(env)
if err != nil {
    return err
}
partitions.Owner("system/thor-web-01") // "east-1", or "" without partitions
for _, m := range partitions.Machines("east-1") {
    fmt.Println(m.ID)
}
```

The map does not change, and any number of goroutines can use it. Build it once.
`Owner` does not allocate, so it can run for every record.

`Environment.SpeakFor` limits `SystemFor`, `ApplianceFor`, `FlowExporterFor` and
`Place` to one instance's machines. Nothing else is limited: `Machines`, the
relationship graph and the lists still hold the whole environment. Code that picks
the machine a record is about has to use those functions or ask the map.

The hosts and devices that `RequiredHosts`, `RequiredVendors`, `RequiredRouters` and
`RequiredKinds` ask for are there once for each instance. They are drawn after
the fleet, instance by instance and from RNGs of their own, so an instance added
at the end of the list changes no other machine. Keep it so: a new draw for
partitions belongs in `partition_assign.go`, after the fleet.

With two or more partitions and failures on, `crossPartitions` in
`failure_partitions.go` tries to make at least one failure stop something in another
partition than its own. It takes the place of a drawn one, or comes on top when fewer
than asked for were drawn, and has an RNG of its own. A few plans have no room for one.
`FailuresReaching` and `ChangesReaching` return what other instances' failures and
change events do in the partition of one.

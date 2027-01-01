# Environment Wire Schema

When a [simulated environment](environment.md) leaves the Blitz process, it
travels as one protobuf message: `blitz.environment.v1.Environment`, defined in
[`environment.proto`](../proto/blitz/environment/v1/environment.proto). Every
process boundary uses this message, so there is one shape to learn and one to
keep stable. The comments in the `.proto` file describe each field.

- **Go**: import `github.com/observiq/blitz/proto/blitz/environment/v1`. The
  generated code is committed.
- **Other languages**: generate from the `.proto` file. It imports only
  `google/protobuf/timestamp.proto`, which protobuf toolchains include.

Inside Blitz, `internal/envwire` converts to and from `datagen.Environment`:

```go
pb, err := envwire.ToProto(env)  // the wire message, to embed in another one
b, err := envwire.Marshal(pb)    // or its bytes

pb, err = envwire.Unmarshal(b)
env, err = envwire.FromProto(pb)
```

## Versions

`schema_version` is the version of what the message means. It is `1` today, and
a writer always sets it. A reader follows two rules:

- **Unknown version**: reject the message when `schema_version` is `0` (not set)
  or newer than the newest version the reader knows. The fields may still parse,
  but the reader would misunderstand them. In Go this is
  `envwire.ErrUnsupportedVersion`.
- **Unknown field**: ignore it and use the rest. A newer writer may add fields
  at any time without changing the version. A process that passes the message on
  forwards the message it received, because converting it to a
  `datagen.Environment` and back drops the fields it does not know.

| Change | What to do |
|--------|------------|
| Add a field or message | Keep the version. |
| Change what an existing field means | Raise `SchemaVersion` in `internal/envwire`, and read both meanings. |
| Remove, renumber, rename or retype a field | Not allowed in `v1`. It needs a new `blitz.environment.v2` package. |

`make proto-breaking` fails on the changes in the last row.

## What a reader can rely on

- **List order is significant.** Blitz picks the host a generator describes by
  its position in the list, and by the system's `built_for_apps`. A decoded
  environment therefore gives the same hosts as the original, once the reader
  has [bound its generators](#generators-and-their-machines).
- **References are names.** `username` refers to a `User`, `sid` to a `User`,
  `Group` or `ComputerAccount`, `subnet_id` to a `Network`, `system_ref` to a `System` by hostname,
  a clock's `upstream` to a `TimeServer` or `System` by hostname, and a
  `location` to the `Site` and what is in it, and a relationship's `machine_id`
  to a machine of any kind by kind and name. The security messages refer to users by
  `username`. The field's comment says which.
  Blitz refuses to encode or decode an `admin_username` that names no user in the
  message, a clock whose `upstream` has no clock or whose `stratum` is not one
  more than its upstream's, a `location` in a place that is not in `sites`, that
  does not fit in its rack or that another machine fills, an IP or MAC address
  that two machines have or that is not valid, a multicast address, an IPv6 address with a
  zone or with an IPv4 address in it, an IP address that is reserved in the subnet that its
  `subnet_id` names or not in it, a `subnet_id` that names no network, a network with
  machines whose `gateway` is no address or whose range is not valid or smaller than a /29
  (IPv4) or /64 (IPv6), a group, account, credential,
  certificate, role or vault that refers to something missing, or a relationship
  with a machine or software that is not there.
  The entries of `relationships` have [rules of their own](#rules-for-relationships).
  It also refuses more than 100 top-of-rack switches in one rack, and a hyperconverged
  cluster that [its type](#types-of-hyperconverged-clusters) or the
  [model of its HyperFlex nodes](#hyperflex-models) does not allow.
- **`domain.type` is `windows` or `samba`.** An environment without the field comes from
  a Blitz that knew only Windows domain controllers. A
  [Samba domain](environment.md#samba-domains) has no `ca`. Blitz refuses any other type and
  a Samba domain with a `ca`.
- **The names of the domain are valid.** `domain.name`, `domain.forest_name` and
  `dns_suffix` follow the [rules for a domain name](environment.md#domain), without a dot
  at the end. `domain.netbios_name` has at most 15 letters, digits and hyphens. Blitz
  refuses others, and a `domain` without a `name`.
- **`domain` and `directory` can be missing.** The environment is then in no
  [domain](environment.md#domain): `groups` is empty, a `System` has no `domain`,
  `ou_path` or `cert`, and a `User` no `sid`, `upn` or `dn`. `dns_suffix` is set either
  way, except by an older Blitz.
- **`start` is when every machine booted**, unless a simulated reboot came later. It is
  the launch of the Blitz that built the environment, so all readers count the same
  uptime. A program that converts an environment it has built calls
  `Environment.SetLaunched` before. When `start` is not set, nobody knows. An older Blitz
  does not send it. Blitz refuses one outside the years 1970 to 2200.
  A Blitz whose clock is still before `start` when it joins counts from that moment, so
  that no uptime is negative.
- **Clock values have limits.** Blitz also refuses a clock with a value outside
  the range that the field's comment gives. An unset `poll_seconds` is 0, which
  is outside.
- **`relationships` is not the whole graph.** It lists only what no other field
  tells. Domain controller replication, for example, follows from `directory`.
  In Go, `datagen.NewRelationshipGraph` adds the rest.
  [environment.md](environment.md#relationships) tells which are which.
- **`user_programs` are as before the first event.** There is one for each runtime that
  such programs run in, whether or not a machine has it or a `deploy` releases it. An
  environment without change events has none.
- **`change_events` are not applied.** The rest of the message is as it was before
  the first one. Blitz refuses events that are not in order of time, outside the years
  1970 to 2200, that happen to a machine or software that is not there, or that have a
  `rate`, `latency` or `peer_rate` above 1000. When several hold at once, their combined
  factors stop at 1000 too. A reader can meet a `kind` that it does not know, and still
  apply its other fields.
- **`hardware` says 0 for a number that is not known.** That goes for the `watts` of a
  supply and the `bytes` of a disk, for `min_watts` and `max_watts` together, and for
  `inlet_min_celsius` and `inlet_max_celsius` together. With only one of a pair, leave out both, since Blitz
  refuses a maximum below its minimum. A machine without a fan in its
  `components` may have fans that nobody publishes.
- **`hardware` has to fit together.** `supplies_needed` is at least 1 and at most the
  number of power supplies, and 0 only when there are none. Each component has a `type`
  and an `id` of its own, a `parent` that is there, and a `feed` that is in the
  machine's rack. The numbers of a component are not negative, nor are the watts
  of the machine. A lowest air temperature can be. Blitz also refuses a system
  with more than 8192 `cpu_cores`, 268435456 `memory_mb` or 1073741824 `disk_gb`.
- **`failures` holds only root failures.** What fails in turn follows from the
  relationships and from each machine's `hardware`, and a reader derives it. In Go,
  `datagen.Consequences` does. [Components and power](environment.md#components-and-power)
  has the rules for a machine that loses parts. One of them needs more than `hardware`: a
  machine whose `network` components have all failed is cut off, unless its data goes
  through ports that are not in the schema. Those machines are the ones in `hci_nodes` and
  `mainframes`, a storage system with the `model` `Alletra MP X10000`, and an edge gateway
  with the `uplink` `lte`. Blitz refuses failures that are not in order of time,
  outside the years 1970 to 2200, that happen to a machine or software that is not
  there, that have a `rate` or `latency` above 1000, or that name a `component` their
  target does not have. A `kind` can be new to a reader, but `state` is one of the
  four in the schema.
- **`traffic` holds no connections.** It has only their origin in time and their
  seed. `internal/traffic` works them out. See [traffic.md](traffic.md). Blitz
  refuses a `start` that is not set, not in the years 1970 to 2200, or before the
  `start` of the environment. The machines booted at that one. This one is a little
  later, when the environment was built, and an older Blitz takes it for both.
- **`partitions` is all or nothing.** When there are any, every machine is in
  exactly one, by kind and name. Blitz refuses to encode or decode anything else.
  A reader that speaks for one instance calls `Environment.SpeakFor` with its
  name before it binds its generators. See
  [Partitions](coordination.md#partitions).
- **Vocabularies are open.** Values such as `role`, `arch` and `vendor` are
  strings, not enums, so a new operating system or vendor is not a schema
  change. Expect values you do not know. A few values have to be ones that Blitz knows,
  such as the [type of a hyperconverged cluster](#types-of-hyperconverged-clusters) or
  the `effect` and `transport` of a [relationship](#rules-for-relationships). This page or
  the comment of the field says so for each of them.
- **Empty and missing lists are the same.** Both read back as `nil` in Go. A
  message that is not set does differ from an empty one: a network device
  without `firewall` has no firewall.
- **Times are UTC instants** with nanosecond precision. A time that is not set
  reads back as Go's zero time.
- **Integers are 64-bit.** On a 32-bit platform, Blitz rejects a value that does
  not fit rather than truncate it.

The same environment always encodes to the same bytes in one build of Blitz.
With a fixed seed and a fixed `EnvironmentOpts.Now`, so does a regenerated one.
Protobuf does not promise the same bytes across library versions or languages,
so compare decoded messages, not bytes, between processes.

A default environment is about 130 KB on average, or 170 KB with a domain, and larger
when its arrays have many drives. One with 1,000 systems and 5,000 users is about 3.7
MB, or 6 MB with a domain. Check that against the message size limit of the transport:
by default 1 MB for NATS and 4 MB for a gRPC receiver.

## Types of hyperconverged clusters

The `hci_nodes` with one `cluster_name` form a cluster. Its software, the `os` of the
nodes, and their `hypervisor` together are its type, which decides how many nodes it can
have and how many of them it can lose. With HyperFlex, the model of the nodes decides how
many it can have. The versions of the two do not matter. Write the values as they are here:

| `os.vendor` | `os.family` | `hypervisor.type` | Most nodes | Source |
|-------------|-------------|-------------------|------------|--------|
| `Cisco` | `HX Data Platform` | `esxi` | By the model of the nodes, see below | [HyperFlex models](#hyperflex-models) |
| `Nutanix` | `AOS` | `nutanix-ahv` | 32 | [AOS 6.8](https://www.nutanixbible.com/5a-book-of-ahv-architecture.html) |
| `Nutanix` | `AOS` | `esxi` | 48 | [AOS 6.8](https://www.nutanixbible.com/6a-book-of-vsphere-architecture.html) |
| `VMware` | `vSAN` | `esxi` | 64 | [vSAN 9.1](https://www.vmware.com/docs/vmw-vsan-design-large-vs-small) |

### HyperFlex models

The `model` of each HyperFlex node says how large its cluster can be, without compute-only
nodes. Write it as it is here. With nodes of several limits, the lowest counts.

| `model` | Most nodes | Source |
|---------|------------|--------|
| `HX220C-M5SX`, `HXAF220C-M5SX`, `HX240C-M5SX`, `HXAF240C-M5SX`, `HXAF220C-M5SN`, `HX220C-M6S`, `HXAF220C-M6S`, `HXAF220C-M6SN`, `HX240C-M6SX`, `HXAF240C-M6SX`, `HXAF240C-M6SN`, `HX225C-M6S`, `HXAF225C-M6S`, `HX245C-M6SX`, `HXAF245C-M6SX`, `HXAF240C-M5SN` | 32 | [HX Data Platform 5.5][hx55] |
| `HX220C-M4S`, `HXAF220C-M4S`, `HX240C-M4SX`, `HXAF240C-M4SX` | 32 | [HX Data Platform 5.0][hx50], [product IDs][hxm4] |
| `HX240C-M5L`, `HX240C-M6L` (large form factor drives) | 16 | [HX Data Platform 5.5][hx55] |
| `HX240C-M5L` with a drive of 12 TB or more | 8 | [Validated design 4.0][hx40] |
| `HX-E-220M5SX`, `HXAF-E-220M5SX`, `HX-E-240-M5SX`, `HXAF-E-240-M5SX`, `HX240C-M5SD`, `HXAF240C-M5SD` (M5 Edge) | 4 | [Edge data sheet][hxedge], [product IDs][hxpids] |
| `HX-E-220M6S`, `HXAF-E-220M6S`, `HX-E-220-M6S`, `HXAF-E-220-M6S`, `HX-E-225M6S`, `HXAF-E-225M6S`, `HX-E-240-M6SX`, `HXAF-E-240-M6SX`, `HX-E-245-M6SX`, `HXAF-E-245-M6SX` (M6 Edge) | 4 | [Edge installation guide][hxm6e], [HX220 spec sheet][hx220m6e] |

- The nodes with large form factor drives cannot be in one cluster with the others, as
  the [validated design for 4.0][hx40] says.
- Cisco has more rules for the nodes of one cluster, which Blitz does not check: all are
  HX220 or all HX240, all have the same type (hybrid, all-flash or all-NVMe), and M6 nodes
  all have Intel or all AMD processors. See the [administration guide for 5.0][hx50mix].
- Blitz generates `HX220C-M5SX`, `HX240C-M5SX` and `HXAF240C-M5SX`.
- Cisco also limits a cluster without Fabric Interconnects to 12 nodes. The environment
  does not say how a cluster is connected, so that limit is not checked.
- The validated design for 4.0 has 16 for the all-NVMe nodes. Release
  [4.0(2b)][hx402b] raised that to 32.
- The table has the models of releases 5.0 and 5.5 that have a product ID. An Edge cluster
  of M4 nodes, or of `HX220C-M5SX` and `HXAF220C-M5SX`, cannot be told apart from another one
  with these IDs, so it has their limit of 32.
- Cisco writes that an Edge cluster which grows beyond 4 nodes becomes a cluster without
  Fabric Interconnects. Blitz takes nodes with an Edge product ID as an Edge cluster.

[hx55]: https://www.cisco.com/c/en/us/td/docs/hyperconverged_systems/HyperFlex_HX_DataPlatformSoftware/release-guidelines-and-support-timeline/b-recommended-hx-data-platform-sw-releases/m-software-requirements-5-5.pdf
[hx50]: https://www.cisco.com/c/en/us/td/docs/hyperconverged_systems/HyperFlex_HX_DataPlatformSoftware/release-guidelines-and-support-timeline/b-recommended-hx-data-platform-sw-releases/m-software-requirements-5-0.pdf
[hxm4]: https://www.cisco.com/c/en/us/td/docs/hyperconverged_systems/HyperFlex_HX_DataPlatformSoftware/hyperflex-drive-compatibility/b-hx-drive-compatibility-guide/m-drive-compatibility-matrix-for-m4-sed-nodes.html
[hxm6e]: https://www.cisco.com/c/en/us/td/docs/hyperconverged_systems/HyperFlex_HX_DataPlatformSoftware/HyperFlex_Installation_Guide_for_Intersight/b_HyperFlex_Installation_Guide_for_Intersight/m_edge_installation.html
[hx220m6e]: https://www.cisco.com/c/dam/en/us/products/collateral/hyperconverged-infrastructure/hyperflex-hx-series/hyperflex-hx220-m6-edge-spec-sheet.pdf
[hx40]: https://www.cisco.com/c/en/us/td/docs/unified_computing/ucs/UCS_CVDs/hx_4_vsi_vmware_esxi.html
[hx50mix]: https://www.cisco.com/c/en/us/td/docs/hyperconverged_systems/HyperFlex_HX_DataPlatformSoftware/AdminGuide/5-0/b-hxdp-admin-guide-5-0/m_expand_the_cisco_hx_cluster.html
[hx402b]: https://www.cisco.com/c/en/us/td/docs/hyperconverged_systems/HyperFlex_HX_DataPlatformSoftware/Cisco_HXDataPlatform_RN_4_0.html
[hxedge]: https://www.cisco.com/c/en/us/products/collateral/hyperconverged-infrastructure/hyperflex-hx-series/hyperflex-hx240C-edge-m5-node.html
[hxpids]: https://www.cisco.com/c/en/us/td/docs/unified_computing/ucs/UCS_CVDs/hx_edge_4_5_aci_terraform.html

### Node failures

The vendors document how many nodes a cluster can lose and still serve its data. Where the
administrator can choose, this is the default. A cluster of one node can lose none:

| Type | Two nodes | Three or four | Five or more | With more lost | Source |
|------|-----------|---------------|--------------|----------------|--------|
| HyperFlex | 1 | 1 | 2 | The cluster shuts down | [Administration guide 6.0](https://www.cisco.com/c/en/us/td/docs/hyperconverged_systems/HyperFlex_HX_DataPlatformSoftware/AdminGuide/6-0/b-hxdp-admin-guide-6-0/m_hxcluster_overview.html), [shutdown](https://www.cisco.com/c/en/us/support/docs/hyperconverged-infrastructure/hyperflex-hx-data-platform/214512-handy-hyperflex-tidbits-you-would-want-t.html), [two nodes](https://www.cisco.com/c/en/us/products/collateral/hyperconverged-infrastructure/hyperflex-hx-series/whitepaper-c11-741999.html) |
| Nutanix, with either hypervisor | 1 | 1 | 1 | The cluster is down, which has no source | [Default](https://portal.nutanix.com/page/documents/details?targetId=Prism-Central-Guide-vpc_2024_3_1:mul-create-cluster-pc-t.html), [sizes](https://portal.nutanix.com/page/documents/details?targetId=Web-Console-Guide-Prism-v7_6%3Awc-1nor1d-cft-c.html) |
| vSAN | 1 | 1 | 1 | Some objects are inaccessible, and the nodes are degraded | [Default policies](https://techdocs.broadcom.com/us/en/vmware-cis/vsan/vsan/8-0/vsan-administration/using-vsan-policies/about-the-vsan-default-storage-policy.html), [vSAN FAQ](https://www.vmware.com/docs/vmw-vsan-faqs) |

- **Two nodes** need a witness outside of the cluster with all three vendors. The
  environment does not have it, and Blitz takes it as there.
- **HyperFlex** has this with the replication factor 3, which Cisco recommends for
  production, and its default access policy, lenient.
- **vSAN** has two documented defaults for the Express Storage Architecture: one failure,
  and two from six hosts on. The environment does not say which one a cluster has, so
  Blitz takes the lower one, which is also the default of the Original Storage Architecture.

Blitz refuses to encode or decode an environment with a cluster of another type
or of none, with a HyperFlex model that is not in the table, with nodes of different types
or of small and large form factor drives in one cluster, or with more nodes than the type
or the models allow. That holds for a document written by hand as well as for one from Blitz.

To add a type, add it to `hciClusterRules` in `internal/datagen/hci.go` with its sources,
and to these tables. A HyperFlex model goes into `hyperFlexModels` there. A Blitz without
it refuses environments that have such a cluster.

## Rules for relationships

Blitz refuses to encode or decode a message in which an entry of `relationships` breaks one
of these rules:

- It has a `type`. `from` and `to` name machines of the message, and software that runs on
  them if they name any. They are not the same.
- No entry is there twice, except a `talks_to`.
- `port` is from 1 to 65535 and `transport` is `tcp` or `udp` when there is a `protocol`.
  Without one, both are unset.
- A machine that asks for the time, as the client of the protocol `ntp`, has a clock.
- A `talks_to` does not set `opened_by_target`.
- Only a `depends_on` sets `requirement`, `needed`, `effect` or `standby`. It always has a
  `requirement`, and its `effect` is `down` or `degraded`.
- Alternatives, which are the `depends_on` with the same `from` and `requirement`, all have
  the same `needed` and `effect`. Each has another `to`. `needed` is at least 1 and at most
  their number, and at least one of them is not a `standby`.

The rule for alternatives also counts each `depends_on` that Blitz derives from other
fields. An entry that is the same as a derived one in every field is allowed. Three
requirements have derived alternatives:

| Requirement      | Derived from                            | `needed`                                                      | `effect`                        |
|------------------|-----------------------------------------|---------------------------------------------------------------|---------------------------------|
| `network`        | The top-of-rack switches of the rack    | 1                                                             | `down`                          |
| `cluster`        | The other nodes of the cluster          | All but [what it can lose](#types-of-hyperconverged-clusters) | `down`, or `degraded` with vSAN |
| `object_storage` | The `object_store` of a service account | 1                                                             | `degraded`                      |

A service that belongs to an application on the same machine counts as that application
here: `postgresql` as PostgreSQL, `W3SVC` as Internet Information Services, and
`MSSQLSERVER` as Microsoft SQL Server 2019.

## Generators and their machines

The message describes the machines, not the generators that run on them. Which
machine a generator gets, including one placed with `machine`, follows from the
environment and the `generators` list together. So a reader works it out again
from its own list:

```go
env, err := envwire.FromProto(pb)
err = dispatch.BindGenerators(env, generators)
```

- Call it once per decoded environment, before anything else looks up a machine.
  Without it, placed generators can land on different machines, and
  `Environment.GeneratorsOn` returns nothing.
- With the same `generators` list as the sender, in the same order, every
  generator gets the same machine as in the sender. A reader that runs only some
  of them still passes the whole list, because entries of one type take their
  machines in order.
- It fails when the environment has no machine that suits a generator, or no
  separate one for each placement. That happens only when the environment was
  built for another list.

`dispatch.BuildEnvironment` does this for an environment it builds. It is not
for a decoded one, since it generates a new fleet.

## Trace context

`trace_context` carries the W3C `traceparent` and `tracestate` header values of the
span in which the snapshot was built, so a reader's span can link to it. The schema
only carries them. `ToProto` leaves the field unset, and a builder that is tracing
fills it in. Whoever passes the snapshot on leaves the field as it is. A reader
ignores a value it cannot parse.

Over NATS the same values are also in the message headers. See
[Coordinating Several Instances](coordination.md#trace-context) for how the two
stay consistent.

## What stays off the wire

Everything reachable from `datagen.Environment` is on the wire, except:

| Field | Reason |
|-------|--------|
| `Environment.mu` | A lock, meaningless in another process. |
| `Environment.behind` | When a process joined by its own clock, if that was before `start`. The reader finds its own. |
| `Environment.hostPicks`, `Environment.devicePicks`, `Environment.machinePicks` | The machine each configured generator describes. The reader redoes it for its own generators. |
| `Environment.graph` | A cache of what the rest tells. The reader builds its own. |
| `Environment.bindings` | The generators each machine runs in the sending process. The reader records its own. |
| `Environment.own`, `Environment.instance` | The machines the sending process speaks for, and its name. The reader sets its own. |

A field may stay off the wire for one of two reasons: it only means something
inside the process (a lock, a cache, a file handle, which generators the process
runs), or it is a real secret, one that grants access to something outside the
simulation. No message carries a secret value, not even a simulated one: the
certificate messages hold no key material, and a `Credential` describes a password
or key without its value. Keep it so, because snapshots reach other processes and
their logs.

## Adding a field

1. Add the field to the datagen struct.
2. Add it to the matching message in `environment.proto`, with an unused number
   and a comment. Name it as the Go field in snake_case (`OUPath` is `ou_path`).
   Use plain protobuf types: `int64` for a Go `int`, `string` for a string type,
   `google.protobuf.Timestamp` for a time, and a repeated message instead of a
   `map`, since map order is not stable across languages.
3. Run `make proto`, which lints the schema and regenerates the Go code.
4. Copy the field in both `encode.go` and `decode.go` in `internal/envwire`.

`TestEveryFieldIsOnTheWire` walks the datagen structs and fails until the field
is converted in both directions. If the field must stay off the wire, add it to
`excluded` in that test and to the table above, with the reason. A new pointer
to a user goes in `references`, next to it.

| Command | What it does |
|---------|--------------|
| `make proto` | Lints the schema and regenerates the Go code. |
| `make proto-check` | Also fails when the committed code is out of date. CI runs it. |
| `make proto-breaking` | Fails when the schema breaks existing readers or writers, compared with where the branch left `main`, or with the commit in `PROTO_BASE`. CI compares a pull request with its base branch. |

The tools run at pinned versions through `go run`, so there is nothing to
install. The first run compiles [buf](https://buf.build), which takes a few
minutes.

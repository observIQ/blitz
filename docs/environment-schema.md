# Environment Wire Schema

When a [simulated environment](environment.md) leaves the Blitz process, it
travels as one protobuf message: `blitz.environment.v1.Environment`, defined in
[`environment.proto`](../proto/blitz/environment/v1/environment.proto). Every
process boundary uses this message, so there is one shape to learn and one to
keep stable. The comments in the `.proto` file describe each field. The
[plugin interface](plugin-interface.md) carries it to plugins.

- **Go**: import `github.com/observiq/blitz/proto/blitz/environment/v1`. The
  generated code is committed.
- **Other languages**: generate from the `.proto` file. It imports only
  `google/protobuf/timestamp.proto` and `google/protobuf/any.proto`, which protobuf
  toolchains include.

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
  that two machines have, a multicast address, an IP address that is reserved in the
  subnet that its `subnet_id` names or not in it, an account, credential,
  certificate, role or vault that refers to something missing, or a relationship
  with a machine or software that is not there.
  It also refuses more than 100 top-of-rack switches in one rack, and a hyperconverged
  cluster that [its type](#types-of-hyperconverged-clusters) does not allow.
- **`domain.type` is `windows` or `samba`.** An environment without the field comes from
  a Blitz that knew only Windows domain controllers. A
  [Samba domain](environment.md#samba-domains) has no `ca`.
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
- **`hardware` says 0 for what is not known.** A machine without a fan in its
  `components` may have fans that nobody publishes. Blitz refuses hardware with two
  components of one `id`, a `parent` that is not there, a `feed` that is not in the
  machine's rack, or more `supplies_needed` than there are. It also refuses a system
  with more than 8192 `cpu_cores`, 268435456 `memory_mb` or 1073741824 `disk_gb`.
- **`failures` holds only root failures.** What fails in turn follows from the
  relationships and from each machine's `hardware`, and a reader derives it. In Go,
  `datagen.Consequences` does. Blitz refuses failures that are not in order of time,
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
- **`extra_identities` can hold any type.** [Plugins](plugin-interface.md#contributing-to-the-environment)
  contribute them, and Blitz passes them on unread. Skip the types that you do not know.
- **Vocabularies are open.** Values such as `role`, `arch` and `vendor` are
  strings, not enums, so a new operating system or vendor is not a schema
  change. Expect values you do not know. Only a hyperconverged cluster of an unknown
  type has to [name its limits](#types-of-hyperconverged-clusters).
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

A default environment is about 110 KB, or 150 KB with a domain. One with 1,000
systems and 5,000 users is about 3.6 MB, or 6 MB with a domain. Check that against
the message size limit of the transport: by default 1 MB for NATS and 4 MB for a
gRPC receiver.

## Types of hyperconverged clusters

The `hci_nodes` with one `cluster_name` form a cluster. Its software, the `os` of the
nodes, and their `hypervisor` together are its type, which decides how many nodes it can
have and how many of them it can lose. The versions of the two do not matter. Write the
values as they are here:

| `os.vendor` | `os.family` | `hypervisor.type` | Most nodes | Source |
|-------------|-------------|-------------------|------------|--------|
| `Cisco` | `HX Data Platform` | `esxi` | 32, without compute-only nodes | [HX Data Platform 5.5](https://www.cisco.com/c/en/us/td/docs/hyperconverged_systems/HyperFlex_HX_DataPlatformSoftware/release-guidelines-and-support-timeline/b-recommended-hx-data-platform-sw-releases/m-software-requirements-5-5.html) |
| `Nutanix` | `AOS` | `nutanix-ahv` | 32 | [AOS 6.8](https://www.nutanixbible.com/5a-book-of-ahv-architecture.html) |
| `Nutanix` | `AOS` | `esxi` | 48 | [AOS 6.8](https://www.nutanixbible.com/6a-book-of-vsphere-architecture.html) |
| `VMware` | `vSAN` | `esxi` | 64 | [vSAN 9.1](https://www.vmware.com/docs/vmw-vsan-design-large-vs-small) |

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

If the administrator chose another number, each node of the cluster has it as
`max_failed_nodes`. It can be 0, or up to these:

| Type | Two to four nodes | Five or six | Seven or more | Source |
|------|-------------------|-------------|---------------|--------|
| HyperFlex | 1 | 2 | 2 | As above |
| Nutanix, with either hypervisor | 1 | 2 | 2 | [Creating a cluster](https://portal.nutanix.com/page/documents/details?targetId=Prism-Central-Guide-vpc_2024_3_1:mul-create-cluster-pc-t.html) |
| vSAN | 1 | 2 | 3 | [Policies](https://techdocs.broadcom.com/us/en/vmware-cis/vsan/vsan/8-0/vsan-administration/using-vsan-policies/about-vsan-policies.html), [hosts for each](https://techdocs.broadcom.com/us/en/vmware-cis/vcf/vcf-9-0-and-later/9-0/vsan-deployment-administration-and-monitoring/vsan-planning-and-deployment/designing-and-sizing-a-virtual-san-cluster/design-considerations-for-a-virtual-san-cluster.html) |

A cluster of another type, such as one from a [plugin](plugin-interface.md), says both
itself. Each of its nodes has

- `max_cluster_nodes`, from 1 to 128, which is how large it can be,
- `max_failed_nodes`, from 0 to one less than it has, which is how many nodes it can lose.
  With more lost, it is down.

In a cluster of a type in the tables both can be missing. When `max_cluster_nodes` is there,
the lower of the two limits counts, so it never raises one.

Blitz refuses to encode or decode an environment with a cluster

- without a type, or of a type that is not in the tables when a node lacks
  `max_cluster_nodes` or `max_failed_nodes`,
- with nodes of different types, or that disagree on `max_cluster_nodes`,
- with `max_failed_nodes` in only some of its nodes, with different ones, or with one that
  is negative or more than such a cluster can lose,
- with more nodes than its limit.

That holds for a document written by hand as well as for one from Blitz.

To add a type, add it to `hciClusterRules` in `internal/datagen/hci.go` with its sources,
and to these tables. A Blitz without it refuses environments that have such a cluster,
unless its nodes have `max_cluster_nodes` and `max_failed_nodes`.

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

`trace_context` carries the W3C `traceparent` and `tracestate` header values, so
Blitz's own spans can continue on the other side of the boundary. The schema
only carries them. `ToProto` leaves the field unset, and a sender that is tracing
fills it in. A reader ignores a value it cannot parse.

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
| `make proto-breaking` | Fails when the schema breaks existing readers or writers, compared with where the branch left `main`. CI runs it. |

The tools run at pinned versions through `go run`, so there is nothing to
install. The first run compiles [buf](https://buf.build), which takes a few
minutes.

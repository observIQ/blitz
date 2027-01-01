# Coordinating Several Instances

Several Blitz instances can take part in one simulation. They find each other
over [NATS](https://nats.io) and describe the same
[simulated environment](environment.md): the same hosts, users, networks and
devices, down to the certificate dates.

Coordination is off by default. It needs a NATS server you run yourself, 2.2 or
newer, with default settings. JetStream is not used.

## Quick start

Start a server, then two instances with the same configuration except for
`instance`. On one computer, `metrics.port` has to differ as well, because an
instance does not start when its port is taken:

```bash
nats-server &
```

```yaml
generators:
  - type: hostmetrics
  - type: nginx
output:
  type: stdout
coordination:
  servers: ["nats://localhost:4222"]
  simulation: demo
  instance: a              # b on the other instance
  environmentProvider: a
  partitions: [a, b]
metrics:
  port: 9100               # 9101 on the other instance
```

The instance named by `environmentProvider` builds the environment. The others
wait for it, up to `startTimeout`, and can be started in any order.

Each instance describes hosts of its own. Without `partitions`, both would
describe the same two hosts, because they run the same generators.

## Dividing the work

There are two ways to divide a simulation. Blitz logs at startup which one is in
force.

| | Set | Each instance runs | A machine is described by |
|---|---|---|---|
| **By machine** | `coordination.partitions` | The same generators | One instance |
| **By generator** | nothing more | Different generators, such as logs on one and metrics and traces on the other | Every instance that has a generator for it |

Do not run the same type of generator on two instances without `partitions`. They
then describe the same host, and the destination gets its data twice.

### Partitions

`partitions` lists every instance of the simulation, the provider included. Use
the same list, in the same order, on all of them. Its length is the number of
instances, from one for several datacenters to several for one datacenter.

```yaml
environment:               # only on the provider, east-1
  counts:
    systems: 6000          # fills three datacenters
coordination:
  instance: east-1
  environmentProvider: east-1
  partitions: [east-1, east-2, west-1]
```

- **Every machine is in one partition**, of every kind and wherever it is. Each
  instance still knows the whole environment, so its records can name machines
  of the others, as a client or a database for example. Only the machine that a
  record is about, and comes from, is always one of its own.
- **Datacenters stay whole while there are enough.** With as many instances as
  datacenters, each has one. With fewer, some have several. With more, the
  datacenters with the most machines are shared by several instances. Offices and
  wiring closets belong to the datacenter at their site. How many datacenters
  there are follows from the size of the fleet, one for about every 2,700
  systems: see [Physical locations](environment.md#physical-locations).
- **It repeats.** The same list, environment settings and seeds give the same
  partitions.
- **Every partition suits the provider's generators**, and one of each kind that
  any generator can require. For the `hardware` generator, that is a machine of
  every kind, such as a storage array and a mainframe. What the fleet lacks is
  added in the instance's own datacenter, or at a field site for an edge gateway.
  So an environment grows with the number of instances: with the default settings,
  by about 20 to 30 machines for each after the first. Several `hardware` entries
  of one `kind` get a machine each. On an instance whose own list needs more
  machines than its partition has, entries of one type share a machine. Groups
  with a `machine` cannot: three groups that each need a domain controller, with
  only two there, end in an error that names the generators and the partition. To
  avoid both, list the same generators on the provider and restart every instance,
  since the environment stays the same while any of them runs.
- **An instance added at the end of the list moves little.** Every machine that was
  there stays what and where it was. The new instance takes over whole
  datacenters or its share of one, and the others keep the rest. A few machines
  can move between the others, when one of them needs a kind of machine that the
  new one took. Adding it anywhere else in the list, or taking one out, can move
  many more.
- **One timeline for all.** [Change events](environment.md#change-events) and
  [failures](environment.md#failures) are planned once the machines of every
  partition are there, so they can happen to any of them. Every instance has the
  same events and logs all of them, and shows those of its own machines. When a
  server leaves a load balancer's pool, its peers send more, on whichever instance
  they are, and what a failure stops in turn stops there as well. With failures on
  and at least two instances, the plan tries to have one failure or more that stops
  something on another instance than its own. A few plans have no room for one. Every
  instance that runs the provider's generators shows a failure, with
  [few exceptions](#failures-across-instances). An instance added to the list leaves the
  machines alone, but brings a new timeline, with events at other times and on other
  machines.
- **Both ends of a connection match.** With [traffic](traffic.md) on, the instance
  that has the client and the one that has the server tell of the same connection.
- **The list is fixed while the simulation runs.** An instance that is not in the
  list, or has another list than the running simulation, exits with an error. To
  change it, stop all instances and start them again.
- **Nobody takes over for an instance that stopped.** Its machines are silent, as
  they would be if their site lost its connection. When it starts again under the
  same name, it describes the same machines.

A generator describes one host or device, so most machines of a large partition
have none. The startup log says how many (`without_generator`), and lists them at
the `debug` level.

### Failures across instances

A database fails on one instance, and a web server that needs it returns errors on
another. No message tells it to. All instances have the same plan, with the same
times, and each works out for itself what that means for its own machines.

To see it, save this as `a.yaml`, the file of the provider:

```yaml
environment:                 # only in a.yaml
  domain_name: corp.example.com
  seed_config: {shared: 69129}
  failures: {enabled: true}
  change_events: {duration: 5m}
generators:
  - type: postgres
    postgres: {workers: 1, rate: 200ms}
  - type: json
    json: {workers: 1, rate: 200ms}
  - type: nginx
    nginx: {workers: 1, rate: 200ms}
output:
  type: file
  file: {path: a.log}        # b.log and c.log in the others
coordination:
  servers: ["nats://localhost:4222"]
  simulation: cascade
  instance: a                # b and c in the others
  environmentProvider: a
  partitions: [a, b, c]
```

Save it again as `b.yaml` and `c.yaml`, each with its own `instance` and log file, and
without the `environment` block: only the provider can have one. On one computer, also
give each its own `metrics.port`. Then start all three.

About 43 seconds after the start, PostgreSQL crashes on `tyr-web-11`, which instance
`b` describes. For 30 seconds:

| Instance | Its output |
|----------|------------|
| `b` | No PostgreSQL log lines at all. They begin again after the 30 seconds. |
| `a` | Every request in the nginx log fails, with status 500, 502, 503 or 504. Its host `jormungandr-db-06` runs a program that uses that database. Before and after, only a few requests fail. |
| `c` | Nothing changes yet. None of its generators describes anything that needs the database. |

About 1 minute 26 seconds after the start, a rack loses its power for 30 seconds. It
holds machines of all three instances, so each of them has a log that stops meanwhile.

All three log the same `failure` and `failure consequence` lines at the start (see
[What to compare with](environment.md#what-to-compare-with)). Instance `a` also logs
that this one comes from another instance. So does `c`, but there `described` is empty:

```json
{"message":"failures and changes from other instances","instance":"a","failures":1,"changes":0}
{"message":"failure from another instance","id":"failure-1","kind":"crash","from":["b"],"start":"2026-12-31T21:55:13.328Z","end":"2026-12-31T21:55:43.328Z","affected":2,"described":[{"machine":"system/jormungandr-db-06","software":"nginx"}]}
```

These messages and fields stay as they are, so a test can read them:

| Message | Fields |
|---------|--------|
| `failures and changes from other instances` | `instance` (this one), `failures` and `changes` (how many reach its partition) |
| `failure from another instance`, one for each | `id`, `kind`, `from` (the instances that have it), `start` and `end` (of what happens here), `affected` (how many machines and programs here, including the clients of a database or cache that is slow or fails and, with [traffic](traffic.md) on, all that open connections to what is down or slow), `described` (those of them whose trouble shows in the records of a generator of this instance, so look for these in the output. One that only opens connections to what is down or slow does not count) |
| `change from another instance`, one for each | `time`, `kind`, `from`, `target`, `peers` (how many here do the target's work meanwhile), `clients` (how many here notice it as their database or cache, or connect to it while it is down or slow when traffic is on), `described` (the peers that a generator of this instance describes, and the clients whose calls `traces` tell of) |

A failure that hits machines of several instances at once, such as the power of a
site, counts as one of each of them.

[Change events](environment.md#change-events) reach other instances in fewer ways than
failures. The peers in a load balancer's pool send more. The calls in `traces` take
longer or fail while the database or cache of their program does badly, and fail while
it is down and no other server can take over. With traffic on, connections to what is
down fail, and those to what is slow can take longer. That a machine sends more or fewer
records also changes its connections, but does not count as reaching the other end.

An instance that joins late, or restarts in the middle of a failure, shows what the
plan says for that moment. When an instance leaves, its own output stops, but its
failures still happen on the others, and end on time.

The plan gives every instance at least one failure in its own output, unless one of
these limits is in the way. The `failures planned` log line says how many failures show
(`reach_generators`).

- **The same generators everywhere.** The provider plans the failures and knows only
  its own `generators`. An instance with others can still show a failure, but nothing
  makes sure of it.
- **Enough failures.** `environment.failures.count` has to be at least the number of
  partitions. It is 4 by default. With fewer, Blitz looks for failures that show on
  several instances at once, and an instance for which it finds none shows none.
- **Something suitable can fail.** Where the plan has no room for a failure that an
  instance would show, it goes without. This can happen when an instance has only a
  `wel` or `paloalto` generator, since few failures show there.
  See the exceptions in [Time and limits](environment.md#time-and-limits).

Most other failures reach machines that no generator describes. More generators on each
instance, or a higher `count`, show more.

## Configuration

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `coordination.servers` | `--coordination-servers` | `BLITZ_COORDINATION_SERVERS` | (empty) | NATS server URLs, `nats://host:port` or `tls://host:port`. Empty turns coordination off. |
| `coordination.simulation` | `--coordination-simulation` | `BLITZ_COORDINATION_SIMULATION` | `default` | Isolates this group of instances from others on the same servers. |
| `coordination.instance` | `--coordination-instance` | `BLITZ_COORDINATION_INSTANCE` | (required) | This instance's name, unique in the simulation. Keep it stable between runs. |
| `coordination.environmentProvider` | `--coordination-environmentprovider` | `BLITZ_COORDINATION_ENVIRONMENTPROVIDER` | (required) | The instance that builds the simulated environment. Set the same name on every instance. |
| `coordination.partitions` | `--coordination-partitions` | `BLITZ_COORDINATION_PARTITIONS` | (empty) | The names of all instances, to give each its own part of the machines. Set the same list on every instance. See [Partitions](#partitions). |
| `coordination.heartbeatInterval` | `--coordination-heartbeatinterval` | `BLITZ_COORDINATION_HEARTBEATINTERVAL` | `2s` | How often this instance reports that it is alive. |
| `coordination.memberTimeout` | `--coordination-membertimeout` | `BLITZ_COORDINATION_MEMBERTIMEOUT` | `10s` | How long a silent instance stays a member. At least twice the heartbeat interval, and the same on every instance. |
| `coordination.startTimeout` | `--coordination-starttimeout` | `BLITZ_COORDINATION_STARTTIMEOUT` | `30s` | How long to wait for a NATS server, and then again for the environment, before Blitz exits with an error. |
| `coordination.username` | `--coordination-username` | `BLITZ_COORDINATION_USERNAME` | (empty) | User name. Needs `password`. |
| `coordination.password` | `--coordination-password` | `BLITZ_COORDINATION_PASSWORD` | (empty) | Password. |
| `coordination.token` | `--coordination-token` | `BLITZ_COORDINATION_TOKEN` | (empty) | Token. |
| `coordination.credentialsFile` | `--coordination-credentialsfile` | `BLITZ_COORDINATION_CREDENTIALSFILE` | (empty) | Path to a NATS `.creds` file. |
| `coordination.enableTLS` | `--coordination-enable-tls` | `BLITZ_COORDINATION_ENABLE_TLS` | `false` | Require TLS on every connection. A `tls://` URL needs it. |
| `coordination.tls.cert` | `--coordination-tls-cert` | `BLITZ_COORDINATION_TLS_CERT` | (empty) | Path to the client certificate, for mutual TLS. |
| `coordination.tls.key` | `--coordination-tls-key` | `BLITZ_COORDINATION_TLS_KEY` | (empty) | Path to its private key. |
| `coordination.tls.ca` | `--coordination-tls-ca` | `BLITZ_COORDINATION_TLS_CA` | (empty) | Paths to the CA files that the server's certificate is checked against. |
| `coordination.tls.skipVerify` | `--coordination-tls-skip-verify` | `BLITZ_COORDINATION_TLS_SKIP_VERIFY` | `false` | Do not check the server's certificate. For testing only. |
| `coordination.tls.minVersion` | `--coordination-tls-min-version` | `BLITZ_COORDINATION_TLS_MIN_VERSION` | `1.2` | Minimum TLS version: `1.2` or `1.3`. |

Without `servers`, any other setting of the block that is not at its default is an
error, as Blitz would run alone and ignore it. The same goes for a setting in `tls`
without `enableTLS`, and for `tls.insecure`, which belongs to the `otlp-grpc` output.

Names are letters, digits, hyphens and underscores, at most 128 of them.

Use one of `username` and `password`, `token`, or `credentialsFile`. A URL with
credentials in it is rejected. Blitz never logs a secret, but other users of the
machine can read command-line flags, so prefer the environment variables or the
config file for `password` and `token`.

On a server with permissions, an instance publishes and subscribes to
`blitz.<simulation>.>` and `_INBOX.>`.

## The shared environment

- **One snapshot.** The provider generates the environment once and every
  instance, the provider included, uses the environment decoded from those bytes.
  Generating it on each instance would not work: even with the same seeds, parts
  such as certificate dates depend on when it is generated.
- **Only the provider configures it.** An `environment` setting on any other
  instance is an error, wherever it comes from: the file, a flag or a variable.
- **It suits every generator.** The provider cannot know what the others run. So
  it adds one host or device of each kind that a generator can require (an AIX
  host, a Linux host running PostgreSQL, a Palo Alto firewall) unless the fleet
  already has enough. Two kinds that one host could be, such as a PostgreSQL and
  an nginx host, count as two. A coordinated environment is therefore usually
  larger than the configured counts. An instance with several entries that need the same
  kind of host may get the same host for two of them. Raise the provider's
  `environment.counts` to avoid it.
- **A domain controller is there only on request.** The provider has to ask for a
  [domain](environment.md#domain). Set `environment.domain_name` on it when any instance
  runs `wel` with `role: dc`, and leave `environment.domain_type` at `windows`. That
  instance exits with an error otherwise.
- **A `machine` group needs one host that suits all of it.** The provider makes
  sure of that for its own groups (see
  [Placing generators on one machine](environment.md#placing-generators-on-one-machine)),
  but it does not know those of the other instances. There, a group always finds
  a host when it has at most one application (`nginx`, `apache-*`, `postgres` or
  `f5`) and the rest can run on a Linux server. Another mix, or a second group
  with the same needs, may not. Blitz then exits with an error that names the
  `machine`, rather than spread the group over several hosts. Raise the
  provider's `environment.counts.systems`, or run that group on the provider.
- **It outlives its provider.** Every instance passes the snapshot on. A new
  instance can join after the provider has gone, and a restarted provider takes
  the running environment back instead of building another. Changed `environment`
  settings then have no effect, and Blitz logs that. A new one is built only after
  all instances have stopped.
- **It says when the machines booted**: when the instance that built it was launched. So
  every instance gives a machine the same uptime, also one that joins later or
  starts again, the provider included. A simulated reboot sets it back to zero for all
  of them. A new environment, after all instances have stopped, starts anew. An
  environment from an older Blitz does not say it. Then an instance counts from the start
  of the [traffic](traffic.md) or, without traffic, from its own launch, or from the first
  change event or failure when it joins after that. The clock of an instance can be a
  little behind, so that it joins before that moment by its own clock. Its machines then
  count from when it joined.
- **It has a size limit.** An encoded environment can have 1 GiB, which is enough
  for several hundred thousand systems. A large one takes longer to build and to
  send, so raise `startTimeout` with it.
- **The same generator describes the same host**, unless the instances have
  [partitions](#partitions). Two instances that both run one `nginx` generator
  describe the same server, as the choice depends only on the environment and the
  generator's type and position.

If the provider starts while it cannot reach instances that already have an
environment (a split NATS cluster, or a server restart at that very moment), it
builds a second one. Both sides then log `an instance uses another simulated
environment`. An instance that starts now gets either of them. Choose the one to
keep, stop every instance that uses the other, and then start those again.

## Lifecycle

- **Start**: Blitz joins before it creates generators. It exits with an error if
  no server or no environment appears within `startTimeout`, if the server
  refuses it, or if another live instance has its name.
- **Restart after a crash**: usually at once. If the server still holds the
  crashed run's connection, Blitz first waits until that has been silent for
  `memberTimeout`. Anything else that listens to all of the simulation's messages,
  such as `nats sub 'blitz.>'`, has the same effect on every start, since the server
  does not say who listens.
- **Lost connection**: generators carry on, and the client reconnects for as long
  as Blitz runs. The others drop this instance after `memberTimeout`, and see it
  again when it is back.
- **Two processes with one name**: the one that runs stays, and the second exits
  with an error before it generates anything. If both start at the same moment,
  one of them does. If they could not reach each other at the start, as in a
  split NATS cluster, both generate until they can. Then the one that started
  later, by its own clock, stops and exits with an error. Neither can tell a split from the inside,
  so give every instance its own name.
- **Stop**: Blitz leaves after its generators have stopped, so the others know
  at once.

## What is deterministic

Instances run on different machines, so not everything can repeat exactly.

| Deterministic | Not deterministic |
|---------------|-------------------|
| The environment: identical on every instance. | When an instance joins, and when others notice. |
| Which instance speaks for each machine, and which host each generator describes, given the environment. | Whether an instance is a member at a given moment. |
| Which failures and changes happen, when, and what they do on each instance, given the environment. | How far apart the clocks of the instances are. |
| The [traffic](traffic.md) between the machines, once an instance knows the rates of the others' generators. | When those rates arrive. |
| The order of members and states in a snapshot: by name. | The order in which changes and events arrive. |
| The order `CompareEvents` gives events: by tick, topic, instance, sequence. | Whether an event arrives. A subscriber learns how many it missed. |
| The latest value of each state, once an instance has caught up. | Which intermediate values of a state an instance sees. |

A new run of the whole simulation builds a new environment. With fixed seeds it
is the same except for certificate dates. That holds only
[within the same Blitz version](datagen.md#seed-value-contract).

## Using the bus from Go

The `coordination` package is what the parts of Blitz that need to share more
build on. An [embedding host](embed.md#coordinating-embedded-instances) can use
it as well. It carries bytes with a type name and a version, and offers three
ways to share them:

| | For | Guarantee | Size |
|---|---|---|---|
| **State**: `SetState`, `Snapshot`, `Watch` | A value one instance owns | Every instance ends up with the latest value, also after joining late, losing a message, or reconnecting | One NATS message (1 MB by default) |
| **Event**: `Publish`, `Subscribe` | Something that happened | At most once, to the current subscribers | One NATS message |
| **Document**: `Offer`, `Fetch` | Large data that rarely changes | Complete and unaltered, or an error | 1 GiB |

## Wire protocol

This section is for programs that are not Blitz. The messages are defined in
[`coordination.proto`](../proto/blitz/coordination/v1/coordination.proto). Every
NATS message holds one `blitz.coordination.v1.Envelope`.

| Subject | Messages |
|---------|----------|
| `blitz.<simulation>.member` | `Join`, `Heartbeat`, `Leave` |
| `blitz.<simulation>.state` | `State` |
| `blitz.<simulation>.direct.<instance>` | To one instance: `Claim`, answered on the reply subject with `Claimed`, and `Claimed`, `Heartbeat`, `SyncRequest`, `SyncState`, `SyncEnd` |
| `blitz.<simulation>.event.<topic>` | `Event` |
| `blitz.<simulation>.offer.<name>` | `FetchRequest` to any holder of a document, answered on the reply subject with a `Chunk` |
| `blitz.<simulation>.holder.<instance>.<name>` | The same to one holder |

**Joining.** An instance first subscribes to its own direct subject and the member
subject, on a connection that does not echo its own messages. It then sends a
`Claim` request to its direct subject. No responders means the name is free, and
`Claimed` means it is taken. So does any other message from another run of that
name, except `Leave` and the `Claim` of a run that is joining as well. A run that has
joined sends a `Claim` with the direct subject as its reply subject (see below), and
that name is taken. Of two runs that claim it at once, the one
with the lower `incarnation` stays: it answers the other with `Claimed`. With no
answer at all, the instance repeats the claim until `memberTimeout` has passed,
and then has the name. If the connection is lost meanwhile, it goes on after the
reconnect, for `startTimeout` at most. It then sends `Join`, and every other instance
answers with a `Heartbeat` on its direct subject. It sends `Join` again after each
reconnect.

**Two running instances of one name** also settle on the lower `incarnation`. An
instance that hears a higher one sends `Claimed` to the direct subject. One that
hears a lower one sends a `Claim` with the direct subject as its reply subject,
since the message can be left over from a run that has ended. When it gets a
`Claimed` from the lower one, it sends `Leave` and stops.

**State.** Each change to any of an instance's states raises its revision by one.
A heartbeat carries the latest revision. An instance that has seen less, or
that notices a gap, sends a `SyncRequest`. The owner answers with a `SyncState`
for each state and then a `SyncEnd`. That has the sum of the states' revisions. If
those that arrived add up to less, the instance asks again on the next heartbeat.

**Events** are for programs that use the bus. Blitz itself sends none.

**Documents.** Every holder subscribes in the queue group `offer`, so NATS picks
one. The reader asks for the bytes from an offset on and gets as many as the
holder chooses, never more than half of the server's message limit. It sends the
next requests to the same instance on its `holder` subject, until it has `size`
bytes, then checks them against `sha256`. If that instance stops answering, it
goes on with any other. It starts over if the digest changes on the way. No
responders means that nobody has the document. Because the parts are small, no
server needs a higher limit, and because each request stands alone, a holder
that leaves in the middle can be replaced by another.

**The environment** is the document `environment`, of type
`blitz.environment.v1.Environment` (see the
[environment wire schema](environment-schema.md)). The version of the payload is the
`schema_version` in it. Each instance also has a state `environment`, of type
`blitz.environment.digest` and version 1, with the 32 bytes of the SHA-256 digest of the
document it uses.

**The rates of the generators** are the state `traffic-rates`, of type
`blitz.traffic.rates` and version 1. Each instance has one when the environment has
[traffic](traffic.md#several-instances). An instance that starts waits for that of every
member, for up to 2 seconds. The data is JSON:

```json
{
  "east-1": [
    {
      "from": -9223372036854775808,
      "rates": [{"machine_id": "system/web-01", "software": "nginx", "micros_per_second": 2000000}]
    },
    {"from": 362, "rates": []}
  ]
}
```

- **Each key is an instance**, with its loads in order of `from`. An instance sends all
  that it knows, also about instances that have left. A reader adds it to what it knows
  and forgets nothing. When that was news, it sends its own state again.
- **`from` is the first window in which a load holds**, until the next one of the same
  instance. A window is 10 seconds long, and window 0 begins at the `start` of the
  environment's `traffic`. The lowest 64-bit integer means for all time, which the first
  load of an instance has. Loads that ended more than 12 windows ago may be missing.
- **`rates` says how many records the generators write about a program**, in millionths
  of a record per second, from 0 to 1000000000000. The list is in order of `machine_id`
  and then `software`, both compared by their bytes, and has each pair once. It is empty
  when no generator of the instance writes about a program. The names are those of the
  environment's relationships. The rate of a program in a window is the sum over all
  instances.
- **Of two loads of an instance with the same `from`, the larger one counts.** Compare
  the first entries by `machine_id`, `software` and `micros_per_second`, then the next
  ones. When one list ends first, the longer one is larger.
- **An instance changes its load only by adding one**, at least 2 windows ahead and later
  than every other of its loads. It also does so when it learns of a later or larger load
  under its name that differs from its own.
- A reader that finds a rate out of range or out of order ignores the whole state and
  warns.

### Versions

`protocol_version` is `1` and covers the subjects and messages. It is not part
of the subject, so instances of different versions see each other. Each ignores
the other's messages, warns once a minute, and counts them in
`blitz.coordination.messages_rejected`. Adding a field does not change the
version. Changing what an older instance would misread does.

Payloads have their own version. An instance that cannot read the environment's
schema version exits with an error. Run the same Blitz version everywhere.

### Trace context

A message carries the sender's W3C trace context in the NATS headers
`traceparent` and `tracestate`. They are absent when the sender is not tracing,
and always on `Heartbeat`, `Claimed`, `SyncRequest` and `SyncEnd`, on a `Join` after a
reconnect, and on the `Claim` of an instance that has joined. A `SyncState` has the
context that the state was set in, a `FetchRequest` that of the reader, and a `Chunk`
the one that the document was offered in.

A trace context that cannot be parsed is ignored, and the message still counts. A
`tracestate` over 512 bytes is neither sent nor accepted, and the `traceparent`
then stands alone. W3C baggage is neither sent nor read, since a host may keep
private data in it and Blitz has no use for that of a peer.

The environment also has a `trace_context` field, and the two always agree: both
hold the span the snapshot was built in, on every chunk, whichever instance
sends it. A relay keeps them and does not put its own span there. A program that
offers an environment must set both or neither.

## Traces

Blitz can trace its own work, so that an operation that spans several instances is
one trace. These are real traces of Blitz. They never reach the configured
outputs, and do not count towards `generator.count`.

Point every instance at the same OTLP backend:

```yaml
telemetry:
  traces:
    otlpEndpoint: localhost:4317
    insecure: true
```

An embedded instance uses the
[`TracerProvider` of its host](embed.md#self-telemetry-logs-metrics-traces)
instead. Without either there are no spans, and next to no cost.

| Span | Kind | What it covers |
|------|------|----------------|
| `blitz.coordination.join` | Internal | Connecting, claiming the instance name, and announcing the instance |
| `blitz.coordination.leave` | Internal | Leaving, also when another process keeps the name |
| `blitz.coordination.refuse` | Internal | Turning away a second process of this instance's name |
| `publish blitz.{simulation}.member`, `.state`, `.event.<topic>` | Producer | Sending that this instance joins or leaves, a new state, or an event |
| `process blitz.{simulation}.member`, `.state`, `.event.<topic>` | Consumer | Handling it on another instance. For an event, this includes the handler |
| `process blitz.{simulation}.direct.{instance}` | Consumer | Learning a state later than the others, after joining or after a lost message |
| `blitz.environment.share` | Internal | Getting the shared environment. The steps below are its children |
| `blitz.environment.fetch` | Client | Waiting for an instance that has the environment, and reading it. One span, however often it asks |
| `blitz.coordination.serve` | Server | Handing the environment to a reader, on the instance that answers its first request |
| `blitz.environment.build` | Internal | Generating the environment, on the provider only |
| `blitz.environment.decode`, `.offer`, `.bind` | Internal | Decoding and checking it, offering it to others, and finding machines for the generators |
| `blitz.failure.inject`, `blitz.change.inject` | Internal | The moment at which a failure or change of this instance's [partition](#partitions) begins |
| `blitz.failure.reach`, `blitz.change.reach` | Internal | The moment at which one of another instance begins to show in this instance's partition |

**One operation is one trace.** What an instance does directly because of a
message is a child of the sender's span: another instance noticing a join or a
state, handing out the environment, or handling an event and everything that
event leads to. What builds on something that may have ended long ago starts a
trace of its own with a link to it:

- leaving links to joining
- a state learned late links to where it was set
- a failure or a change links to how the instance got the environment

No message announces a failure, so its spans on several instances are separate
traces. Search for `blitz.failure.id` to find all of them. An instance that starts in
the middle of a failure records the span at once. So does one whose embedding host
loads modules again with the same node, so the span can be there once for each load.

Decoding the environment is a part of getting it, and also links to where it was
built, on whichever instance and whenever that was. An embedding program that gives
`Start` or `Stop` a context with a span has joining or leaving in that trace.

So a run of several days is many short traces and not one endless one. All spans
carry `blitz.coordination.simulation` and `blitz.coordination.instance`, to find
those that belong together.

**Not traced:** heartbeats and the answers to them, requests for missing states,
reconnects, members that time out, and every message whose sender did not trace
it. An instance without trace export therefore leaves a gap. A sender's decision
not to sample a trace holds on the instances it reaches, unless a host's own sampler
ignores it.

**Attributes** follow the OpenTelemetry semantic conventions for messaging, with
`nats` as `messaging.system.name`, and `server.address`, `server.port` and
`error.type`. The others are:

| Attribute | On |
|-----------|----|
| `blitz.coordination.peer` | `process`, `serve` and `refuse`: the other instance |
| `blitz.coordination.message.kind` | `publish` and `process`: `join`, `leave`, `state`, `sync_state` or `event` |
| `blitz.coordination.state.name` | States |
| `blitz.coordination.event.tick`, `.sequence`, `.missed` | Events. `missed` only when some were lost before this one |
| `blitz.coordination.document.name`, `.size` | `serve` |
| `blitz.coordination.refusal.reason` | `refuse`: `duplicate_instance` |
| `blitz.failure.id`, `.kind`, `.instances` | `blitz.failure.*`: as in the log, with the instances that have the failure |
| `blitz.change.kind`, `.machine`, `.instance` | `blitz.change.*`: the target, and the instance that has it |
| `blitz.environment.found`, `.size`, `.fetch.attempts` | `fetch`. `found` is `false` on the provider when it has to build the environment |

A new state that could not be sent at once has the span event
`blitz.coordination.state.deferred`. The others ask for it later.

A failed step has the status `Error`, the message, and an `error.type` such as
`duplicate_instance`, `partitions_differ`, `not_offered`, `unusable_environment`,
`unauthorized` or `unreachable`. The message is cut to 256 bytes, and can quote a value
from the environment, such as the names of its partitions. Otherwise no span holds any
part of a payload, and none holds a credential or a server URL.

### From Go

`Publish` and `SetState` create their spans by themselves, and so does handling
what they send. Three things are up to the caller:

- **Begin with `StartOperation`** where something of your own originates, and
  publish with the context it returns. A generator's own context belongs to a span
  that is open for the whole run.
- **Pass on the context a handler gets**, so that what follows from an event stays
  in its trace.
- **Wrap the context in `Untraced`** for frequent traffic, which would bury
  everything else. A handler that answers such an event has to do so as well.

```go
ctx, span := node.StartOperation(ctx, "myhost.rollout.begin")
err := node.Publish(ctx, "rollout", tick, payload)
coordination.EndSpan(span, err)
```

## Metrics

See [`coordination/monitoring.md`](../coordination/monitoring.md).

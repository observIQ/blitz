# Coordinating Several Instances

Several Blitz instances can take part in one simulation. They find each other
over [NATS](https://nats.io) and describe the same
[simulated environment](environment.md): the same hosts, users, networks and
devices, down to the certificate dates.

Coordination is off by default. It needs a NATS server you run yourself, 2.2 or
newer, with default settings. JetStream is not used.

## Quick start

Start a server, then two instances with the same `coordination` block except for
`instance`:

```bash
nats-server &
```

```yaml
coordination:
  servers: ["nats://localhost:4222"]
  simulation: demo
  instance: a              # b on the other instance
  environmentProvider: a
```

The instance named by `environmentProvider` builds the environment. The others
wait for it, up to `startTimeout`, and can be started in any order.

## Configuration

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `coordination.servers` | `--coordination-servers` | `BLITZ_COORDINATION_SERVERS` | (empty) | NATS server URLs, `nats://host:port` or `tls://host:port`. Empty turns coordination off. |
| `coordination.simulation` | `--coordination-simulation` | `BLITZ_COORDINATION_SIMULATION` | `default` | Isolates this group of instances from others on the same servers. |
| `coordination.instance` | `--coordination-instance` | `BLITZ_COORDINATION_INSTANCE` | (required) | This instance's name, unique in the simulation. Keep it stable between runs. |
| `coordination.environmentProvider` | `--coordination-environmentprovider` | `BLITZ_COORDINATION_ENVIRONMENTPROVIDER` | (required) | The instance that builds the simulated environment. Set the same name on every instance. |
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
  it adds one host or device of each kind that a generator can require (a domain
  controller, an AIX host, a Linux host running PostgreSQL, a Palo Alto firewall)
  unless the fleet already has enough. Two kinds that one host could be, such as a
  PostgreSQL and an nginx host, count as two. A coordinated environment is
  therefore usually larger than the configured counts. An instance with several
  entries that need the same kind of host may get the same host for two of them.
  Raise the provider's `environment.counts` to avoid it.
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
- **It has a size limit.** An encoded environment can have 1 GiB, which is enough
  for several hundred thousand systems. A large one takes longer to build and to
  send, so raise `startTimeout` with it.
- **The same generator describes the same host.** Two instances that both run
  one `nginx` generator describe the same server, as the choice depends only on
  the environment and the generator's type and position.

If the provider starts while it cannot reach instances that already have an
environment (a split NATS cluster, or a server restart at that very moment), it
builds a second one. Both sides then log `an instance uses another simulated
environment`. An instance that starts now gets either of them. Choose the one to
keep, stop every instance that uses the other, and then start those again.

## Lifecycle

- **Start**: Blitz joins before it creates generators. It exits with an error if
  no server or no environment appears within `startTimeout`, if the server
  refuses it, or if another live instance has its name.
- **Lost connection**: generators carry on, and the client reconnects for as long
  as Blitz runs. The others drop this instance after `memberTimeout`, and see it
  again when it is back.
- **Two processes with one name**: normally the second does not start. If both
  start at the same moment, the newer run wins and the older one logs an error,
  stops taking part, and keeps generating.
- **Stop**: Blitz leaves after its generators have stopped, so the others know
  at once.

## What is deterministic

Instances run on different machines, so not everything can repeat exactly.

| Deterministic | Not deterministic |
|---------------|-------------------|
| The environment: identical on every instance. | When an instance joins, and when others notice. |
| Which host each generator describes, given the environment. | Whether an instance is a member at a given moment. |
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
| `blitz.<simulation>.direct.<instance>` | To one instance: `Claim`, `Heartbeat`, `SyncRequest`, `SyncState`, `SyncEnd` |
| `blitz.<simulation>.event.<topic>` | `Event` |
| `blitz.<simulation>.offer.<name>` | `FetchRequest` to any holder of a document, answered on the reply subject with a `Chunk` |
| `blitz.<simulation>.holder.<instance>.<name>` | The same to one holder |

**Joining.** An instance first sends a `Claim` request to its own direct subject.
No responders means the name is free, and `Claimed` means it is taken. It then
subscribes and sends `Join`, and every other instance answers with a `Heartbeat`
on its direct subject.

**State.** Each change to any of an instance's states raises its revision by one.
A heartbeat carries the latest revision. An instance that has seen less, or
that notices a gap, sends a `SyncRequest`. The owner answers with a `SyncState`
for each state and then a `SyncEnd`. That has the sum of the states' revisions. If
those that arrived add up to less, the instance asks again on the next heartbeat.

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
[environment wire schema](environment-schema.md)). Each instance also has a state
`environment`, of type `blitz.environment.digest`, with the SHA-256 digest of the
document it uses.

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
`traceparent` and `tracestate`. They are absent when the sender is not tracing.

The environment also has a `trace_context` field, and the two always agree: both
hold the span the snapshot was built in, on every chunk, whichever instance
sends it. A relay keeps them and does not put its own span there. A program that
offers an environment must set both or neither.

## Metrics

See [`coordination/monitoring.md`](../coordination/monitoring.md).

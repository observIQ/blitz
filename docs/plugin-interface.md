# Plugin Interface

A Blitz plugin is a separate program that Blitz starts and calls over gRPC. This
page is the contract between the two. It holds for every language with a gRPC
library, and together with two `.proto` files it is all a plugin author needs:

- [`plugin.proto`](../proto/blitz/plugin/v1/plugin.proto): the service and its
  messages. The comments describe each method and field.
- [`environment.proto`](../proto/blitz/environment/v1/environment.proto): the
  simulated environment, explained in
  [environment-schema.md](environment-schema.md).

A plugin that handles network flows also needs
[`flow.proto`](../proto/blitz/flow/v1/flow.proto), and one that is a
[push adapter](#push-adapters) needs [`push.proto`](../proto/blitz/push/v1/push.proto).
Go code can import the generated packages under `github.com/observiq/blitz/proto/blitz`. In this page,
the *host* is Blitz.

There are SDKs for [Go](../sdk/go/README.md), [Python](../sdk/python/README.md) and
[Lua](../sdk/lua/README.md) that take care of most of this page. Each has the same small
plugin to start from, in [Go](../sdk/go/examples/doorbadges/main.go),
[Python](../sdk/python/examples/door_badges.py) and
[Lua](../sdk/lua/examples/door-badges.lua).

If you have not written a plugin yet, start with [Writing Plugins](PLUGIN_AUTHORING.md).
[plugins.md](plugins.md) describes how a user configures a plugin.

## Capabilities

A plugin declares what it can do by setting fields in its `Describe` response.
There are five capabilities, a plugin may have several, and version 1 will not
gain others.

| Capability | It | Must declare | Must serve |
|------------|----|--------------|------------|
| Producer | makes records | the signal types it emits | `Generate` with a `tick` |
| Output | delivers records | the signal types it accepts | `Consume` without a `translation` |
| Translator | turns one signal type into another | its (from, to) pairs | `Consume` and `Generate` with a `translation` |
| Effector | acts outside of Blitz, such as running a server | nothing more | `Start` and `Stop` |
| DatagenProvider | adds to the simulated environment, or overrides parts of it | the surfaces it can contribute to | `Contribute` |

Every plugin also serves `Describe`, `Initialize` and `OnEnvironmentChange`,
even if it ignores the environment. A capability without settings is declared by
setting its empty message. In Python that takes
`response.effector.SetInParent()`.

These declarations are errors that stop Blitz at startup:

- a `name` that differs from the one in the user's configuration
- no capability at all, or an empty list where the table asks for something
- a type URL in another form than [Records](#records) describes, or a translation of
  a type into itself
- a [surface](#contributing-to-the-environment) that Blitz does not have, or one
  that is there twice with the same mode
- a contribution mode that is not set, not known, or not possible for the surface

## Starting a plugin

Blitz starts plugins with
[hashicorp/go-plugin](https://github.com/hashicorp/go-plugin), whose
[guide for other languages](https://github.com/hashicorp/go-plugin/blob/main/docs/guide-plugin-write-non-go.md)
describes the process side: the handshake line on standard output and the
standard gRPC health service. The handshake's application protocol version is
always `1`. It says nothing about the version of this interface, which is
negotiated in `Describe`.

That guide leaves some choices open. Blitz makes them as follows.

**Where to listen**

- On Linux, macOS and FreeBSD, a plugin listens on a Unix socket in the directory
  that `PLUGIN_UNIX_SOCKET_DIR` names. Blitz makes a new one for each start of a
  plugin, only the user Blitz runs as can enter it, and Blitz removes it. Blitz
  refuses any other address, a TCP port included, because other users of the
  machine could connect to it.
- On Windows, where go-plugin has no Unix sockets, a plugin listens on
  `127.0.0.1`. Other users of the same machine can connect to that port.
- The connection has no TLS. go-plugin can set up mutual TLS (AutoMTLS), but next
  to a private socket it would add nothing, and the handshake failed when we tried
  it with a Python plugin (grpcio 1.86).

**Being ready and healthy**

- Print the handshake line once the server accepts calls. The health status of the
  service `plugin` has to be `SERVING` by then.
- Blitz repeats the health check while the plugin runs, also during other calls,
  so give the server more than one thread. A plugin that misses three checks in a
  row is restarted.

**Environment variables and input**

- A plugin does not inherit Blitz's environment, because that can hold
  credentials. It gets what programs need to run, such as `PATH`, `HOME`,
  `TMPDIR`, `TZ` and the locale, and go-plugin's own variables. Everything else
  belongs in the plugin's configuration.
- `BLITZ_PLUGIN` is set to `4b1f0c52-6a0e-4d0b-9a55-0f6f3f7f2f6e`. This is the
  "magic cookie" of go-plugin. A plugin may check it, to print a helpful message
  when a person starts it by hand. It is not a secret.

**Output**

- After the handshake line, what a plugin prints goes to Blitz's log, at debug
  level. Lines on standard error in the JSON format of
  [go-hclog](https://github.com/hashicorp/go-hclog) keep their own level.
- The last lines on standard error are part of the message when a plugin crashes.

**Exiting**

- If the environment variable `BLITZ_PLUGIN_STDIN` is `held`, exit when standard
  input reaches its end. Otherwise, ignore standard input.
- Blitz always sets the variable. It holds standard input open while it wants the
  plugin, writes nothing to it, and closes it when it is done. The system closes it
  when Blitz dies. Other go-plugin hosts, such as a test of your own, may pass an
  empty standard input, which is why the variable has to be checked. `BLITZ_PLUGIN`
  does not tell them apart.
- go-plugin does not watch standard input for a plugin. Its own shutdown call is a
  second way that Blitz asks a plugin to exit, for plugins that have it. A plugin
  that is still there two seconds later is killed.
- Blitz then also kills the processes that the plugin started. If Blitz itself is
  killed, Linux, FreeBSD and Windows end the plugin with it. On macOS only the end
  of standard input tells it.
- Ctrl-C in a terminal reaches only Blitz, which then stops its plugins in order.

## Version negotiation

The version is in the protobuf package name: version 1 is `blitz.plugin.v1`.

1. The host calls `blitz.plugin.v1.PluginService/Describe`, whatever versions the
   two sides support. Every plugin serves this method, even one built only for a
   later version, so it never changes in an incompatible way.
2. The plugin returns every version it serves in `interface_versions`.
3. The host picks the highest version both sides support, and uses only that
   package from then on. If that is a later version than 1, it calls that
   version's own `Describe` for the capabilities.
4. With no version in common, Blitz stops at startup with an error that names the
   plugin and the versions of both sides.

Blitz keeps supporting every version it has shipped, so an upgrade of Blitz does
not break a plugin.

Within version 1, new fields, messages and methods may be added at any time.
Both sides ignore fields they do not know. Removing or renumbering a field,
changing what it means, or adding something that an older plugin must understand
takes a new version. `make proto-breaking` guards the first two. The
environment has its own `schema_version`, and a plugin that cannot read it fails
`Initialize` with `FAILED_PRECONDITION`.

## Order of calls

| Step | Call | When |
|------|------|------|
| 1 | `Describe` | First, and again after a restart |
| 2 | `Contribute` | While Blitz builds the environment, [each question twice](#contributing-to-the-environment) |
| 3 | `Initialize` | Once, after the environment is complete |
| 4 | `Start` | Once, after `Initialize` |
| 5 | `Generate`, `Consume`, `OnEnvironmentChange` | While Blitz runs |
| 6 | `Stop` | Once, before the process is told to exit |

- **At most one call per capability is in flight.** Different capabilities do run
  at the same time, so a slow Output does not hold up the Producer in the same
  plugin. Protect state they share.
- **`Contribute`, `Initialize` and `OnEnvironmentChange` run alone.** No other
  call is in flight, apart from `Describe`. Every record is therefore made with a
  known snapshot.
  Blitz starts no new tick while such a call waits, but `Consume` goes on until the
  running `Generate` is done, which may be waiting for a plugin to take its records.
- **After a crash**, Blitz starts the plugin again and runs steps 1, 3 and 4 with
  the current environment. It does not call `Contribute` again, because the
  environment already holds the contributions. `Describe` has to declare the same
  as the first time, in any order, since Blitz is set up for that.
- **Restarts are limited.** Blitz waits 1 second before the first one and twice as
  long before each further one, up to 30 seconds. After 5 in a row it gives up on
  the plugin and goes on without it. Once a plugin has run for a minute, earlier
  crashes no longer count.
- **Every call has a deadline.** Stop working when the call is canceled. A plugin
  has 30 seconds to become ready, 30 seconds for each call of steps 1 to 4 and for
  `OnEnvironmentChange`, one minute for `Generate` or `Consume`, and 10 seconds for
  `Stop`. The time that `Generate` waits for Blitz does not count.
- **When Blitz stops**, it lets the calls in flight finish, for up to 10 seconds,
  before it calls `Stop`. Only `OnEnvironmentChange` is canceled at once.

`Initialize` and `OnEnvironmentChange` carry a complete `EnvironmentContext`.
Keep what you need from it. `Generate` and `Consume` never carry it, so its cost
depends on how often the environment changes, not on how fast records flow. When
several Blitz instances share an environment, each plugin still talks only to its
own host, which learns about the others on its behalf.

- **`instance`** is the name of the plugin's own Blitz instance, and
  **`peer_instances`** has the names of the others that run now and use the same
  environment, sorted. Without [coordination](coordination.md) both are empty.
- **`revision`** is 1 in the first context of a run and only goes up. A restarted
  plugin gets the newest context with `Initialize`, so it may start with a higher
  one.
- **Each change of the other instances is a new context**: one joins, leaves, is
  not heard from for a while, or comes back. A quick restart can change only
  `revision`. The environment itself stays the same for the whole run.
- **Quick changes can become one**, so revisions can skip numbers. The last one always
  arrives, unless the plugin refuses it.

The environment also tells what happens during the run: `change_events`,
`failures`, `traffic`, and the `hardware` of each machine. A plugin that describes
machines should read them, or its records contradict those of the built-in
generators. With `partitions`, speak only for the machines in the entry whose
`instance` is your own. That does not depend on `peer_instances`, because nobody takes
over the machines of an instance that is gone. The records of a plugin go to the
outputs of its own instance. [What a reader can
rely on](environment-schema.md#what-a-reader-can-rely-on) tells what each of them
leaves for the reader to work out.

## Configuration

`config` is the plugin's own section of the Blitz configuration. Blitz passes it
on without looking inside, so the plugin validates it and answers
`INVALID_ARGUMENT` with a message that tells the user what to fix. It is a
`google.protobuf.Struct`, which has the types of JSON. Every number is a double,
so an integer beyond 2^53 has to be written as text in the configuration. Blitz
refuses one that is not. Keys arrive as the user wrote them, and dates as text.

`Contribute` gets the same `config`, since it runs before `Initialize`.

## Determinism

The same configuration and seeds give the same telemetry on every run. A plugin
does its part by using only what it is given:

| Result | Depends only on |
|--------|-----------------|
| `Generate` for a tick | `config`, `seed`, the latest environment, `tick.index` and `tick.time` |
| `Contribute` | its request |

- Derive the random numbers of a tick from `seed` and `tick.index`, rather than
  from one generator that runs on from tick to tick. Then a restarted plugin,
  which continues at the next index, gives the same records as one that never
  stopped.
- When instances join and leave differs from run to run. Records that depend on
  `peer_instances` or `revision` differ too.
- Take timestamps from `tick.time` and `now`, not from the clock.
- The seed is a signed 64-bit integer. Where the language has only doubles, as
  Lua does, handle it as text or in two halves, because rounding it would give
  different output.
- Random number libraries differ between languages, and between versions of one
  language. [Random numbers](#random-numbers) defines the ones to use.
- Compare decoded messages, not bytes. Protobuf does not promise the same bytes
  from every library.

Effectors run on their own schedule and have no ticks. They get the seed in
`Initialize`.

### Random numbers

The SDKs draw random numbers as defined here, so a plugin gives the same telemetry
in every language. A plugin without an SDK should do the same.

All arithmetic is on unsigned 64-bit integers. `Random(state)` is
[SplitMix64](https://prng.di.unimi.it/splitmix64.c), started from `state`:

| Method | Result |
|--------|--------|
| `uint64()` | the next output of SplitMix64 |
| `below(n)` | `u mod n`, where `u` is the first `uint64()` below the largest multiple of `n` that is not over 2^64 |
| `random()` | the top 53 bits of `uint64()`, divided by 2^53 |
| `choice(options)` | `options[below(length)]` |
| `bytes(n)` | the first `n` bytes of consecutive `uint64()`, each with its highest byte first |

`Random.derive(seed, n1, n2, ...)` makes unrelated generators for separate things.
With `first(s)` for the first output of SplitMix64 from state `s`, it starts at
`state = first(seed)`, sets `state = first(state xor n)` for each number, and
returns `Random(state)`. A negative number counts as its two's complement.

The generator of a tick is `Random.derive(seed, tick.index)`. In `Contribute`, the
one for the thing with number `n` is `Random.derive(request.seed, n)`.

An implementation is right when it gives these values:

| Expression | Value |
|------------|-------|
| `Random(0).uint64()` | `16294208416658607535` |
| `Random(-1).uint64()` | `16490336266968443936` |
| `Random.derive(7, 0).uint64()` | `11241344834629033336` |
| `Random.derive(-9223372036854775808, 3).below(1000)` | `466` |
| `Random.derive(7, 1).random()` | `0.43775600474440823` |
| `Random.derive(7, 1).bytes(8).hex()` | `'7010c70c013e27ec'` |

## Records

A `Record` is one item of telemetry in a `google.protobuf.Any`. The type URL of
the `Any` is the signal type:

```text
type.googleapis.com/acme.medical.v1.InfusionPump
```

It is always `type.googleapis.com/` and the full name of the message, which is
what the `Pack` functions of the protobuf libraries write. Blitz compares the
whole string, so another prefix would be another type.

The type URL is all Blitz needs to route a record. It never decodes a payload
that it does not have to, and passes the bytes on as they are. So a new signal
type needs no change to Blitz or to this interface: define a message in your own
package, and declare its type URL in the Producer and in the Output or Translator
that takes it. Changing the message incompatibly takes a new name, such as
`acme.medical.v2`.

- A Producer emits only the types it declared, and an Output receives only the
  types it declared. Blitz drops a record of an undeclared type and reports it.
- If nothing takes a type that a Producer declares, [a Translator](#translating) can
  help. Without one, Blitz names the type in the log at startup and drops its records.
  It does not start if the plugin makes nothing else that is taken and has no other
  capability.
- One record is one item, so that Blitz can count records without decoding them.
- A record goes to every output that takes its type. One that is malformed is
  dropped by the outputs that have to decode it, which are the built-in ones.

### Native signals

| Signal | Message | One item is |
|--------|---------|-------------|
| Logs | `opentelemetry.proto.logs.v1.ResourceLogs` | one log record |
| Metrics | `opentelemetry.proto.metrics.v1.ResourceMetrics` | one metric with one data point |
| Traces | `opentelemetry.proto.trace.v1.ResourceSpans` | one span |
| Flows | `blitz.flow.v1.FlowRecord` | one flow |

The first three are [OTLP](https://github.com/open-telemetry/opentelemetry-proto)
messages, and published packages exist for most languages. Each one holds exactly
one scope with one item, next to the resource it comes from. Flows have their own
message, because OTLP has none: as a log record, a flow could no longer be told
apart from a log by its type, or be exported as NetFlow without guessing.

Resource and attributes follow the OpenTelemetry semantic conventions. Set at
least `host.name` and `telemetry.source` in the resource. Within each list, a key
appears once.

**Logs**

- `body` is the raw line as text. When the producer of the log also has it in
  parsed form, `body` is the parsed form, a key-value list, and the attribute
  `log.record.original` is the raw line. Without that attribute, an output that
  needs a line writes a body that is not text as JSON.
- A line that is not valid UTF-8 travels as `bytes_value`, since protobuf text has
  to be UTF-8.
- `severity_text` is the severity as the source writes it, such as `WARN`. The
  built-in outputs do not read `severity_number`.
- The attribute `blitz.log.syslog_framed`, set to `true`, marks a line that
  already has its syslog header, so a syslog output adds none. It is an
  instruction to the output and not part of the telemetry.
- The attribute `com.splunk.sourcetype`, set to text, is the sourcetype that the line
  has in Splunk. The `hec` output sends it, and the other built-in outputs do not write
  it. The logs of the built-in generators have it when there is
  [an established one](output/hec.md#sourcetypes).

**Metrics**

- A gauge is a `gauge`. A counter is a `sum` with `is_monotonic`, and a sum that
  can fall is one without. A histogram is a `histogram` with explicit bounds,
  each finite and higher than the one before. The last bucket goes up to +Inf without a
  bound. Bounds and `bucket_counts` can also be left out together. With them,
  `count` is the sum of `bucket_counts`, and the built-in outputs do not take a
  histogram where it is not. Sums and histograms are cumulative. A histogram that
  is not empty has its `sum`, `min` and `max`.
- The data point of a gauge or a sum has a value. The built-in outputs cannot show the
  flag for no recorded value, so a point with it reaches only an Output plugin. To end
  a series, stop sending it.
- `start_time_unix_nano` of a sum or histogram is when the counting began. Leave it
  out if that is not known. Of the built-in outputs that speak a metric protocol, only
  `otlp-grpc` sends it.
- The built-in outputs handle these kinds, with text attributes. They write an
  attribute of another type as text. Other kinds, such as exponential histograms,
  reach only an Output plugin.

**Traces**

- A trace ID has 16 bytes and a span ID 8, and neither is all zero. A root span has no
  `parent_span_id`.
- The built-in outputs handle the IDs, name, kind, times, status and attributes
  of a span. Links and events reach only an Output plugin.

## Ticks

A tick is one request for records. `tick.index` starts at 0 and grows by one, and
`tick.time` is the time the records are from.

- **Ticks start at a fixed rate**, one second unless the user sets another
  `rate`. The first one comes after one interval.
- **One tick at a time.** If a tick is not done when the next one is due, the next
  one starts right after it. Blitz does not make up for the ticks that were missed
  in between, and no index is left out.
- **While the plugin restarts there are no ticks**, and the next one has the next
  index. A tick that a crash interrupts is not repeated. Neither is one that starts
  just after the crash, before Blitz has noticed it.
- **After an error** the next tick comes later, up to about 5 seconds or the interval if
  that is longer, for as long as ticks fail.
- **When an output fails**, Blitz waits before it reads on, up to 5 seconds, and
  the plugin waits with it.

## Generate and Consume

`Generate` answers with a stream. Send the records of a tick in as many messages
as needed and close the stream after the last one. A tick without records closes
it at once. Blitz may cancel the stream when it has enough, such as at the end of
a finite run.

`Consume` takes a batch and returns when the plugin is done with it. An Output
answers only after the records have reached their destination, because Blitz then
counts them as delivered and may shut down.

A batch for an Output has whatever is waiting, up to the [size limit](#message-size), and
can mix the types that the plugin takes. Blitz does not wait for a batch to fill up. It
sends a batch up to three times, 1 and 2 seconds apart, and only after `UNAVAILABLE` or a
crash. A batch does not go to a plugin that is restarting, and waits for it instead.

Both slow the other side down without further messages. A plugin that sends
faster than Blitz reads has to wait in its send call, and Blitz has at most one
batch waiting in `Consume`.

To translate, Blitz sends a batch with `Consume`, with `translation` set to one of
the declared pairs. Then it calls `Generate` with the same `translation` and reads
the results to the end before it sends the next batch. A record may give no
result or several. The results of a batch are all returned at that point: a
Translator holds nothing back for a later batch.

## Translating

A Translator makes a type useful to outputs that do not know it.

**A new type reaches OTLP as logs.** Declare a translation from your type to
`type.googleapis.com/opentelemetry.proto.logs.v1.ResourceLogs`. A log record with
attributes can carry nearly any structured data, and every output for logs can deliver
it. Put a readable line into `body`, the fields into attributes, and the time into
`time_unix_nano`.

**When Blitz translates**

- Only records of a type that no output takes are translated. If an output takes the
  type itself, it gets the records as they are, and nobody gets a translation as well.
  Otherwise, an output that takes both types would get each record twice.
- The type that comes out has to be one that an output takes. Blitz does not use the
  results of one translation for another. Each step can deliver a batch again after a
  failure, so the duplicates would add up. If you need two steps, do both in one plugin.
- This holds for the native signals of the built-in generators too.
- If a plugin offers several usable translations of a type, Blitz takes logs, metrics,
  traces or flows, in this order, or else the type that comes first by name. Between
  plugins, the [priority](plugins.md#translating-telemetry) decides.

**Rules for the results**

- They are of type `to_type_url`. Blitz drops others, and reports them.
- Results can come in any number of messages, each below the [size
  limit](#message-size), and Blitz passes them on as they arrive.
- All translations of a plugin take turns: no other batch comes between `Consume` and
  its `Generate`.
- If either call fails with `UNAVAILABLE`, or the plugin crashes, Blitz begins the batch
  again with `Consume`, twice at most. Results that had arrived before are not
  taken back, so they come twice.
- In a run with a count, the record that went in counts, and not the results. It counts
  once all that came out of it is delivered, or at once if that is nothing. Blitz does
  not know which result belongs to which record. If one is not delivered, the whole
  batch is made again.

## Start and Stop

An Effector does its work between `Start` and `Stop`, such as running a server.
Blitz asks for nothing in between. What the plugin does is its own affair.

**Start**

- Answer once the side effects are there, for example when the server accepts
  connections. Blitz starts its generators after that, so an output can send to the
  server from the first record on. Outputs exist earlier. One that connects at once,
  such as `tcp`, logs failed attempts until the server is up, and keeps trying.
- Keep working after the answer. The context of the call ends with it, so do not tie
  the work to that context.
- All plugins start at the same time, and stop at the same time. Do not count on
  another plugin being there first. Try again instead.
- If the work fails later, exit or stop reporting `SERVING`. Blitz then restarts the
  plugin.

**Stop**

- Blitz calls `Stop` after its outputs have sent their last records. It also calls it
  before it restarts a plugin that is unhealthy but still runs, and after a `Start`
  that failed or ran out of time, even if that call is still busy. So `Stop` has to
  undo half a start, and succeed when nothing runs.
- Undo everything before you answer, because the process ends right after. When the
  10 seconds are over, Blitz kills it.

**When there is no Stop**

After a crash, or when Blitz itself is killed, nobody has called `Stop`. The next
`Start` comes in a new process, and has to cope with what the old one left behind:

- Files, and objects in other systems, are still there. Use names that the next
  `Start` can find again, and replace or remove what it finds.
- The system closes the ports of the old process, but may keep one reserved for a
  while. Set `SO_REUSEADDR` on Linux and macOS, as Go does by itself.
- After a crash, Blitz kills the processes that the plugin had started. On Linux, macOS
  and FreeBSD it cannot reach one that has left the process group, such as a daemon.
  There, nobody ends them either when Blitz itself is killed.
- While a plugin restarts, its side effects are gone. Clients have to connect again.

## Push adapters

A push adapter speaks a protocol in which clients connect to a server and get telemetry
pushed. A plugin can be one: it has the sockets, and Blitz has the queues, decides who
gets a record, and counts. `Consume` cannot do that, since it is one call at a time for
the whole plugin, and one slow client would hold up all others. [Push Core](push.md) explains the engine.

> Blitz has the code for such plugins, but no setting that uses one yet.

Such a plugin serves a second service, `blitz.push.v1.PushAdapterService`, on the same
gRPC server. It is no capability of its own, so `PluginService` knows nothing of it. The
plugin declares Effector, because its server is a side effect. `Start` and `Stop` can do
nothing.

1. After `Start`, Blitz calls `Listen`. The plugin opens its server and answers
   `listening`. From then on it sends a `connection` for each client that has finished its
   handshake, with an ID and the policy for a slow client. That policy is the one of the
   system that the plugin simulates.
2. For each connection, Blitz calls `Deliver` and first sends the ID.
3. For each record, Blitz calls `Encode` once, however many clients there are, and sends
   the frame in the `Deliver` calls of those that get it. The plugin writes the frame and
   answers. The next one only comes after that.
4. When a client leaves, the plugin ends its `Deliver` call at once, not only at the next
   frame.
5. At the end, Blitz ends its side of `Listen`, and the plugin takes no more clients.
   Then Blitz ends its side of each `Deliver` call once the client has all its frames, and
   the plugin closes that connection.

These calls overlap with each other and with all calls of `PluginService`. They have no
deadline, except that `Encode` has the few seconds that a generator waits. When Blitz
cancels a `Deliver` call, the plugin has to end a write that is stuck.

When the plugin exits, its clients are gone, and records that were on their way to them are
lost. After a restart Blitz calls `Listen` again.

The Go SDK has [`PushAdapter`](../sdk/go/README.md#push-adapters) for this. The SDKs for
Python and Lua have nothing for it. In Python, generate the code from `push.proto` and
serve it without the SDK.

## Contributing to the environment

A DatagenProvider contributes to *surfaces*. A surface is a named part of how
Blitz builds its simulated environment. Its name is a family, a dot, and a
member:

| Surface | The plugin returns | Modes |
|---------|--------------------|-------|
| `seed.` and a key of `environment.seed_config`, such as `seed.users`. `seed.shared` is the seed of every stage without one of its own, and changes no plugin's seed | the seed, 0 or more | override |
| `value.first_name`, `value.surname`, `value.department`, `value.title` | the values that users get, with weights | both |
| `naming.hostname` | a hostname for each machine that Blitz lists | override |
| `environment.domain` | an `Environment` with only a `domain` | override |
| `environment.` and `networks`, `users`, `groups`, `systems`, `storage_systems`, `network_systems`, `object_stores`, `backup_appliances`, `hci_nodes`, `mainframes` or `edge_gateways` | an `Environment` with only that list | both |
| `identity.` and the full name of a message, such as `identity.acme.medical.v1.InfusionPump` | identities of a type that `Environment` has no message for | add |

Later versions of Blitz can have more members. The family `profile`, for sets of
behavior, is reserved: Blitz has no behavior profiles yet and refuses its surfaces.

[Site Names](../sdk/go/examples/sitenames/README.md) is a complete example. It overrides
`naming.hostname`, and its guide explains each decision.

Blitz derives everything else in an `Environment` from these parts, so no plugin
changes it: clocks and time servers, locations, certificates, accounts, access policies,
relationships, hardware, change events, failures, traffic and the
[partitions](coordination.md#partitions). They cover contributed machines like built-in
ones.

A claim is a surface with a mode:

- **ADD** puts new entries next to the built-in ones, which all stay. Any number of
  plugins can add to a surface, and the user does not have to allow it.
- **OVERRIDE** replaces what is built in. Only one plugin can override a surface, and only
  if its entry in the user's configuration [allows it](plugins.md#when-plugins-compete).
  The `priority` in a claim is not used.

A claim is an offer. The `grants` in a `ContributeRequest` say which claims Blitz uses, and
the plugin answers for those alone. If a plugin claims both modes and may not
override, it is asked to add. If it claims only to override and may not, Blitz does
not start.

**The order of the questions**

1. `seed` and `value`, before there is an environment.
2. Overrides in the order of the table above. `base` has the parts before it and the
   built-in version of the part itself. What Blitz generates afterwards builds on the new
   part, so an overridden network has built-in machines in it.
3. Additions, in the same order. `base` has all parts, with what was added before.
4. `naming.hostname`, for the machines of all plugins as well. If the instances have
   partitions and one of them lacks a machine, Blitz adds it and asks again for that one.
5. `identity`. `base` has all machines with their final names, clocks and locations.

Blitz then asks everything a second time, in the opposite order, and also reverses
`name_subjects`. **If an answer differs, Blitz does not start.** The error shows the
first difference. So derive each answer from its request, and not from one random number
generator that runs on from question to question. Blitz does not know the type of an
identity, so it compares the bytes of the `Any`. **Marshal the same identity the same way
each time.** The SDKs do that. If you pack an `Any` without one, turn on the deterministic
mode of your protobuf library, since many write the entries of a map in a random order. An
`Any` inside the identity needs the same care. All this happens before
generation starts, so a contribution never costs a call per record.

In a [simulation of several instances](coordination.md), only plugins of the instance that
builds the environment are asked. Those of the others get the finished environment.

**What an answer has to satisfy**

Anything that does not fit stops Blitz at startup with an error that names the plugin and
the surface. Blitz never goes on with the built-in part instead.

- **Only what was asked for** is in the answer. An `Environment` has the granted
  field and `schema_version`, and nothing else.
- **Seeds:** the sign of a negative one is dropped.
- **Values:** a weight of 0 counts as 1. A built-in value has the weight 1. First names
  and surnames become part of usernames, so they have up to 16 letters, hyphens and
  apostrophes. A username that Blitz makes of them has up to 20 characters. If it would
  get longer with the number that tells it from others, the end of the surname is left out
  there, but not in the UPN and the mail address. A department has up to 64
  characters, and none of `, = + < > # ; " \`.
- **Names** come back in the order of `name_subjects`, one for each. An empty name keeps
  the default. A name has up to 63 letters, digits and hyphens. No two machines can have
  the same one, in upper or lower case, and `ntp-01` to `ntp-04` belong to the time
  servers. Blitz changes everything that contains the name, such as the FQDN and the
  certificate. Storage arrays have no hostname.
- **Names that stay:** `index` makes a name unique. It is the machine's position, with
  contributed machines behind the built-in ones, so an additional machine never changes
  the index of another. The subjects of a call can be in any order, and need not be all of
  them.
- **Lists** refer only to what is in `base` or in the same answer. An override with an empty
  list is an error.
- **The domain** is there only when somebody has asked for one. The
  [configuration](environment.md#domain) can do that, and so does a plugin that overrides
  `environment.domain`. Without one, `base` has no `domain`, but always a `dns_suffix`
  for the FQDNs. `type` is `windows`, also if you leave it out, or `samba`. A Windows
  domain has a `ca`, and a Samba domain has none.
- **Networks** have an `id`, a `name` and an IPv4 `cidr` of /29 or larger. The gateway, if
  there is one, is an address in it. When a subnet is full, Blitz adds a /24 like it for
  the machines that do not ask for a subnet, by its ID or with an IPv6 address in it. For
  one that does, a full subnet is an error. The added ones are in 10.11.0.0 to
  10.29.255.255, so stay out of that range.
  No two networks overlap, neither in IPv4 nor in IPv6, and that includes the built-in
  ones if you add to them. DNS servers are IP addresses, and a VLAN is 0 to 4094.
- **Users** have a `username` and `display_name`, and in a domain a `upn`, `sid` and `dn`.
  A `username` has up to 20 characters and a `department` up to 64, as in Active Directory.
  A character that takes two units in UTF-16, such as an emoji, counts twice.
  **Groups** are there only in a domain, and have a `name`, `sid`, `dn`, `scope` and
  `type`. A membership can be in the user's `group_sids`, in the group's `member_sids` or
  in both, and Blitz completes the other side. Users that override the built-in ones come
  before the groups, so they name none.
- **Machines** can leave out what Blitz can fill in: the FQDN, the domain, the OU, the S3
  endpoint, the `system_ref` of services and applications, and in each interface the
  subnet and the addresses. Hosts need a `host_id`, an operating system, a `role`, a
  `tier` and an `arch` that Blitz knows. Appliances need what their messages describe.
  Leave out `clock`, `location` and `hardware`, which Blitz always sets itself.
- **What needs a domain** is an error without one that names `environment.domain_name`:
  a group, a machine with the role `dc`, a domain, an OU or a certificate of a machine,
  and the `upn`, `sid`, `dn` or `group_sids` of a user. A controller runs Windows in a
  Windows domain, and one of [these Linux releases](environment.md#samba-domains) in a
  Samba domain, where no machine that you contribute has a certificate.
- **Numbers of machines** are not negative, and 0 stands for one you leave out, where
  the machine can do without. A machine has up to 8192 cores, 256 TiB of memory, 1073741824
  in `disk_gb` and 1 EB of storage capacity. Mind the unit in the name of the field.
- **A hyperconverged cluster** is formed by the nodes with one `cluster_name`. Each needs
  `max_cluster_nodes`, the largest cluster that its maker supports, from 1 to 128. It is
  the same in all nodes of the cluster, and the cluster has no more nodes than that. The
  software in `os` and the type of the `hypervisor` are the same too, but not their
  versions. If Blitz [knows that type](environment-schema.md#types-of-hyperconverged-clusters),
  such as Nutanix AOS on ESXi with 48 nodes, its limit holds as well. The nodes that Blitz
  generates leave the field out, so set it if your answer has them from `base`.
- **How many nodes a cluster can lose** and still serve its data is `max_failed_nodes`, from
  0 to one less than it has, and the same in all of its nodes. A cluster of a type that
  Blitz does not know needs it, and 0 is not the same as leaving it out. If it loses more,
  all of its nodes are down. For a type that Blitz knows, leave it out to get the vendor's
  default, or set what the administrator chose. Blitz refuses more than
  [the vendor allows](environment-schema.md#types-of-hyperconverged-clusters) for that many
  nodes. Leave it out of nodes that join a cluster of `base`, whose nodes do not have it.
- **Interface names** exist once on a machine, and one without a name counts as
  `management`. They become the IDs of hardware components, so they are not named like
  another part, such as `disk-1`, `fan-1` or `fc-1`. The same holds for the IDs of storage
  controllers. Drive slots, shelves, nodes and partitions have a name each as well.
- **Hardware** follows from the `model` of an appliance. One with a model that Blitz does
  not know has none, so no component of it fails, and the hardware metrics do not have
  it. Hosts always have hardware.
- **IP addresses** are inside a subnet of the environment, and are not its first or last
  IPv4 address or the gateway. A machine that leaves out its IPv6 address has none. In a
  subnet without an `ipv6_cidr`, a machine cannot have one.
- **IP and MAC addresses** belong to one machine. One that another machine has is an error
  that names both. If an override takes the address of a built-in machine, that machine
  gets another one instead.
- **IDs, hostnames, usernames, UPNs, SIDs, group names and CIDRs** exist once.
  In a domain, Blitz gives some to accounts and groups of its own, so no user or group
  has the RID 502, 515, 516, 517 or one from 100000 in the SID of the domain, or a SID
  that starts with `S-1-5-80-`. No group is named `Domain Computers`,
  `Domain Controllers` or `Cert Publishers`, which Blitz adds to the others with the
  machines in them. No user is named `krbtgt`, ends in `$`, or is like `svc-iis-prod`:
  `svc-`, then `iis`, `sp`, `node` or `java`, then `-prod`, `-stage`, `-test` or `-dev`.
  Without a domain, only the names with `node` and `java` are taken.
- **Applications and services** can be on a host twice, such as two versions of a
  runtime. For everything that Blitz derives they count as one, and the first is it.
- **Machines that the generators need** still have to be there after an override. The error
  names the generator and the missing kind of machine. Blitz adds none to a list that a
  plugin has replaced, not for a partition either. An instance that finds no machine for a
  generator in its partition says so when it starts.

**Identities of your own types** reach every plugin in
`EnvironmentContext.extra_identities`, unopened. That includes plugins of other authors
and of other instances. So do not put real secrets into them, or into anything else that
you contribute.

## Errors

An error is a gRPC status. Its message is shown to the user, so say what is wrong
and do not include secrets.

| Status | Meaning |
|--------|---------|
| `INVALID_ARGUMENT` | The configuration or the request is wrong. Trying again does not help. |
| `FAILED_PRECONDITION` | The call came at the wrong time, or the environment's `schema_version` is not supported. |
| `UNIMPLEMENTED` | The plugin does not serve the method. For a declared capability this is a bug in the plugin. |
| `RESOURCE_EXHAUSTED` | A message is over the size limit. gRPC returns it by itself, so do not use it for "try again later". |
| `UNAVAILABLE` | It did not work this time. The only status after which Blitz may send the same batch again. |
| Any other | The call failed. |

| Failed call | Effect |
|-------------|--------|
| `Describe`, `Contribute`, `Initialize`, `Start` | Blitz does not start. After a restart, it counts as another crash. |
| `Generate` | The records received before the error count. The tick is not repeated, and the next one has the next index. |
| `Consume` | The whole batch counts as not delivered. After `UNAVAILABLE` Blitz may repeat it, so a record can arrive twice. |
| `OnEnvironmentChange` | The plugin keeps running. After `INVALID_ARGUMENT`, `FAILED_PRECONDITION`, `UNIMPLEMENTED` or `RESOURCE_EXHAUSTED` it gets the current environment with the next change or restart. After any other error Blitz also tries again, first after 1 second and then less and less often, up to every 5 minutes. |
| `Stop` | Blitz reports it and ends the process anyway. |

If only some records of a batch can never be delivered, answer without an error
and list them in `rejected`. Blitz does not send the batch again for them. In a counted
run they do not count, so a generator makes others in their place, and a file replay
tries the same line up to three more times. An index that is not in the batch is a bug
in the plugin. Blitz then takes the whole batch as not delivered.

A failing plugin does not stop Blitz once it runs.

## Message size

gRPC libraries refuse to receive more than 4 MiB by default. An environment can be
larger, so both sides **raise the limit for received messages to 64 MiB**. A
plugin that does not works with small environments and fails with
`RESOURCE_EXHAUSTED` on large ones:

```go
grpc.NewServer(grpc.MaxRecvMsgSize(64 << 20))
```

```python
grpc.server(executor, options=[("grpc.max_receive_message_length", 64 << 20)])
```

Keep each message with records below 4 MiB. `Generate` can send any number of
them, and Blitz splits batches for `Consume` in the same way. An Output does not get a
record that is larger than that alone. Blitz reports an
environment over 64 MiB as an error instead of sending it.

## Changing the interface

Edit the `.proto` files, then run `make proto`, which lints them and regenerates
the Go code. The Python SDK has generated code of its own: run
`python scripts/generate_proto.py` in `sdk/python`. `make proto-check` and
`make proto-breaking` run in CI. The tests in `proto/blitz/plugin/v1` run every
method and capability against an in-memory plugin. One of them fails when a native
record type gains a field, until [Native signals](#native-signals) has a place for
it.

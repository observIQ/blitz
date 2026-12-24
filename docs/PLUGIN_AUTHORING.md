# Writing Plugins

A plugin adds something to Blitz that it does not have: another kind of telemetry, another
destination, or other machines and names in the environment that Blitz simulates. It is a
program of its own, so it needs no change to Blitz and can be in any language.

This guide goes from an empty directory to a plugin that runs on two Blitz instances at
once. You need Go, and Linux or macOS for the commands as they are here.

- [How a plugin works](#how-a-plugin-works)
- [Choose a language](#choose-a-language)
- [Run a first plugin](#run-a-first-plugin)
- [What is behind an SDK](#what-is-behind-an-sdk)
- [Test it alone](#test-it-alone)
- [Several capabilities in one plugin](#several-capabilities-in-one-plugin)
- [Capabilities that need each other](#capabilities-that-need-each-other)
- [Override what is built in](#override-what-is-built-in)
- [Run it on several instances](#run-it-on-several-instances)
- [Give it to others](#give-it-to-others)

Two other pages have the details. [Plugin Interface](plugin-interface.md) is the contract
between Blitz and a plugin. [Running Plugins](plugins.md) is for the people who use yours.

## How a plugin works

The user lists the plugin in the configuration of Blitz. Blitz then starts the program and
calls it over gRPC, on the same computer. The plugin never calls Blitz.

First, Blitz asks what the plugin can do. There are five capabilities, and a plugin has one
or more of them:

| Capability | Use it to | Blitz calls it |
|------------|-----------|----------------|
| Producer | make telemetry | at a fixed rate, for the records of one *tick* |
| Output | deliver telemetry to a place that Blitz does not know | with a batch of records |
| Translator | turn one type of telemetry into another, so that an output can take it | with a batch of records |
| Effector | do something outside of Blitz, such as running a server | to start and to stop |
| DatagenProvider | add to the simulated environment, or replace parts of it | while Blitz builds the environment |

The *simulated environment* is the company that Blitz makes up: machines, users, networks
and more. The generators take their hostnames and addresses from it, and every plugin gets
it too. Use it, and your telemetry fits theirs. [environment.md](environment.md)
describes it.

## Choose a language

| | Go | Python | Lua |
|---|----|--------|-----|
| Guide | [sdk/go](../sdk/go/README.md) | [sdk/python](../sdk/python/README.md) | [sdk/lua](../sdk/lua/README.md) |
| How it runs | a compiled program | a Python program that serves gRPC itself | a script in `blitz-lua`, a program that has a Lua VM and the Go SDK in it |
| To give to users | one file | the program and a Python environment | one script, since the packages of Blitz have `blitz-lua` |
| Choose it for | anything | Python libraries that you want to use | small plugins that make or change telemetry. A script has no access to files or the network |

**Go comes first.** Blitz is written in Go, the Go SDK is what the Lua runner is built on, and
the larger examples are in Go.

**Any other language works as well.** All that a plugin needs is a standard gRPC library: the
service is in [plugin.proto](../proto/blitz/plugin/v1/plugin.proto), and Blitz has no private
calls for its own SDKs. A plugin that keeps to the [contract](plugin-interface.md) works,
whatever it is written in. The SDKs only save you work.

The same small plugin exists in [Go](../sdk/go/examples/doorbadges/main.go),
[Python](../sdk/python/examples/door_badges.py) and
[Lua](../sdk/lua/examples/door-badges.lua). A test checks that all three make the same records
from the same seed, so you can compare them line by line.

## Run a first plugin

That small plugin, `door-badges`, logs a line whenever someone opens a door. Get Blitz, and
build it together with the plugin:

```sh
git clone https://github.com/observIQ/blitz
cd blitz
go build -o blitz ./cmd/blitz
go build -o plugins/door-badges ./sdk/go/examples/doorbadges
```

Save this as `config.yaml`:

```yaml
plugins:
  - name: door-badges
    config:
      doors: [lobby, pharmacy]
output:
  type: stdout
```

Blitz finds the program because it is in `plugins` and has the name of the entry. Start it,
and stop it with Ctrl-C:

```sh
./blitz --config config.yaml
```

Between the log lines of Blitz, there is one from the plugin every second:

```text
2026-01-15T09:30:00Z badge accepted user=jsmith door=pharmacy
```

Now make it yours. Copy the directory of the example, change it, and build it again. The
guide of each SDK shows the whole program, how to install the SDK in a project of your own,
and what each function gets and returns.

## What is behind an SDK

Skip this section if you use an SDK. It shows what one does, for writing a plugin in another
language.

A plugin is a gRPC server with two services: `PluginService` from
[plugin.proto](../proto/blitz/plugin/v1/plugin.proto), and the standard
[health service](https://github.com/grpc/grpc/blob/master/doc/health-checking.md). In the life
of a plugin, Blitz calls these methods:

| Order | Method | The plugin |
|-------|--------|------------|
| 1 | `Describe` | says its name, version and capabilities |
| 2 | `Contribute` | gives its part of the environment, if it is a DatagenProvider |
| 3 | `Initialize` | checks its settings, and gets the seed and the environment |
| 4 | `Start` | begins its work outside of Blitz, if it is an Effector |
| 5 | `Generate`, `Consume` | makes, takes or translates records |
| 5 | `OnEnvironmentChange` | learns that another Blitz instance has joined or left |
| 6 | `Stop` | ends what `Start` began |

[without_sdk.py](../sdk/python/examples/without_sdk.py) is a complete, short plugin
in Python that does not use the SDK of Blitz. Each step is one that you need in any language:

1. **Generate code** from the `.proto` files, with the tool of your language.
2. **Implement the methods** of your capabilities, and `Describe`, `Initialize` and
   `OnEnvironmentChange` in any case. Refuse an environment with a `schema_version` that you do
   not know.
3. **Let the server accept large messages**, up to 64 MiB. An environment can be that large.
4. **Listen on a Unix socket** in the directory that `PLUGIN_UNIX_SOCKET_DIR` names. On Windows,
   listen on `127.0.0.1` instead.
5. **Report the service `plugin` as healthy**, and then print one line, the handshake. It tells
   Blitz where to connect: `1|1|unix|/path/of/the/socket|grpc`.
6. **Exit when standard input ends**, if `BLITZ_PLUGIN_STDIN` is `held`.

To run it, in the clone of Blitz from above:

```sh
python3 -m venv .venv
.venv/bin/pip install grpcio-tools grpcio-health-checking opentelemetry-proto
.venv/bin/python -m grpc_tools.protoc -I proto --python_out=plugins --grpc_python_out=plugins \
  blitz/plugin/v1/plugin.proto blitz/environment/v1/environment.proto
(echo "#!$PWD/.venv/bin/python"; cat sdk/python/examples/without_sdk.py) > plugins/hello
chmod +x plugins/hello
```

With `name: hello` in the configuration, and no `config`, it logs lines such as
`hello from thor-web-01`.

[The contract](plugin-interface.md) has the rest, such as deadlines, errors and the
[random numbers](plugin-interface.md#random-numbers) that make a run repeatable.

## Test it alone

Test in three steps, from fast to real.

**1. The functions, without Blitz.** The Go SDK has `plugintest`, which plays the part of Blitz
in a normal Go test, as in [the test of door-badges](../sdk/go/examples/doorbadges/main_test.go).
It also [runs Lua scripts](../sdk/lua/README.md#testing).

**2. The program, in Blitz.** Run it with a count, so that Blitz ends by itself:

```sh
./blitz --config config.yaml --generator-count 5
```

Blitz checks a lot at the start: what the plugin declares, its settings, and what it adds to the
environment. If something is wrong, Blitz ends with an error that names the plugin.

**3. The same run twice.** Set the seed, and compare what comes out:

```yaml
plugins:
  - name: door-badges
output:
  type: stdout
environment:
  seed_config:
    shared: 42
```

Both runs should pick the same users in the same order. Only the times differ. If more
does, the plugin uses the clock, other random numbers, or something without a
fixed order, such as a Go map. Take random numbers from the tick instead. They also stay the same
when Blitz restarts the plugin after a crash.

## Several capabilities in one plugin

Put capabilities into one plugin when they share something. Otherwise, write two plugins. They
are easier to test, and the user can run one without the other.

[Medical Devices](../sdk/go/examples/medicaldevices/README.md) is the example to read. It
simulates devices such as infusion pumps, and reports on them in two ways. As a Producer, it gives
Blitz metrics and logs. As an Effector, it sends messages to an MQTT broker:

```go
		Producer:   &blitzplugin.Producer{Produces: []string{blitzplugin.Metrics, blitzplugin.Logs}, Produce: m.produce},
		Effector:   &blitzplugin.Effector{Start: m.start, Stop: m.stop},
```

- **Have one source of truth.** Both reports are made from the same state of the same devices,
  so they agree. If each part had devices of its own, the two would soon contradict each other.
- **Protect what the parts share.** Blitz makes one call at a time for each capability, but calls
  for different ones overlap. Medical Devices keeps its MQTT connection in an atomic pointer,
  because `Stop` can take it away during a tick.
- **No part may hold up another.** Blitz waits for each tick, so a tick must not wait for
  the broker. Medical Devices drops messages that it cannot send, and counts them.
- **Declare what the program can do**, not what the user has switched on. Blitz asks for the
  capabilities before the plugin gets its settings. Without a broker in the settings, `Start` of
  Medical Devices does nothing.

## Capabilities that need each other

**Blitz does not know that one part of your plugin needs another, and does not check it.** That is
your job, within one plugin and between several. This is what you can rely on:

- `Contribute` comes first. Then `Initialize`, and then `Start`. Ticks and batches begin when the
  `Start` of every plugin has returned.
- All plugins start at the same time, and stop at the same time. There is no order between them.
- After a crash, Blitz starts the plugin again and calls `Initialize` and `Start`, but not
  `Contribute`. The environment still has what the plugin gave it the first time.

So plan for these cases:

| If | Then |
|----|------|
| the Producer needs what `Start` sets up | set it up before `Start` returns, and return an error if that fails |
| the Producer needs what `Contribute` made | do not keep it in a variable, because it is gone after a crash. Read it from the environment that `Initialize` gets |
| the Effector shows what the Producer makes | let the ticks drive it, as Medical Devices does. A clock of its own would run on when the ticks end |
| the plugin needs another plugin | try again until that one is there, and say in your README that both are needed |
| an Output needs a type that only your Producer makes | nothing to do: Blitz matches them by type, and does not start if a plugin that is only an Output would get nothing. For a plugin with other capabilities too, it logs a warning |

## Override what is built in

A DatagenProvider changes the simulated environment before anything runs. It works on
*surfaces*, such as `environment.users` or `naming.hostname`.
[The contract](plugin-interface.md#contributing-to-the-environment) lists them all. For each, a
plugin claims one of two modes, or both:

- **Add** puts something next to what is there. Any number of plugins can, and the user has to
  allow nothing.
- **Override** replaces what is built in. Only one plugin can, and only if the user allows it.

[Site Names](../sdk/go/examples/sitenames/README.md) is the example for an override. It replaces
hostnames such as `thor-web-01` with ones such as `chi-srv-0042`. Its README explains every
decision. These patterns apply to all overrides:

- **Leave the decision to the user.** Their configuration names the surface, as in
  `datagen: [naming.hostname]`. If the plugin can only override and is not allowed to, Blitz does
  not start and shows the line that is missing. Put that line into your README.
- **Claim both modes if both make sense.** Without permission to override, the plugin is then
  asked to add. Look at what was granted, and answer only that.
- **Claim as little as you can.** Two plugins that override the same surface cannot both have it.
- **Work from the request alone.** Blitz asks each question twice, the second time in the opposite
  order, and does not start if the answers differ. So keep no counter and no random number generator
  between calls. The SDKs have a random number generator for this that depends on the request.
- **Pack an identity the same way each time.** Blitz compares its bytes. The SDKs take care of
  that. An `Any` that you pack without the SDK needs the deterministic mode of your protobuf
  library, or a map in it can differ from one answer to the next.
- **Keep what you do not know.** In `naming.hostname`, an empty name keeps the built-in one. A later
  version of Blitz can have machines of a new kind, and the plugin should not fail on them.
- **Change the part, and Blitz changes the rest.** A new hostname is also in the certificate of the
  machine and in its FQDN.

## Run it on several instances

Several Blitz instances can [simulate one environment together](coordination.md). They find each
other through a [NATS](https://nats.io) server, and divide the machines between them. A plugin
talks only to its own instance and needs no NATS client. But a plugin that knows nothing of this
does the same work on every instance.

**Decide who speaks for what.** There are two ways:

- **One instance runs the plugin.** List it only there. This suits a plugin that does not
  describe the simulated machines, such as Medical Devices.
- **Every instance runs it, for its own machines.** The environment has a list of *partitions*, one
  for each instance, and the plugin knows the name of its own.

[heartbeats](../sdk/go/examples/heartbeats/main.go) does the second. It logs a line for each host of
its instance. This is how it finds them:

```go
	own := map[string]bool{}
	for _, partition := range partitions {
		if partition.GetInstance() == snapshot.Instance() {
			for _, id := range partition.GetMachineIds() {
				own[id] = true
			}
		}
	}
	var hosts []*environmentv1.System
	for _, host := range snapshot.Systems() {
		if own["system/"+host.GetHostname()] {
			hosts = append(hosts, host)
		}
	}
	return hosts
```

To see it, build it and Site Names in the clone of Blitz:

```sh
go build -o plugins/heartbeats ./sdk/go/examples/heartbeats
go build -o plugins/site-names ./sdk/go/examples/sitenames
```

Save this as `mesh.yaml`:

```yaml
plugins:
  - name: heartbeats
  - name: site-names
    datagen: [naming.hostname]
    config:
      site: chi
output:
  type: stdout
coordination:
  servers: ["nats://localhost:4222"]
  simulation: heartbeats
  instance: a
  environmentProvider: a
  partitions: [a, b]
```

Start [a NATS server](https://docs.nats.io/running-a-nats-service/introduction/installation) on
the same computer with `nats-server`. Then start each instance in a terminal of its own. The
second one gets another name, and another port for its metrics:

```sh
./blitz --config mesh.yaml
```

```sh
./blitz --config mesh.yaml --coordination-instance b --metrics-port 9101
```

Both log lines such as `heartbeat of chi-srv-0002`, and no host is in both. This is what happened:

- **Only instance `a` asked Site Names for names**, because it is the `environmentProvider`. Instance
  `b` got the finished environment, with the same names in it. It logs a warning that its own
  plugins did not contribute.
- **Each plugin got the whole environment**, so it can name machines of the other instance, for
  example as the client of a server. It only speaks for its own.

When an instance joins or leaves, each plugin is told. The guides of the SDKs say how. Three
things are good to know:

- **Do not take over.** If an instance is gone, its machines are silent, and the partitions stay as
  they are. The built-in generators do the same.
- **Be ready to be told twice.** If the plugin answers with an error, Blitz can tell it the same
  again.
- **Expect no order between instances.** Who joins when differs from run to run, so telemetry that
  depends on it cannot be repeated.

A test does not need NATS: the test of heartbeats
[hands the plugin partitions](../sdk/go/examples/heartbeats/main_test.go) and looks at what it makes.

## Give it to others

There is no store for plugins, and Blitz never downloads one. Users get your program from you and put
it into [a directory where Blitz looks](plugins.md#where-blitz-looks), or name its `path`.

- **Go:** build one file for each system, with `CGO_ENABLED=0`. It then also runs in
  [the container image of Blitz](plugins.md#in-a-container), which has no other programs in it.
- **Python:** users need Python and your dependencies. [The guide](../sdk/python/README.md#install-and-run)
  shows how a virtual environment and an entry point make one program of that.
- **Lua:** give them the script. It has to be in a directory that
  [only administrators can change](../sdk/lua/README.md#install-and-run).

Tell your users:

- the lines for their configuration, with every setting and its default
- which surfaces the plugin overrides, and that they have to allow it
- on which instances to list it, if they run several
- what it sends to other systems, and where

Before you release it, check that:

- the name in the program is the one that you tell users to write
- a wrong setting gives an error that says what to change, and no error or log line has a password in it
- the plugin still works after its process was killed, since Blitz starts it again
- it stops within 10 seconds, and leaves nothing behind

Blitz keeps supporting every version of the interface that it has shipped, so
[a new Blitz runs old plugins](plugin-interface.md#version-negotiation).

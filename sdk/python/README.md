# Blitz Plugin SDK for Python

Write a [Blitz](https://github.com/observIQ/blitz) plugin in Python. A plugin is a
program of its own that Blitz starts and calls over gRPC. The SDK does the
process and protocol part of the
[plugin interface](../../docs/plugin-interface.md), and you write one class.

It needs CPython 3.11 or later.

If plugins are new to you, start with [Writing Plugins](../../docs/PLUGIN_AUTHORING.md).

A plugin can make telemetry (Producer), deliver it (Output), translate it
(Translator), run something of its own (Effector), or change the simulated environment
(DatagenProvider).

## An example

This plugin produces a log line whenever someone opens a door. It is in
[examples/door_badges.py](examples/door_badges.py):

```python
import blitz_plugin as blitz


class DoorBadges(blitz.Plugin):
    name = "door-badges"
    version = "1.0.0"
    produces = (blitz.LOGS,)

    def initialize(self):
        if unknown := sorted(self.config.keys() - {"doors"}):
            raise blitz.ConfigError(f"there is no setting {unknown[0]}")
        doors = self.config.get("doors")
        self.doors = ["lobby"] if doors is None else doors
        names = self.doors if isinstance(self.doors, list) else []
        if not names or not all(isinstance(name, str) and name for name in names):
            raise blitz.ConfigError("doors has to be a list with at least one name")

    def produce(self, tick):
        user = tick.random.choice(self.environment.users)
        door = tick.random.choice(self.doors)
        yield blitz.log_record(
            f"{tick.time:%Y-%m-%dT%H:%M:%SZ} badge accepted user={user.username} door={door}",
            time_unix_nano=tick.time_unix_nano,
            severity_text="INFO",
            resource={"host.name": f"badge-{door}", "telemetry.source": self.name},
        )


if __name__ == "__main__":
    blitz.serve(DoorBadges())
```

With `doors` set to `["pharmacy"]` in its configuration, it gives lines such as:

```text
2023-11-14T22:13:20Z badge accepted user=mgarcia door=pharmacy
```

## Install and run

The package is not published. Install it from the repository into a virtual
environment, next to your plugin:

```sh
python3 -m venv .venv
.venv/bin/pip install "blitz-plugin-sdk @ git+https://github.com/observIQ/blitz#subdirectory=sdk/python"
```

Blitz runs one executable file, without a shell, and passes on only a few
environment variables. `PYTHONPATH` and `VIRTUAL_ENV` are not among them, so the
file has to find its own Python. On Linux and macOS, a first line with the full path
does that. With the example above in `door_badges.py`:

```sh
mkdir plugins
(echo "#!$PWD/.venv/bin/python"; cat door_badges.py) > plugins/door-badges
chmod +x plugins/door-badges
```

A configuration file for Blitz names the plugin and has its settings:

```yaml
plugins:
  - name: door-badges
    config:
      doors: [pharmacy]
output:
  type: stdout
```

Without a `path`, Blitz looks for a file called `door-badges` in `plugins` in the
working directory, among other places. Start Blitz, and it prints a line a second:

```sh
blitz --config config.yaml
```

[plugins.md](../../docs/plugins.md) has the other keys, such as `rate` and `seed`,
where Blitz looks, and which programs it refuses to run.

For a plugin with more than one file, package it with an entry point.
`pip install` then writes the executable file, here `.venv/bin/door-badges`:

```toml
[project.scripts]
door-badges = "door_badges:main"
```

`main` is a function that calls `blitz.serve(DoorBadges())`. Name the file with its
full path in the configuration, as in `path: /opt/door-badges/.venv/bin/door-badges`.
On Windows, where the SDK is not tested yet, it is `.venv\Scripts\door-badges.exe`.

Do not use `.venv/bin/python` as the `path`, with your file in `args`. It is a link,
and Blitz runs the Python that it points to, which does not know the virtual
environment.

A plugin started by hand only says that it is one.

## What to write

Extend `Plugin`, set `name`, and override the methods of the capabilities your
plugin has. The SDK declares them to Blitz, and refuses to start when a method and
its attribute do not match.

| Capability | Attribute | Methods |
|------------|-----------|---------|
| Producer | `produces`: type URLs | `produce(tick)` returns or yields records |
| Output | `delivers`: type URLs | `deliver(batch)` returns once the records have arrived |
| Translator | `translates`: pairs of type URLs, from and to | `translate(batch)` returns or yields all results |
| Effector | | `start()` and `stop()` |
| DatagenProvider | `contributes`: `Claim.add(surface)` or `Claim.override(surface)` | `contribute(request)` returns a `contribution(...)` |

Two more methods are optional. `initialize()` checks the configuration and
prepares the plugin. `environment_changed()` updates what you derived from the
environment.

From `initialize()` on, the plugin has these attributes:

| Attribute | It is |
|-----------|-------|
| `self.config` | the plugin's section of the Blitz configuration, as a `dict` |
| `self.seed` | the seed. `tick.random` already uses it |
| `self.environment` | the latest environment: `users`, `systems` and the rest of [environment.proto](../../proto/blitz/environment/v1/environment.proto) |
| `self.snapshot` | its `revision`, the names of this `instance` and its `peers`, and `identities(MessageClass)` from other plugins |

`contribute()` runs before `initialize()`, so it gets everything in its request:
`grants`, `config`, `seed`, `now`, `base`, `name_subjects` and `random()`.

`self.snapshot.peers` has the instances that run now. Which machines belong to which
instance does not depend on them, but is in `self.environment.partitions`. When another
instance joins or leaves, Blitz calls `environment_changed()`:

- **Make it safe to repeat.** After an error, Blitz can call it again with the same
  revision. `self.snapshot` is the new one by then.
- **Make it quick.** The plugin does nothing else meanwhile.

### Contributing to the environment

[The contract](../../docs/plugin-interface.md#contributing-to-the-environment) lists the
surfaces and what an answer has to have. `contribute()` answers for the surfaces in
`request.grants`.

- **Overriding needs the user.** Their entry for the plugin has to list the surface under
  `datagen`, or to have a `priority`. If neither is there and the plugin cannot add
  instead, Blitz does not start.
- **Blitz asks every question twice**, the second time in the opposite order, and does not
  start if an answer differs. `request.random(index)` is made for that: it gives the same
  numbers for the same index, whenever you ask. Do not use the `random` module, a
  generator that you keep between calls or subjects, the clock, or the order of a `set`.
- **An empty answer is an error** for an `environment` surface, so contribute at least one
  entry.
- **Hyperconverged nodes need `max_cluster_nodes`**, the largest cluster that their maker
  supports. The nodes in `request.base` that Blitz generated do not have it. In a cluster
  of a type that Blitz does not know they also need `max_failed_nodes`, how many nodes it can
  lose.
- **Every plugin can read identities** that you contribute, those of other authors
  included. Keep secrets out of them.

### Records

`log_record`, `gauge`, `counter`, `histogram`, `span` and `flow` make the native
signals, whose types are `LOGS`, `METRICS`, `TRACES` and `FLOWS`. For a type of
your own, `record(message)` wraps any protobuf message, `type_url(MessageClass)`
gives its type URL, and `unpack(record, MessageClass)` opens it. An Output finds
the type of a record in `record.payload.type_url`.

A `histogram` with observations needs `minimum` and `maximum`, the lowest and the
highest value so far. Without them it raises `ValueError`.

Times are integers in nanoseconds, since a `datetime` has only microseconds. Use
`tick.time_unix_nano` and not the clock. Attributes are written in the order of
their keys, so that the same ones always make the same record.

A record has to be smaller than 4 MiB. The SDK splits a tick over as many messages
as it needs.

### Errors

| Raise | When |
|-------|------|
| `ConfigError(message)` | the user has to change the configuration |
| `RetryableError(message)` | a delivery failed and the same batch can be sent again, so records may arrive twice |
| `PluginError(message, code)` | another gRPC status fits better |

Any other exception fails the call as well, and its traceback goes to the log.
Blitz shows its type and text to the user, so keep secrets out of it.

When only some records of a batch can never be delivered, call
`batch.reject(index, reason)` for each and return normally.

### Threads

Blitz makes one call per capability at a time, and the SDK holds back a call until
the one before it has ended. Calls for *different* capabilities overlap, in
different threads. If `produce` and `deliver` share a variable, protect it with a
lock. `initialize`, `environment_changed` and `contribute` never overlap with
anything.

Blitz gives up on a call that takes too long. A loop in `deliver` or `produce`
that waits for something should check `batch.cancelled` or `tick.cancelled`.

### Output and logging

Use `logging`. The SDK sends it to Blitz's log with its level, from `INFO` up,
unless you have configured the root logger yourself.

`print` is safe, because the SDK points standard output at standard error, also
for child processes. Only what is flushed *before* `serve()` can break the start,
since Blitz expects its handshake on the first line of standard output.

### Stopping

When Blitz stops the plugin, `serve()` returns and the program can clean up. There
are about two seconds before Blitz ends it by force. If side effects still run,
because Blitz has crashed for example, the SDK calls `stop()` first. If that or
another call has not ended after 1.7 seconds, `serve()` ends the program instead
of returning.

Standard input belongs to the SDK. Its end is how Blitz asks a plugin to exit.

## Random numbers

Draw from `tick.random`, and in `contribute()` from `request.random(n)`, with a
different number for each thing. `Random.derive(seed, n1, n2, ...)` makes more
generators. They have `uint64()`, `below(n)`, `random()`, `choice(options)` and
`bytes(n)`, and give the
[same numbers in every language](../../docs/plugin-interface.md#random-numbers).

Do not use the `random` module or `hash()` of a text for records. The first starts
differently on each run unless you seed it, and the second always does.

## Development

The SDK has its own tools and CI job (`.github/workflows/sdk-python.yml`), and
nothing in the Go build depends on it. In this directory, with
pip 25.1 or later:

```sh
python3 -m venv .venv && . .venv/bin/activate
pip install -e . --group dev
ruff check && ruff format --check && mypy
coverage run -m pytest && coverage combine && coverage report
python scripts/generate_proto.py
```

The last command regenerates the code under `src/blitz_plugin/proto` after a
change to a `.proto` file. The code is committed, as it is for Go, and CI fails
when it is out of date.

The end-to-end tests need Go. Without it they are skipped, except in CI. They run
plugins under small programs in `tests/hosts`, which are built with Blitz's
`go.mod` but belong to none of its packages:

- `goplugin.go` is a plain go-plugin client. It passes calls through without
  decoding them, so the tests themselves are Python.
- `blitz.go` takes a plugin through a crash, a restart and a stop in Blitz's own
  host.
- `decode.go` decodes the records of an answer with Blitz's own code, and writes what
  Blitz sees.
- `nats.go` is the server through which two instances of Blitz find each other.

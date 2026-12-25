# Running Plugins

A plugin is a separate program that adds to Blitz. This page is for people who run
plugins. To write one, start with [Writing Plugins](PLUGIN_AUTHORING.md).

Blitz runs a plugin when the `plugins:` list of its configuration file names it, and
only then. A program that merely lies in a plugin directory is never started.

```yaml
plugins:
  - name: door-badges
    config:
      doors: [lobby, pharmacy]
```

| Key | Default | Description |
|-----|---------|-------------|
| `name` | required | The name the plugin gives itself: lowercase letters, digits and hyphens. Each name can be there once. |
| `path` | | Absolute path of the program. Without it, Blitz looks for a file called `name`, see [Where Blitz looks](#where-blitz-looks). |
| `args` | | List of arguments for the program. Other users of the machine can see them, so keep credentials in `config`. |
| `seed` | derived | Seed for the plugin's random choices, see [Seeds](#seeds). |
| `rate` | `1s` | Time from one request for telemetry to the next, such as `500ms`, for a plugin that makes telemetry. See [Telemetry from plugins](#telemetry-from-plugins). |
| `priority` | | Rank from -2147483648 to 2147483647. It lets the plugin override every part of the simulated environment that it offers to, and ranks its translations. The highest wins. See [When plugins compete](#when-plugins-compete). |
| `datagen` | | List of surfaces of the simulated environment, such as `naming.hostname`, that this plugin may override, whatever the priorities say. |
| `config` | | The plugin's own settings. Blitz passes them on without looking inside. |

A key that is not in this table is an error. Since plugins are a list, there are no
flags or environment variables for them.

Blitz starts the listed plugins, waits until they are ready, and then starts its
generators. If a plugin cannot start, Blitz does not start either. A plugin that
crashes later is [started again](plugin-interface.md#order-of-calls). When Blitz
stops, it stops the plugins last.

A plugin can make telemetry (the Producer capability), deliver it (Output), translate it
(Translator), run something of its own (Effector), and
[change the simulated environment](#changing-the-simulated-environment)
(DatagenProvider).

A plugin that only acts outside of Blitz, such as one that runs a server, needs no
generator and no output. The `plugins:` list alone is a complete configuration. Blitz
then runs until it is stopped, even if the plugin fails for good. That is also so with a
`generator.count`, because there is nothing to count. It logs a warning in that case.
With `onFinish: idle`, plugins keep running after the count is reached.

A Blitz that is [embedded](embed.md) in another program does not run plugins. It
refuses a configuration that lists any.

## Plugins in this repository

These are examples to learn from. They work, but none is in the packages of Blitz. The page
of each says how to get it running.

| Plugin | What it does | Written in | How to get it |
|--------|--------------|------------|---------------|
| Door Badges | Makes a log line whenever someone opens a door. The smallest one, to start from | [Go](../sdk/go/README.md#an-example), [Python](../sdk/python/README.md#an-example) and [Lua](../sdk/lua/README.md#an-example) | Build the Go one, install the Python one, or use the Lua script as it is |
| [Heartbeats](PLUGIN_AUTHORING.md#run-it-on-several-instances) | Makes a log line for each host, divided between several instances | Go | Build it from the repository |
| [Site Names](../sdk/go/examples/sitenames/README.md) | Gives the simulated machines names such as `chi-srv-0042` | Go | Build it from the repository |
| [Medical Devices](../sdk/go/examples/medicaldevices/README.md) | Simulates medical devices on a network, with metrics, logs and MQTT messages | Go | Build it yourself. It is a Go module of its own |

## Telemetry from plugins

A plugin that makes logs, metrics, traces or flows needs no generator next to it:

```yaml
plugins:
  - name: door-badges
    rate: 500ms
output:
  type: otlp-grpc
```

- **Rate:** Blitz asks the plugin for telemetry once in each interval, and the plugin
  decides how much it answers with. There are no workers.
- **Outputs** get what they can take. If a plugin also makes something that no output
  takes, and no plugin [translates](#translating-telemetry), Blitz logs a warning at
  startup and drops it. If that is all the plugin does, Blitz does not start. An output
  that would get nothing from any generator or plugin is an error, as it is without
  plugins.
- **`generator.count`** covers the generators and the plugins together, see
  [Finite Generation](finite-generation.md#per-telemetry-type-semantics). If a run has a
  count and no output takes anything it makes, Blitz stops with an error, since the run
  would never end. The `count` of an entry in `generators:` is for that entry alone. The
  plugins then run until every entry with a `count` has reached it.
- **A file replay** has to be the only source, so Blitz refuses one next to a plugin
  that makes telemetry.
- **If a plugin fails for good**, Blitz logs an error and goes on without it. If the run
  has a count that nothing else can reach, Blitz stops with an error that says how many
  records were delivered. With `onFinish: idle` it logs the error and stays idle.

## Telemetry to plugins

A plugin that delivers telemetry is an output like the built-in ones. It gets what the
generators and other plugins make, as far as it is of a type that the plugin takes:

```yaml
plugins:
  - name: pager
generator:
  type: json
```

- **Without `output`**, or with `output` of type `nop`, the plugins are the only outputs.
  To have a `nop` output that discards telemetry next to them, put it into `outputs:`.
- **Next to other outputs**, the rules for [several outputs](configuration.md#output-configuration)
  hold. Each output has a queue of 100 batches, a full queue drops records for that
  output alone, and one that is slow or down does not slow the others. A single
  built-in output gets such a queue too, and is `outputs[0]` in logs and metrics.
- **As the only output**, a plugin with a full queue makes the generators and the other
  plugins wait. Nothing is dropped, except when a write waits for more than 5 seconds.
- **If a plugin is unavailable**, it gets the same batch up to three times, so records can
  arrive twice. While it restarts, Blitz waits.
- **If a plugin fails for good**, Blitz logs an error, and records only go to the other
  outputs. With a count, a record counts once every output has it. If the failure
  leaves the count out of reach, the run ends as described above.
- **When Blitz stops**, it first hands over the records in the queue, for up to half of
  the 30 seconds that a stop may take. If that is not enough, Blitz reports how many
  records are lost and returns an error.
- **A plugin that would get nothing**, because nothing makes a type that it takes, is an
  error at startup. If it has other capabilities, it is only a warning.

## Translating telemetry

A plugin can turn one type of telemetry into another, so that an output gets something
that it can deliver. List it next to the others, and Blitz uses it where it is needed:

```yaml
plugins:
  - name: infusion-pumps    # makes a type of its own
  - name: pumps-to-logs     # turns it into logs
output:
  type: otlp-grpc
```

- **Only what no output takes is translated.** As soon as one output takes the type
  itself, there is no translation, so nothing arrives twice. The log says at startup
  what is translated by which plugin, who makes it, and who gets the result. It has a
  warning for a plugin whose translations are not needed.
- **Generators** can be translated too, such as logs for an output plugin that takes
  only its own type.
- **One step.** The result has to be a type that an output takes. Blitz does not put
  several translations in a row.
- **If two plugins can translate the same type**, the one with the higher `priority` in its
  entry does. Without one, the priority is 0. If two share the highest, Blitz does not
  start.
- **If a type cannot reach any output**, although a listed plugin translates it, Blitz does
  not start. The error has the type, who makes it, and the available translations.
- **Slow and failing plugins:** a translator has a queue of 100 batches. When it is full,
  whoever makes the records waits. Otherwise the rules for
  [output plugins](#telemetry-to-plugins) hold: up to three tries, and a wait while the
  plugin restarts. If the plugin fails for good, what it would translate is lost.
- **When Blitz stops**, translators finish after the generators and before the outputs.
  They have up to half of the 30 seconds, and the outputs up to half of the rest.

## Changing the simulated environment

A plugin can bring its own machines, users, networks, names and more into the
[simulated environment](environment.md). The generators then use them like the built-in
ones, and other plugins get them too:

```yaml
plugins:
  - name: hospital-names       # offers to replace the host names
    datagen: [naming.hostname]
  - name: infusion-pumps       # adds machines
```

- **Adding** needs no setting. What is built in stays, with the same names and
  addresses. Rack positions, relationships, change events and failures can come out
  differently, since they depend on how many machines there are.
- **Replacing** a built-in part, a *surface* such as `naming.hostname`, needs your
  permission. List the surface under `datagen`, or give the plugin a `priority`. If a
  plugin can only replace, and its entry does not allow it, Blitz does not start. The
  error shows the lines that would allow it.
- **A `priority` allows all of it.** If you set one for the sake of
  [translations](#translating-telemetry), the plugin may also replace everything that it
  offers to.
- **The log** has a line for each surface: which plugin has replaced it and because of
  which setting, or which plugins have added to it and how much. It also names a plugin that
  only adds to a surface that it could replace, and how to allow that.
- **Your own settings** and a plugin can contradict each other. If you set
  `environment.seed_config.users`, `environment.domain_name` or `environment.domain_type`
  and a plugin overrides the same thing, Blitz does not start. Remove one of the two.
- **A [domain](environment.md#domain)** is there only when somebody asks for it. A plugin
  that replaces the domain does that. One that brings a group or a domain controller does
  not, so set `environment.domain_name` for it.
- **Mistakes of a plugin**, such as an address that is taken, stop Blitz at startup with an
  error that names the plugin. If the shared seed is random, Blitz first
  [tries others](datagen.md#seeds-that-give-an-impossible-environment), since the plugin may
  fit another environment. A plugin that gives another answer when it is asked twice stops
  Blitz at once, since such a run could not be repeated.
- **Without the plugin**, the same seed gives the built-in environment again.
- **With several [coordinated](coordination.md) instances**, only the plugins of the
  `environmentProvider` contribute. List them there. On other instances, and when the
  environment of an earlier run is still in use, Blitz logs a warning that they do not.

[The interface](plugin-interface.md#contributing-to-the-environment) has all surfaces.

## Where Blitz looks

For a plugin without `path`, Blitz looks in these directories and takes the first
file with the right name:

1. the directory in the environment variable `BLITZ_PLUGIN_DIR`, an absolute path
2. `plugins` in the working directory
3. `/usr/share/blitz/plugins`, or on Windows `plugins` next to `blitz.exe`

On Windows the file is called `name.exe`. Only `.exe` files run there, also with
`path`.

The first file with the right name decides. If it cannot be used, because it is not
executable for example, Blitz stops with an error and does not go on to the next
directory. It also stops when `BLITZ_PLUGIN_DIR` names a directory that does not
exist. The log says which file was loaded.

## Security

A plugin runs with all the rights of Blitz. Blitz does not check signatures or limit
what a plugin does.

- **Who can change the configuration file can run programs** as the user that Blitz
  runs as. The same goes for who can change a plugin or its directory.
- **`./plugins` depends on where Blitz is started.** It comes before the installed
  plugins, so in a directory with a `plugins` folder, a program from there takes the
  place of an installed one with the same name. Where that matters, use `path` or set
  `BLITZ_PLUGIN_DIR`. The packaged systemd service runs in `/`.
- **Programs that others could replace are refused** on Linux, macOS and FreeBSD.
  Blitz stops if every user can write to the program or to a directory on its path,
  or if another user has put it into a shared directory such as `/tmp`. For
  `./plugins`, everything on the path has to belong to root or to the user that
  Blitz runs as. This covers links too: Blitz checks each step and runs the file that
  the link points to.
- **Two things are not checked:** groups that can write, and access control lists.
  On Windows, permissions are access control lists, so there Blitz checks none. Keep
  plugins in a directory that only administrators can write to.
- **Files in `args` are not checked** either, such as the script of a
  [Lua plugin](../sdk/lua/README.md#install-and-run). Who can change such a file
  decides what the plugin does.
- **Settings in `config` are not logged** by Blitz. A plugin gets them over a private
  connection and not as arguments or environment variables. What the plugin itself
  prints does go to Blitz's log.

## Watching plugins

The log has a line for each change: `plugin is running`, `plugin failed and will be
started again`, `plugin is running again`, `plugin failed for good` and `plugin
stopped`. The [metrics](metrics.md#plugin-metrics) have the current state of each
plugin and the number of restarts:

```text
blitz_blitz_plugin_state_ratio{plugin_name="door-badges",plugin_state="running"} 1
blitz_blitz_plugin_restarts_total{plugin_name="door-badges"} 2
```

With several [coordinated](coordination.md) instances, `a plugin did not take the changed
environment` means that a plugin could not deal with an instance that joined or left. It
keeps running with what it knew before.

Blitz keeps running without a plugin that has failed for good, even if it has nothing
else to do. To notice that, watch for the state `failed`.

## When plugins compete

A plugin can offer to override a part of the simulated environment, a *surface* such
as `naming.hostname`. Only one plugin can override a surface. Blitz decides like this:

1. The plugin that lists the surface under `datagen` overrides it.
2. Otherwise, of the plugins with a `priority` in their entry, the one with the highest
   does. If two share the highest, Blitz does not start.
3. Otherwise nobody does. The built-in part stays, and plugins that can also add to it do
   that. For a plugin that can only override, Blitz does not start.

A priority that a plugin gives itself does not count.

For example, this settles which of two plugins that both offer host names is used:

```yaml
plugins:
  - name: hospital-names
    datagen: [naming.hostname]
  - name: factory-names
```

The other one may still do everything else that it can.

Any number of plugins can add to a surface without replacing what is there.

The `priority` also decides between plugins that can
[translate](#translating-telemetry) the same type.

Blitz does not start either if a surface is listed under `datagen` of two plugins, or
of a plugin that does not offer to override it, or if an entry has a `priority` and its
plugin neither overrides nor translates anything. The error lists all such problems at
once, with the plugins and surfaces they are about.

## Settings

`config` can hold anything that JSON can. Keys keep their upper and lower case. A date
arrives as text, the way it is written.

Numbers reach a plugin as doubles, which hold every integer up to 2^53
(9007199254740992). Blitz refuses a larger one, since the plugin would get another
number. Write it as text instead:

```yaml
config:
  AccountID: "9007199254740993"
```

Put a version in quotes too. Without them, `8.10` arrives as the number 8.1.

## Seeds

A plugin makes its random choices from a seed. Without `seed`, or with a negative one,
Blitz derives it from the shared seed of the environment
(`environment.seed_config.shared`) and the name of the plugin. So each plugin gets a
different seed, one shared seed repeats the whole run, and adding or moving plugins
does not change the others.

If the shared seed is random, so are the seeds of the plugins. The log shows the seed
of each plugin. Set `seed` to that number to repeat what it did.

A plugin gets its seed when it starts, before there is an environment. If the first random
seed gives an [impossible environment](datagen.md#seeds-that-give-an-impossible-environment),
Blitz takes another one, and the plugins keep theirs. To repeat such a run, set the shared
seed that was used last, and `seed` for each plugin.

## With systemd

The packaged service asks Blitz to stop, and Blitz then stops its plugins
(`KillMode=mixed`). Keep that setting in a unit of your own. The default,
`control-group`, ends the plugins at the same time as Blitz, before they can finish.

The service also forbids programs to create code while they run
(`MemoryDenyWriteExecute=true`). Plugins that depend on a just-in-time compiler, such
as those for Node.js or Java, do not start that way. Go, Python and Lua plugins do. To
allow it for such a plugin, run `systemctl edit blitz` and add:

```ini
[Service]
MemoryDenyWriteExecute=false
```

`BLITZ_PLUGIN_DIR` can be set in `/etc/blitz/blitz.env`.

## In a container

The Blitz image contains no shell, no interpreter and no `/tmp`. A plugin has to be a
program that runs without other files, and Blitz needs a temporary directory for the
connection to it. For example:

```bash
docker run --tmpfs /tmp -v "$PWD/plugins:/usr/share/blitz/plugins:ro" \
  -v "$PWD/config.yaml:/config.yaml:ro" ghcr.io/observiq/blitz:latest --config /config.yaml
```

When Blitz stops, each plugin has 10 seconds to clean up, after the outputs have sent
their last records. `docker stop` kills the container after 10 seconds in total, so give
it more time with `-t`.

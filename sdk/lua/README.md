# Blitz Plugin SDK for Lua

Write a [Blitz](https://github.com/observIQ/blitz) plugin as one Lua script. The
program `blitz-lua` runs it. It has a Lua VM built in and does everything that the
[plugin interface](../../docs/plugin-interface.md) asks of a plugin, so there is
nothing to compile and no Lua to install.

If plugins are new to you, start with [Writing Plugins](../../docs/PLUGIN_AUTHORING.md).

A plugin can make telemetry (Producer), deliver it (Output), translate it
(Translator), run something of its own (Effector), or change the simulated environment
(DatagenProvider).

## An example

This plugin produces a log line whenever someone opens a door. It is in
[examples/door-badges.lua](examples/door-badges.lua):

```lua
local plugin = {
  name = "door-badges",
  version = "1.0.0",
  produces = {blitz.LOGS},
}

function plugin:initialize()
  for setting in pairs(self.config) do
    if setting ~= "doors" then
      error(blitz.ConfigError("there is no setting " .. setting))
    end
  end
  self.doors = self.config.doors
  if self.doors == nil then
    self.doors = {"lobby"}
  end
  local wrong = blitz.ConfigError("doors has to be a list with at least one name")
  if type(self.doors) ~= "table" or #self.doors == 0 then
    error(wrong)
  end
  for _, door in ipairs(self.doors) do
    if type(door) ~= "string" or door == "" then
      error(wrong)
    end
  end
end

function plugin:produce(tick)
  local user = tick.random:choice(self.environment.users)
  local door = tick.random:choice(self.doors)
  local time = blitz.format_time(tick.time_unix_nano, "%Y-%m-%dT%H:%M:%SZ")
  return blitz.log_record{
    body = string.format("%s badge accepted user=%s door=%s", time, user.username, door),
    time_unix_nano = tick.time_unix_nano,
    severity_text = "INFO",
    resource = {["host.name"] = "badge-" .. door, ["telemetry.source"] = self.name},
  }
end

return plugin
```

With `doors` set to `["pharmacy"]` in its configuration, it gives lines such as:

```text
2024-01-15T09:30:00Z badge accepted user=jsmith door=pharmacy
```

## Install and run

The runner is one program without dependencies. The Linux packages of Blitz install it
as `/usr/bin/blitz-lua`, and the archives for all systems have it next to `blitz`. With
Go you can also build it:

```sh
go install github.com/observiq/blitz/sdk/lua/cmd/blitz-lua@main
```

A configuration file for Blitz names the plugin, the runner and the script, both with
their full path, and has the plugin's settings:

```yaml
plugins:
  - name: door-badges
    path: /usr/bin/blitz-lua
    args: [/etc/blitz/plugins/door-badges.lua]
    config:
      doors: [pharmacy]
output:
  type: stdout
```

**Protect the script.** Who can change it decides what the plugin does. Blitz refuses a
program in `path` that every user can change, but it does not look at a file in `args`.
So keep the script and its directory writable for administrators only, and readable for
the user that Blitz runs as:

```sh
sudo install -D -m 0644 door-badges.lua /etc/blitz/plugins/door-badges.lua
```

Start Blitz, and it prints a line a second:

```sh
blitz --config config.yaml
```

[plugins.md](../../docs/plugins.md) has the other keys, such as `rate` and `seed`.

On Linux, macOS and FreeBSD a script can also be a program itself, which Blitz does
check. Give it the first line `#!/usr/bin/blitz-lua`, make it executable, and save it as
`door-badges` in a [directory where Blitz looks](../../docs/plugins.md#where-blitz-looks).
Then the configuration needs neither `path` nor `args`.

The runner takes these flags, in `args` before the script:

| Flag | Default | |
|------|---------|---|
| `-timeout` | `20s` | how long each function of the script may run |
| `-memory` | `1024` | how much memory the program may use, in MiB, or 0 for no limit |

Started by hand, the runner loads the script and shows what is wrong with it. If
nothing is, it only says that it is a plugin.

## What to write

The script makes a table and returns it. It has a `name` and at least one
capability, which is a function and the list that belongs to it:

| Capability | Field | Functions |
|------------|-------|-----------|
| Producer | `produces`: type URLs | `produce(tick)` returns the records of a tick |
| Output | `delivers`: type URLs | `deliver(batch)` returns once the records have arrived |
| Translator | `translates`: pairs of type URLs, from and to | `translate(batch)` returns all results of a batch |
| Effector | | `start()` and `stop()` |
| DatagenProvider | `contributes`: `blitz.Claim.add(surface)` or `blitz.Claim.override(surface)` | `contribute(request)` returns a `blitz.contribution` |

Declare the functions with a colon, as in `function plugin:produce(tick)`. The
plugin is `self` then. The runner ends with a message when a declaration is wrong.

Two more functions are optional. `initialize()` runs once before the others.
`environment_changed()` updates what you derived from the environment. The runner
sets these fields before it calls them:

| Field | |
|-------|---|
| `self.config` | the configuration, as tables |
| `self.seed` | the seed of the run |
| `self.environment` | the simulated environment |
| `self.snapshot` | the `environment` with its `revision`, the names of this `instance` and its `peers`, and `identities(type_url)` |

`contribute` runs before `initialize`, so these fields are not there yet. Its
request has what it needs: `grants`, `config`, `seed`, `now_unix_nano`, `base`,
`name_subjects` and `random(...)`.

Lua gives nil for a field that does not exist, which hides typing errors. The
tables of the runner raise an error instead. `self` and `self.config` are plain
tables, so you can ask those for a field that may be missing.

### Configuration

Every number is a double on the way to the plugin. An integer beyond 2^53 has to be
text in the configuration, and `blitz.integer(text)` reads it. A null is the same as
no setting, and a list must not contain one.

### The environment

The fields have the names of
[environment.proto](../../proto/blitz/environment/v1/environment.proto):

```lua
for _, system in ipairs(self.environment.systems) do
  blitz.log.info(system.hostname .. " runs " .. system.os_info.name)
end
```

A message that is not set is nil. An enum is the name of its value. The functions
share the tables, so do not change them.

`self.snapshot.peers` has the instances that run now. Which machines belong to which
instance does not depend on them, but is in `self.environment.partitions`. When another
instance joins or leaves, Blitz calls `environment_changed`:

- **Make it safe to repeat.** After an error, Blitz can call it again with the same
  revision. `self.snapshot` is the new one by then.
- **Make it quick.** The plugin does nothing else meanwhile.

### Contributing to the environment

[The contract](../../docs/plugin-interface.md#contributing-to-the-environment) lists the
surfaces and what an answer has to have. `contribute` answers for the surfaces in
`request.grants`, and `blitz.contribution` takes a table with one or more of `seeds`,
`values`, `names`, `environment` and `identities`.

- **Overriding needs the user.** Their entry for the plugin has to list the surface under
  `datagen`, or to have a `priority`. If neither is there and the plugin cannot add
  instead, Blitz does not start.
- **Blitz asks every question twice**, the second time in the opposite order, and does not
  start if an answer differs. `request:random(index)` is made for that: it gives the same
  numbers for the same index, whenever you ask. Do not keep a `blitz.Random` or a counter
  in a variable that lasts between calls or subjects.
- **An empty answer is an error** for an `environment` surface, so contribute at least one
  entry.
- **Give `blitz.record` a table for an identity** if the runner knows its type. It encodes the
  same table the same way each time. If you give it the encoded message as text, the text has
  to be the same each time too, so write the entries of a map in a fixed order.
- **Hyperconverged nodes need `max_cluster_nodes`**, the largest cluster that their maker
  supports. The nodes in `request.base` that Blitz generated do not have it. In a cluster
  of a type that Blitz does not know they also need `max_failed_nodes`, how many nodes it can
  lose.
- **Every plugin can read identities** that you contribute, those of other authors
  included. Keep secrets out of them.

### Records

`log_record`, `gauge`, `counter`, `histogram`, `span` and `flow` make the native
signals, whose types are `blitz.LOGS`, `METRICS`, `TRACES` and `FLOWS`. Each takes
one table. Fields in brackets are optional, and every record also takes
`[attributes]`:

| Function | Fields |
|----------|--------|
| `log_record` | `body`, `time_unix_nano`, `resource`, `[severity_text]`, `[severity_number]`, `[original]`, `[syslog_framed]` |
| `gauge` | `name`, `value`, `time_unix_nano`, `resource`, `[unit]`, `[description]` |
| `counter` | the same and `[start_time_unix_nano]`, `[monotonic]`, which is true unless you set it |
| `histogram` | `name`, `bounds`, `bucket_counts`, `total`, `minimum`, `maximum`, `time_unix_nano`, `resource`, `[unit]`, `[description]`, `[start_time_unix_nano]` |
| `span` | `name`, `trace_id`, `span_id`, `start_time_unix_nano`, `end_time_unix_nano`, `resource`, `[parent_span_id]`, `[kind]`, `[status_code]`, `[status_message]` |
| `flow` | `src_ip`, `dst_ip`, `time_unix_nano`, `start_time_unix_nano`, `end_time_unix_nano`, `resource`, and optional ones such as `[src_port]`, `[protocol]`, `[bytes]`, `[exporter_ip]`, `[exporter_boot_time_unix_nano]` |

The `bounds` of a histogram rise and are finite, since the last bucket has none.
The `minimum` and `maximum` of a histogram are the lowest and the highest value so far.
They may only be left out while nothing has been measured.

The boot time of an exporter is what NetFlow v5/v9 and sFlow count their times from.
Without it, they count from the launch of Blitz.

The `resource` needs `host.name` and `telemetry.source`:

```lua
local resource = {["host.name"] = "web-01", ["telemetry.source"] = "example"}
tick:emit(blitz.gauge{
  name = "queue.length", value = tick.random:below(100), unit = "{item}",
  time_unix_nano = tick.time_unix_nano, resource = resource,
})
tick:emit(blitz.span{
  name = "GET /", kind = "SPAN_KIND_SERVER",
  trace_id = tick.random:bytes(16), span_id = tick.random:bytes(8),
  start_time_unix_nano = tick.time_unix_nano, end_time_unix_nano = tick.time_unix_nano + 1500000,
  resource = resource,
})
```

`produce` and `translate` return a record, a list of records or nothing. For many
records, `tick:emit(record)` or `batch:emit(record)` sends one at a time, so they
need not all be in memory. A record has to be smaller than 4 MiB. The runner splits
a tick over as many messages as it needs.

An attribute or a body is text, true or false, a number, or a table. A table with
the keys 1, 2, 3 and so on is a list, and so is an empty one. Any other needs text
as its keys. Text has to be UTF-8, and `blitz.bytes(text)` is for binary data.

`blitz.unpack(record)` opens a record as a table with the fields of its protobuf
message, and `blitz.record(type_url, table)` makes one from such a table. Both know
the types of OpenTelemetry and Blitz. For a type of your own, `blitz.record` takes
the encoded message as text, and `record.value` has it.

### Numbers

Lua has one type of number, a double, which rounds integers beyond 2^53. The time
in nanoseconds is already larger. So the runner never passes a rounded number, and
where it needs a whole number it refuses a Lua number beyond 2^53. It cannot see
that your script rounded one to 2^53 or less, as `tonumber("9007199254740993")` does.

- A whole number up to 2^53 is an ordinary Lua number.
- A larger one is a `blitz.integer`. It is exact, from -2^63 to 2^64 - 1.
  `tick.time_unix_nano`, `tick.index`, the seed, random numbers and fields of
  messages can be one.

```lua
local time = tick.time_unix_nano
local seconds = time / 1000000000                      -- a whole number, rounded down
local later = time + 250                               -- exact
local id = blitz.integer("9223372036854775807")        -- from text
local started = tonumber(time) > 5                     -- compared with a small number
blitz.log.info(string.format("%d %s %s %s", id, later, seconds, tostring(started)))
```

The operators `+ - * / %` work between a `blitz.integer` and another one, or a whole
number up to 2^53. The result is exact, and an ordinary number again if it is small
enough. A result beyond 64 bits is an error, and so is a fraction as the other operand:
`tonumber(time)` gives the nearest double for calculations where rounding is fine.

Three things are not as you may expect:

- `<`, `<=`, `>` and `>=` compare a `blitz.integer` only with another one, and an
  ordinary number is an error. To compare with a number between -2^53 and 2^53, write
  `tonumber(time) > 5`, which also works when `time` is an ordinary number. `tonumber`
  rounds, so compare two `blitz.integer` values directly: `later > time`.
- Two equal ones are equal with `==`, but they are different keys of a table. Use
  `tostring(time)` as the key. A `blitz.integer` never equals an ordinary number, not
  even `1e18` with the same value.
- A number like `9007199254740993` in the script is an error when it is loaded,
  since Lua would round it. So is one that this Lua cannot read, such as
  `0x8000000000000000`, or would take for an octal number, such as `0010`. Beyond 64
  bits, one with a point or an exponent, such as `1e30`, stands for the nearest double.

In attributes, bodies and metric values, a whole Lua number up to 2^53 becomes an
integer, and one with a fraction a double. A larger whole number is an error. For a
double that may be whole or that large, write `blitz.double(value)`.

### Time and random numbers

Use `tick.time_unix_nano` as the time. `blitz.format_time(time, format)` formats it
in UTC, with the letters of `strftime`, and `%f` for microseconds.

For random numbers use `tick.random`, or `blitz.Random(state)` and
`blitz.Random.derive(seed, ...)`. They give the
[same numbers in every language](../../docs/plugin-interface.md#random-numbers):

| Method | |
|--------|---|
| `random:below(limit)` | a whole number from 0 to `limit - 1` |
| `random:random()` | a number from 0 up to, but not including, 1 |
| `random:choice(list)` | one item |
| `random:bytes(count)` | text with that many bytes |
| `random:uint64()` | 64 random bits |

`math.random` raises an error, because it would give other numbers on every run. The
text of a table or a function, such as `table: 0xc000123`, differs too. `pairs`
gives the fields in the order in which they were set, which is the same every time.

### Errors

Call `error` with one of these:

| Error | When |
|-------|------|
| `blitz.ConfigError(message)` | the user has to change the configuration |
| `blitz.RetryableError(message)` | a delivery failed and the same batch can be sent again, so records may arrive twice |
| `blitz.PluginError(message, code)` | another gRPC status fits better, such as `"NOT_FOUND"` |

Any other error fails the call too, and its stack goes to the log. Blitz shows the
text of an error to the user, so keep secrets out of it.

When only some records of a batch can never be delivered, call
`batch:reject(index, reason)` for each and return. The index counts from 1.

An error of `emit` fails the tick, even if the script catches it.

### Logging

`blitz.log.info`, `warning` and `error` write to Blitz's log. `print` does too, with
the level debug.

## What a script cannot do

The runner has Lua 5.1 with the libraries `string`, `table`, `math` and `coroutine`
and the basic functions. A script cannot reach files, the network, other programs or
native code. There is no `os`, `io`, `package`, `require`, `debug`, `load`,
`loadstring`, `loadfile`, `dofile`, `getfenv`, `setfenv` or `string.dump`.

So a script is a good Producer, Translator or DatagenProvider. An Output or Effector
that has to talk to another system needs the SDK for
[Go](../go/README.md) or [Python](../python/README.md).

`coroutine.yield` does not work inside of `pcall`, `table.sort`, a function that
`string.gsub` calls, a metamethod or an iterator of a `for` loop. `emit` does not
work inside of a coroutine.

### Time

A function that runs for longer than `-timeout` is stopped with an error, which
`pcall` cannot catch. The plugin goes on with the next call. The time in which `emit`
waits for Blitz does not count. The time limit is also for loading the script. Blitz
itself waits for 30 seconds or more, but only 10 for `stop`, so that one is stopped
earlier.

**One thing cannot be interrupted: a single call of a library function.** The ones
that can take long are `string.find`, `match`, `gmatch` and `gsub`, with a pattern
that has several `*`, `+` or `-` in a row, or with a text of some hundred kilobytes.
If such a call still runs one second after the time is up, the runner logs it and
exits, and Blitz starts it again. Variables of the script are lost then.

### Memory

A script that uses more than `-memory` ends the runner too. The runner checks 20
times a second, so a script can use more for a moment. If the memory of the machine
has to be safe in any case, limit it from the outside, for example with `MemoryMax=`
for the systemd service of Blitz. That limit is for Blitz and all of its plugins
together. Blitz does not pass `GOMEMLIMIT` on to plugins.

### Calls take turns

All functions of a script share their variables, and only one runs at a time. The
others wait for it. So no locks are necessary, but a slow `deliver` holds up
`produce`.

The one exception is `emit`. While it waits for Blitz, other functions run, and
variables may have changed when it returns.

## Testing

Run the script with the runner to find syntax errors and wrong declarations. In Go,
package `luaplugin` loads a script, and
[plugintest](../go/README.md#testing) runs it in memory:

```go
source, err := os.ReadFile("door-badges.lua")
require.NoError(t, err)
plugin, err := luaplugin.Load("door-badges.lua", source, luaplugin.Options{})
require.NoError(t, err)
host := plugintest.New(t, plugin)
require.NoError(t, host.Initialize(map[string]any{"doors": []any{"pharmacy"}}))
records, err := host.Produce(0)
```

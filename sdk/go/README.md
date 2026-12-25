# Blitz Plugin SDK for Go

Write a [Blitz](https://github.com/observIQ/blitz) plugin in Go. A plugin is a
program of its own that Blitz starts and calls over gRPC. The SDK does the
process and protocol part of the
[plugin interface](../../docs/plugin-interface.md), and you write a few functions.

If plugins are new to you, start with [Writing Plugins](../../docs/PLUGIN_AUTHORING.md).

A plugin can make telemetry (Producer), deliver it (Output), translate it
(Translator), run something of its own (Effector), or change the simulated environment
(DatagenProvider).

## An example

This plugin produces a log line whenever someone opens a door. It is in
[examples/doorbadges](examples/doorbadges):

```go
package main

import (
	"context"
	"fmt"
	"slices"

	"github.com/observiq/blitz/sdk/go/blitzplugin"
)

type doorBadges struct {
	Doors []string `json:"doors"`
}

func (d *doorBadges) initialize(_ context.Context, req *blitzplugin.InitializeRequest) error {
	d.Doors = nil
	if err := req.Config.Decode(d); err != nil {
		return err
	}
	if d.Doors == nil {
		d.Doors = []string{"lobby"}
	}
	if len(d.Doors) == 0 || slices.Contains(d.Doors, "") {
		return blitzplugin.ConfigErrorf("doors has to be a list with at least one name")
	}
	return nil
}

func (d *doorBadges) produce(_ context.Context, tick *blitzplugin.Tick, emit blitzplugin.Emit) error {
	user := blitzplugin.Choice(tick.Random, tick.Snapshot.Users())
	door := blitzplugin.Choice(tick.Random, d.Doors)
	return emit(blitzplugin.LogRecord{
		Time:         tick.Time,
		Body:         fmt.Sprintf("%s badge accepted user=%s door=%s", tick.Time.Format("2006-01-02T15:04:05Z"), user.GetUsername(), door),
		SeverityText: "INFO",
		Resource:     blitzplugin.Attributes{"host.name": "badge-" + door, "telemetry.source": "door-badges"},
	}.Record())
}

func plugin() blitzplugin.Plugin {
	d := &doorBadges{}
	return blitzplugin.Plugin{
		Name:       "door-badges",
		Version:    "1.0.0",
		Initialize: d.initialize,
		Producer:   &blitzplugin.Producer{Produces: []string{blitzplugin.Logs}, Produce: d.produce},
	}
}

func main() {
	blitzplugin.Serve(plugin())
}
```

With `doors` set to `["pharmacy"]` in its configuration, it gives lines such as:

```text
2024-01-15T09:30:00Z badge accepted user=jsmith door=pharmacy
```

A larger example is in [examples/medicaldevices](examples/medicaldevices/README.md): a
fleet of devices that change over time, with metrics, logs and an MQTT connection.

## Install and run

The SDK is a package of the Blitz module. In the directory of your `main.go`:

```sh
go mod init door-badges
go get github.com/observiq/blitz/sdk/go/blitzplugin@main
go build -o plugins/door-badges .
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
working directory, among other places. On Windows, call it `door-badges.exe`. Start
Blitz, and it prints a line a second:

```sh
blitz --config config.yaml
```

[plugins.md](../../docs/plugins.md) has the other keys, such as `rate` and `seed`,
where Blitz looks, and which programs it refuses to run.

A plugin links the SDK, go-plugin, gRPC and the protobuf packages, but none of
Blitz's generators, outputs or configuration. Started by hand, it only says that it
is a plugin.

## What to write

Fill in a `Plugin` and pass it to `Serve`. It needs a `Name` and at least one
capability:

| Capability | Declares | Functions |
|------------|----------|-----------|
| `Producer` | `Produces`: type URLs | `Produce` emits the records of a tick |
| `Output` | `Delivers`: type URLs | `Deliver` returns once the records have arrived |
| `Translator` | `Translates`: pairs of type URLs, from and to | `Translate` emits all results of a batch |
| `Effector` | | `Start` and `Stop` |
| `DatagenProvider` | `Contributes`: `AddClaim(surface)` or `OverrideClaim(surface)` | `Contribute` returns a `Contribution` |

`Serve` ends the program with a message when a declaration is wrong, and lists
everything that is.

Two more functions are optional. `Initialize` gets the configuration, the seed and
the first environment. `EnvironmentChanged` updates what you derived from the
environment. `Contribute` runs before `Initialize`, so its request has everything
it needs.

The context of a call ends with that call. If `Start` begins something that runs
on, give that a context of its own and end it in `Stop`.

### Configuration

`Config.Decode` fills a struct by its `json` tags, and leaves fields that the
configuration does not have as they are. A field that the struct does not have, or
a value of the wrong type, is an error that you can return as it is. `Config.Map`
returns the plain values. `Decode` ignores the case of a name, and `Map` does not.

Every number is a float64 on the way to the plugin. An integer beyond 2^53 has to
be text in the configuration.

### The environment

Each tick and batch has a `Snapshot` of the environment: `Users`, `Systems`,
`Networks`, and `Environment` for the rest of
[environment.proto](../../proto/blitz/environment/v1/environment.proto). It also
has the `Revision`, the names of this `Instance` and its `Peers`, and
`Identities[*acme.InfusionPump](snapshot)` returns the ones that other plugins
added. Calls share a snapshot, so do not change it.

`Peers` has the instances that run now. Which machines belong to which instance does not
depend on them, but is in `Environment().GetPartitions()`. When another instance joins or
leaves, Blitz calls `EnvironmentChanged`:

- **Make it safe to repeat.** After an error, Blitz can call it again with the same
  revision. Ticks and batches already have the new snapshot by then.
- **Make it quick.** The plugin does nothing else meanwhile.

### Contributing to the environment

[The contract](../../docs/plugin-interface.md#contributing-to-the-environment) lists the
surfaces and what an answer has to have. `Contribute` answers for the surfaces in
`Grants`, and `Granted(surface)` asks for one.
[examples/sitenames](examples/sitenames/README.md) replaces the hostnames and explains each
decision.

- **Overriding needs the user.** Their entry for the plugin has to list the surface under
  `datagen`, or to have a `priority`. If neither is there and the plugin cannot add
  instead, Blitz does not start.
- **Blitz asks every question twice**, the second time in the opposite order, and does not
  start if an answer differs. `request.Random(index)` is made for that: it gives the same
  numbers for the same index, whenever you ask. Do not use a random number generator that
  you keep between calls or subjects, the clock, or the order of a map.
- **An empty answer is an error** for an `environment` surface, so contribute at least one
  entry.
- **Hyperconverged nodes need `MaxClusterNodes`**, the largest cluster that their maker
  supports. The nodes in `Base` that Blitz generated do not have it. In a cluster
  of a type that Blitz does not know they also need `MaxFailedNodes`, how many nodes it can
  lose.
- **Give messages, not bytes.** The SDK packs the same identity the same way each time, also
  one with a map. If you pack an `*anypb.Any` yourself, use `anypb.MarshalFrom` with
  `proto.MarshalOptions{Deterministic: true}`, since `anypb.New` changes the order of a map.
- **Every plugin can read identities** that you contribute, those of other authors
  included. Keep secrets out of them.

### Records

`LogRecord`, `Gauge`, `Counter`, `Histogram`, `Span` and `Flow` make the native
signals, whose types are `Logs`, `Metrics`, `Traces` and `Flows`. Their `Record`
method returns a record and an error, and `emit` takes both:

```go
err := emit(blitzplugin.Gauge{ /* ... */ }.Record())
```

A `Histogram` with observations needs `Min` and `Max`, the lowest and the highest value
so far. Without them, `Record` returns an error.

For a type of your own, `NewRecord(message)` wraps any protobuf message,
`TypeURL(message)` gives its type URL, and `Unpack[*acme.InfusionPump](record)`
opens it.

Use `tick.Time` and not the clock. For random numbers use `tick.Random`, or
`NewRandom` and `DeriveRandom`. They give the
[same numbers in every language](../../docs/plugin-interface.md#random-numbers).

A record has to be smaller than 4 MiB. The SDK splits a tick over as many messages
as it needs. After an error, `emit` returns that error for every further record,
and the tick fails with it.

### Errors

| Return | When |
|--------|------|
| `ConfigErrorf(...)` | the user has to change the configuration |
| `RetryableErrorf(...)` | a delivery failed and the same batch can be sent again, so records may arrive twice |
| `Errorf(code, ...)` | another gRPC status fits better |

Any other error fails the call too. So does a panic, and its stack goes to the log.
A panic in a goroutine that you started ends the plugin, as in any Go program, and
Blitz starts it again. Blitz shows the text of an error to the user, so keep
secrets out of it.

When only some records of a batch can never be delivered, call
`batch.Reject(index, reason)` for each and return nil.

### Concurrency

Blitz makes one call per capability at a time, and the SDK holds back a call until
the one before it has ended. Calls for *different* capabilities overlap. If
`Produce` and `Deliver` share a variable, protect it with a mutex. `Initialize`,
`EnvironmentChanged` and `Contribute` never overlap with anything, except that the
functions of a `PushAdapter` overlap with `EnvironmentChanged`.

`emit` and `batch.Reject` may be called from several goroutines, until the function
they were passed to returns.

Blitz gives up on a call that takes too long. Its context ends then, so pass the
context on to whatever waits.

### Output and logging

Use `log/slog`, or `log`. The SDK sends it to Blitz's log with its level, from
`Info` up, unless the program has set up its own logger before `Serve`.

`fmt.Println` is safe too, also in child processes and C libraries. Only what is
printed *before* `Serve` breaks the start, since Blitz expects its handshake on the
first line of standard output.

### Stopping

When Blitz stops the plugin, `Serve` returns and `main` can clean up. There are
about two seconds before Blitz ends it by force. If side effects still run, because
Blitz has crashed for example, the SDK calls `Effector.Stop` first, and `Stop` of a
[push adapter](#push-adapters). If not every call has ended after 1.5 seconds, `Serve`
ends the program instead of returning.

Standard input belongs to the SDK. Its end is how Blitz asks a plugin to exit.

## Push adapters

A plugin can also be the server of a protocol in which clients connect and get telemetry
pushed. Blitz has the queues and decides who gets a record. No setting of Blitz uses such
a plugin yet. Set `PushAdapter`, which has three functions:

- `Encode` returns the bytes that a client gets for a record. All clients share them.
- `Start` opens the server. For each client, do the handshake on a goroutine of its own and
  call `clients.Serve`, which returns when the connection is over.
- `Stop` closes the server to new clients. The others go on until their `Serve` returns.

```go
func (a *adapter) client(clients *blitzplugin.PushClients, socket net.Conn) {
	defer socket.Close()
	ctx, left := context.WithCancel(context.Background())
	go func() {
		defer left() // The client says nothing, so the read ends when it leaves.
		_, _ = io.Copy(io.Discard, socket)
	}()
	_ = clients.Serve(ctx, blitzplugin.PushBlock(), func(ctx context.Context, frame []byte) error {
		defer context.AfterFunc(ctx, func() { _ = socket.Close() })()
		_, err := socket.Write(frame)
		return err
	})
}
```

The policy says what happens when a client is slow. Take the one of the system that you
simulate: `PushBlock`, `PushDrop`, `PushBuffer` or `PushRetain`. These functions overlap
with each other and with everything else but `Initialize`, so protect what they share.
[The contract](../../docs/plugin-interface.md#push-adapters) has the details. In a test,
the `Push` client of a `plugintest.Host` makes the calls.

## Testing

Package `plugintest` runs a plugin in memory, behind a real gRPC connection. This
is the test of the example:

```go
func TestDoorBadges(t *testing.T) {
	host := plugintest.New(t, plugin())
	err := host.Initialize(map[string]any{"doors": "pharmacy"})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.NoError(t, host.Initialize(map[string]any{"doors": []any{"pharmacy"}}))

	records, err := host.Produce(0)
	require.NoError(t, err)
	require.Len(t, records, 1)
	logs, err := blitzplugin.Unpack[*logspb.ResourceLogs](records[0])
	require.NoError(t, err)
	body := logs.GetScopeLogs()[0].GetLogRecords()[0].GetBody().GetStringValue()
	require.Equal(t, "2024-01-15T09:30:00Z badge accepted user=jsmith door=pharmacy", body)
}
```

`plugintest.Environment` is the environment that the plugin gets. Change
`host.Context` for another one, such as `plugintest.EnvironmentWithoutDomain`, and
`host.Seed` for another seed. To have an instance join, set `host.Context.PeerInstances`
and call `host.ChangeEnvironment`.

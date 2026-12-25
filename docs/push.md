# Push Core

Most outputs connect to a target and send. In a push protocol it is the other way round: Blitz is the server, clients connect to it and stay, and Blitz pushes telemetry to them. Server-Sent Events work like this, and so does MQTT, where a broker sends to its subscribers. Kafka is different: its consumers stay connected too, but fetch the records after their offset when they want them. An adapter for it has to answer these requests, and not send by itself.

Push Core is the engine that all such protocols share. It knows who is connected, hands each record to those that get it, and does what the real system would do with a slow client. A protocol adds an adapter, which only knows the sockets and the format. This page is for people who work on Blitz or add a protocol. To use one, see the [`sse`](output/sse.md) output.

- [The parts](#the-parts)
- [The way of a record](#the-way-of-a-record)
- [Two strategies](#two-strategies)
- [Slow clients](#slow-clients)
- [The adapter contract](#the-adapter-contract)
- [Add an adapter in Go](#add-an-adapter-in-go)
- [Add an adapter as a plugin](#add-an-adapter-as-a-plugin)

## The parts

The engine is in `internal/push`.

| Part | What it does |
|------|--------------|
| `Registry` | Knows the connections. Looking them up takes no lock, so a record does not wait for a client that connects or leaves. |
| `Hub` | Takes records from the generators and hands each to the connections it is for. To a generator it is a consumer of logs, metrics, traces and flows, like any other. |
| `Conn` | One client. It has a queue, or a place for one record, and the policy for when that is full. |
| `Adapter` | Speaks the protocol. It has the listener, the sockets and all goroutines. The hub has none. |

A connection is in one of these states, and only moves forward:

| State | Meaning |
|-------|---------|
| open | The client has connected, and the handshake is going on. It gets no records. |
| active | It gets records. |
| draining | It gets no new records. Those it was handed are still written. |
| closed | It is over. |

## The way of a record

1. A generator gives a record to the hub, on its own goroutine.
2. The hub asks the `Selector` which active connections get it.
3. The adapter encodes it, once. All connections share the bytes.
4. The hub puts it into the queue of each of these connections, and only then waits for those whose policy says so. So a slow client does not keep a record from the others.
5. The goroutine of each connection writes it to its client.
6. The `Semantics` of the connection say when the client has it.

If nobody is connected, a record goes nowhere, as with a real server that nobody listens to. A record that counts towards a [finite run](finite-generation.md) waits for a client instead. [Other outputs](output/sse.md#next-to-other-outputs) next to it do not wait. The record counts once every connection that it was for has it. If one of them misses it, it does not count, and the generator makes another one.

## Two strategies

Protocols differ in two things that the hub does not decide. Each has an interface and one implementation, the one that Server-Sent Events need.

| | Question | Now | What it is made for |
|--|----------|-----|---------------------|
| `Selector` | Who gets a record? | `Broadcast`: everyone | Topics with wildcards (MQTT), partitions that the consumers of a group divide between them (Kafka), subjects and queue groups (NATS) |
| `Semantics` | When is it delivered? | `FireAndForget`: when it is written | Acknowledgments (MQTT QoS 1 and 2), offsets that consumers commit (Kafka) |

A hub has one selector. Semantics belong to a connection, because clients of one server can ask for different ones.

## Slow clients

A client can be slower than the generators. What then happens is part of what Blitz simulates. A test that passes only because Blitz was kinder than the real system is worth nothing.

So the rule is **strict fidelity: configure it as you would configure the real system**.

- An adapter uses the behavior of the real system, and by default that of its default configuration.
- If the real system has a setting for it, Blitz has the same one, under the same name and with the same meaning.
- If the real system has none, Blitz has none. There is no switch of its own to make a slow client harmless.

These are the policies. Each connection has one.

| Policy | When the client is slow | Example |
|--------|-------------------------|---------|
| `Block` | The generator waits until the client has taken the record. There is no queue. | A server that writes to a TCP connection |
| `SSE` | As for `Block`, but a client that takes nothing for 5 seconds is disconnected. | An HTTP server with a write timeout, for Server-Sent Events |
| `Buffer` | Records wait in a queue. When it is full, the generator waits. | A producer with a limited buffer |
| `Drop` | Records wait in a queue. When it is full, new ones are dropped. | A broker with a limit for each subscriber, such as MQTT brokers have |
| `Retain` | Records wait in a queue. When it is full, the oldest is dropped. | A log with a retention, such as that of Kafka, where a consumer that fetches too late misses the oldest records |

A generator does not wait forever. Its write has a time limit, 5 seconds for most, and after that the slow client misses the record. With `Block` it stays connected all the same, since the hub does not know what the real system would do. Whether and when a server gives up on a client is part of its policy, as for `SSE`. A record that a client misses is in the metric [`blitz.push.entries_dropped`](metrics.md#push-metrics) with the reason, and, sampled, in the log. One whose write failed is in `blitz.output.send_errors` instead.

Waiting reaches the generator only if the push output is the only one. Next to others, each output of a [fan-out](configuration.md#multiple-outputs-fan-out) has a queue of its own.

## The adapter contract

`push.Adapter` has four methods.

| Method | It |
|--------|----|
| `Name` | returns the `output_type` for the metrics |
| `Encode` | returns the bytes for a record. An error is that of the record, and the connections go on. |
| `Start` | takes clients, and returns once they can connect |
| `Stop` | takes no more clients, calls `Hub.Stop`, and ends everything that the adapter runs |

For each client, on a goroutine of that client, the adapter does this:

1. `Hub.Connect` registers the connection, with its policy and its semantics.
2. The handshake, with a time limit. If it fails, `Conn.Close`.
3. `Conn.Serve` calls the write function of the adapter for each record, until the connection is over.

Two things are easy to forget:

- **Notice when a client leaves**, also while there is nothing to write. End the context of `Conn.Serve` then. Otherwise a finite run waits for a client that is gone.
- **Free a write that is stuck.** Once `Conn.Done` is closed, close the socket or give it a deadline. Otherwise the stop waits for a client that does not read.

`pushtest.Contract` tests all of this: order, several clients, a slow client, a client that leaves in the middle, both kinds of stop, and that no goroutine is left. It works for protocols with the policy `Block` or `SSE`.

## Add an adapter in Go

`pushtest.LengthPrefixed` in `internal/push/pushtest` is a whole adapter in few lines, and passes the contract. This is the life of one of its clients:

```go
// serve is the whole life of one client.
func (a *LengthPrefixed) serve(socket net.Conn, id string) {
	defer func() { _ = socket.Close() }()
	conn, err := a.hub.Connect(id, push.WithPolicy(push.Block()))
	if err != nil {
		return // The hub was stopped.
	}
	defer conn.Close()
	// This frees a read and a write that are stuck.
	a.running.Go(func() {
		<-conn.Done()
		_ = socket.Close()
	})

	if err := socket.SetDeadline(time.Now().Add(cmp.Or(a.HandshakeTime, 5*time.Second))); err != nil {
		return // Safety net: the socket was closed in this moment.
	}
	if err := greet(socket, socket); err != nil {
		return
	}
	if _, err := io.WriteString(socket, greeting); err != nil {
		return // Safety net: the client left in this moment.
	}
	if err := socket.SetDeadline(time.Time{}); err != nil {
		return // Safety net, as above.
	}

	// The client says nothing more, so the read ends when it leaves.
	ctx, left := context.WithCancel(context.Background())
	defer left()
	a.running.Go(func() {
		defer left()
		_, _ = io.Copy(io.Discard, socket)
	})
	_ = conn.Serve(ctx, func(d *push.Delivery) error {
		_, err := socket.Write(d.Message.Frame)
		return err
	})
}
```

This is its end:

```go
// Stop implements push.Adapter.
func (a *LengthPrefixed) Stop(ctx context.Context) error {
	_ = a.listener.Close()
	err := a.hub.Stop(ctx)
	// The hub has closed the connections, and with them the sockets.
	done := make(chan struct{})
	go func() {
		a.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return err
	case <-ctx.Done():
		return errors.Join(err, ctx.Err()) // Safety net: nothing here waits for long.
	}
}
```

To add a protocol:

1. Find out what the real server does with a slow client, and which settings it has for that. This is the policy. Add a constructor for it in `internal/push/policy.go`, such as `SSE`, that says where it comes from.
2. Write the adapter in `output/<name>`, and make it an output: a type with the writer for each signal it takes, which passes records to the hub that `push.Start` returns. `output/sse` is the example.
3. Limit what a client can do to Blitz: the time for the handshake, the size of what it sends, and the number of connections. `internal/netlimit` has a listener for the last one.
4. Run `pushtest.Contract` with a client for the protocol. Test its format against the specification, and not against the adapter's own client.
5. Do the rest as for [every output](architecture.md#adding-new-outputs): configuration, documentation, README.

## Add an adapter as a plugin

A protocol does not have to be part of Blitz. A [plugin](PLUGIN_AUTHORING.md) can have the sockets and speak the protocol, while Blitz has the same hub, the same policies and the same counting. `internal/push/bridge` makes an adapter out of such a plugin, and that adapter passes the same `pushtest.Contract`.

- In Go, set `PushAdapter` of the SDK. See [the SDK's guide](../sdk/go/README.md#push-adapters).
- In other languages, serve `blitz.push.v1.PushAdapterService`. See [Push adapters](plugin-interface.md#push-adapters) in the plugin interface.

The differences to an adapter in Go:

- Blitz hears of a client only after its handshake, so there is no connection that is open.
- Encoding a record is a call to another process. It happens once for each record, and not for each client.
- The plugin's answer to a frame says when the client has it. So a plugin can wait for an acknowledgment, but Blitz sends that client nothing else before.
- The bridge has only the push metrics. An adapter in Go also counts what it writes.
- A plugin can crash. Its clients are gone then, and records on their way to them are lost. Blitz goes on with new clients once the plugin is back.

No setting of Blitz starts such a plugin yet.

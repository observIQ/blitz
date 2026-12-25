# SSE Output

The SSE output is a server for Server-Sent Events, the streaming format that browsers read with `EventSource`. Blitz listens, clients connect over HTTP, and each log is pushed as an event to all of them. Use it to test a client or a collector that reads an event stream.

It takes logs only. [Push Core](../push.md) explains the engine behind it.

## Data Mutation

Each log is one event. The message of the log is its `data`, and nothing else of the record is sent:

```
data: {"level":"INFO","message":"user logged in"}

data: the first line
data: the second line

```

The format follows the [HTML standard](https://html.spec.whatwg.org/multipage/server-sent-events.html). It changes a message in two cases:

- A message with several lines has a `data:` line for each, and a client puts them together again with line feeds. So a `\r\n` or `\r` in the message arrives as `\n`.
- An event stream is always UTF-8. Bytes that are not valid UTF-8 become the replacement character U+FFFD.

Event names, IDs and keep-alive comments are not sent.

## Configuration

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `output.type` | `--output-type` | `BLITZ_OUTPUT_TYPE` | `nop` | Output type. Set to `sse` to use this output. |
| `output.sse.listenAddress` | `--output-sse-listenaddress` | `BLITZ_OUTPUT_SSE_LISTENADDRESS` | `0.0.0.0:8080` | Host and port on which clients connect |
| `output.sse.path` | `--output-sse-path` | `BLITZ_OUTPUT_SSE_PATH` | `/events` | Path of the event stream. Every other path is not found. |

> **The stream has no authentication and no TLS**, and by default it is on every network interface. Use it in networks that you trust, or set `listenAddress` to `127.0.0.1:8080` to keep it on this machine.

A web page can only read the stream if it comes from the same origin, because Blitz sends no `Access-Control-Allow-Origin` header.

## Example Configuration

```yaml
generator:
  type: json
  json:
    workers: 1
    rate: 100ms
output:
  type: sse
  sse:
    listenAddress: 127.0.0.1:8080
    path: /events
```

Then read the stream:

```bash
curl -N http://127.0.0.1:8080/events
```

## Clients

- A client gets the logs from the moment Blitz has added it to its list of clients, which is just after it gets the response header. There is no history.
- Several clients each get every log. One generator worker's logs arrive in order. With several workers, clients can see them in a different order.
- While no client is connected, logs go nowhere, as with a real server that nobody listens to.
- Blitz serves 1,000 clients at a time. More clients wait until one leaves.

### Slow Clients

A real server writes to the response, and the write blocks once the client stops reading. Blitz does the same, and there is no setting for it. When the buffers of the connection are full, the generator waits, and so the other clients get nothing new either.

A client that takes nothing for 5 seconds is disconnected, as a server with a write timeout does. The generator and the other clients then go on. So the client sees a break, instead of a gap that nothing tells it of. When it connects again, as a browser does by itself, it is a new client and gets the logs from then on. The log that waited for it is in the metric `blitz.push.entries_dropped` with the reason `timeout`, and the disconnect is a warning in the log of Blitz.

A client that you stop in a debugger for longer than that is disconnected too.

Next to [other outputs](../configuration.md#multiple-outputs-fan-out), a slow client does not slow the generator. Each output has a queue there, and drops logs when it is full.

### Finite Runs

With [`generator.count`](../finite-generation.md), logs wait for the first client if `sse` is the only output. So you can start Blitz first and the client whenever you like, and it gets all of them:

```bash
blitz --generator-type json --generator-count 100 --output-type sse
```

While they wait, each worker of the generator tries again and again, and logs an error each time. A try takes 5 seconds. The pause after it is short at first and grows to about 5 seconds, or to the `rate` of the generator if that is longer. A client that connects during a pause gets its first log after it.

A [file replay](../generator/filegen.md#replay-mode) waits for the first client too, also without a count, and then starts with the first line. It tries nothing until then, and the log of Blitz says once that it waits. The same goes when `onFinish: idle` and a restart replay the file again: the replay waits if no client is connected at that moment.

A replay that has started does not wait for another client if all of them leave. It tries each line for 5 seconds and goes on with the next. After the last one it goes through the missed lines again, up to three times, and then drops them. So the next client can get the lines in another order, or miss some.

A log counts once every client that was connected has it. If one misses it, or leaves before, another log is made for all of them. A client that does not read is disconnected after 5 seconds, and if it was the only one, the run waits for the next. At the end of the run the streams end too.

#### Next to Other Outputs

With several `outputs:`, the others do not wait for a client. `sse` has a queue there, and only the first 100 logs or so wait in it. What the other outputs get until a client comes depends on the run:

- **A `count` above that:** the queue is full, and `sse` drops each further log. Blitz makes another one in its place, and every other output gets that too. So a file, for example, grows far beyond the count, at the `rate` of the generator, until a client comes. The client still gets as many logs as the count says.
- **A lower `count`:** the other outputs get all logs at once. The run ends when a client has them too.
- **A file replay:** the other outputs get the first line, and the rest once a client is there, however long that takes.

If you stop Blitz while logs wait in the queue, the stop takes about 15 seconds and ends with an error.

So connect the client first. It has to try again until Blitz listens:

```bash
curl -N --retry 60 --retry-connrefused --retry-delay 1 http://127.0.0.1:8080/events
```

Then start Blitz, with a `rate` that makes at most 50 logs a second in all. The queue then has room until the client is there. A client that is slower than the generator fills the queue later on, and then the other outputs get more than the count too.

## Measure a Client

`blitz capacity` measures how many events a connected client takes in a second. See [Measuring What a Target Takes](../capacity.md).

## Self-Telemetry

The output has the [output metrics](../metrics.md#output-metrics) with the `output_type` `sse`, and the [push metrics](../metrics.md#push-metrics), such as the number of connected clients.

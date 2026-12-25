# Finite Generation

Blitz supports generating a finite number of telemetry entries instead of running indefinitely. This is useful for testing scenarios where a specific volume of data is needed, benchmarking, or scripted test workflows.

## Configuration

### Count

The `generator.count` setting controls how many total telemetry entries to deliver across all workers. When set to `0` (the default), generation runs indefinitely.

**YAML:**

```yaml
generator:
  type: json
  count: 10000
  json:
    workers: 4
    rate: 100ms
```

**Flag:**

```bash
blitz --generator-type json --generator-count 10000
```

**Environment Variable:**

```bash
BLITZ_GENERATOR_COUNT=10000
```

The count is shared across all workers. For example, with 4 workers and a count of 10000, each worker competes to acquire permits from the shared pool. The run counts exactly 10000 delivered entries. The destination can receive a few more, since a replacement can duplicate an entry that was in fact delivered (see [Delivery](#delivery)).

In a [coordinated simulation](coordination.md), the count is per instance. Three instances with a count of 10000 deliver 30000 entries in total, with or without `coordination.partitions`. Each exits, or idles, when it reaches its own count.

### Several Generators

Each generator in a `generators:` list can have a `count` of its own:

```yaml
generators:
  - type: json
    count: 1000
  - type: nginx
    count: 50
  - type: postgres
```

This run delivers 1000 JSON logs and 50 NGINX logs:

- A `count` covers the generator it is set on, with all of its workers. That generator stops at its count, and the others go on.
- The run is finished when every generator with a `count` has reached it. `onFinish` applies then.
- A generator without a `count`, such as `postgres` here, runs until then. With `onFinish: idle` it goes on after that too.
- If no generator has a `count`, the run has no end.
- A `hostmetrics` entry with several systems in `os` becomes one generator for each system, and each has the whole `count` for itself. With `os: linux,windows` and `count: 4`, the entry delivers 8 scrapes.
- The messages about counts number these generators and not the entries of the file. So after such an entry, the number in a name such as `generators[2]` is higher than the position in the file.
- The `count` of a `nop` generator is ignored if another generator has one, since `nop` makes nothing. Blitz logs a warning.

To limit the whole run instead, set `--generator-count` or `BLITZ_GENERATOR_COUNT` next to the list. All generators then share that count, and it takes precedence over the `count` of each.

### Delivery

The count is of entries delivered to the destination, not attempts. Most outputs queue an entry and send it later, so an entry counts only once its send succeeds. When a send fails, or an output drops a queued entry, its permit goes back to the pool and the generator makes a replacement. The run ends, and `onFinish` applies, only after the last entry is delivered, so a run against a destination that never accepts keeps retrying until blitz is stopped.

Delivery is at least once. When blitz cannot tell which entries of a failed send arrived, it replaces all of them, so the destination may receive duplicates but never fewer entries than the count.

Each output counts an entry as delivered at this point:

| Output                    | Delivered when                                                                   |
|---------------------------|----------------------------------------------------------------------------------|
| `tcp`, `syslog` over TCP  | the socket write returns                                                         |
| `udp`, `syslog` over UDP  | the datagram is sent (UDP has no acknowledgement, with or without DTLS)          |
| `file`                    | the line is written to the file                                                  |
| `stdout`                  | the buffer holding the record is flushed                                         |
| `hec`                     | Splunk acknowledges the batch, or an HTTP 2xx with ACKs off or no ackId returned |
| `otlp-grpc`               | the export call for the batch succeeds with nothing rejected                     |
| `prometheus-remote-write` | the endpoint accepts the batch                                                   |
| `prometheus-scrape`       | the sample is stored for scraping                                                |
| `sse`                     | the event is written to every client that is connected. Without one it waits, within the [limits](output/sse.md#finite-runs) of a replay and of several outputs |
| `flow`                    | the packet is sent                                                               |
| `nop`                     | the write returns                                                                |
| an output plugin          | the plugin answers and does not reject the entry                                 |

A TCP write returns once the kernel has the data, so a destination that resets the connection can still lose the entries written just before the reset.

With several `outputs:`, an entry counts once every output has delivered it. If any output fails, the replacement goes to all of them, so the outputs that succeeded receive a duplicate. HEC with ACKs on resends a batch whose acknowledgement times out, including when the ACK endpoint cannot be queried, so Splunk can index that batch twice. An otlp-grpc collector that rejects part of a batch (a partial success) does not say which entries it rejected, so the whole batch is replaced, and the entries it accepted arrive twice.

### When the Count Is Out of Reach

A simulated machine that is down sends nothing and takes no permit, so the rest of the count waits for it or goes to the generators on other machines. The run still delivers exactly the count. With a `count` for each generator in a [list](#several-generators), no other generator can stand in, so the count waits for its own machine.

When every generator that delivers the count is on a machine that never comes back, or its records have to go through a [plugin](plugins.md) that has failed for good, and no plugin that makes records can deliver it either, the count can never be reached. Blitz then starts no further record and waits for those on their way. If they are not enough, it does not wait forever. With `onFinish: exit` it shuts down with a non-zero exit code and an error such as `812 of 5000 records delivered, every machine is down for good`. With `onFinish: idle` it logs the error and stays idle until a [restart](#restarting-generation) or a stop. The error names each reason once.

In a [list with several counts](#several-generators), one of them can be out of reach while the others are not. The other generators still deliver theirs. After that, the run ends as above, and the error says which generators fell short, such as `generators[1] (wel): 12 of 50 records delivered, every machine is down for good`.

An embedding host has its own count, so it gets a log line for each machine that goes down for good.

A trace that loses a span because its machine goes down does not count, and another one takes its place.

### On Finish

The `onFinish` setting controls what happens when the generation count is reached, or all of them for a [list with several counts](#several-generators).

| Value  | Behavior |
|--------|----------|
| `exit` | (Default) Blitz shuts down gracefully after the count is reached. |
| `idle` | Blitz stops generating but stays running. Generation [can be restarted](#restarting-generation). |

**YAML:**

```yaml
onFinish: idle
generator:
  type: json
  count: 5000
```

**Flag:**

```bash
blitz --generator-type json --generator-count 5000 --onfinish idle
```

**Environment Variable:**

```bash
BLITZ_ONFINISH=idle
```

### File generator replay

A filegen generator in replay mode (`generator.filegen.mode: replay`) is finite without a count: its count is the number of lines in its input, so the run ends at the end of the input. A lower `count` ends it early. A run-level `generator.count` takes precedence over the generator's own `count`, as for any generator, so a lower generator `count` has no effect when a run-level count is set. A replay must be the only generator. With `sse` as the only output, it [waits for the first client](output/sse.md#finite-runs). See [Replay Mode](generator/filegen.md#replay-mode).

## Restarting Generation

When using `onFinish: idle`, you can restart generation by sending SIGUSR1 to the Blitz process:

```bash
kill -USR1 $(pidof blitz)
```

With [the controller](control.md) on, `blitz control restart` does the same, also on Windows.

This resets the count to its original value, allowing another round of generation. With several counts it resets all of them, also those of generators that are still short of theirs. This can be repeated as many times as needed. An entry in flight when the reset lands does not count toward the new round.

**Note:** Windows has no SIGUSR1. Without a count, a restart changes nothing, and the log says so.

## Per-Telemetry-Type Semantics

The count represents the total number of telemetry entries delivered, regardless of generator type. Each delivered entry consumes one permit from the count tracker, with these exceptions: a `traces` permit is one trace, counted once all of its spans are delivered, and a `hostmetrics` permit is one scrape, counted once every scraper's batch is. A `hardware` permit is one scrape too, which is one batch. A failed batch replaces the whole scrape, so the scrapers that succeeded send a duplicate.

Records from [plugins](plugin-interface.md) share `generator.count` with the generators, one permit for each record. The counts in a `generators:` list are for its generators alone, and the plugins run until those are reached. A trace from a plugin therefore counts once for each span. A record that is dropped because no output takes its type, or because the plugin did not declare it, does not count. If a run has nothing else, Blitz stops at startup with an error, since the count could not be reached. A plugin that makes, takes or translates records and fails for good can leave [the count out of reach](#when-the-count-is-out-of-reach). Once the count is reached, Blitz ends the tick in progress and asks for no more.

When a plugin [translates](plugins.md#translating-telemetry) a record, the original counts, once, however many records it was turned into. It counts when all of those are delivered, or right away if there are none. If one of them is lost, all originals that were translated with it are replaced, so the destination can get duplicates.

For generators with multiple workers, the permits are distributed on a first-come, first-served basis. This means the distribution across workers is not guaranteed to be even, but the run always ends once exactly the count has been delivered (see [Delivery](#delivery) for the extras a destination can still receive).

## Examples

### Generate exactly 1000 JSON logs and exit

```bash
blitz --generator-type json --generator-count 1000 --output-type stdout
```

### Generate 5000 logs in idle mode, restart with SIGUSR1

```bash
blitz --generator-type apache-common --generator-count 5000 --onfinish idle --output-type stdout
```

In another terminal:

```bash
# Wait for generation to complete, then restart
kill -USR1 $(pidof blitz)
```

### Give two generators different counts

```yaml
generators:
  - {type: json, count: 1000}
  - {type: nginx, count: 50}
output:
  type: stdout
```

### Use in a script with finite output to file

```bash
blitz --generator-type json \
  --generator-count 10000 \
  --generator-json-workers 4 \
  --generator-json-rate 10ms \
  --output-type file \
  --output-file-path /tmp/test-logs.json
```

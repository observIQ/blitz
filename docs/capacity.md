# Measuring What a Target Takes

`blitz capacity` finds out how much the target of an output takes: a Splunk HEC endpoint, an OTLP endpoint, a syslog receiver, a disk, and so on. It works with every output and with output plugins. If the result says something about the target, the report also recommends settings for about 70% of it.

> **This loads the target on purpose**, up to the point where it slows down or refuses data. Tell the people who run it, send to a place of its own, such as a separate index, and remember that the data can cost money or count towards a license.

## Run It

`blitz capacity` takes the configuration of a normal run, with one generator and one output. For a Splunk HEC endpoint:

```yaml
# capacity.yaml
generator:
  type: filegen
  filegen:
    source: /var/log/my-app.log   # lines like those you will send
output:
  type: hec
  hec:
    host: splunk.example.com
    port: 8088
    index: blitz_capacity         # required
    batchSize: 1000
    compression: gzip             # the collector's default
    maxContentLength: 2097152     # the collector's default
```

```bash
export BLITZ_OUTPUT_HEC_TOKEN=your-hec-token
blitz capacity --config capacity.yaml --max-data 5GB
```

Your own lines give the best result, because their size and how well they compress matter. Any other generator works too, if the output takes what it makes: logs, metrics, traces or flows.

| Flag | Default | Description |
|------|---------|-------------|
| `--max-data` | none, required | The most data to send, such as `500MB` or `2GB`. It counts requests, lines or packets before compression, or after it if that is more. HTTP headers and TLS are not in it. |
| `--max-time` | `30m` | The longest time to send |
| `--max-workers` | `64` | The most workers to try, for an output that has them. Each sends one request at a time. |
| `--step` | `10s` | How long to measure each load, at least. It can take up to three times as long if the rate varies, or if fewer than 20 requests or writes are completed. With `prometheus-scrape` it is one scrape instead. |
| `--report` | stdout | Write the report to this file. If that is not possible, the run ends before it sends anything. If it fails only at the end, such as on a full disk, the report goes to stdout, and the exit code is 1. |
| `--json` | `false` | Print the report as JSON |

These are flags only. They have no key in the configuration file and no environment variable. The report goes to stdout, and logs go to stderr. With the `stdout` output the data goes to stdout, so `--report` is required there, and a report that does not get into its file goes to stderr. The exit code is 1 if there is no result.

Like a normal run, `blitz capacity` does not start if its port for metrics is taken. To measure while another Blitz runs on the same computer, give it another port with `--metrics-port`.

`blitz capacity` sets the workers and the rate of the generator, and the workers of the output, itself. It does not work with a `count`, a replay, coordination, the controller, or several generators. It also refuses several outputs: they would share one generator, so the slowest would set the pace of all. Measure them one after the other.

## What the Result Means

A number is worth only as much as what it counts. The report says so in the lines `Counted` and `Confirmed`, and in `proof` and `meaning` of the JSON report.

| Output | Proof | What the number is | Overload |
|--------|-------|--------------------|----------|
| `hec` | `confirmed` | Events that Splunk indexed, or only accepted, see [below](#splunk-hec-accepted-or-indexed) | Status 429 or 503, a timeout, a missing acknowledgment, HEC codes 24 and 25 |
| `otlp-grpc` | `confirmed` | Log records, metrics or spans in requests that were answered with success. A collector with a queue can answer before it has handled them. | `RESOURCE_EXHAUSTED`, `UNAVAILABLE`, a timeout, or a partial success that rejects anything |
| `prometheus-remote-write` | `confirmed` | Samples in requests that were answered with success | Status 429, 503 or 504, or a timeout |
| output plugin | `confirmed` | Records that the plugin accepted. What that says about the target behind it depends on the plugin. | A rejected record, `RESOURCE_EXHAUSTED`, `UNAVAILABLE`, or a timeout |
| `tcp` | `written` | Lines that were written to the connections. Once the receiver is full it holds Blitz back, and the number is its rate. | A write that waits for 5 seconds |
| `syslog` over TCP or TLS | `written` | As for `tcp` | As for `tcp` |
| `file` | `written` | Lines that were written to the file. The system keeps them in memory first, so they need not be on the disk yet. | A write that waits for 30 seconds |
| `stdout` | `written` | Lines that were written. A pipe that is full holds Blitz back, and the number is the rate of its reader. | A write that waits for 30 seconds |
| `prometheus-scrape` | `written` | Series in one response that the scraper read to its end within its timeout. Whether it stored them is not visible. | A response that was not read in time |
| `sse` | `written` | Events that were written to every client. A client that does not keep up holds Blitz back, and the number is the rate of the slowest. | A write that waits for 5 seconds |
| `udp` | `sent` | Datagrams that Blitz sent. The network and the receiver can lose any of them. | None is visible |
| `syslog` over UDP, also with DTLS | `sent` | As for `udp` | None is visible |
| `flow` | `sent` | Packets with flow records that Blitz sent. The collector can lose any of them. | None is visible |
| `nop` | `generated` | Logs that this machine generated. Nothing was sent. | None |

- **`confirmed`** is the rate that the target said it took.
- **`written`** is a rate at which the target, or the system in front of it, held Blitz back. If it did not, Blitz only filled buffers. The report then says so, and has a lower bound and no recommendation. If a buffer took the first steps faster than the target, these do not count. Check at the target that all of the data has arrived before you rely on it.
- **`sent`** and **`generated`** say how fast Blitz is on this machine, and nothing about the target. There is no recommendation. Compare the number of packets in the report with what the target has counted. If the target has fewer, send less, with the generator's workers and rate in a normal run, until nothing is lost.

## What It Does

How the load rises depends on the output:

| Outputs | Load |
|---------|------|
| `hec`, `otlp-grpc`, `tcp`, `udp`, `syslog` | The workers of the output, while the generator is as fast as they let it. It starts with one and adds one at a time, or 10% from 20 on. |
| `prometheus-remote-write`, `file`, `stdout`, `sse`, `flow`, `nop`, plugins | The rate of the generator, since these send one thing at a time. It rises up to ten times at first, and by 5% when the output is nearly busy. |
| `prometheus-scrape` | The size of the response, by 5% at a time near the timeout |

For each load it waits until the target has answered what was sent before, and then measures until at least 20 requests or writes are completed and both halves of the measurement agree within 10%. If that takes more than three times `--step`, the measurement counts anyway, and the report marks it with a `*`.

It stops for one of these reasons:

| Reason | Meaning | Result |
|--------|---------|--------|
| `throughput stopped rising` | The last three steps brought less than 5% more | The capacity |
| `indexing fell behind` | Splunk accepted over 25% more than it acknowledged | The capacity, as the rate of indexing |
| `overload` | The target refused something or was too slow, see the table above | The step before it. It is a lower bound if it had over 10% less load, if the generator was as fast as it can when the target refused, or if the data was only `written` and the target had not held Blitz back in that step. |
| `error` | Another failed request, for example because there is no connection | A lower bound |
| `data limit`, `time limit`, `worker limit`, `interrupted` | A limit of yours, or Ctrl+C | A lower bound |

After the first failed request nothing more is sent, and nothing is sent twice. Requests that are on their way are allowed to finish.

For `sent` and `generated`, the number is the speed of Blitz. It is a lower bound unless it had stopped rising.

If Blitz itself could not send more, the report says so, and the result is a lower bound. That is the case when the output waited for the target for less than 80% of its time, or when Blitz used over 90% of its CPUs. For a `written` output that sends one thing at a time, half of the time is enough if each write took at least twice as long as at a low load. Then the buffer in front of the target is full, so the target stays busy while Blitz makes the next record.

When Blitz was the limit, a `confirmed` result still has a recommendation, since the target did take that much. A `written` one has none.

## Notes on Some Outputs

### Splunk HEC: Accepted or Indexed

If the token has indexer acknowledgment on, Blitz uses it, and the report counts events that Splunk has indexed. Blitz finds that out by itself. If the answer does not tell, as with a status 502 of a load balancer, the run ends before it sends anything.

Without it, the report counts events that Splunk **accepted**. Splunk puts these in a queue and can index them later, so for a short time it can accept more than it can index. The report says which of the two it is. For a safe result, measure with a token that has acknowledgment on, or use a longer `--step`.

`enableAck` and `maxRetries` are not used. Blitz polls for acknowledgments every tenth of a step, or more often if `ackPollInterval` says so, and waits for one for a minute, or less if `ackTimeout` says so.

### TCP and Syslog

A target takes data into its buffers before it handles it. These fill up at the start of each step, so a short `--step` can show too much. During a measurement Blitz keeps its own send buffer at 128 KB for each connection.

### Files

`--max-data` has to fit into 90% of the free disk space, or the measurement does not start. This check does not count on `rotation.maxBackups`. With `rotation.compress`, a rotated file and its compressed copy exist at the same time for a moment.

### Prometheus Remote Write

There is one sender, so that the samples of a series stay in order. If its requests are as quick as at a low load when the rate stops rising, one request at a time was the limit, and not the endpoint. The report then gives a lower bound, and a larger `batchSize` shows more. In a measurement no series is dropped when the buffer is full. The generator waits instead, and Blitz sends what is in the buffer at once, even if that is less than a batch.

### Prometheus Scrape

Here the target asks, so point Prometheus or the collector at Blitz before you start, and at nothing else that scrapes Blitz at the same time. Each scrape is one step. If the generator makes fewer series than the step needs, they repeat with another value of the label `blitz_copy`.

Blitz takes the timeout from the header `X-Prometheus-Scrape-Timeout-Seconds`, which Prometheus sends. Without the header it assumes 10 seconds, the default of Prometheus, and the report says so. If nobody scrapes for two minutes, the measurement ends with an error. Limits of the scraper such as `sample_limit` are not visible to Blitz.

### SSE

Here the clients connect to Blitz, and one has to do so within 5 seconds after the start, or the measurement ends with an error. Start it first and let it try again, such as `curl -N --retry 100 --retry-delay 1 --retry-connrefused http://127.0.0.1:8080/events > /dev/null`. A client that leaves ends the measurement too, and so does one that takes nothing for 5 seconds, which Blitz disconnects. As for TCP, the buffers of a connection take data at first, so a short `--step` can show too much.

### Output Plugins

The plugin has to be the only one, with no other capability than being an output, and without a built-in output. If its process ends during the measurement, that is an error and not a limit.

## Use the Result in the Collector

For `hec`, the report ends with settings for the [`splunk_hec` exporter](https://github.com/open-telemetry/opentelemetry-collector-contrib/tree/main/exporter/splunkhecexporter):

```yaml
exporters:
  splunk_hec:
    # token, endpoint, index ...
    disable_compression: false
    max_content_length_logs: 163840
    sending_queue:
      num_consumers: 7
      batch:
        sizer: items
        min_size: 1000
        max_size: 1000
```

| Setting | From the report |
|---------|-----------------|
| `sending_queue.num_consumers` | The workers. The exporter's default is 10. |
| `sending_queue.batch.min_size` and `max_size` | The events in a request |
| `max_content_length_logs` | The size of a request, plus 25% so that an average batch is not split. Like Blitz, the exporter counts it after compression. Its default is 2097152. |
| `disable_compression` | Whether the measurement ran without gzip. The exporter compresses by default. |

For `otlp-grpc`, it has the same `sending_queue` settings for the OTLP gRPC exporter.

- **The settings are for all collectors together.** With 7 consumers, 7 collectors can have one each.
- **Workers limit how much is sent at once, not the rate.** If the endpoint answers faster than during the measurement, the same settings send more. For a fixed limit, use one at the source.
- **The `splunk_hec` exporter waits 10 seconds for an answer** by default (`timeout`), and Blitz 30. If the report shows request times of several seconds, use smaller requests.
- **The other 30%** are for peaks, for what a collector sends again after an outage, and for searches.
- **A different batch needs a new measurement.** Set `batchSize` to what your collectors send.

## Get a Result You Can Trust

- **Measure at peak hours.** At night, the target has capacity that your other data needs during the day.
- **Measure more than once**, on different days, and use the lowest result.
- **Run Blitz where the collectors run.** The network between them is part of the result.
- **Use smaller requests**, with `batchSize` or `maxExportBatchSize`, when the target is already full with a few workers. The steps are finer then.

The report does not say:

- how much the target takes over hours or days, or whether your license covers it
- how searches and other data suffer from the load
- whether the limit is the target, a load balancer in front of it, or the network
- how other signals behave, or records of another size

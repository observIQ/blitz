# Measuring a Splunk HEC Endpoint

`blitz capacity` finds out how much your own Splunk HTTP Event Collector (HEC) endpoint takes, and recommends settings for about 70% of that. Use them for the Splunk HEC destination of the OpenTelemetry Collector.

> **This loads the endpoint on purpose**, up to the point where it slows down or refuses data. Tell the people who run it, send to an index of its own, and remember that the data counts towards your Splunk license.

## Run It

`blitz capacity` takes the configuration of a normal run, with one generator of logs and the `hec` output:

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

Your own lines give the best result, because their size and how well they compress matter. Any other generator of logs works too, such as `nginx`. [Sourcetypes](output/hec.md#sourcetypes) are the same as in a normal run.

| Flag | Default | Description |
|------|---------|-------------|
| `--max-data` | none, required | The most data to send, such as `500MB` or `2GB`. It counts request bodies before compression, or after it if that is more. HTTP headers and TLS are not in it. |
| `--max-time` | `30m` | The longest time to send |
| `--max-workers` | `64` | The most workers to try. Each sends one request at a time. |
| `--step` | `10s` | How long to measure each number of workers, at least. It can take up to three times as long if the rate varies, or if fewer than 20 requests are completed. |
| `--json` | `false` | Print the report as JSON |

These are flags only. They have no key in the configuration file and no environment variable. The report goes to stdout, and logs go to stderr. The exit code is 1 if there is no result.

Like a normal run, `blitz capacity` does not start if its port for metrics is taken. To measure while another Blitz runs on the same computer, give it another port with `--metrics-port`.

The generator's workers and rate, and `workers`, `enableAck` and `maxRetries` of the output, are not used: `blitz capacity` sets them itself. It polls for acknowledgments every tenth of a step, or more often if `ackPollInterval` says so, and waits for one for a minute, or less if `ackTimeout` says so. It does not work with a `count`, a replay, plugins, coordination, the controller, or several outputs or generators.

## What It Does

It starts with one worker and adds one at a time, or 10% from 20 workers on. For each number it waits until the endpoint has answered what was sent before, and then measures until at least 20 requests are completed and both halves of the measurement agree within 10%. If that takes more than three times `--step`, the measurement counts anyway, and the report marks it with a `*`.

It stops for one of these reasons:

| Reason | Meaning | Result |
|--------|---------|--------|
| `throughput stopped rising` | The last three steps brought less than 5% more | The capacity |
| `indexing fell behind` | Splunk accepted over 25% more than it acknowledged | The capacity, as the rate of indexing |
| `overload` | Status 429 or 503, a request that took over 30 seconds, an acknowledgment that did not come, or the warning that a queue is nearly full (HEC codes 24 and 25) | The step before it. If that had over 10% fewer workers, it is a lower bound. |
| `error` | Another failed request, for example because the token may not use the index | A lower bound |
| `data limit`, `time limit`, `worker limit`, `interrupted` | A limit of yours, or Ctrl+C | A lower bound |

After the first failed request nothing more is sent, and nothing is sent twice. Requests that are on their way are allowed to finish.

If Blitz itself could not send more, the report says so, and the result is a lower bound. That is the case when the workers waited for the endpoint for less than 80% of their time, or when Blitz used over 90% of its CPUs.

## Accepted or Indexed

If the token has indexer acknowledgment on, Blitz uses it, and the report counts events that Splunk has indexed. Blitz finds that out by itself. If the answer does not tell, as with a status 502 of a load balancer, the run ends before it sends anything.

Without it, the report counts events that Splunk **accepted**. Splunk puts these in a queue and can index them later, so for a short time it can accept more than it can index. The report says which of the two it is. For a safe result, measure with a token that has acknowledgment on, or use a longer `--step`.

## Use the Result in the Collector

The report ends with settings for the [`splunk_hec` exporter](https://github.com/open-telemetry/opentelemetry-collector-contrib/tree/main/exporter/splunkhecexporter):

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

- **The settings are for all collectors together.** With 7 consumers, 7 collectors can have one each.
- **Workers limit how much is sent at once, not the rate.** If the endpoint answers faster than during the measurement, the same settings send more. For a fixed limit, use one at the source.
- **The exporter waits 10 seconds for an answer** by default (`timeout`), and Blitz 30. If the report shows request times of several seconds, use smaller requests.
- **The other 30%** are for peaks, for what a collector sends again after an outage, and for searches.
- **A different batch needs a new measurement.** Set `batchSize` to what your collectors send.

## Get a Result You Can Trust

- **Measure at peak hours.** At night, the endpoint has capacity that your other data needs during the day.
- **Measure more than once**, on different days, and use the lowest result.
- **Run Blitz where the collectors run.** The network between them is part of the result.
- **Use a smaller `batchSize`** when the endpoint is already full with a few workers. The steps are finer then.

The report does not say:

- how much Splunk takes over hours or days, or whether your license covers it
- how searches and other data suffer from the load
- whether the limit is Splunk, a load balancer in front of it, or the network
- how metrics or traces behave, or logs of another size

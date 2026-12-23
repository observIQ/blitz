# Medical Devices, an Example Plugin

A Blitz plugin in Go that simulates infusion pumps, syringe pumps and pulse oximeters
on a network. It reports on the equipment: whether a device is connected, its battery,
its temperature, its self-test, when it needs calibration, and its technical alarms.

**Data note:** it emits only synthetic device-operational telemetry, no patient or
physiological data. Makers and models are made up.

## What to learn from it

The [guide of the SDK](../../README.md) shows the smallest plugin. This one shows what
comes up in a real one, in about 900 lines. Read the files in this order:

| File | What it shows | Copy it when |
|------|---------------|--------------|
| [main.go](main.go) | Two capabilities that share one simulation. Checking the configuration. | your plugin makes telemetry and also acts outside of Blitz |
| [fleet.go](fleet.go) | Things that change over time, and still are the same for the same seed, also after a restart. | your records depend on earlier ones |
| [report.go](report.go) | Events as the difference between two states, so that each alarm begins and ends. | you simulate anything with alarms or sessions |
| [records.go](records.go) | Metrics and logs that keep their details in every output. | you want to use Blitz's own outputs |
| [mqtt.go](mqtt.go) | A connection that comes and goes without ever holding up Blitz. A password that is never logged. | you send to a server of your own |
| [plugin_test.go](plugin_test.go) | A list of everything that the plugin may say, checked against all that it does say. | there is data that must never come out |

Three decisions carry the design:

- **The ticks drive everything.** Blitz asks for telemetry once per tick. That moves the
  devices on, and their reports then go out both as records and over MQTT. If the MQTT part
  had a clock of its own, the two would soon contradict each other. The price is that
  nothing is sent while Blitz makes no ticks, such as after a `generator.count`.
- **A state follows from the seed and the number of the tick**, not from the time. The
  numbers of all ticks are known after a restart, and their times are not. So a plugin
  that Blitz restarts goes through the earlier ticks again and carries on where it was.
- **MQTT may lose messages, and Blitz never waits for it.** The next state replaces the
  last one, so waiting or keeping old ones would help nobody. The log says how many were
  lost.

## Run it

You need Go, a clone of the Blitz repository and, for the MQTT part, a broker that
speaks MQTT 5, such as Mosquitto. In this directory:

```sh
go build -mod=mod -o plugins/medical-devices .
```

On Windows, call it `medical-devices.exe`. Then save this as `config.yaml` next to the
directory `plugins`, and run `blitz --config config.yaml` there:

```yaml
plugins:
  - name: medical-devices
    config:
      devices: 20
      mqtt:
        url: mqtt://localhost:1883
output:
  type: otlp-grpc
  otlp-grpc:
    port: 4317
```

Without `mqtt`, there are only the records. Without `output`, there are only the MQTT
messages. To watch those, run `mosquitto_sub -V mqttv5 -t 'medical-devices/#' -v`.

The plugin is not part of the Blitz packages. It is a Go module of its own, because Blitz
itself should not depend on an MQTT library. In a repository of your own, leave out the
`replace` line in [go.mod](go.mod) and run `go get github.com/observiq/blitz@main`.

## Settings

| Setting | Default | Description |
|---------|---------|-------------|
| `devices` | `20` | How many devices there are, from 1 to 10000. A third of them is of each kind. |
| `step` | `1m` | How much time passes for the devices from one tick to the next, from `1s` to `1h`. |
| `mqtt` | | Without it, nothing is sent over MQTT. |
| `mqtt.url` | required | `mqtt://host:port`, or `mqtts://host:port` for TLS. The ports are 1883 and 8883 if there is none. |
| `mqtt.topic` | `medical-devices` | What all topics begin with. |
| `mqtt.username` | | |
| `mqtt.password_file` | | A file that has only the password. Blitz has to be able to read it. |
| `mqtt.ca_file` | | Certificates in PEM format to check the broker with, in place of those of the system. |

With the default `step` and the default `rate` of one tick a second, the devices live 60
times as fast as we do, so that a run of a few minutes shows alarms. Timestamps are those
of the ticks. For devices in real time, set `step` to the `rate` of the plugin.

There is no setting for a password in an environment variable, because
[Blitz does not pass its environment on to plugins](../../../../docs/plugin-interface.md#starting-a-plugin).

## What it sends

Each device that is connected reports once a tick. One that is not is silent. When it
is back, it reports everything that has changed in the meantime.

**Metrics.** Each has the attributes `device.id`, `device.manufacturer`,
`device.model.name`, `hw.firmware_version`, `mdc.device.type` and `mdc.device.code`.
`hw.battery.charge` and `hw.temperature` also have `hw.id`, which is `battery` and `case`.
The resource of metrics and logs has `host.name`, the name of the device, and
`telemetry.source`. Not every output sends it, which is why the device is in the records
too.

| Metric | Unit | Value |
|--------|------|-------|
| `medical_device.connected` | `1` | 1, or 0 once when the device disconnects |
| `hw.battery.charge` | `1` | from 0 to 1 |
| `hw.temperature` | `Cel` | inside of the case |
| `medical_device.self_test.passed` | `1` | 1 or 0, from the last time that the device connected |
| `medical_device.calibration.due` | `1` | 1 or 0 |

**Logs.** `medical_device.event` is `connected`, `disconnected`, `self_test`,
`calibration_due`, `calibrated` or `alarm`. Outputs that write lines have the text, such
as `infusion-pump-001 alarm start: occlusion`. Others have the details too:

```json
{
  "message": "infusion-pump-001 alarm start: occlusion",
  "medical_device.event": "alarm",
  "mdc.event": "MDC_EVT_FLUID_LINE_OCCL",
  "mdc.event.code": 196940,
  "mdc.event.phase": "start",
  "mdc.alarm.state": "active",
  "mdc.alarm.priority": "PH",
  "mdc.alert.type": "ST",
  "device.id": "infusion-pump-001",
  "device.manufacturer": "Example Medical Devices",
  "device.model.name": "Example Infusion Pump",
  "hw.firmware_version": "3.1.0",
  "mdc.device.type": "MDC_DEV_PUMP_INFUS_MDS",
  "mdc.device.code": 69985
}
```

**MQTT.** JSON, on two topics for each device. `medical-devices/<device>/state` has the
whole state once a tick at QoS 0, with the active alarms and how the device gets its power,
which no metric says. `medical-devices/<device>/event` has the same events as the logs, at
QoS 1. No message is retained.

The two carry the same reports, apart from what either one loses. When a
`generator.count` ends the run in the middle of a tick, the broker has the whole tick.

## The vocabulary

Names that start with `MDC_`, their codes, and the values for the status, the power and
the alarms are from the nomenclature of IEEE 11073, which medical devices use among
themselves. For example, `PH` is a high priority and `ST` is a technical alarm.

The standard is not free. [vocabulary.go](vocabulary.go) has the few terms used here,
and names the public document that shows each. Where there was none, such as for the
result of a self-test, there is a plain name and no code.

The identifiers that start with `MDC_` and their numeric codes are from the ISO/IEEE
11073-10101 nomenclature, copyright IEEE. They are used here only to identify terms. The
Apache License of this repository grants no rights to that nomenclature. This project is
not affiliated with or endorsed by IEEE, and does not claim to conform to IEEE 11073.

Look terms up in the [RTMMS](https://rtmms.nist.gov) of NIST before you add any.

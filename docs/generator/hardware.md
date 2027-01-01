# Hardware Generator

**Class:** Producer (embed-eligible; see [docs/embed.md](../embed.md))

The Hardware generator reports the health of a simulated machine's own components: its power supplies, fans, temperature sensors, voltages, disks, RAID controller and battery, memory modules, processors and network ports. It is what a management controller such as an iDRAC, or a network device's own sensors, would tell a monitoring system.

## Telemetry Type

This generator produces **metrics** (not logs). It must be paired with an output that supports metrics, such as `otlp-grpc` or `stdout`.

## Which machine

Each entry describes one machine of the [simulated environment](../environment.md#hardware), with the components that its model has. `kind` says which kind of machine:

| `kind` | Machine |
|--------|---------|
| `system` (default) | a server or workstation |
| `storage_system` | a storage array |
| `network_system` | a switch, router, firewall or load balancer |
| `object_store` | an object store, with every one of its nodes |
| `backup_appliance` | a backup appliance |
| `hci_node` | a hyperconverged node |
| `mainframe` | a mainframe |
| `edge_gateway` | an industrial edge gateway |

Any other value is a config error. A virtual machine has no hardware sensors, so there is no kind for one, and a machine without hardware is refused.

Entries of the same kind get machines of their own while the environment has enough of them. Set `environment.counts` for more. To see the hardware of the machine that other generators describe, put them on one `machine`. That works for the kind `system` only:

```yaml
generators:
  - type: postgres
    machine: db
  - type: hostmetrics
    machine: db
  - type: hardware
    machine: db
  - type: hardware
    hardware: {kind: storage_system}
```

## Metrics

The names, units, instruments, attributes and states are those of the [OpenTelemetry hardware conventions](https://github.com/open-telemetry/semantic-conventions/tree/v1.45.0/docs/hardware), version 1.45.0. They have Development status there, so a later version can change them.

| Metric | Instrument | Unit | Of |
|--------|------------|------|----|
| `hw.status` | UpDownCounter | `1` | every component: one point for each state that its type can have, `1` for the present one |
| `hw.host.power` | Gauge | `W` | the machine |
| `hw.host.energy` | Counter | `J` | the machine |
| `hw.host.ambient_temperature` | Gauge | `Cel` | the machine, the same as its inlet |
| `hw.power_supply.usage`, `hw.power_supply.utilization`, `hw.power_supply.limit` | UpDownCounter, Gauge, UpDownCounter | `W`, `1`, `W` | power supplies |
| `hw.voltage`, `hw.voltage.nominal` | Gauge | `V` | the input of each power supply |
| `hw.fan.speed_ratio` | Gauge | `1` | fans |
| `hw.temperature` | Gauge | `Cel` | the inlet, the chassis and each processor |
| `hw.temperature.limit` | Gauge | `Cel` | the inlet, when the vendor publishes the range |
| `hw.battery.charge` | Gauge | `1` | batteries |
| `hw.logical_disk.limit`, `hw.physical_disk.size`, `hw.memory.size` | UpDownCounter | `By` | disks and memory modules |
| `hw.network.up` | UpDownCounter | `1` | network ports |
| `hw.errors` | Counter | `{error}` | disks (`bad_sector`), memory modules (`corrected`) and network ports (`crc`) |

`hw.id` names the component. It is unique in the machine and stays the same. A network port has the name of its interface. `hw.parent` is the component that this one is part of, such as the supply that a fan is in. The metrics of the whole machine have the `hw.id` `host`, or the name of the node in an object store. The machine itself is in the resource: `host.name`, `device.manufacturer`, `device.model.name` and the other attributes that the machine's other telemetry has. A storage array has no hostname, so its `host.name` is its serial number.

What the vendor does not publish is left out. A machine whose draw is not known has no metrics of power and energy, and a supply of unknown size no limit and no utilization. [The table of models](../environment.md#hardware) shows what is known.

**No metric for it.** The conventions have none for whether the supplies are still redundant, for the kind of input that a supply has, or for humidity, so these are left out. Left out for want of data are the fan speed in rpm, processor frequency, link speed, disk wear and S.M.A.R.T. values.

## Failures

Without failures every component is `ok`, and the readings move with the load only. The generator reports what the simulation says has failed, in the component itself and in what depends on it:

| What fails | What shows |
|------------|------------|
| A power supply | It is `failed` and delivers 0 W. The others take over its load. Its input still has its voltage. Its own fan is `degraded` and stands still. |
| The power feed of a supply | The supply is `degraded` and delivers 0 W. Its input reads 0 V, and that sensor is `failed`. The others take over its load. Its own fan is `degraded` and stands still. |
| The fan of a supply | The fan is `failed`, and the supply `degraded`. |
| A fan | It is `failed` and stands still. The others turn faster, and the chassis and the processors get warmer. |
| A disk behind a RAID controller | It is `failed`, and its logical disk `degraded`, or `failed` when no disk is left or the controller itself fails. The machine then stops. |
| A disk or memory module that is about to fail | `predicted_failure` or `degraded`, and `hw.errors` rises. Once it has failed, the count stays until the component is replaced. The replacement starts at 0. |
| A battery | Its charge is 0. |
| A network port | `hw.network.up` is 0. If it is the only one that works, the machine is cut off, and nothing comes from it instead. Some machines have [other ports](../environment.md#components-and-power) that are not simulated, and stay online. |

**No input or a broken supply?** The conventions define `failed` as "has failed and is not operational" and `degraded` as "operating with reduced functionality". A supply without input is not broken, so it is `degraded`. To tell the cases apart, look at the voltage sensor whose `hw.parent` is the supply: 0 V means that the feed is gone, and a normal voltage that the supply is at fault. A supply that is `degraded` with a normal voltage has a bad fan.

A type without the state `predicted_failure`, such as a fan, shows `degraded` instead.

Turn the [failures](../environment.md#failures) on to see this. At least one of them then hits the machine of this generator: one of its components, a power feed of its rack, or something that makes it go silent. The log says what failed, and when. The [change events](../environment.md#change-events) reboot machines, which shows here as described next.

## When the machine is down

A machine with a [management controller](../environment.md#hardware), such as a server, keeps reporting while its operating system reboots or has crashed. Its load, and with it its power draw, is then at the lowest. It goes silent when all power is gone, or when the machine is cut off from the network. A node of an object store goes silent on its own when its power is gone. The controller has the same way to the network as the machine. Every other device goes silent as soon as it stops.

`hw.host.energy` is the exact sum of `hw.host.power` over time. Its start time tells when the counting began:

| What happens | `hw.host.energy` and `hw.errors` |
|--------------|----------------------------------|
| The operating system of a machine with a controller reboots | They go on. |
| The machine is cut off from the network | A gap. Afterwards they include the time in between. |
| All power is lost | They begin again at 0, with the return of the power as their start time. |
| A device without a controller restarts | They begin again at 0, with the restart as their start time. |

Before that, a machine with a controller was last without power at some time in the first half of 2025, so its counters are large from the start. A device without a controller boots when Blitz is launched, and its counters begin at 0 then.

## The load

Power, temperatures and fan speeds follow the load of the machine, which goes up and down over the day and within minutes. It depends on the machine and the time only.

[`hostmetrics`](hostmetrics.md) uses the same load when a `hardware` generator in the same Blitz process describes the same machine, so high CPU utilization and high power draw fall together:

- Without its `process` scraper, `system.cpu.utilization` is that load.
- With it, the processes have a load of their own, from the generators on the machine. It rises and falls with that of the machine, but its level is another one.

The two are independent when they run in different instances of a [coordinated simulation](../coordination.md).

## Assumptions

No vendor publishes the values behind these readings. They are chosen to be plausible beside each other:

- The load is between 10% and 70% of the capacity, and higher while the machine is under strain. Power goes in a straight line from the lowest to the highest draw of the model. The losses in the supplies are left out.
- The inlet is at 18 to 25 degrees Celsius. The chassis is 6 warmer at no load and 14 at full load, and a processor 15 and 40, but never above 100.
- Fans turn at 35% of their highest speed at no load and 70% at full load. When some are lost, the others make up for them as far as they can, and the difference to the inlet still grows by 0.6 times the share that is lost. Without any fan it doubles.
- A worn fan turns at 60% of the speed that it should have, and a worn battery holds half of its charge.
- The input voltage is within 1.03% of 230 V.
- A component that is about to fail has one error a minute.
- The temperature sensors of the chassis and the processors have no published limits, so their status stays `ok` when they get warmer. That of the inlet has the limits of the vendor.

## Configuration

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|----------------------|---------|-------------|
| `generator.type` | `--generator-type` | `BLITZ_GENERATOR_TYPE` | `nop` | Generator type. Set to `hardware` to use this generator. |
| `generator.hardware.rate` | `--generator-hardware-rate` | `BLITZ_GENERATOR_HARDWARE_RATE` | `1s` | Scrape interval. A real monitoring system asks every 30 to 60 seconds. |
| `generator.hardware.kind` | `--generator-hardware-kind` | `BLITZ_GENERATOR_HARDWARE_KIND` | `system` | Kind of machine, see [above](#which-machine). |

There is no `workers` setting, since a machine has one set of readings. There is no `seed` either. The components come from the seeds of the environment, and the readings from the machine and the time, so the same environment has the same readings at the same moment in every instance.

One scrape is one batch and takes one `generator.count` permit. The number of points depends on the components:

| Kind | Points in a scrape |
|------|--------------------|
| `edge_gateway` | 18 |
| `system` | up to about 160 |
| `backup_appliance` | up to about 100 |
| `mainframe` | up to about 100 |
| `network_system` | up to about 330 |
| `hci_node` | up to about 350 |
| `object_store` | 1440, since it reports all 12 of its nodes |
| `storage_system` | up to about 1800, since an array can have 288 drives |

**Outputs.** The `otlp-grpc` output does not send the resource of metrics yet, so the machines of several entries cannot be told apart there. The `stdout` output has it, and the Prometheus outputs label every series with its host.

## Example Configuration

```yaml
generator:
  type: hardware
  hardware:
    rate: 30s
    kind: network_system
output:
  type: stdout
```

## Example CLI Usage

```bash
blitz --generator-type hardware --output-type stdout --generator-hardware-rate 10s
```

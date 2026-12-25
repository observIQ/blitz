# Blitz Architecture

This document provides a comprehensive overview of the blitz application architecture, covering the main components, their responsibilities, and how they interact to create a robust telemetry generation and forwarding system.

## Overview

Blitz is a high-performance telemetry generation and forwarding application designed to simulate realistic telemetry traffic for testing and benchmarking purposes. The application follows a modular architecture with clear separation of concerns, making it extensible and maintainable.

## Architecture Diagram

```
┌─────────────────┐    ┌─────────────────┐    ┌─────────────────┐
│   main.go       │    │   Service       │    │   Generator     │
│                 │    │                 │    │                 │
│ • Lifecycle     │───▶│ • Orchestration │───▶│ • Data Creation │
│ • Configuration │    │ • Start/Stop    │    │ • Worker Mgmt   │
│ • Signal Handle │    │ • Error Handle  │    │ • Rate Control  │
└─────────────────┘    └─────────────────┘    └─────────────────┘
         │                       │                       │
         │                       │                       ▼
         │                       │              ┌─────────────────┐
         │                       │              │   Output        │
         │                       │              │                 │
         │                       └─────────────▶│ • Destinations  │
         │                                      │ • Worker Mgmt   │
         │                                      │ • Connection    │
         │                                      │ • Retry Logic   │
         │                                      └─────────────────┘
         │
         ▼
┌─────────────────┐
│   Config        │
│                 │
│ • Validation    │
│ • Overrides     │
│ • File/Env/Flag │
└─────────────────┘
```

## Core Components

### 1. main.go - Application Lifecycle Management

**Location:** `cmd/blitz/main.go`

The main.go file serves as the application entry point and manages the entire application lifecycle. It handles:

#### Key Responsibilities:
- **Configuration Management**: Parses command-line flags, environment variables, and configuration files
- **Component Initialization**: Creates and configures logger, generator, and output components
- **Signal Handling**: Manages graceful shutdown on SIGINT/SIGTERM signals
- **Error Handling**: Provides comprehensive error handling with proper exit codes
- **Lifecycle Orchestration**: Coordinates startup and shutdown of all components

#### Lifecycle Flow:
1. **Parse Configuration**: Process flags, environment variables, and config files
2. **Validate Configuration**: Ensure all required settings are valid
3. **Initialize Logger**: Set up structured logging with appropriate levels
4. **Create Signal Context**: Set up graceful shutdown handling
5. **Initialize Components**: Create generator and output instances
6. **Start Service**: Begin telemetry generation and forwarding
7. **Wait for the End**: Block until a shutdown signal, or until a finite run has reached its count
8. **Graceful Shutdown**: Stop all components cleanly

#### Configuration Priority:
1. Command-line flags (highest priority)
2. Environment variables
3. Configuration file (when `--config` specified)
4. Default values (lowest priority)

### 2. internal/config Package - Configuration Management

**Location:** `internal/config/`

The config package provides a comprehensive configuration system with validation, overrides, and multiple input sources.

#### Key Components:

##### Config Structure (`config.go`)
```go
type Config struct {
    Logging      Logging           `yaml:"logging,omitempty"`
    Generator    Generator         `yaml:"generator,omitempty"`
    Generators   []Generator       `yaml:"generators,omitempty"`
    Output       Output            `yaml:"output,omitempty"`
    Outputs      []Output          `yaml:"outputs,omitempty"`
    Metrics      Metrics           `yaml:"metrics,omitempty"`
    Environment  EnvironmentConfig `yaml:"environment,omitempty"`
    Telemetry    Telemetry         `yaml:"telemetry,omitempty"`
    Coordination Coordination      `yaml:"coordination,omitempty"`
    Control      Control           `yaml:"control,omitempty"`
    Plugins      []Plugin          `yaml:"plugins,omitempty"`
    OnFinish     string            `yaml:"onFinish,omitempty"`
}
```

##### Override System (`override.go`)
- **Override Structure**: Defines configuration overrides with field mapping, flags, and environment variables
- **Flag Generation**: Automatically creates command-line flags from configuration fields
- **Environment Mapping**: Maps configuration fields to environment variables with `BLITZ_` prefix
- **Validation**: Ensures configuration values meet requirements

##### Configuration Types:
- **Logging**: Output destination and log level configuration
- **Generator / Generators**: One generator, or a list of them, each with its type-specific configuration
- **Output / Outputs**: One output, or a list that fans every record out to each of them
- **Metrics**: The port for blitz's own Prometheus metrics endpoint
- **Environment**: The simulated deployment's identities and seeds (see [environment.md](environment.md))
- **Telemetry**: OTLP export of blitz's own spans and logs
- **Control**: The controller that changes the load while Blitz runs (see [control.md](control.md))
- **Coordination**: The link to other instances in one simulation (see [coordination.md](coordination.md))
- **Plugins**: The programs that add to Blitz (see [plugins.md](plugins.md))
- **OnFinish**: What a finite run does when its count is reached

#### Features:
- **Multi-source Configuration**: Supports YAML files, environment variables, and command-line flags
- **Validation**: Comprehensive validation with detailed error messages
- **Type Safety**: Strong typing with proper validation constraints
- **Extensibility**: Easy to add new configuration options

### 3. internal/service Package - Service Orchestration

**Location:** `internal/service/service.go`

The service package provides high-level orchestration of the generator and output components.

#### Service Structure:
```go
type Service struct {
    Output output.Output

    runtime *runtime.Runtime
}
```

`New` takes the generators as `embed.ProducerModule`s. The `Runtime` in
`internal/runtime` starts them, and stops them in reverse order.

#### Key Responsibilities:
- **Component Coordination**: Manages the interaction between generator and output
- **Lifecycle Management**: Handles start and stop operations for all components
- **Error Propagation**: Ensures errors from components are properly handled
- **Graceful Shutdown**: Coordinates shutdown with timeout handling

#### Lifecycle Methods:
- **Start()**: Initiates the generators, which begin producing telemetry
- **Stop()**: Stops both generator and output with 30-second timeout

### 4. generator Package - Telemetry Data Generation

**Location:** `generator/`

The generator package creates realistic telemetry data with configurable patterns and rates.

#### Generator Lifecycle:
A generator is an `embed.Module`:
```go
type Module interface {
    Name() string
    Start(ctx context.Context) error
    Stop(ctx context.Context) error
}
```

A generator takes its consumer (`embed.LogConsumer`, `MetricConsumer`, or
`TraceConsumer`) at construction and writes records to it. The CLI hands it a
single output through the `output.WriterAsLogConsumer` family of adapters,
and a fan-out as the `output.MultiOutput` itself, which takes whole batches.
A flow output is itself the `embed.FlowConsumer` a flow generator takes.

The README lists every generator. The two below illustrate the pattern.

#### NOP Generator Implementation (`nop.go`):

##### Key Features:
- **No Operation**: Performs no work and generates no data
- **Testing Utility**: Useful for testing application infrastructure without generating actual telemetry
- **Minimal Resource Usage**: Consumes minimal CPU and memory resources
- **No Configuration**: Requires no additional configuration options

##### Use Cases:
- **Infrastructure Testing**: Test the application startup and shutdown without generating data
- **Development**: Quick testing of configuration changes without data generation
- **CI/CD**: Automated testing without external dependencies

#### JSON Generator Implementation (`json.go`):

##### Key Features:
- **Realistic Log Data**: Generates JSON logs with realistic fields (timestamp, level, environment, location, message)
- **Configurable Workers**: Supports multiple worker goroutines for parallel generation
- **Rate Control**: Configurable generation rate with exponential backoff
- **Rich Content**: 100+ unique log messages of ~500 bytes each
- **Randomization**: Random selection of log levels, environments, and locations

##### Worker Management:
- **Concurrent Workers**: Multiple goroutines generate logs simultaneously
- **Exponential Backoff**: Automatic retry with increasing delays on failures
- **Graceful Shutdown**: Clean worker termination with context cancellation
- **Error Handling**: Comprehensive error logging and recovery

##### Log Structure:
```json
{
    "component": "database",
    "correlation_id": "cd288d66-1294-7958-03de-d3332198e5cb",
    "duration_ms": 6995,
    "environment": "staging",
    "host": "fenrir-proxy-15",
    "level": "DEBUG",
    "location": "us-west1",
    "message": "File upload completed successfully, file_id=file_789012, ...",
    "region": "ap-southeast-1",
    "request_id": "cb1cda65-5edc-fc84-af45-6c5318345dcd",
    "service": "event-bus",
    "span_id": "49699436095629a9",
    "timestamp": "2026-10-21T08:45:48.140307905-04:00",
    "trace_id": "5112eb80e461aa8b1c2cefcc636e7eb5",
    "version": "1.1.0"
}
```

### 5. output Package - Data Forwarding

**Location:** `output/`

The output package handles forwarding generated telemetry to external destinations.

#### Output Interfaces:
```go
// Writer is the base every output implements.
type Writer interface {
    Stop(ctx context.Context) error
    SupportedTelemetry() []telemetry.Type
}

// One extension per signal the output accepts.
type LogWriter interface {
    Writer
    WriteLog(ctx context.Context, data LogRecord) error
}
type MetricWriter interface {
    Writer
    WriteMetric(ctx context.Context, data MetricRecord) error
}
type TraceWriter interface {
    Writer
    WriteTrace(ctx context.Context, data TraceRecord) error
}

type Output = Writer
```

An output implements only the writers for the signals it accepts. This
replaced the single `Output` interface: its `Write` method is now
`LogWriter.WriteLog`, and `Output` is an alias of the lifecycle-only `Writer`.
Code that implemented or called `output.Output` moves to `LogWriter`. Flows
have no writer extension: a flow output implements `embed.FlowConsumer`
(`ConsumeFlows`).

The README lists every output. The three below illustrate the pattern.

#### NOP Output Implementation (`nop.go`):

##### Key Features:
- **No Operation**: Performs no work and discards all data
- **Testing Utility**: Useful for testing application infrastructure without sending data to external destinations
- **Minimal Resource Usage**: Consumes minimal CPU and memory resources
- **No Configuration**: Requires no additional configuration options

##### Use Cases:
- **Infrastructure Testing**: Test the application startup and shutdown without external dependencies
- **Development**: Quick testing of configuration changes without network requirements
- **CI/CD**: Automated testing without external service dependencies

#### TCP Implementation (`tcp.go`):

##### Key Features:
- **Persistent Connections**: Maintains TCP connections for efficient data transfer
- **Worker Management**: Multiple worker goroutines handle concurrent connections
- **Automatic Reconnection**: Failed connections are automatically re-established
- **Timeout Handling**: Configurable timeouts for connection and write operations
- **Data Formatting**: Appends newlines to telemetry data for proper line separation

##### Connection Management:
- **Connection Pool**: Each worker maintains its own TCP connection
- **Error Recovery**: Failed connections trigger worker restart with backoff
- **Graceful Shutdown**: Clean connection closure on shutdown

#### UDP Implementation (`udp.go`):

##### Key Features:
- **Connectionless Protocol**: Uses UDP for high-throughput, low-latency forwarding
- **Worker Management**: Multiple worker goroutines for parallel data transmission
- **Automatic Reconnection**: Failed connections are automatically re-established
- **Timeout Handling**: Configurable write timeouts
- **No Data Formatting**: Raw data transmission without modification

#### Worker Management Integration:

Both TCP and UDP implementations use the `internal/workermanager` package for robust worker management:

- **Automatic Restart**: Failed workers are automatically restarted
- **Exponential Backoff**: Increasing delays between restart attempts
- **Context Awareness**: Workers respect shutdown signals
- **Resource Management**: Proper cleanup and resource tracking

### 6. internal/workermanager Package - Worker Management

**Location:** `internal/workermanager/workermanager.go`

The workermanager package provides a robust worker management system for handling potentially failing operations.

#### Key Features:
- **Automatic Restart**: Failed workers are automatically restarted with exponential backoff
- **Graceful Shutdown**: Context-aware shutdown with proper cleanup
- **Resource Tracking**: Thread-safe worker count tracking
- **Comprehensive Logging**: Detailed logging of failures and retry attempts
- **Configurable Policies**: Customizable retry policies with sane defaults

#### Worker Lifecycle:
1. **Start**: Worker begins execution
2. **Failure Detection**: Worker exits on failure
3. **Backoff Calculation**: Exponential backoff delay calculated
4. **Retry**: Worker restarted after delay
5. **Shutdown**: Clean termination on context cancellation

### 7. internal/plugins Package - Plugin Loading

**Location:** `internal/plugins/`

Loads the [plugins](plugins.md) that the configuration lists. It finds their programs,
refuses those that another user could have put there, agrees on an interface version,
and gives each plugin its seed and settings. It also decides which plugin contributes
to which part of the simulated environment, and refuses plugins that conflict. Its
`Contributor` asks the plugins for their parts while `datagen.GenerateEnvironment` builds
the environment, and `datagen` checks what they answer.
`internal/pluginhost` runs the processes.
`cmd/blitz` launches plugins before it builds the environment, starts them right
before the generators, and stops them after the outputs.

### 8. internal/routing Package - Records from Plugins

**Location:** `internal/routing/`

The routing package takes records from [plugins](plugin-interface.md) to the
outputs, and all telemetry to output plugins. The built-in generators hand their
telemetry to the built-in outputs directly. Only when a plugin takes a signal is it
turned into records as well.

- **Router**: Hands a record to every `Consumer` of its type URL, without decoding
  or copying it. There is no queue, so a slow consumer slows the plugin down
- **Producers**: An `embed.ProducerModule` that asks each plugin for records, tick
  by tick, and takes a count permit for each record
- **Native consumer**: Turns OTLP and flow records into the types of the `embed`
  package, for the outputs. The conversion, in both directions, is in
  `internal/recordwire`. A new field in one of those types also goes there, and a
  test fails until it does
- **Outputs**: The plugins that deliver records. Each is a `Consumer` with a queue
  of 100 batches and one goroutine behind it. `With` puts them next to the native
  consumers of a generator
- **Translators**: The plugins that translate. `plan` picks one for each type that is
  made and not taken, before anything runs. Each has the queue of an output, and
  routes its results to the outputs. `count.NewPermit` ties the results to the permits
  of the records they were made from
- **The end of a count**: `count.Sources` in `generator/count` decides when nothing can
  reach a count anymore. A run has one count, or one for each `generators:` entry that
  sets it (`cmd/blitz/counts.go`), and each count has its own sources. A generator is a
  source while its machine can come back and no plugin that takes or translates its
  signal has failed for good. `Producers.JoinCount` adds the plugins to the count of
  the run

### 9. internal/push Package - Protocols in which Blitz is the Server

**Location:** `internal/push/`

[Push Core](push.md) is the engine for protocols whose clients connect to Blitz and get
telemetry pushed, such as Server-Sent Events.

- **Registry**: Knows the connections, and is read without a lock
- **Hub**: Hands each record to the connections that its `Selector` picks. It runs on the
  goroutine of the generator and has none of its own
- **Policy**: What happens when a client is slow. It is that of the real system, and a
  setting only where the real system has one
- **Adapter**: The contract for a wire protocol. `output/sse` is one, and `bridge` makes
  one out of a plugin. `pushtest.Contract` tests both

## Data Flow

### 1. Configuration Loading
```
Command Line → Environment Variables → Config File → Defaults
```

### 2. Component Initialization
```
main.go → Service → Generator + Output → WorkerManager
```

### 3. Telemetry Generation and Forwarding
```
Generator Workers → Telemetry Creation → Output Channel → Output Workers → Network
```

### 4. Error Handling and Recovery
```
Worker Failure → Exponential Backoff → Worker Restart → Continued Operation
```

## Machine State

A simulated machine does not stay the same for a whole run. It can go down, slow
down, fail more often, or come back with a new version. Every generator learns
this through one shared hook, in `internal/condition`.

- An `Effect` says what holds for a machine, or for one program on it, from one
  time to another: absent, a rate factor, a share of failures, a latency factor
  and changed resource attributes. Effects that overlap combine. Absent wins, the
  factors multiply, the higher share of failures wins, and so does the later
  attribute.
- `dispatch.EffectsOf` derives the effects from the
  [change events](environment.md#change-events) and the
  [failures](environment.md#failures) of the simulated environment, and from what
  fails in turn. The
  CLI and `config.LoadModules` both build their hooks from it with
  `dispatch.ConditionsOf`, and `ForEmbedAt` gives each generator the hook of the
  machine it describes. A generator that speaks for one application, such as
  `nginx`, also follows that application. `json`, `traces` and `fix` speak for a
  program of the user's own, so they follow the runtime it runs in.
- A `Hook` returns the `State` for the present time. It depends only on the
  effects and the clock, so instances that share an environment agree. Reading it
  takes no lock. `Hook.Program` gives the state of any other program on the
  machine.

An absent target does not run, so it starts again when it is back. For a machine
that is a reboot. Set `Isolated` as well for one that runs on but is cut off from
the network. `State.Stopped` tells the two apart, and `State.StartedAt` is the last
start.

An effect can also be about the hardware of a machine, for the
[hardware](generator/hardware.md) generator:

- `PowerLost` stops the machine like `Absent`, and its management controller too.
- `Component` and `Health` say that one component is degraded, about to fail or
  failed. `Feed` says that a power feed gives no power. Neither stops the machine
  by itself. `datagen.Hardware.Runs` tells whether it can go on without what has
  failed, and `Powered` whether any power is left. When one is false, add `Absent`
  or `PowerLost`.
- The worst health of a component wins. `State.Components` and `State.Feeds` have
  the result, and `Hook.History` what held before.

`Hook.At` gives the state at any time, past or future. The
[traffic](traffic.md) between the machines uses it, in `internal/traffic`.

Without effects there are no hooks. Every generator then behaves as if this did
not exist, at the cost of a nil check.

Most of it works without the generators' help:

| Part of the state   | Applied by                                                        |
|---------------------|-------------------------------------------------------------------|
| absent, rate        | `pacing.Backoff` and `pacing.Ticker`, which time every generator  |
| resource attributes | `resource.StaticResources`, which every generator takes them from |
| failures, latency   | the generator, since only it knows what its failures look like    |
| components, feeds   | `hardware`                                                        |

| Generator                                                  | A failure is                | Latency shows in               |
|------------------------------------------------------------|-----------------------------|--------------------------------|
| `json`                                                     | level `ERROR`               | `duration_ms` (type `default`) |
| `nginx`                                                    | a 5xx status                | the request time               |
| `apache-common`, `apache-combined`                         | a 5xx status                | -                              |
| `apache-error`                                             | level `error`               | -                              |
| `postgres`                                                 | severity `ERROR` or `FATAL` | -                              |
| `kubernetes`                                               | an application's error log  | -                              |
| `traces`                                                   | a 500 on the root span      | the span durations             |
| `hostmetrics`                                              | -                           | load averages, CPU utilization |
| `hardware`                                                 | -                           | power, temperatures, fan speed |
| `filegen`, `fix`, `flow`, `f5`, `okta`, `palo-alto`, `wel` | -                           | -                              |

`nop` and the deprecated `winevt` describe no machine, so nothing happens to them.

With its `process` scraper, `hostmetrics` follows every program on the machine, not
only the machine:

| What happens                | What the metrics show                                                                  |
|-----------------------------|----------------------------------------------------------------------------------------|
| the machine reboots         | uptime, `system.cpu.time` and all process counters start from zero, with new PIDs and start times |
| the machine is cut off      | a gap. The counters go on, and include what each program did in between                |
| a program hangs             | its processes stay, but their counters stand still                                     |
| a program restarts          | new PIDs and start times for that program only                                         |
| a program is down           | its processes are gone                                                                 |
| the machine has a latency   | every process takes more processor time, and `system.cpu.utilization` is their sum     |
| a program has a latency     | it gets less done, and holds more file descriptors                                     |
| a program has a rate        | its workers have as much more or less to do                                            |

Every simulated machine boots when Blitz is launched, or when a host calls
`LoadModules`. For [instances that share an environment](coordination.md#the-shared-environment),
that is when the one that built it was launched. Uptimes count from there, and from
zero again after a reboot. No process, session or flow is older than the machine it is
on. So after a reboot, `wel` ends no session or process from before it, and `f5` writes
nothing more about the sessions and DNS queries that were open.

This is about what runs on the machine. Other things outlive it:

- What is stored: the sequence numbers of a `fix` session, those of the logs of
  `palo-alto`, and the date of an ASM policy in `f5`.
- What is somewhere else: the sessions in the logs of `okta`, a cloud service.

The time that a line gives for a single request or query is drawn without a look at the
uptime. So in the first seconds after a boot it can be longer than that. With
[traffic](traffic.md), a line of `nginx` about a request from another machine has the
time of that connection, which began after the boot.

Without that scraper `hostmetrics` has no uptime. Only the `network` scraper with
[traffic](traffic.md#host-counters-are-more-than-the-flows) then has counters that last
from one scrape to the next, and they start from zero at a reboot. Everything else shows
a reboot as a gap only.

What a state changes in the resource of a record, such as `service.version`, shows only
in the [outputs that use the resource](embed.md#resource-attributes).

How a wait and an outage meet:

- The interval between two records passes at the machine's rate and stands still
  while the machine is down. So a slowdown counts from its first moment, and an
  outage that is shorter than the interval still delays the next record by its
  length. A `filegen` replay pauses the same way and then goes on with the next
  line. It never changes a line.
- A scrape interval belongs to the collector, so `hostmetrics` stops with its
  machine but keeps its interval when the rate changes.
- `hardware` speaks for the management controller of a machine that has one. That
  one goes on while the machine is stopped, until the power or the network is gone
  (`condition.Source.OutOfBand`).
- `f5` speaks for up to three hosts. When one is down, the others go on at their
  own rate.
- A worker takes no permit from a count while its machine is down. See
  [Finite Generation](finite-generation.md#when-the-count-is-out-of-reach).

A trace crosses machines. When the program's own machine is down, there is no
trace, and the spans of a request that was under way are lost. When the database
that the program uses in the environment is down, and no standby has taken over,
the call to it fails and so does the request. When the cache is down, only the call
to it fails, because the program can do without. When one of them is slow or
failing, its calls are too. The downstream HTTP services are not part of the environment, so
their calls stay healthy.

## Concurrency Model

### Worker Architecture:
- **Generator Workers**: Multiple goroutines generate telemetry concurrently
- **Output Workers**: Multiple goroutines handle network I/O concurrently
- **Channel Communication**: Buffered channels coordinate between components
- **Context Propagation**: Context cancellation propagates through all workers

### Synchronization:
- **WaitGroups**: Ensure proper worker cleanup
- **Mutexes**: Protect shared state in worker managers
- **Channels**: Coordinate data flow and shutdown signals
- **Context**: Provide cancellation and timeout handling

## Error Handling Strategy

### Configuration Errors:
- **Validation Failures**: Detailed error messages with specific field information
- **File Read Errors**: Clear error messages for missing or invalid config files
- **Early Exit**: Application exits with appropriate error codes

### Runtime Errors:
- **Worker Failures**: Automatic restart with exponential backoff
- **Network Errors**: Connection retry with increasing delays
- **Resource Exhaustion**: Graceful degradation and error reporting

### Shutdown Errors:
- **Timeout Handling**: 30-second timeout for graceful shutdown
- **Resource Cleanup**: Proper cleanup of connections and goroutines
- **Error Propagation**: Shutdown errors are logged and reported

## Performance Characteristics

### Scalability:
- **Horizontal Scaling**: Multiple workers for both generation and output
- **Configurable Concurrency**: Adjustable worker counts for different loads
- **Efficient I/O**: Buffered channels and persistent connections

### Reliability:
- **Automatic Recovery**: Failed operations are automatically retried
- **Graceful Degradation**: Partial failures don't stop the entire system
- **Resource Management**: Proper cleanup prevents resource leaks

### Observability:
- **Structured Logging**: Comprehensive logging with contextual information
- **Metrics**: Worker counts, failure rates, and performance indicators
- **Error Tracking**: Detailed error logging for troubleshooting

## Extension Points

### Without Changing Blitz:
A [plugin](plugins.md) can add telemetry, destinations and parts of the simulated environment. It is a program of its own, in any language with gRPC. See [Writing Plugins](PLUGIN_AUTHORING.md). The steps below are for what becomes part of Blitz itself.

### Adding New Generators:
1. Implement `embed.ProducerModule` and yield records to the consumer for its signal
2. Honor `generator.count`: add a `SetCountTracker(*count.Tracker)` method (the CLI finds it by interface assertion and hands over the tracker of the run or of the entry), take a permit with the tracker's `Acquire` before each record, pass it to the consumer with `count.WithPermit(ctx, permit)`, then `Commit` it once the write returns or `Release` it when the write fails (see `generator/count`)
3. Follow the state of the machine: put `Under(hook)` on the static resource, time the worker with `pacing.NewWriteBackoff` or `pacing.NewTicker`, and call `Hold` after each tick, before `Acquire`. If the records can fail or have a duration, use `State.Fails` and `State.Stretch` (see [Machine State](#machine-state))
4. Add configuration types and overrides to the config package
5. Construct it in `dispatch.ForEmbedAt` (`internal/dispatch/embed.go`, wrapped by `ForEmbed`), which the CLI and embedded hosts share
6. Add validation rules and tests, a `docs/generator/<name>.md` page, a README entry, and a docker-compose service

### Adding New Outputs:
1. Implement `output.Writer` plus the writer for each signal it accepts
2. If the output sends a record after its write call returns, take `count.Hold(ctx)` in the write call and settle it with the send's result, so a finite run counts only delivered records (see [Finite Generation](finite-generation.md#delivery))
3. Add configuration types and overrides to the config package
4. Construct it in the CLI's output builder (`cmd/blitz/main.go`)
5. Add validation rules and tests, a `docs/output/<name>.md` page, and a README entry

For a protocol in which clients connect to Blitz, write an adapter for [Push Core](push.md#add-an-adapter-in-go) instead of an output with its own connections.

### Configuration Extensions:
1. Add new fields to configuration structures
2. Create override definitions for flags and environment variables
3. Add validation rules
4. Update documentation

This architecture provides a solid foundation for a high-performance, reliable telemetry generation and forwarding system that can be easily extended and maintained.

# Roadmap

> **This roadmap is fluid. Everything here is subject to change, and nothing here carries an
> expected timeline or delivery date.** It is direction, not a schedule or a commitment. Rounds get
> reordered, rescoped, split, merged, and dropped as we learn.

Blitz aims to be the last, best, most magnificent telemetry generation/simulation tool anyone will
ever need. That means any signal, any protocol that carries telemetry, and any system that produces
or transports it. It ships to whatever consumes that telemetry, so OpenTelemetry is one important
consumer among many rather than the defining purpose.

## How to read this

Work is organized into numbered rounds. **The numbers are our chosen work order, not a strict
dependency graph.** Some rounds do unlock others. Round 6 is the foundation for the streaming
protocols, the MQTT broker, and the message brokers, and Round 9 for the API simulators. The rest
are sequenced because we chose to finish the core before adding breadth.

Blitz is growing from a *generator* that emits telemetry into a *simulator* that stands in for the
systems telemetry comes from. A simulator here is a thin, faithful facade over shared synthetic
state. A real tool can talk to it and get consistent answers.

## Shipped

### Round 1: Foundation

What everything else builds on: finite generation, declaratively-defined metrics, shared synthetic
data generation, the embedded data library, and a normalized per-record metadata contract. This
round also added the embed seam and public embed API, so blitz can be consumed as a library.

### Round 2: Bugfixes, tech debt, and standards

The maintenance and conformance round. It landed the fixes and tech-debt work that surfaced during
Round 1's review cycles, and brought the existing components up to one consistent standard.

### Round 3: Additional data types and sources

NetFlow, sFlow, and IPFIX flow records. An F5 multi-product log generator spanning BIG-IP ASM,
AFM, APM, DNS, audit, and iRules, NGINX Plus, NGINX App Protect, and the F5OS platform. A
Prometheus output offering both a scrape endpoint and a remote-write client. Fan-out of one stream
to multiple outputs at once. Full-width, spec-accurate PAN-OS logs, and more OS families in the
synthetic environment.

### Round 3.5: Documentation refresh and deterministic file replay

Every doc brought in line with the current generators, outputs, and flags, with a check that
catches the README drifting again. A replay mode for the file generator that emits each line of a
file once, in order, and then stops, plus a seed for its random mode. A finite run now counts only
the records the destination received.

### Round 4: Simulating distributed environments

Blitz went from single-process generation to a coordinated simulation of a whole system of systems.
The environment model now describes how machines relate, where they are, what hardware they have,
and how they change and fail. A failure spreads to whatever depends on the machine or program that
has it, and the generators show it. Several blitz instances share one simulated environment over
NATS and divide its machines between them. Failures and changes cross from one instance to another,
and both ends of a connection between two machines tell of the same traffic.

### Round 5: Plugin and extensibility SDK

Blitz became extensible. A [plugin](docs/plugins.md) can make telemetry, deliver it, translate it,
run a server of its own, or change the simulated environment. Plugins run as separate processes
over a local gRPC connection, next to the native generators and outputs, and in simulations of
several instances too. Anyone can [write one](docs/PLUGIN_AUTHORING.md) in any language, with SDKs
for Go, Python, and Lua.

### Round 6: Push Core

Blitz can be the server that clients connect to and that pushes telemetry to them. One
[engine](docs/push.md) does the fan-out for every such protocol and treats a slow client as the
real system would, and a small adapter speaks the protocol. The first one is the
[`sse`](docs/output/sse.md) output for Server-Sent Events. Every streaming, broker, and push-based
protocol that follows builds on this.

## Up next

### Round 7: ModBus, MQTT, and Sparkplug B

ModBus and MQTT, each shipping as both a data generator and a real protocol server. A ModBus TCP
slave answers register reads from any master, and an MQTT broker serves any MQTT client. Sparkplug B
rides on the MQTT path. A YAML device-profile library covers smart manufacturing, smart grid, and
building automation.

## Planned

### Round 8: Vertical industrial protocols

OPC-UA, BACnet, DLMS/COSEM, IEC 61850, PROFINET, and S7comm, each as both a data generator and a
real protocol server. The device profiles from Round 7 drive them.

### Round 9: API scaffold and REST adapter

The generic, plugin-aware API simulator scaffold plus its first protocol adapter. It shares an HTTP
server, auth, and TLS substrate across every request/response protocol. REST proves the scaffold
before we fan out.

### Round 10: REST SaaS simulators

Stand-ins for SaaS vendor management and control-plane APIs: MongoDB Atlas, Meraki, SentinelOne, and
Akamai. Pipelines and any other consuming tool can be tested against synthetic vendor endpoints
backed by consistent state.

### Round 11: Streaming API simulators

The persistent-connection APIs, built as adapters on Push Core. Covers Server-Sent Events, the
WebSocket family, gRPC streaming, and GraphQL subscriptions.

### Round 12: REST HPE storage suite

HPE storage-array control-plane simulators, built as one coherent vendor-family cluster. An
array's management API can be exercised end to end, not stubbed per endpoint.

### Round 13: Non-REST HTTP API simulators

The remaining HTTP request/response protocols: SOAP, XML-over-HTTP, GraphQL queries and mutations,
JSON-RPC, and XML-RPC. These share the Round 9 transport substrate and differ mainly in dispatch and
encoding.

### Round 14: Message bus simulation

Target the transport layer, not the systems producing telemetry. Kafka, RabbitMQ, NATS, Google Cloud
Pub/Sub, and ActiveMQ each run as a real broker any client can connect to. A blitz generator routes
into the broker. An external consumer reads from it over the real wire protocol, with no idea blitz
is on the other end.

### Round 15: Networking device simulation

Network-fabric devices (switches, routers, firewalls, load balancers) as connectable endpoints. Each
is reachable over the device's real management surfaces, such as SNMP, NETCONF, and gNMI, and backed
by consistent state.

### Round 16: Cloud simulation

Cloud as a first-class entity in the synthetic data model. A simulated host's cloud placement and
image provenance become provider-correct instead of approximated.

### Round 17: User-configurable deployment tiers

Replace the current fixed deployment tiers with a user-configurable tier model, so the environments
blitz simulates match the ones you actually run.

### Round 18: Bugfixes, tech debt, and standards

The successor to Round 2, collecting the fixes, tech debt, and standards work found since.

## Contributing to the roadmap

Requests and ideas are welcome. Open an [issue](https://github.com/observiq/blitz/issues) to propose
a generator, an output, a protocol, or a system worth simulating. The scope test is broad: if it
produces, transports, or consumes telemetry, it is a candidate.

# Traffic Between Machines

With `environment.traffic.enabled: true`, the machines of the
[simulated environment](environment.md) talk to each other, and the generators show
it. A connection from an application server to its database is then in the
network counters of both hosts, in the log of the database, in a span of the
application and in the flow records of every network device on the way. All of
them name the same machines, addresses and ports, as far as they show them, and what
the counters and flows say of its time and bytes is the same. A log line or a span has
the time at which it is written (see [How much](#how-much)). All this also holds when
the generators run in [several Blitz instances](coordination.md).

```yaml
environment:
  seed_config: {shared: 25648}  # with most others, no other machine uses this database
  traffic: {enabled: true}
generators:
  - type: nginx
    nginx: {workers: 2, rate: 200ms}
  - type: postgres
    machine: db
    postgres: {workers: 1, rate: 200ms}
  - type: hostmetrics
    machine: db                  # the counters of the database's host
    hostmetrics: {rate: 10s, scrapers: [network]}
  - type: flow
    flow: {workers: 4, rate: 10ms}
outputs:
  - type: stdout
  - type: flow
    flow: {host: 127.0.0.1, port: 2055, protocol: ipfix}
```

The first PostgreSQL lines are `connection received: host=… port=…`, one for each
connection of an application on another machine. Within about a minute, the flow
records have the same addresses and ports. The host of the database counts these
connections in `system.network.connections` and their bytes in `system.network.io`.
The clients in the nginx log are machines of the environment too. Which hosts these are
depends on the seed and the version of Blitz.

Traffic is off by default. Without it, every generator makes up its own addresses,
and seeded output is the same as before.

## What each generator shows

| Generator | With traffic |
|-----------|--------------|
| `flow` | The connections that go through its device: one record for each direction, with the interfaces to the neighbors on the way. |
| `nginx`, `apache-common`, `apache-combined` | The client address and the response size of the requests to the server, and how long they took in `nginx`. The user agent fits the operating system of the client. |
| `postgres` | The client address, and for each connection one user, database, application and process. A line when a client connects and one when it leaves, with its port. Only what a session can write and then go on, so no failed logins and nothing from the server's own processes. |
| `hostmetrics` | The `network` scraper counts what the host sent and received, for its own interface. It adds `system.network.connections` by state. The `process` scraper does not follow the connections: it lists five backends of a PostgreSQL server for each client, with made-up ports. |
| `traces` | The client of the root span and the port that it asked, and the server, address and port of the database and cache calls. |

The other generators do not change. Traffic changes what records say, not how many
there are, so `generator.count` works as before.

A generator needs something to show. A web server that no machine talks to keeps its
made-up clients, and a `traces` program without a database keeps its made-up calls. A
`postgres` database that no other machine uses has no connections to show, so its lines
come from the server's own machine, with `client=[local]`. `flow` logs at the start when
no traffic goes through its device.

## Who talks to whom

The connections follow the [relationships](environment.md#relationships) of the
environment that have a protocol, from the client to the server's port. Two programs
on one machine do not use the network, so they have no traffic. The nodes of a
hyperconverged cluster and the replicas of SQL Server have no documented protocol in
the environment, so they have none either.

| Protocol | Connections |
|----------|-------------|
| Databases and Redis | 10 that stay open for 30 minutes each, and carry the queries |
| HTTP, HTTPS | One for each request |
| DNS, Kerberos, LDAP, SMB with a domain controller | One for each question |
| NTP | One each time the [clock of the machine](environment.md#clocks) is synchronized |
| Microsoft RPC | One to port 135, and then one to a port from 49152 to 65535 |
| iSCSI, IPsec, backups (also over SMB and NFS) and replication | One that stays open |

No connection is older than the launch of Blitz, when all machines boot. Those that
stay open begin then.

A packet goes up from a machine to its switch and on to the core, and down again on
the other side. The devices on this way see it, and no others.

### How much

- **A generator sets the load of its program.** An `nginx` generator with 10 records a
  second makes 10 requests a second, divided among the clients of that server. The
  program that it sends requests or queries to gets 10 a second from it as well.
- **The client's generator counts first.** A client whose program has a generator, such
  as `traces` or `nginx`, sends what that one says, whatever the rate of the server's
  generator is. A client without one gets its part of the server's rate.
- **Several entries on one program share its connections.** Their rates add up, and no
  request or login is in the output of two of them. An entry that shows no requests, such
  as `apache-error` or `json`, adds its rate too, so an access log or a trace beside it
  leaves more of them out. Entries of `flow` that speak for one device each send a part
  of its records.
- **Everything else has a rate of its own**, for example 360 requests an hour from
  each client of a web server.
- The load goes up and down from one 10 second window to the next, around that rate.

Two connections of a machine to the same address and port never have the same client
port at the same time. A client port is free again for the same server after about a
minute, so a program opens at most 234 connections a second to one server. What is
above that is left out. Programs on one machine that use the same server share the
client ports of the machine. Together they open at most 234 a second, or 403 on Linux.

A line of a log and a span come at the pace of their generator, with the time at which
they are written. A line of an access log and the root span of a trace can be 20 seconds
behind the request, or twice the time between two of them when that is longer. A
`postgres` log tells of logins and logouts in order, one a line, so at a low rate it is
behind when many connections open at once. It leaves out what is more than about a
minute old. The session time in a logout is the exact one.

An access log has as many lines as its generator's rate gives, and the number of
requests is a little different in each window. When no request is left to write, the
line is one more request of the last client, answered without a body: with `304` to a
`GET` or `HEAD`, with `204` to another method, or with the error that it drew. Its size
is `0` in the log of nginx and `-` in those of Apache. Before the first request, and
again after a restart of the server until the next one, there is no last client. The
line then comes from the server's own machine, with the address `127.0.0.1`. When there
are more requests than lines, the log leaves some out. An answer to `HEAD`, a `204` and
a `304` have no body, so a request that did transfer one is logged with another method
or as a `200`.

### Flow records cover only what the rate allows

A device in the middle of a network sees many more connections than a `flow`
generator sends at its default rate. The records then show only a part of the bytes
that the hosts count. Blitz logs a warning at the start when this is likely, with the
rate that would be enough (`needed_records_per_second`). When there are too many,
devices on the same way tend to leave out the same connections.

When there are too few connections for the rate, the generator fills up with made-up
flows of its scenario. These are never with the address of a simulated machine.

The records are not sampled, so `SamplingRate` is 0. sFlow sends one sample for each
packet of such a record, which makes many more datagrams than NetFlow or IPFIX.

A record comes in the 10 second window after the one in which its connection ended.
A connection that stays open gets one every minute.

### Host counters are more than the flows

The network counters hold the connections, 14 bytes of Ethernet header for each
packet, and a background that stands for all traffic that Blitz does not model. So a
host's counters are at least the sum of its flows, and those of a host that talks to
nobody still go up. They are real counters: they start at zero when Blitz is launched
and never go down, except that they begin again at zero when the host reboots, with a
new start time. A counter that reaches 2^62 bytes stands still there. They go on while
the host is cut off, so they have grown when it is back.

## When a machine is down

Traffic follows the [change events](environment.md#change-events) and the
[failures](environment.md#failures), with all that fails in turn:

| What happened | What the traffic shows |
|---------------|------------------------|
| The client is down | It opens nothing. |
| The program of the server is down | Attempts that the server refuses. In Windows, the endpoint mapper on port 135 still answers, that it does not know the service. |
| The program of the server hangs | Attempts that get no answer. The client gives up after 5 seconds. In Windows, port 135 still answers. |
| The server's machine is down, without power or cut off, as when its only network port fails | Attempts that get no answer, also on port 135. |
| The server fails over | Attempts at the failed server until the client has turned to the standby. Then the connections go there. |
| A component or a power feed fails, and the machine goes on | Nothing changes. |
| The server is slow | Connections for one exchange take longer. |
| It sends more or fewer records | As many more or fewer exchanges. That changes the number of connections, or the bytes on those that stay open. Clocks are synchronized as before. |

The environment has one address for an array, a network device or an edge gateway, the one
of its management port. It also stands for the addresses of the data ports, or of the LTE
modem, which are not in the environment. So when only the management port fails, and the
machine [stays online](environment.md#components-and-power), its traffic goes on.

Open connections end when either end goes down. The log of a server that has started
again tells of no connection or request from before that.

## Several instances

No message goes from one instance to another for a connection. Each instance works
out the same ones from the environment that they share, the `traffic` seed in it and
the time. So the [clocks of the instances](coordination.md) should agree to within a
second or so. With [partitions](coordination.md#partitions), each end of a
connection is told by the instance that has the machine.

**One origin of time.** Time counts from the moment when the provider built the
environment. Change events count from the same moment. The machines booted a little
earlier, when the provider was launched. That is in the environment as well. An
instance that joins later, or starts again, sees the same connections as the others.

When the clock of the computer is set back, the traffic waits until the clock has
caught up: no new connections show, and the counters of the hosts stand still.

**The rates of the generators** are the only thing that does not follow from the
environment, because each instance has its own `generators` list. An instance sends
its rates to the others over NATS when it joins, and waits up to 2 seconds for
theirs. An [embedded](embed.md#coordinating-embedded-instances) one does so in
`LoadModules`.

- The first rates of an instance count for all time, also for connections from
  before it joined. The others change their view when it joins, so a connection that
  they had already shown may not match.
- When an instance starts again with other rates, or an embedding host loads other
  ones, the new ones count from the start of the second 10 second window after that,
  and at least one window after the last change. Until then the old ones do. The
  message names that window, so the result is the same for an instance that gets it
  late.
- When an instance starts again with other rates and nobody tells it the old ones within
  those 2 seconds, its new ones count for all time at first. The old ones can still
  arrive later and take their place. The instance notices that, and its own then begin
  again from the start of the second window after that. All instances end up with the
  same rates. Up to that window they go by the old ones, so what the instance has already
  shown may not match.
- The rates of an instance that has left still count.

Run the same version of Blitz on all instances. Another version can work out other
connections. An instance that cannot read the rates of another logs a warning.

## Repeating a run

The `environment.seed_config.traffic` seed decides the connections. The same seeds
and settings give the same pattern, counted from the start of the run. This holds
only [within the same Blitz version](datagen.md#seed-value-contract).

## Where the numbers come from

| Value | Source |
|-------|--------|
| Response sizes of web servers: lognormal (mu 9.357, sigma 1.318), and Pareto (alpha 1.1) above 133 KB for 7% | Barford and Crovella, "Generating Representative Web Workloads for Network and Server Performance Evaluation", SIGMETRICS 1998, table 1 |
| Other responses: median 1 KB, and 80% below 10 KB | Roy et al., "Inside the Social Network's (Datacenter) Network", SIGCOMM 2015, figure 6. Benson et al., "Network Traffic Characteristics of Data Centers in the Wild", IMC 2010, figure 4(a) |
| Duration: median half a second, and 80% below 11 s | Roy et al., figure 7. Benson et al., figure 4(b) |
| Load between windows is lognormal | Benson et al., table 2 |
| 10 connections to a database, for 30 minutes each | The defaults of [HikariCP](https://github.com/brettwooldridge/HikariCP) |
| Client ports 49152 to 65535, and 32768 to 60999 on Linux | [RFC 6335](https://www.rfc-editor.org/rfc/rfc6335) section 6, and the [Linux documentation](https://docs.kernel.org/networking/ip-sysctl.html) |

These are assumptions, as no measurement was found for them: how often each client
asks when no generator sets the rate, how uneven the load is (sigma 0.8), the sizes of
requests, the 5 seconds after which a client gives up, and that `TIME_WAIT` lasts 60
seconds on every system, as it does on Linux.

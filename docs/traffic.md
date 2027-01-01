# Traffic Between Machines

The `internal/traffic` package works out the connections between the machines of the
[simulated environment](environment.md): who opens one, when, from which port, how
much goes each way and how it ends. Everyone who asks gets the same ones: the server,
the client and each network device on the way, also in
[another Blitz instance](coordination.md). No generator uses them yet.

```go
env, err := datagen.GenerateEnvironment(seeds, &datagen.EnvironmentOpts{Traffic: true})
model, err := traffic.New(env, traffic.Options{})
```

| Call | What it tells |
|------|---------------|
| `Model.Exporter` | The flow records of a network device, with the interfaces to the neighbors on the way |
| `Model.Host` | The bytes, packets and TCP connections that a machine has counted |
| `Model.Requests` | The HTTP requests that a program has answered |
| `Model.Sessions` | The connections to a database, and when each opens and closes |
| `Model.Calls` | The connections of a program to its database or cache |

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

`Options.Rates` has the rates at which the generators send records about a program.
The rate of a client program counts first: a web server with 10 records a second sends
10 requests a second to the application behind it, and an application its queries to its
database, whatever the rate of that one is. A client without a rate gets its part of the
server's rate. So a web server with 10 records a second gets 10 requests a second when
its clients have none. Everything else has a rate of its own, for example 360 requests
an hour from each client of a web server. The load goes up and down from one 10 second
window to the next, around that rate.

Two connections of a machine to the same address and port never have the same client
port at the same time. A client port is free again for the same server after about a
minute, so a program opens at most 234 connections a second to one server. What is
above that is left out. Programs on one machine that use the same server share the
client ports of the machine. Together they open at most 234 a second, or 403 on Linux.

An exporter with too few records a second leaves connections out. Devices on the same
way tend to leave out the same ones. `Exporter.Needed` is the rate that would be
enough.

## When a machine is down

Traffic follows the [state of the machines](architecture.md#machine-state) that
`Options.Hook` tells:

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

Open connections end when either end goes down. The counters of a host begin again at
zero when it reboots.

## The same everywhere

A connection follows from the environment, the seed and the time, and nothing else has
to be sent for it. All draws are integer arithmetic, so they are the same on every
architecture.

**One origin of time.** Time counts from `EnvironmentOpts.Now`, as for the
[change events](environment.md#change-events), and is cut into windows of 10 seconds.
A window can be worked out by itself, in any order.

When the clock of the computer is set back, the traffic waits until the clock has
caught up: no new connections show, and the counters of the hosts stand still.

**The rates** are the only thing that does not follow from the environment. `Rates`
holds those of every instance. `Marshal` and `Merge` pass them on.

- The first rates of an instance count for all time.
- Other rates that it has later count from a window that they name. Until then the old
  ones do. So the result is the same for an instance that learns of them late.

`SeedConfig.Traffic` decides the connections. The same seeds and settings give the
same pattern, counted from the origin.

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

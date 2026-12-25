# Controlling a Running Blitz

Blitz can change its load while it runs: the rate and the workers of a generator, and the workers and the batch size of a `hec` output. It can also start `generator.count` over and reload its configuration file. No record is lost on the way, and a count still ends exactly.

There are three ways to ask for it:

- The `blitz control` command, or any other HTTP client, through the controller. It listens on a Unix socket, or on HTTP or HTTPS. The controller is off by default.
- The signals [SIGUSR1 and SIGUSR2](#signals), which work without the controller. Windows has no such signals.
- A change of the configuration file, followed by a reload.

## Quick Start

```bash
blitz --control-enabled --generator-type json --generator-json-rate 1s --output-type stdout
```

In another terminal, as the same user:

```bash
blitz control status
blitz control set generator.rate=10ms generator.workers=4
```

## What Can Change

| Entry | `workers` | `rate` | `batchSize` |
|-------|-----------|--------|-------------|
| `json`, `palo-alto`, `apache-common`, `apache-combined`, `apache-error`, `nginx`, `postgres`, `kubernetes`, `okta`, `wel`, `winevt`, `fix`, `flow`, `f5`, `traces` | yes | yes | |
| `filegen` with `mode: random` | yes | yes | |
| `filegen` with `mode: replay` | no, a replay sends its lines in order | yes | |
| `hostmetrics`, `hardware` | no, one simulated machine has one worker | yes | |
| `hec` output | yes | | yes |
| `nop` generator, and every other output | no | no | no |

Everything else needs a restart of Blitz. That includes the rate of a [plugin](plugins.md), the seeds, the format of the records, the destinations and `generator.count` itself. Blitz refuses such a request, says why, and goes on as before.

A few things to know:

- A worker finishes the record it is sending before it takes over a change. Its wait for the next record then starts again with the new rate.
- A worker that is not needed anymore pauses. It goes on where it stopped when the number goes up again. A worker of a `hec` output first sends the events that it holds, and still waits for their acknowledgment.
- A request can ask for at most 10,000 workers.
- [Simulated traffic](traffic.md) between machines keeps the rates that the generators started with.
- `hostmetrics` keeps its counters in step with the clock. The first scrape after a change covers the time since the last one.

## Names of the Entries

A single generator is `generator`, and a single output is `output`. The entries of a list are `generators[0]`, `generators[1]`, `outputs[0]` and so on, in the order of the file.

A `hostmetrics` entry with several systems in `os` becomes one generator for each system, with a name of its own. The entries after it then have a higher number than their position in the file. Errors about the configuration file always use the position in the file. `blitz control status` shows the names that the controller uses.

## The blitz control Command

| Command | What it does |
|---------|--------------|
| `blitz control status` | Show the load and the counts |
| `blitz control set ENTRY.SETTING=VALUE...` | Change the load. All changes of one command happen, or none does |
| `blitz control restart` | Start the count over |
| `blitz control reload` | Take over the load of the configuration file |

The command finds Blitz through the same `control.*` settings, so give it the same `--config`, flags or environment variables. Each command prints the state of the run as JSON. Quote names with brackets, since they mean something to shells such as zsh:

```bash
blitz control --config blitz.yaml set 'generators[1].rate=100ms' 'outputs[0].batchSize=500'
```

| Exit code | Meaning |
|-----------|---------|
| `0` | Done |
| `1` | A mistake in the command or in its configuration, or a [socket](#unix-socket) that is not safe to use. Nothing was sent |
| `2` | No Blitz answers |
| `3` | Blitz refuses, and nothing has changed. The error says why |

## Reloading the Configuration

A reload reads the configuration file again, with the flags and environment variables that Blitz was started with. As always, those take precedence over the file. It then sets the load of every entry to what the configuration says, which replaces earlier changes through the controller.

Blitz checks the whole configuration first. If the file is invalid, or changes anything besides the load, nothing changes. The error names the settings that need a restart, without their values. Blitz has to have been started with `--config`.

## Signals

| Signal | Same as |
|--------|---------|
| SIGUSR1 | `blitz control restart` |
| SIGUSR2 | `blitz control reload` |

They work on every system but Windows, also with the controller off. The log says whether Blitz has done it, and otherwise why not.

```bash
kill -USR2 $(pidof blitz)
```

## Settings

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `control.enabled` | `--control-enabled` | `BLITZ_CONTROL_ENABLED` | `false` | Start the controller |
| `control.transport` | `--control-transport` | `BLITZ_CONTROL_TRANSPORT` | `socket` | `socket`, `http` or `https` |
| `control.socket` | `--control-socket` | `BLITZ_CONTROL_SOCKET` | see below | Path of the Unix socket |
| `control.address` | `--control-address` | `BLITZ_CONTROL_ADDRESS` | `127.0.0.1:9180` | `host:port` for `http` and `https` |
| `control.tokenFile` | `--control-token-file` | `BLITZ_CONTROL_TOKEN_FILE` | `""` | File with the token for `http` and `https` |
| `control.tls.cert` | `--control-tls-cert` | `BLITZ_CONTROL_TLS_CERT` | `""` | PEM certificate for `https` |
| `control.tls.key` | `--control-tls-key` | `BLITZ_CONTROL_TLS_KEY` | `""` | PEM key for `https` |

The controller belongs to the `blitz` command. A program that [embeds Blitz](embed.md) does not get one.

### Unix Socket

The socket is for the user that runs Blitz, and needs no token. Other users cannot open it, because its directory lets nobody else in. Blitz creates the directory that way if it is missing. If it exists and others can open it, Blitz does not start.

`blitz control` makes the same check, since somebody else could answer in a directory that belongs to another user or that others can open. It then sends nothing and says why. Only root may control the Blitz of another user, and only with `control.socket` set.

The default path is `$XDG_RUNTIME_DIR/blitz/control.sock`. Without that variable, it is `blitz-<user id>/control.sock` in the directory for temporary files. On Windows it is `%LocalAppData%\blitz\control.sock`. A path can have at most 103 characters.

A socket that a crash has left behind does not stop the next start. Blitz replaces it once it has found that nobody answers there. Two instances of one user need a `control.socket` each. Next to the socket, Blitz keeps an empty file with the ending `.lock`, so that two starts at one moment do not remove each other's socket.

With the Linux packages, set `control.enabled: true` and `control.socket: /run/blitz/control.sock` in `/etc/blitz/config.yaml`. The service creates `/run/blitz` for its user:

```bash
sudo -u blitz blitz control --config /etc/blitz/config.yaml status
```

### HTTP and HTTPS

Both need a token of at least 16 characters. It comes from the file `control.tokenFile`, or else from the environment variable `BLITZ_CONTROL_TOKEN`. There is no flag for the token itself, since every user of a machine can see the flags of a process. Create one like this:

```bash
(umask 077; openssl rand -hex 32 > blitz-token)
```

`http` is only for the same machine. Blitz refuses a `control.address` that is not a loopback address, and a name that resolves to another one. `https` can listen on any address and needs `control.tls.cert` and `control.tls.key`. The `blitz control` command trusts the certificates that the system trusts, and `control.tls.cert`. It never sends the token through a proxy or after a redirect.

Blitz answers only if the `Host` header is an IP address, `localhost`, the host of `control.address`, or a name in the certificate. It refuses requests that a web page makes.

## Requests

The API is the same on every transport. A request with a body needs `Content-Type: application/json`. With HTTP and HTTPS, each request needs `Authorization: Bearer <token>`.

| Request | What it does |
|---------|--------------|
| `GET /v1/status` | Returns the state of the run |
| `POST /v1/load` | Changes the load |
| `POST /v1/restart` | Starts the count over |
| `POST /v1/reload` | Takes over the load of the configuration file |

The body of `/v1/load` has an object for each entry:

```bash
curl --unix-socket "$XDG_RUNTIME_DIR/blitz/control.sock" http://localhost/v1/load \
  -H 'Content-Type: application/json' \
  -d '{"generators[1]": {"rate": "10ms", "workers": 4}, "outputs[0]": {"workers": 8, "batchSize": 500}}'
```

Every request that succeeds returns the state after it:

```json
{
  "generators": [
    {"entry": "generators[0]", "type": "hostmetrics", "workers": 1, "rate": "1s"},
    {"entry": "generators[1]", "type": "json", "workers": 4, "rate": "10ms"}
  ],
  "outputs": [
    {"entry": "outputs[0]", "type": "hec", "workers": 8, "batchSize": 500},
    {"entry": "outputs[1]", "type": "file", "fixed": "of the outputs, only hec can change while Blitz runs. For the others, change the configuration and restart Blitz"}
  ],
  "counts": [
    {"entry": "generators[1]", "count": 5000, "delivered": 1234}
  ]
}
```

`fixed` says why nothing of an entry can change. A count without `entry` is that of the whole run.

A request that fails returns `{"error": "..."}` and changes nothing:

| Status | Meaning |
|--------|---------|
| `400` | The body is not what the request needs |
| `401` | The token is missing or wrong |
| `403` | The `Host` header has a wrong name, or a web page makes the request |
| `404`, `405` | There is no such request |
| `409` | Blitz cannot do it. The error says why |
| `413` | The body has more than 64 KiB |
| `415` | The `Content-Type` is not `application/json` |

Requests happen one after the other. The controller handles 16 connections at the same time and closes each one after its answer.

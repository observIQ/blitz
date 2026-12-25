# Syslog Output

The Syslog output formats messages per RFC 3164 or RFC 5424 and sends them via UDP or TCP (called "transport"). Both can be encrypted: TCP with TLS, UDP with DTLS.

## Data Mutation

The Syslog output formats log records according to the selected RFC standard (3164 or 5424). The output adds syslog headers including facility, severity, timestamp, hostname, app name, process ID, and message ID. The original log message is included in the syslog message body.

The header's hostname is `hostname` when set, else the record's host (its `host.name`), so one generator's records all name one host. A generator that writes a device's own syslog line marks it as framed, and the output sends that line as the device would, adding only a `<PRI>` when the line has none.

### Example Transformation

**Input log:**
```
{"timestamp":"2024-01-15T10:30:45Z","level":"INFO","message":"User logged in"}
```

**Output (RFC 5424):**
```
<14>1 2024-01-15T10:30:45.000Z workstation blitz 12345 - - [exampleSDID@32473 iut="3" eventSource="Application"] {"timestamp":"2024-01-15T10:30:45Z","level":"INFO","message":"User logged in"}
```

## Configuration

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `output.type` | `--output-type` | `BLITZ_OUTPUT_TYPE` | `nop` | Output type. Set to `syslog` to use this output. |
| `output.syslog.host` | `--output-syslog-host` | `BLITZ_OUTPUT_SYSLOG_HOST` | `""` | Syslog target host (IP address or hostname) |
| `output.syslog.port` | `--output-syslog-port` | `BLITZ_OUTPUT_SYSLOG_PORT` | `0` | Syslog target port (1-65535) |
| `output.syslog.transport` | `--output-syslog-transport` | `BLITZ_OUTPUT_SYSLOG_TRANSPORT` | `udp` | Transport: `udp` or `tcp` |
| `output.syslog.rfc` | `--output-syslog-rfc` | `BLITZ_OUTPUT_SYSLOG_RFC` | `5424` | Syslog format: `3164` or `5424` |
| `output.syslog.workers` | `--output-syslog-workers` | `BLITZ_OUTPUT_SYSLOG_WORKERS` | `1` | Number of Syslog output workers (must be ≥ 0) |
| `output.syslog.facility` | `--output-syslog-facility` | `BLITZ_OUTPUT_SYSLOG_FACILITY` | `1` | Syslog facility (0–23) |
| `output.syslog.appName` | `--output-syslog-appname` | `BLITZ_OUTPUT_SYSLOG_APPNAME` | `blitz` | App name used in syslog header |
| `output.syslog.hostname` | `--output-syslog-hostname` | `BLITZ_OUTPUT_SYSLOG_HOSTNAME` | `""` | Hostname used in syslog header; empty uses each record's `host.name` |
| `output.syslog.procId` | `--output-syslog-procid` | `BLITZ_OUTPUT_SYSLOG_PROCID` | `""` | Process ID used in syslog header |
| `output.syslog.msgId` | `--output-syslog-msgid` | `BLITZ_OUTPUT_SYSLOG_MSGID` | `""` | Message ID used in syslog header |
| `output.syslog.maxDatagramBytes` | `--output-syslog-maxdatagrambytes` | `BLITZ_OUTPUT_SYSLOG_MAXDATAGRAMBYTES` | `0` | UDP safety limit in bytes; if > 0, messages are truncated to fit. With DTLS it includes what DTLS adds, and must be at least 128 |

### TLS Configuration

TLS is disabled by default. Set `enableTLS: true` to encrypt:

- With `transport: tcp`, Blitz sends syslog over TLS. The receiver's certificate must name `host`, unless `tls.skipVerify` is on.
- With `transport: udp`, which is the default, Blitz sends syslog over DTLS 1.2, as [RFC 6012](https://www.rfc-editor.org/rfc/rfc6012) describes. See [Syslog over DTLS](#syslog-over-dtls).

A certificate and its key are needed only when the receiver asks for a client certificate.

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `output.syslog.enableTLS` | `--output-syslog-enable-tls` | `BLITZ_OUTPUT_SYSLOG_ENABLE_TLS` | `false` | Enable TLS (transport `tcp`) or DTLS (transport `udp`) |
| `output.syslog.tls.cert` | `--output-syslog-tls-cert` | `BLITZ_OUTPUT_SYSLOG_TLS_CERT` | `""` | Path to the TLS certificate file (PEM format) |
| `output.syslog.tls.key` | `--output-syslog-tls-key` | `BLITZ_OUTPUT_SYSLOG_TLS_KEY` | `""` | Path to the TLS private key file (PEM format) |
| `output.syslog.tls.ca` | `--output-syslog-tls-ca` | `BLITZ_OUTPUT_SYSLOG_TLS_CA` | `[]` | Paths to TLS CA certificate files (PEM format). Optional |
| `output.syslog.tls.skipVerify` | `--output-syslog-tls-skip-verify` | `BLITZ_OUTPUT_SYSLOG_TLS_SKIP_VERIFY` | `false` | Whether to skip TLS certificate verification (not recommended) |
| `output.syslog.tls.minVersion` | `--output-syslog-tls-min-version` | `BLITZ_OUTPUT_SYSLOG_TLS_MIN_VERSION` | `1.2` | Minimum TLS version. Valid values: `1.2`, `1.3`. With `transport: udp`, `1.3` is an error, since DTLS 1.3 is not supported |

### Syslog over DTLS

The registered port for syslog over DTLS is 6514/UDP. Blitz has no default port, so set `port` to the one your receiver uses.

**Server check.** The receiver's certificate must name `host`, and must come from a CA in `tls.ca`, or from one that the system trusts when `tls.ca` is empty. `tls.skipVerify: true` turns both checks off. Blitz sends no message before the handshake has succeeded. When it fails, or takes longer than 10 seconds, Blitz logs the error and tries again after a pause that grows up to 30 seconds. It never falls back to plain text.

**Cipher suites.** Blitz offers the ECDHE suites with AES-GCM, ChaCha20-Poly1305 and AES-CBC, for RSA and ECDSA certificates. `TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256`, which [RFC 9662](https://www.rfc-editor.org/rfc/rfc9662) prefers, is the first of those for RSA. A receiver that only has the older `TLS_RSA_WITH_AES_128_CBC_SHA` cannot be used.

**Messages.** Each message goes out as one DTLS record in one datagram, with its length in front of it (`49 <14>1 ...`), as the RFC requires. A record holds at most 16384 bytes with that length. A longer message is not sent and counts as an error, unless `maxDatagramBytes` is set, which truncates it. Networks split datagrams that are longer than their MTU, and a split datagram is lost when one of its parts is. Set `maxDatagramBytes` to avoid that, for example to `1452` for an MTU of 1500 bytes (IPv6 takes 48 of them, IPv4 28).

**rsyslog.** Its DTLS input, `imdtls`, does not remove the length, so the length becomes part of the message. A template can remove it:

```
template(name="raw" type="string" string="%rawmsg:R,ERE,1,FIELD:^[0-9]+ (.*)--end%\n")
```

**What can get lost.** DTLS protects messages, but does not confirm or repeat them. As with plain UDP, the network and the receiver can drop any of them without a word. A receiver that restarts also forgets the encrypted connection and can't read messages that still use it. Blitz makes a new handshake:

- when the receiver ends the connection in an orderly way
- when the receiver's host reports that the port is closed
- every minute in any case, since a restart can go unnoticed

So after a restart, up to a minute of messages per worker can be lost. Blitz counts them as sent.

### Framing and Limitations

- TCP transport currently uses newline-delimited (non-transparent) framing; octet-counting per RFC 6587 is not supported. Many syslog servers accept newline-delimited framing, but if your receiver requires octet-counting, this output will not work as-is.
- UDP transport without TLS sends each formatted message as a single datagram, with no framing. If `maxDatagramBytes` is set and the message would exceed it, the message is truncated to fit.
- To avoid breaking framing, embedded CR/LF in messages are replaced with spaces during formatting.

## How Much a Receiver Takes

`blitz capacity` measures at which rate a receiver takes lines over TCP or TLS, and how fast this machine can send over UDP. Syslog has no answer that confirms them. See [Measuring What a Target Takes](../capacity.md).

## Example Configuration

### Syslog over UDP (RFC 5424)

```yaml
output:
  type: syslog
  syslog:
    host: logs.example.com
    port: 514
    transport: udp
    rfc: "5424"
    workers: 2
    facility: 1
    appName: blitz
```

### Syslog over DTLS (RFC 5424)

```yaml
output:
  type: syslog
  syslog:
    host: logs.example.com
    port: 6514
    transport: udp
    rfc: "5424"
    workers: 2
    maxDatagramBytes: 1452
    enableTLS: true
    tls:
      ca:
        - /path/to/ca.pem
```

### Syslog over TCP with TLS (RFC 5424)

```yaml
output:
  type: syslog
  syslog:
    host: logs.example.com
    port: 6514
    transport: tcp
    rfc: "5424"
    workers: 2
    facility: 1
    appName: blitz
    hostname: workstation-01
    enableTLS: true
    tls:
      cert: /path/to/cert.pem
      key: /path/to/key.pem
      ca:
        - /path/to/ca.pem
      skipVerify: false
      minVersion: "1.2"
```


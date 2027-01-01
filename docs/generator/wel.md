# Windows Event Log (wel) Generator

**Class:** Producer (embed-eligible; see [docs/embed.md](../embed.md)). The XML-output mode in this package is a Producer. A future Windows-API mode that writes directly to the actual Windows Event Log via the EventWriter interface is an Effector and will not be embed-eligible.

The `wel` generator generates Windows Event Log entries spanning many WEL channels (Security, System, Application, PowerShell/Operational, Sysmon/Operational, Defender/Operational, Terminal Services, TaskScheduler, DNS Client, Firewall, plus the Domain-Controller-only DNS Server, DFS Replication, NTDS, AD DS, and Group Policy channels). Event selection is driven by a machine-role filter (`workstation`, `member`, `dc`).

Output is unparsed XML in standard WEL schema form, identical in shape to what `winevt` produces but covering substantially more events, channels, and correlation scenarios (logon/logoff session tracking, process create/exit pairs, etc.).

## Differences from `winevt`

The legacy `winevt` generator emits a single-template Security 4625 (failed logon) variant on a fixed cadence. The `wel` generator:

- Selects from hundreds of event definitions across many channels.
- Tracks short-lived state (logon sessions, process IDs) to emit causally-correlated events (Sysmon Process Create 1 → Process Exit 5, Security Logon 4624 → Logoff 4634, etc.).
- Filters its event pool by machine role so a configured `workstation` instance emits a different event mix than a `dc` instance.
- Allows the channel list to be filtered (e.g. `Security` only).

## Example log

```xml
<Event xmlns="http://schemas.microsoft.com/win/2004/08/events/event">
  <System>
    <Provider Name="Microsoft-Windows-Security-Auditing" Guid="{54849625-5478-4994-a5ba-3e3b0328c30d}"/>
    <EventID>4624</EventID>
    <Version>2</Version>
    <Level>0</Level>
    <Task>12544</Task>
    <Opcode>0</Opcode>
    <Keywords>0x8020000000000000</Keywords>
    <TimeCreated SystemTime="2027-01-01T20:00:10.572154000Z"/>
    <EventRecordID>2349</EventRecordID>
    <Channel>Security</Channel>
    <Computer>BLITZ-WEL</Computer>
  </System>
  <EventData>
    <Data Name="SubjectUserSid">S-1-5-18</Data>
    <Data Name="SubjectUserName">BLITZ-WEL$</Data>
    <Data Name="SubjectDomainName">WORKGROUP</Data>
    <Data Name="SubjectLogonId">0x3e7</Data>
    <Data Name="TargetUserSid">S-1-5-21-0-0-0-968048</Data>
    <Data Name="TargetUserName">jsmith</Data>
    <Data Name="TargetDomainName">BLITZ-WEL</Data>
    <Data Name="TargetLogonId">0x836f02c</Data>
    <Data Name="LogonType">2</Data>
    <Data Name="LogonProcessName">User32 </Data>
    <Data Name="AuthenticationPackageName">Negotiate</Data>
    <Data Name="WorkstationName">BLITZ-WEL</Data>
    <Data Name="LogonGuid">{00000000-0000-0000-0000-000000000000}</Data>
    <Data Name="TransmittedServices">-</Data>
    <Data Name="LmPackageName">-</Data>
    <Data Name="KeyLength">0</Data>
    <Data Name="ProcessId">0xf3f5</Data>
    <Data Name="ProcessName">C:\Windows\System32\svchost.exe</Data>
    <Data Name="IpAddress">127.0.0.1</Data>
    <Data Name="IpPort">0</Data>
    <Data Name="ImpersonationLevel">%%1833</Data>
    <Data Name="RestrictedAdminMode">-</Data>
    <Data Name="TargetOutboundUserName">-</Data>
    <Data Name="TargetOutboundDomainName">-</Data>
    <Data Name="VirtualAccount">%%1843</Data>
    <Data Name="TargetLinkedLogonId">0x0</Data>
    <Data Name="ElevatedToken">%%1843</Data>
  </EventData>
  <RenderingInfo Culture="en-US">
    <Message>An account was successfully logged on.

Subject:
	Security ID:		S-1-5-18
	Account Name:		BLITZ-WEL$
	Logon Type:		2

New Logon:
	Security ID:		S-1-5-21-0-0-0-968048
	Account Name:		jsmith</Message>
    <Level>Information</Level>
    <Task>Logon</Task>
    <Opcode>Info</Opcode>
    <Keywords>
      <Keyword>Audit Success</Keyword>
    </Keywords>
  </RenderingInfo>
</Event>
```

## Configuration

| YAML Path | Flag Name | Environment Variable | Default | Description |
|-----------|-----------|---------------------|---------|-------------|
| `generator.type` | `--generator-type` | `BLITZ_GENERATOR_TYPE` | `nop` | Set to `wel` to use this generator. |
| `generator.wel.workers` | `--generator-wel-workers` | `BLITZ_GENERATOR_WEL_WORKERS` | `1` | Number of WEL generator workers (must be ≥ 1) |
| `generator.wel.rate` | `--generator-wel-rate` | `BLITZ_GENERATOR_WEL_RATE` | `1s` | Per-worker generation interval |
| `generator.wel.role` | `--generator-wel-role` | `BLITZ_GENERATOR_WEL_ROLE` | `""` | Machine role: `workstation`, `member`, or `dc`. Controls which event pool is eligible. Empty follows the environment host (a DC emits DC events, a workstation workstation events, a server member events); a set role also limits which host is chosen. `dc` gives the environment a [domain](../environment.md#domain), and is an error in a [Samba domain](../environment.md#samba-domains), whose controllers have no Windows event log. |
| `generator.wel.channels` | `--generator-wel-channels` | `BLITZ_GENERATOR_WEL_CHANNELS` | (all) | Optional channel filter (comma-separated). Empty = all channels eligible for the role. |
| `generator.wel.computer` | `--generator-wel-computer` | `BLITZ_GENERATOR_WEL_COMPUTER` | `""` | Computer name. Empty uses the simulated host's hostname (see [environment.md](../environment.md)), or `BLITZ-WEL` with no environment host. A set value replaces only the host's name. Always matches `host.name`; a domain-joined host writes it as an FQDN in `<Computer>`. Letters, digits and hyphens, but not only digits, and without the domain |
| `generator.wel.domain` | `--generator-wel-domain` | `BLITZ_GENERATOR_WEL_DOMAIN` | `""` | DNS domain the host is joined to (`contoso.local`): `<Computer>` becomes `HOST.contoso.local` and the account domain `CONTOSO`. `WORKGROUP` makes a workgroup machine (see below). Empty uses the simulated host's domain, or `WORKGROUP` when it is in none or with no environment host. This setting does not give the environment a domain. The [rules for a domain name](../environment.md#domain) apply |
| `generator.wel.manageEventSources` | `--generator-wel-manageeventsources` | `BLITZ_GENERATOR_WEL_MANAGEEVENTSOURCES` | `false` | Reserved for the Effector Windows-API mode (no-op for XML mode) |

`domain` is a DNS domain (`contoso.local`), not a NetBIOS name. A config
written for earlier releases with a NetBIOS value such as `domain: CONTOSO`
now reads it as the DNS domain `contoso`, so `<Computer>` becomes
`HOST.contoso`, and logs a warning; set the full DNS domain instead. The
account domain is still derived from it (`CONTOSO`).

### Security events

The header and the fields of each event in the Security channel are those in the example on
[Microsoft's page](https://learn.microsoft.com/en-us/previous-versions/windows/it-pro/windows-10/security/threat-protection/auditing/event-4624)
about it, in the version that Windows Server 2016 and later log. Codes such as `%%2313` are
in the fields as Windows writes them, and the message has their text. 1102 comes from
`Microsoft-Windows-Eventlog`, and has its fields in `<UserData>` instead of `<EventData>`.

The values in an event belong together, as in recordings of real hosts. For example, a logon
has the logon process, the package, the source and the program of its type, and a new process
has the command line, the parent and the token of its program. An account has the same SID in
every Security event.

Events of one Blitz instance also follow each other. These pairs have the same user and the
same IDs:

| First | Then | Tied by |
|-------|------|---------|
| 4624 | 4634, 4647, 4672, 4778, 4779, 4800 to 4803 | Logon ID. 4647 and 4800 to 4803 are only for logons at a desktop (types 2, 10 and 11), and 4778 and 4779 for type 10. |
| 4688 | 4689 | Process ID |
| 4656 | 4663, 4660, 4658 | Process ID and handle ID. 4658 and 4660 are only for files. |
| 4768 | 4769, 4770 | User and client address, and in 4769 also the hash of the ticket |

Each event of a channel is as frequent as any other, but not every first event can have each
of the second ones. Only 2 or 3 in 10 logons are at a desktop, for example, and a user logs
off only once. So some second events never have a first one, however long the log is. They are
about something that seems to be from before the log begins:

| Event | Share with a first event in a long log |
|-------|----------------------------------------|
| 4663, 4769, 4770, 4778, 4779, 4800 to 4803 | All |
| 4634, 4689 | Nearly all |
| 4658 | 7 in 10, since the other handles are not to files |
| 4672 | 6 in 10 of those about users. Only logons with an elevated token have one. |
| 4647 | 2 to 3 in 10 |
| 4660 | 1 in 10, since few handles are opened to delete a file |

At the beginning of a log, all these shares are lower. The logon IDs of users in all other
events, and in 4688, are not ones of a 4624.

### Names of the domain

Each field has the form that Microsoft documents for the event. With `corp.example.com`:

| Where | Form |
|-------|------|
| Domain of an account, `DOMAIN\user` | `CORP` |
| User principal names, `DSName`, DNS zones and hosts | `corp.example.com` |
| Distinguished names | `DC=corp,DC=example,DC=com` |
| Kerberos realm (4768 to 4771) | `CORP.EXAMPLE.COM` |

- Accounts and local groups that are made, changed or listed on a host belong to the
  domain on a domain controller, and to the host itself (`HOST`, with no user principal
  name and no distinguished name) anywhere else.
- `SYSTEM`, `LOCAL SERVICE` and `NETWORK SERVICE` have the domain `NT AUTHORITY` and the
  SIDs `S-1-5-18`, `S-1-5-19` and `S-1-5-20`. As the subject of a Security event, `SYSTEM`
  is the computer account (`HOST$`). They are not in events that only a user can cause.
- A domain of one label, such as `CORP`, gives `user@corp` and `DC=corp`.
- A Windows member of a [Samba domain](../environment.md#samba-domains) gets the same
  names as one of a Windows domain.

### What only some hosts have

- Only a domain controller has the shares `SYSVOL` and `NETLOGON` (5140, 5145), the
  database `DomainController.dit` (ESENT 326) and the right `SeMachineAccountPrivilege`,
  and changes attributes of the domain in 4739. Anywhere else, 4739 is about the policy
  of the host itself.
- Logons with cached credentials (type 11) are on hosts of the domain that are not its
  controllers.
- Only a workstation runs the tasks for System Restore and WinSAT, which Windows Server
  does not have.

### Hosts in no domain

The simulated hosts are in a workgroup unless the environment has a
[domain](../environment.md#domain). Such a host logs what Windows does without one:

- `<Computer>` is the bare name, `WORKGROUP` is the domain of the computer's own
  account, and the domain of the users is the computer's name, since they are local.
  The `wel.domain` attribute is `WORKGROUP`.
- There is no Kerberos and no logon with cached credentials (type 11), and a logon
  has no `LogonGuid` other than zeros.
- Accounts have no user principal name, and members of a group no distinguished name.
- Events that only a domain has are missing: those about global groups, time from a
  domain peer, and all channels of a domain controller. With `role: dc` and
  `domain: WORKGROUP`, the generator logs a warning and writes what a standalone
  server does.

## Example configurations

### Workstation host emitting a mix of Security + Sysmon + Application events

```yaml
generator:
  type: wel
  wel:
    workers: 2
    rate: 500ms
    role: workstation
    computer: WS-12345
    domain: contoso.local
```

### Domain controller emitting AD DS / GPO / NTDS / DNS Server events

```yaml
generator:
  type: wel
  wel:
    workers: 1
    rate: 250ms
    role: dc
    computer: DC01
    domain: contoso.local
```

### Security-only stream (login auditing scenarios)

```yaml
generator:
  type: wel
  wel:
    workers: 1
    rate: 1s
    role: member
    channels:
      - Security
```

## Metrics

The WEL generator emits the same weaver-generated counters as every other Producer generator:

- `blitz.generator.entries` (Counter, attributes `generator_type=wel`, `channel=<channel>`): Total events emitted.
- `blitz.generator.active_workers` (Gauge, attribute `generator_type=wel`): Active worker count.
- `blitz.generator.write_errors` (Counter, attributes `generator_type=wel`, `error_type` ∈ {`unknown`, `timeout`}): Consumer-rejection count.

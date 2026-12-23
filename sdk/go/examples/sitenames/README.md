# Site Names, an Example Plugin

A Blitz plugin in Go that gives the machines of the
[simulated environment](../../../../docs/environment.md) other hostnames. The
built-in ones are mostly from mythology, such as `thor-web-01`. With this plugin they say
where a machine is, what it does and which one it is: `chi-srv-0042`. Many companies name
their machines like that.

It is the example of a plugin that *overrides* something built in. The
[guide of the SDK](../../README.md) has a smaller plugin to start with, which makes
telemetry.

## Run it

You need Go and a clone of the Blitz repository. In this directory:

```sh
go build -o plugins/site-names .
```

On Windows, call it `site-names.exe`. Then save this as `config.yaml` next to the
directory `plugins`, and run `blitz --config config.yaml` there:

```yaml
plugins:
  - name: site-names
    datagen: [naming.hostname]
    config:
      site: chi
environment:
  seed_config:
    shared: 42
generators:
  - type: palo-alto
  - type: wel
output:
  type: stdout
```

The new names are in the log lines of both generators: a firewall
`chi-fw-0024.blitz.local` and a Windows server `chi-srv-0012`, which writes no domain
because the environment has none. Start Blitz again, and the names are the same. Take
out the entry under `plugins`, and the built-in names are back.

## The names

`<site>-<role>-<number>`:

- **Site** is the setting `site`, by default `hq`. It has 1 to 5 lowercase letters and
  digits.
- **Role** is one of these:

  | Code | Machine | Code | Machine |
  |------|---------|------|---------|
  | `srv` | server | `wlc` | wireless controller |
  | `ws` | workstation | `obj` | object store |
  | `dc` | domain controller | `bkp` | backup appliance |
  | `rtr` | router | `hci` | hyperconverged node |
  | `sw` | switch | `mf` | mainframe |
  | `fw` | firewall | `edge` | edge gateway |
  | `lb` | load balancer | | |

  There are domain controllers only in an environment with a
  [domain](../../../../docs/environment.md#domain).

- **Number** is the position of the machine in the environment, from `0001`. All roles
  share it, so there are gaps within a role. From 10,000 machines on it gets longer.

Windows computer names have at most 15 characters, and up to `9999` these names always fit.
All machines get the same site. Blitz decides later which of its own simulated sites a
machine is at, so the plugin cannot know.

## Being allowed to override

A plugin only offers to replace something:

```go
Contributes: []blitzplugin.Claim{blitzplugin.OverrideClaim("naming.hostname")},
```

The entry in the user's configuration decides, since a plugin that could replace parts of
the simulation on its own would be a surprise. There are two ways to allow it.

**`datagen` names the surface. Prefer this one**, as the configuration above does. It says
what the plugin may replace and nothing more, and it wins over every priority. If two
plugins have the same surface under `datagen`, Blitz does not start.

**`priority` is for a choice between plugins:**

```yaml
plugins:
  - name: site-names
    priority: 10
```

Of all plugins that have a priority and offer the same surface, the one with the highest
number replaces it. The log names those that were passed over. If two share the highest,
Blitz does not start. Use it if you have several such plugins and switch between them. It
allows the plugin to replace *everything* that it offers to, also what a later version of
the plugin adds.

With neither, Blitz does not start, and the error shows the lines to add. The plugin has no
say in this: there is no priority in its code. More is in
[Running Plugins](../../../../docs/plugins.md#when-plugins-compete).

## What to copy into your own

[main.go](main.go) is short. These are the decisions in it:

- **A name comes only from the machine it is for.** Blitz may ask for some machines first
  and for others later, in any order. It also asks everything twice, the second time
  backwards, and does not start if a name differs. So there is no counter in `contribute`,
  and no random number generator that runs on. Tests ask in several ways and compare.
- **The number is `index`, and that makes the name unique.** Counting for each role would
  look nicer, but takes a count over all machines, and `contribute` may see only a few.
  Machines that another plugin adds come behind the others, so nobody's name changes.
- **This convention needs no random numbers**, so the `seed` of the plugin changes nothing.
  If yours does, take them from `req.Random(subject.GetIndex())`. They follow from the seed
  and the machine, so they are the same each time.
- **A machine that the plugin does not know keeps its name.** An empty name means that. A
  later version of Blitz can have more kinds of machines, and they should not stop it.
- **The settings are read twice.** `contribute` runs before `initialize`, so it reads them
  itself. `initialize` checks them too, because `contribute` is never called when
  [another instance](../../../../docs/coordination.md) builds the environment.
- **Blitz does the rest.** It changes the FQDN, the certificate and everything else that has
  the name in it, and refuses names that are not valid or not unique.

[The interface](../../../../docs/plugin-interface.md#contributing-to-the-environment) lists
everything that a plugin can override.

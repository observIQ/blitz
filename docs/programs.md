# Programs

A machine with Linux, FreeBSD, OpenBSD or Solaris has the programs that the packages for its
release install: PostgreSQL 14 on Ubuntu 22.04, and PostgreSQL 13 on Red Hat Enterprise
Linux 9. The values are in `internal/datagen/programs`, one JSON file for each program. They
are built into the binary, and people update them by hand.

Services, applications, upgrades and the processes in the host metrics all read them. The
desktop applications of Linux workstations are there too. In Go, ask for them with
`ProgramOf`:

```go
p, ok := datagen.ProgramOf(system.OSInfo, system.Arch, datagen.AppPostgreSQL)
fmt.Println(p.Version(), p.Path) // "14.2 /usr/lib/postgresql/14/bin/postgres"
```

The products for Windows are in `applications.go`, and Samba is in `samba.go`.

## The files

A file has the `name` that the code asks for, the `vendor` of an application, and `rows`:

```json
{
  "name": "nginx",
  "vendor": "Nginx Inc.",
  "rows": [
    {"for": ["redhat_family"], "unit": "nginx", "path": "/usr/sbin/nginx", "account": "nginx", "sources": ["https://..."]},
    {"for": ["redhat_family 9"], "package": "nginx", "versions": ["1.20.1"], "sources": ["https://..."]},
    {"for": ["fedora 42"], "package": "nginx", "versions": ["1.26.3", "1.30.1"], "sources": ["https://..."]}
  ]
}
```

One row covers as many releases as have the same values. `for` says which ones:

| Place | Releases |
|-------|----------|
| `redhat_family`, `debian_family` | All of the distributions that share packages |
| `ubuntu` | All of one system, by its `id` in `os_releases.json` |
| `redhat_family 9` | All minor releases of 9 |
| `rhel 9.4` | One release |
| `redhat_family 9.4-9.8` | From one release to another, with both |
| `ubuntu 22.10+` | One release and all later ones |

Each field comes from the row for the fewest releases that has it, so a row only needs what
is different. One release goes before a major version, that goes before a range, and a range
goes before a row without a version. Among equals, a distribution goes before a family. Two
rows that are equal cannot have the same field for the same release.

A row is for both processors that these machines can have, `amd64` and `arm64`. Where one of
them is different, a row with `arch` has what is different, and goes before all rows without
it:

```json
{"for": ["ubuntu 24.04-26.10"], "arch": "arm64", "package": "thunderbird snap", "versions": ["160.0", "161.0"], "sources": ["https://..."]}
{"for": ["debian 11-13"], "arch": "arm64", "compiled": "repo.mysql.com has packages for amd64 only.", "sources": ["https://..."]}
{"for": ["debian_family", "redhat_family"], "arch": "arm64", "missing": "Slack is closed, and has no build for arm64.", "sources": ["https://..."]}
```

A machine gets no application that is `missing` for its processor, and a host that has to run
one gets another processor. The programs of services cannot be missing, because a machine
always has those.

| Field | Meaning |
|-------|---------|
| `arch` | `amd64` or `arm64`, when the row is for that processor only |
| `package` | The package with the values. For a module of Red Hat, also its stream |
| `compiled` | In place of `package`, when there is none: what was looked up, and whose values these are |
| `missing` | In place of `package`, when nobody can have the program on the processor in `arch`: what was looked up |
| `versions` | What the release had, oldest first. Machines start with the first one, and upgrades bring a later one |
| `unit`, `description` | The systemd service, without `.service` |
| `path` | The program that the unit starts, or the main program of a desktop application |
| `account` | The account that does the work, also when root starts the program |
| `install` | Where an application says it is, when that is not `path` |
| `data`, `config` | The data directory and the configuration that the command line names |
| `on_demand` | `true` when systemd starts the program for a connection |
| `sources` | The pages that have the values. Every row needs them |
| `note` | Anything else that a reader needs to know |

`{major}` in a path stands for the first number of the version, and `{arch}` for `amd64` or
`arm64`. A field with another name is an error.

A row with `versions` or `compiled` has to end somewhere, so `redhat_family` and `ubuntu
22.10+` cannot have them. A new major version has no version until somebody looks it up, and
`TestEveryReleaseHasEveryProgram` fails until then.

## Where values come from

Take the first of these that exists:

1. The distribution's own package. On Red Hat, that is the default stream of a module. The
   first version is the one that the release came out with, and the later ones are its
   updates. A snap counts as Ubuntu's own where its package only installs the snap.
2. The package that the vendor of the program builds for that release, or that EPEL, RPM
   Fusion or Flathub has for it. One package for all releases needs one row. Check that it
   still runs on the oldest ones. The first version is one that was out five weeks before
   the date of the data, because the applications were installed in that time.
3. Neither: write `compiled`, with what you looked up, and take the values of the closest
   release that has a package.

Look for each processor. A program with open source that has a package for one of them only
is compiled on the other. One with closed source is missing there, as Slack is on `arm64`.

Read the unit, path and account out of the package, and do not guess them. Red Hat
Enterprise Linux has the values of Rocky Linux and AlmaLinux, whose packages are public.

## Adding a release

1. Add it to [`os_releases.json`](os-releases.md#adding-a-release).
2. Run `go test ./internal/datagen`. It names a program that has no value on the release. A
   new minor release usually needs no row, because the row for the major version covers it.
   Check that its versions are still right, and that both processors have them.
3. Look up the versions, and add rows for what is different. The version in
   `systemd-journald.json` is that of systemd, and decides how the processes look.

## Adding a program

1. Add a file with the rows, and a constant with its name in `programs.go` or
   `applications.go`.
2. Add the name to `linuxServerApps` or `linuxWorkstationApps` in `applications.go`, or to
   the lists of services in `services.go`. The test then asks for every release and
   processor. An application that a processor has nowhere also goes into its `noBuild`.
3. Say how its processes look in `generator/hostmetrics/linux_programs.go`. The host metrics
   show no processes of desktop applications, so those need nothing there.

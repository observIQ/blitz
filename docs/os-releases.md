# Operating System Releases

Every simulated machine runs a real release of its operating system, with a kernel or
build number that this release really had. This page says how a machine gets one, and lists
all releases that Blitz knows.

The releases are in one file, `internal/datagen/os_releases.json`. It is part of Blitz,
and Blitz never downloads anything to choose a release. Each version of Blitz comes with
the file of its day, so the machines keep up with the world when you update Blitz.

## How a machine gets its release

These are the rules when the configuration does not name any system. To choose the systems,
list them in [`environment.os_mix`](environment.md#choosing-the-operating-systems). The
list then takes the place of the rules on the newest release and on the distribution, and
all others stay.

- **The newest release.** A machine runs the newest [release](#releases) of its system
  that was out on the date of the file and that has builds. Ubuntu is the newest one with
  long-term support, so 26.04 and not 26.10. For Windows Server, Windows 11 and the other
  systems, it is the last release in their table.
- **One Linux distribution.** All Linux machines of an environment run the same one:
  Ubuntu, Debian, Red Hat Enterprise Linux, Rocky Linux, AlmaLinux or Fedora. The seed
  chooses it, and each has the same chance. That includes virtual machines, domain
  controllers, `openstack-kvm` hosts and the hosts that generators ask for.
- **Only the seed chooses it.** Nothing that an environment needs has a say: not a
  [Samba domain](environment.md#samba-domains), not an `openstack-kvm` host, and not
  [sharing](coordination.md) it between instances. All of that runs on any of the six.
- **The patch level differs.** Machines in production are 90 to 365 days behind with
  patches. In staging, test and development, it is 30 to 120 days. A release that is
  younger than a year has no such old patches. There, the same shares of its age count, so
  its machines differ too.
- **The architecture fits.** Windows Server runs on amd64 only, macOS 27 on arm64 only,
  and AIX on ppc64. A Mac with amd64 runs macOS 26. Kernel names carry the architecture of
  the machine.
- **Windows products fit the system.** A machine has Exchange or SharePoint only on a
  Windows Server that Microsoft supports it on, see below.
- **Linux programs follow the distribution.** Services, paths, accounts and versions are
  those of its packages, see [below](#programs-of-the-linux-distributions).
- **Patches go forward.** The patches of the
  [change events](environment.md#change-events) bring a machine to the next build of its
  release.

Ages count from the date of the file, not from today. The same seed gives the same
machines on any day, but only
[within the same Blitz version](datagen.md#seed-value-contract), since a newer version
can come with newer releases.

Hyperconverged nodes are different. They run the ESXi release that belongs to the
software of their cluster.

Two Windows products are not on every system:

| Product | Where |
|---------|-------|
| Exchange Server Subscription Edition | Windows Server 2019, 2022 and 2025. Never beside SharePoint, since Microsoft does not support that |
| SharePoint Server Subscription Edition | Windows Server 2019, 2022 and 2025. Never beside Exchange |

## Programs of the Linux distributions

Every release can have every program of a server and every application of a workstation,
with the names, paths, accounts and versions of the packages for that release. They come
from the distribution's own package. Where it has none, they come from the package that the
vendor of the program builds for the release. Where that is missing too, the program counts
as compiled, with the values of the closest release that has a package. No application of a
workstation is compiled. [Programs](programs.md) describes the files with all of it.

These are the versions on the newest release of each distribution. An older release, which
[`environment.os_mix`](environment.md#choosing-the-operating-systems) can list, has older
ones: Ubuntu 22.04 has PostgreSQL 14.2, and Red Hat Enterprise Linux 9.6 has 13.20.

| Program | Ubuntu | Debian | Red Hat, Rocky, Alma | Fedora |
|---------|--------|--------|----------------------|--------|
| nginx | 1.28.3 | 1.26.3 | 1.26.3 | 1.30.5 |
| Apache HTTP Server | 2.4.66 | 2.4.71 | 2.4.63 | 2.4.68 |
| PostgreSQL | 18.3 | 17.12 | 16.15 | 18.3 |
| MySQL | 8.4.8 | 8.4.11 | 8.4.11 | 8.4.11 |
| Redis | 8.0.5 | 8.0.2 | 8.8.0 | 8.8.0 |
| Docker Engine | 29.1.3 | 26.1.5 | 29.8.2 | 29.7.2 |
| OpenJDK Runtime Environment | 17.0.21 | 17.0.21 | 17.0.21 | 17.0.21 |
| Node.js | 20.10.0 | 20.10.0 | 20.10.0 | 20.10.0 |

Workstations have these applications:

| Application | Ubuntu | Debian | Red Hat, Rocky, Alma | Fedora |
|-------------|--------|--------|----------------------|--------|
| Mozilla Firefox | 160.0.1 | 153.5.1 | 153.6.0 | 158.0.1 |
| Thunderbird | 160.0 | 140.12.0 | 153.6.0 | 156.0 |
| LibreOffice | 26.2.2.2 | 25.2.3 | 26.8.3.1 | 26.8.1.1 |
| GIMP | 3.2.2 | 3.0.4 | 3.2.8 | 3.2.6 |
| VLC media player | 3.0.23 | 3.0.24 | 3.0.24 | 3.0.24 |
| Google Chrome | 158.0.8127.36 | 158.0.8127.36 | 158.0.8127.36 | 158.0.8127.36 |
| Visual Studio Code | 1.147.0 | 1.147.0 | 1.147.0 | 1.147.0 |
| Slack | 4.53.292 | 4.53.292 | 4.53.292 | 4.53.292 |

Not all of them are packages of the distribution:

- Firefox is a snap since Ubuntu 22.04, and Thunderbird since 24.04. On Debian, Firefox is
  `firefox-esr`.
- Red Hat dropped LibreOffice and GIMP in release 10. There they are flatpaks from Flathub.
- VLC on the Red Hat distributions is from EPEL, and on their release 8 from RPM Fusion.
- Google Chrome, Visual Studio Code and Slack are the packages of their vendors, one for all
  distributions. Slack stays at 4.50.143 on Ubuntu 20.04, Debian 11 and release 8 of the Red
  Hat distributions, since later ones need a newer C++ library.

A machine with `arm64` has the same programs, apart from Slack, which has no build for it.

The services differ too:

| Service | Debian and Ubuntu | The others |
|---------|-------------------|------------|
| OpenSSH server | `ssh` | `sshd` |
| cron | `cron` | `crond` |
| chrony | `chrony`, runs as `_chrony` | `chronyd`, runs as `chrony` |
| nginx | Runs as `www-data` | Runs as `nginx` |
| Apache HTTP Server | `apache2`, runs as `www-data` | `httpd`, runs as `apache` |
| MySQL | `mysql` | `mysqld` |
| Redis | `redis-server` | `redis` |
| Nova compute | `nova-compute` | `openstack-nova-compute` |
| D-Bus | `dbus`, runs as `messagebus` | `dbus-broker`, runs as `dbus` |

`rsyslog` runs as `syslog` on Ubuntu, and as `root` elsewhere. Since Ubuntu 22.10, systemd
starts the SSH server for a connection, so an idle machine has no `sshd` process. Ubuntu
26.10 has `dbus-broker` too, and release 8 of the Red Hat distributions still has `dbus`.

## Releases

"Builds" are the kernels or build numbers from the oldest to the newest that Blitz knows,
as amd64 machines have them where there is a choice. Where each architecture has numbers
of its own, the table has a range for each. The list starts about a year and a half before
the date of the data, since no machine is further behind than a year.
"Support ends" is the end of the support that comes with the product. An end that costs
extra is in brackets.

<!-- releases: written by a test, see "Changing the releases" -->

The data is from 2026-12-25.

### Ubuntu (`ubuntu`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `20.04` | 2020-04-23 | 2025-05-31 (2030-04-23) | `5.4.0-216-generic` | [1](https://launchpad.net/ubuntu/focal/+source/linux-meta) [2](https://launchpad.net/ubuntu/focal/+source/base-files) [3](https://endoflife.date/api/v1/products/ubuntu/) |
| `22.04` | 2022-04-21 | 2027-06-01 (2032-04-21) | `5.15.0-142-generic` to `5.15.0-217-generic` | [1](https://launchpad.net/ubuntu/jammy/+source/linux-meta) [2](https://launchpad.net/ubuntu/jammy/+source/base-files) [3](https://endoflife.date/api/v1/products/ubuntu/) |
| `24.04` | 2024-04-25 | 2029-05-31 (2034-04-25) | `6.8.0-62-generic` to `6.8.0-163-generic` | [1](https://launchpad.net/ubuntu/noble/+source/linux-meta) [2](https://launchpad.net/ubuntu/noble/+source/base-files) [3](https://endoflife.date/api/v1/products/ubuntu/) |
| `25.10` | 2025-10-09 | 2026-07-09 | `6.17.0-5-generic` to `6.17.0-40-generic` | [1](https://launchpad.net/ubuntu/questing/+source/linux-meta) [2](https://launchpad.net/ubuntu/questing/+source/base-files) [3](https://endoflife.date/api/v1/products/ubuntu/) |
| `26.04` | 2026-04-23 | 2031-05-29 (2036-04-23) | `7.0.0-14-generic` to `7.0.0-56-generic` | [1](https://launchpad.net/ubuntu/resolute/+source/linux-meta) [2](https://launchpad.net/ubuntu/resolute/+source/base-files) [3](https://endoflife.date/api/v1/products/ubuntu/) |
| `26.10` | 2026-10-15 | 2027-07-15 | `7.3.0-9-generic` to `7.3.0-23-generic` | [1](https://launchpad.net/ubuntu/stonking/+source/linux-meta) [2](https://launchpad.net/ubuntu/stonking/+source/base-files) [3](https://endoflife.date/api/v1/products/ubuntu/) |

### Debian GNU/Linux (`debian`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `11` | 2021-08-14 | 2026-08-31 | `5.10.0-35-amd64` to `5.10.0-46-amd64` | [1](https://snapshot.debian.org/package/linux-signed-amd64/) [2](https://metasnap.debian.net/) [3](https://wiki.debian.org/LTS) [4](https://endoflife.date/api/v1/products/debian/) |
| `12` | 2023-06-10 | 2028-06-30 | `6.1.0-37-amd64` to `6.1.0-59-amd64` | [1](https://snapshot.debian.org/package/linux-signed-amd64/) [2](https://metasnap.debian.net/) [3](https://wiki.debian.org/LTS) [4](https://endoflife.date/api/v1/products/debian/) |
| `13` | 2025-08-09 | 2030-06-30 | `6.12.38+deb13-amd64` to `6.12.122+deb13-amd64` | [1](https://snapshot.debian.org/package/linux-signed-amd64/) [2](https://metasnap.debian.net/) [3](https://wiki.debian.org/LTS) [4](https://endoflife.date/api/v1/products/debian/) |

### Red Hat Enterprise Linux (`rhel`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `8.10` | 2024-05-22 | 2029-05-31 (2033-05-31) | `4.18.0-553.56.1.el8_10.x86_64` to `4.18.0-553.201.1.el8_10.x86_64` | [1](https://access.redhat.com/articles/red-hat-enterprise-linux-release-dates) [2](https://access.redhat.com/support/policy/updates/errata_legacy) [3](https://access.redhat.com/hydra/rest/securitydata/csaf.json?package=kernel) |
| `9.4` | 2024-04-30 | 2026-04-30 (2028-04-30) | `5.14.0-427.72.1.el9_4.x86_64` to `5.14.0-427.173.1.el9_4.x86_64` | [1](https://access.redhat.com/articles/red-hat-enterprise-linux-release-dates) [2](https://access.redhat.com/support/policy/updates/errata_legacy) [3](https://access.redhat.com/hydra/rest/securitydata/csaf.json?package=kernel) |
| `9.5` | 2024-11-12 | 2025-05-20 | `5.14.0-503.40.1.el9_5.x86_64` | [1](https://access.redhat.com/articles/red-hat-enterprise-linux-release-dates) [2](https://access.redhat.com/support/policy/updates/errata_legacy) [3](https://access.redhat.com/hydra/rest/securitydata/csaf.json?package=kernel) |
| `9.6` | 2025-05-20 | 2027-05-31 (2029-05-31) | `5.14.0-570.23.1.el9_6.x86_64` to `5.14.0-570.169.1.el9_6.x86_64` | [1](https://access.redhat.com/articles/red-hat-enterprise-linux-release-dates) [2](https://access.redhat.com/support/policy/updates/errata_legacy) [3](https://access.redhat.com/hydra/rest/securitydata/csaf.json?package=kernel) |
| `9.7` | 2025-11-11 | 2026-05-19 | `5.14.0-611.5.1.el9_7.x86_64` to `5.14.0-611.55.1.el9_7.x86_64` | [1](https://access.redhat.com/articles/red-hat-enterprise-linux-release-dates) [2](https://access.redhat.com/support/policy/updates/errata_legacy) [3](https://access.redhat.com/hydra/rest/securitydata/csaf.json?package=kernel) |
| `9.8` | 2026-05-19 | 2028-05-31 (2030-05-31) | `5.14.0-687.5.1.el9_8.x86_64` to `5.14.0-687.78.1.el9_8.x86_64` | [1](https://access.redhat.com/articles/red-hat-enterprise-linux-release-dates) [2](https://access.redhat.com/support/policy/updates/errata_legacy) [3](https://access.redhat.com/hydra/rest/securitydata/csaf.json?package=kernel) |
| `9.9` | 2026-11-10 | not published | `5.14.0-741.14.1.el9_9.x86_64` to `5.14.0-741.38.1.el9_9.x86_64` | [1](https://access.redhat.com/articles/red-hat-enterprise-linux-release-dates) [2](https://access.redhat.com/support/policy/updates/errata_legacy) [3](https://access.redhat.com/hydra/rest/securitydata/csaf.json?package=kernel) |
| `10.0` | 2025-05-20 | 2027-05-31 (2029-05-31) | `6.12.0-55.18.1.el10_0.x86_64` to `6.12.0-55.129.1.el10_0.x86_64` | [1](https://access.redhat.com/articles/red-hat-enterprise-linux-release-dates) [2](https://access.redhat.com/support/policy/updates/errata_legacy) [3](https://access.redhat.com/hydra/rest/securitydata/csaf.json?package=kernel) |
| `10.1` | 2025-11-11 | 2026-05-19 | `6.12.0-124.8.1.el10_1.x86_64` to `6.12.0-124.56.1.el10_1.x86_64` | [1](https://access.redhat.com/articles/red-hat-enterprise-linux-release-dates) [2](https://access.redhat.com/support/policy/updates/errata_legacy) [3](https://access.redhat.com/hydra/rest/securitydata/csaf.json?package=kernel) |
| `10.2` | 2026-05-19 | 2028-05-31 (2030-05-31) | `6.12.0-211.7.1.el10_2.x86_64` to `6.12.0-211.86.1.el10_2.x86_64` | [1](https://access.redhat.com/articles/red-hat-enterprise-linux-release-dates) [2](https://access.redhat.com/support/policy/updates/errata_legacy) [3](https://access.redhat.com/hydra/rest/securitydata/csaf.json?package=kernel) |
| `10.3` | 2026-11-10 | not published | `6.12.0-264.9.1.el10_3.x86_64` to `6.12.0-264.29.1.el10_3.x86_64` | [1](https://access.redhat.com/articles/red-hat-enterprise-linux-release-dates) [2](https://access.redhat.com/support/policy/updates/errata_legacy) [3](https://access.redhat.com/hydra/rest/securitydata/csaf.json?package=kernel) |

- All of `8`: released 2019-05-07, support ends 2029-05-31. Sources: [1](https://endoflife.date/api/v1/products/rhel/)
- All of `9`: released 2022-05-18, support ends 2032-05-31. Sources: [1](https://endoflife.date/api/v1/products/rhel/)
- All of `10`: released 2025-05-20, support ends 2035-05-31. Sources: [1](https://endoflife.date/api/v1/products/rhel/)
- `9.9`: Support ends when the next minor release comes out, so no date is known.
- `10.0`: The first end follows from the 24 months that Red Hat gives, since it publishes no date.
- `10.2`: The first end follows from the 24 months that Red Hat gives, since it publishes no date.
- `10.3`: Support ends when the next minor release comes out, so no date is known.

### Rocky Linux (`rocky`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `8.10` | 2024-05-30 | 2029-05-31 | `4.18.0-553.56.1.el8_10.x86_64` to `4.18.0-553.201.1.el8_10.x86_64` | [1](https://rockylinux.org/news) [2](https://dl.rockylinux.org/vault/rocky/) [3](https://dl.rockylinux.org/pub/rocky/) [4](https://endoflife.date/api/v1/products/rocky-linux/) |
| `9.6` | 2025-06-04 | 2025-12-01 | `5.14.0-570.22.1.el9_6.x86_64` to `5.14.0-570.58.1.el9_6.x86_64` | [1](https://rockylinux.org/news) [2](https://dl.rockylinux.org/vault/rocky/) [3](https://dl.rockylinux.org/pub/rocky/) [4](https://endoflife.date/api/v1/products/rocky-linux/) |
| `9.7` | 2025-12-01 | 2026-05-27 | `5.14.0-611.9.1.el9_7.x86_64` to `5.14.0-611.55.1.el9_7.x86_64` | [1](https://rockylinux.org/news) [2](https://dl.rockylinux.org/vault/rocky/) [3](https://dl.rockylinux.org/pub/rocky/) [4](https://endoflife.date/api/v1/products/rocky-linux/) |
| `9.8` | 2026-05-27 | 2026-11-16 | `5.14.0-687.10.1.el9_8.0.1.x86_64` to `5.14.0-687.66.1.el9_8.x86_64` | [1](https://rockylinux.org/news) [2](https://dl.rockylinux.org/vault/rocky/) [3](https://dl.rockylinux.org/pub/rocky/) [4](https://endoflife.date/api/v1/products/rocky-linux/) |
| `9.9` | 2026-11-16 | not published | `5.14.0-741.22.1.el9_9.x86_64` to `5.14.0-741.38.1.el9_9.x86_64` | [1](https://rockylinux.org/news) [2](https://dl.rockylinux.org/vault/rocky/) [3](https://dl.rockylinux.org/pub/rocky/) [4](https://endoflife.date/api/v1/products/rocky-linux/) |
| `10.0` | 2025-06-11 | 2025-11-25 | `6.12.0-55.17.1.el10_0.x86_64` to `6.12.0-55.41.1.el10_0.x86_64` | [1](https://rockylinux.org/news) [2](https://dl.rockylinux.org/vault/rocky/) [3](https://dl.rockylinux.org/pub/rocky/) [4](https://endoflife.date/api/v1/products/rocky-linux/) |
| `10.1` | 2025-11-25 | 2026-05-28 | `6.12.0-124.13.1.el10_1.x86_64` to `6.12.0-124.56.1.el10_1.x86_64` | [1](https://rockylinux.org/news) [2](https://dl.rockylinux.org/vault/rocky/) [3](https://dl.rockylinux.org/pub/rocky/) [4](https://endoflife.date/api/v1/products/rocky-linux/) |
| `10.2` | 2026-05-28 | 2026-11-16 | `6.12.0-211.16.1.el10_2.0.1.x86_64` to `6.12.0-211.74.1.el10_2.x86_64` | [1](https://rockylinux.org/news) [2](https://dl.rockylinux.org/vault/rocky/) [3](https://dl.rockylinux.org/pub/rocky/) [4](https://endoflife.date/api/v1/products/rocky-linux/) |
| `10.3` | 2026-11-16 | not published | `6.12.0-264.16.1.el10_3.x86_64` to `6.12.0-264.29.1.el10_3.x86_64` | [1](https://rockylinux.org/news) [2](https://dl.rockylinux.org/vault/rocky/) [3](https://dl.rockylinux.org/pub/rocky/) [4](https://endoflife.date/api/v1/products/rocky-linux/) |

- All of `8`: released 2021-05-01, support ends 2029-05-31. Sources: [1](https://endoflife.date/api/v1/products/rocky-linux/)
- All of `9`: released 2022-07-14, support ends 2032-05-31. Sources: [1](https://endoflife.date/api/v1/products/rocky-linux/)
- All of `10`: released 2025-06-11, support ends 2035-05-31. Sources: [1](https://endoflife.date/api/v1/products/rocky-linux/)
- `9.9`: Support ends when the next minor release comes out, so no date is known.
- `10.3`: Support ends when the next minor release comes out, so no date is known.

### AlmaLinux (`almalinux`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `8.10` | 2024-05-28 | 2029-05-31 | `4.18.0-553.56.1.el8_10.x86_64` to `4.18.0-553.201.1.el8_10.x86_64` | [1](https://wiki.almalinux.org/release-notes/) [2](https://repo.almalinux.org/vault/) [3](https://repo.almalinux.org/almalinux/) [4](https://endoflife.date/api/v1/products/almalinux/) |
| `9.6` | 2025-05-20 | 2025-11-17 | `5.14.0-570.23.1.el9_6.x86_64` to `5.14.0-570.62.1.el9_6.x86_64` | [1](https://wiki.almalinux.org/release-notes/) [2](https://repo.almalinux.org/vault/) [3](https://repo.almalinux.org/almalinux/) [4](https://endoflife.date/api/v1/products/almalinux/) |
| `9.7` | 2025-11-17 | 2026-05-26 | `5.14.0-611.5.1.el9_7.x86_64` to `5.14.0-611.55.1.el9_7.x86_64` | [1](https://wiki.almalinux.org/release-notes/) [2](https://repo.almalinux.org/vault/) [3](https://repo.almalinux.org/almalinux/) [4](https://endoflife.date/api/v1/products/almalinux/) |
| `9.8` | 2026-05-26 | 2026-11-16 | `5.14.0-687.5.3.el9_8.x86_64` to `5.14.0-687.66.2.el9_8.x86_64` | [1](https://wiki.almalinux.org/release-notes/) [2](https://repo.almalinux.org/vault/) [3](https://repo.almalinux.org/almalinux/) [4](https://endoflife.date/api/v1/products/almalinux/) |
| `9.9` | 2026-11-16 | not published | `5.14.0-741.22.1.el9_9.x86_64` to `5.14.0-741.38.1.el9_9.x86_64` | [1](https://wiki.almalinux.org/release-notes/) [2](https://repo.almalinux.org/vault/) [3](https://repo.almalinux.org/almalinux/) [4](https://endoflife.date/api/v1/products/almalinux/) |
| `10.0` | 2025-05-27 | 2025-11-24 | `6.12.0-55.9.1.el10_0.x86_64` to `6.12.0-55.43.1.el10_0.x86_64` | [1](https://wiki.almalinux.org/release-notes/) [2](https://repo.almalinux.org/vault/) [3](https://repo.almalinux.org/almalinux/) [4](https://endoflife.date/api/v1/products/almalinux/) |
| `10.1` | 2025-11-24 | 2026-05-26 | `6.12.0-124.8.1.el10_1.x86_64` to `6.12.0-124.56.5.el10_1.x86_64` | [1](https://wiki.almalinux.org/release-notes/) [2](https://repo.almalinux.org/vault/) [3](https://repo.almalinux.org/almalinux/) [4](https://endoflife.date/api/v1/products/almalinux/) |
| `10.2` | 2026-05-26 | 2026-11-16 | `6.12.0-211.7.3.el10_2.x86_64` to `6.12.0-211.74.2.el10_2.x86_64` | [1](https://wiki.almalinux.org/release-notes/) [2](https://repo.almalinux.org/vault/) [3](https://repo.almalinux.org/almalinux/) [4](https://endoflife.date/api/v1/products/almalinux/) |
| `10.3` | 2026-11-16 | not published | `6.12.0-264.16.1.el10_3.x86_64` to `6.12.0-264.29.1.el10_3.x86_64` | [1](https://wiki.almalinux.org/release-notes/) [2](https://repo.almalinux.org/vault/) [3](https://repo.almalinux.org/almalinux/) [4](https://endoflife.date/api/v1/products/almalinux/) |

- All of `8`: released 2021-03-30, support ends 2029-05-31. Sources: [1](https://endoflife.date/api/v1/products/almalinux/)
- All of `9`: released 2022-05-26, support ends 2032-05-31. Sources: [1](https://endoflife.date/api/v1/products/almalinux/)
- All of `10`: released 2025-05-27, support ends 2035-05-31. Sources: [1](https://endoflife.date/api/v1/products/almalinux/)
- `9.9`: Support ends when the next minor release comes out, so no date is known.
- `10.3`: Support ends when the next minor release comes out, so no date is known.

### CentOS Linux (`centos`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `8.5.2111` | 2021-11-16 | 2021-12-31 | `4.18.0-348.7.1.el8_5.x86_64` | [1](https://vault.centos.org/8.5.2111/BaseOS/) [2](https://www.centos.org/centos-linux-eol/) [3](https://endoflife.date/api/v1/products/centos/) |

- All of `8`: released 2019-09-24, support ends 2021-12-31. Sources: [1](https://endoflife.date/api/v1/products/centos/)
- `8.5.2111`: The last release of CentOS Linux, which is not CentOS Stream. The build is its last kernel.
- Machines run it only where [`environment.os_mix`](environment.md#choosing-the-operating-systems) lists it.

### Fedora Linux (`fedora`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `42` | 2025-04-15 | 2026-05-27 | `6.15.3-200.fc42.x86_64` to `6.19.14-108.fc42.x86_64` | [1](https://bodhi.fedoraproject.org/updates/?packages=kernel&releases=F42) [2](https://dl.fedoraproject.org/pub/fedora/linux/releases/42/) [3](https://endoflife.date/api/v1/products/fedora/) |
| `43` | 2025-10-28 | 2026-12-02 | `6.17.1-300.fc43.x86_64` to `7.3.6-100.fc43.x86_64` | [1](https://bodhi.fedoraproject.org/updates/?packages=kernel&releases=F43) [2](https://dl.fedoraproject.org/pub/fedora/linux/releases/43/) [3](https://endoflife.date/api/v1/products/fedora/) |
| `44` | 2026-04-28 | 2027-06-02 | `6.19.10-300.fc44.x86_64` to `7.3.11-200.fc44.x86_64` | [1](https://bodhi.fedoraproject.org/updates/?packages=kernel&releases=F44) [2](https://dl.fedoraproject.org/pub/fedora/linux/releases/44/) [3](https://endoflife.date/api/v1/products/fedora/) |
| `45` | 2026-11-03 | 2027-12-08 | `7.2.11-300.fc45.x86_64` to `7.3.11-300.fc45.x86_64` | [1](https://bodhi.fedoraproject.org/updates/?packages=kernel&releases=F45) [2](https://dl.fedoraproject.org/pub/fedora/linux/releases/45/) [3](https://endoflife.date/api/v1/products/fedora/) |

### Windows Server (`windows_server`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `2016` | 2016-10-15 | 2027-01-12 (2030-01-08) | `10.0.14393.8148` to `10.0.14393.9784` | [1](https://learn.microsoft.com/en-us/windows-server/get-started/windows-server-release-info) [2](https://endoflife.date/api/v1/products/windows-server/) |
| `2019` | 2018-11-13 | 2029-01-09 | `10.0.17763.7434` to `10.0.17763.9625` | [1](https://learn.microsoft.com/en-us/windows-server/get-started/windows-server-release-info) [2](https://endoflife.date/api/v1/products/windows-server/) |
| `2022` | 2021-08-18 | 2031-10-14 | `10.0.20348.3807` to `10.0.20348.6019` | [1](https://learn.microsoft.com/en-us/windows-server/get-started/windows-server-release-info) [2](https://endoflife.date/api/v1/products/windows-server/) |
| `2025` | 2024-11-01 | 2034-11-14 | `10.0.26100.4349` to `10.0.26100.34034` | [1](https://learn.microsoft.com/en-us/windows-server/get-started/windows-server-release-info) [2](https://endoflife.date/api/v1/products/windows-server/) |

### Windows (`windows_client`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `10-22h2` | 2022-10-18 | 2025-10-14 (2028-10-10) | `10.0.19045.5968` to `10.0.19045.7943` | [1](https://learn.microsoft.com/en-us/windows/release-health/release-information) [2](https://endoflife.date/api/v1/products/windows/) [3](https://support.microsoft.com/en-US/servicing/os/windows-10/2022/06/kb5015684-featured-update-to-windows-10-version-22h2-by-using-an-enablement-package) |
| `11-23h2` | 2023-10-31 | 2025-11-11 | `10.0.22631.5472` to `10.0.22631.6199` | [1](https://learn.microsoft.com/en-us/windows/release-health/windows11-release-information) [2](https://endoflife.date/api/v1/products/windows/) [3](https://support.microsoft.com/en-us/servicing/os/windows-11/2023/05/kb5027397-feature-update-to-windows-11-version-23h2-by-using-an-enablement-package) |
| `11-24h2` | 2024-10-01 | 2026-10-13 | `10.0.26100.4351` to `10.0.26100.9711` | [1](https://learn.microsoft.com/en-us/windows/release-health/windows11-release-information) [2](https://endoflife.date/api/v1/products/windows/) |
| `11-25h2` | 2025-09-30 | 2027-10-12 | `10.0.26200.6584` to `10.0.26200.10253` | [1](https://learn.microsoft.com/en-us/windows/release-health/windows11-release-information) [2](https://endoflife.date/api/v1/products/windows/) [3](https://support.microsoft.com/en-us/servicing/os/windows/docs/2025/02/kb5054156-feature-update-to-windows-11-version-25h2-by-using-an-enablement-package) |
| `11-26h1` | 2026-02-10 | 2028-03-14 | `10.0.28000.1575` to `10.0.28000.3784` | [1](https://learn.microsoft.com/en-us/windows/release-health/windows11-release-information) [2](https://endoflife.date/api/v1/products/windows/) [3](https://techcommunity.microsoft.com/blog/windows-itpro-blog/what-to-know-about-windows-11-version-26h1/4491941) |
| `11-26h2` | 2026-09-29 | 2028-10-10 | `10.0.26300.9457` to `10.0.26300.10253` | [1](https://learn.microsoft.com/en-us/windows/release-health/windows11-release-information) [2](https://endoflife.date/api/v1/products/windows/) [3](https://support.microsoft.com/en-us/servicing/os/windows-11/2026/09/kb5121794-feature-update-to-windows-11-version-26h2) |

- `10-22h2`: its files have the build `19041`.
- `11-23h2`: its files have the build `22621`.
- `11-25h2`: its files have the build `26100`.
- `11-26h2`: its files have the build `26100`.

### macOS (`macos`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `13` | 2022-10-24 | 2025-09-15 | `22H625` to `22H730` | [1](https://gdmf.apple.com/v2/pmv) [2](https://support.apple.com/en-us/100100) [3](https://api.ipsw.me/v4/device/Mac16,1?type=ipsw) [4](https://en.wikipedia.org/wiki/MacOS_Ventura) [5](https://endoflife.date/api/v1/products/macos/) |
| `14` | 2023-09-26 | 2026-09-14 | `23H626` to `23J643` | [1](https://gdmf.apple.com/v2/pmv) [2](https://support.apple.com/en-us/100100) [3](https://api.ipsw.me/v4/device/Mac16,1?type=ipsw) [4](https://en.wikipedia.org/wiki/MacOS_Sonoma) [5](https://endoflife.date/api/v1/products/macos/) |
| `15` | 2024-09-16 | not published | `24F74` to `24H350` | [1](https://gdmf.apple.com/v2/pmv) [2](https://support.apple.com/en-us/100100) [3](https://api.ipsw.me/v4/device/Mac16,1?type=ipsw) [4](https://en.wikipedia.org/wiki/MacOS_Sequoia) [5](https://endoflife.date/api/v1/products/macos/) |
| `26` | 2025-09-15 | not published | `25A354` to `25G450` | [1](https://gdmf.apple.com/v2/pmv) [2](https://support.apple.com/en-us/100100) [3](https://api.ipsw.me/v4/device/Mac16,1?type=ipsw) [4](https://en.wikipedia.org/wiki/MacOS_Tahoe) [5](https://endoflife.date/api/v1/products/macos/) |
| `27` | 2026-09-14 | not published | `26A428` to `26C91` | [1](https://gdmf.apple.com/v2/pmv) [2](https://support.apple.com/en-us/100100) [3](https://api.ipsw.me/v4/device/Mac16,1?type=ipsw) [4](https://en.wikipedia.org/wiki/MacOS_Golden_Gate) [5](https://endoflife.date/api/v1/products/macos/) |

### VMware ESXi (`esxi`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `7.0` | 2020-04-02 | 2025-10-02 | `24723872` to `24784741` | [1](https://www.virten.net/repo/esxiReleases.json) [2](https://endoflife.date/api/v1/products/esxi/) |
| `8.0` | 2022-10-11 | 2027-10-11 | `24674464` to `25926933` | [1](https://techdocs.broadcom.com/us/en/vmware-cis/vsphere/vsphere/8-0/release-notes/esxi-update-and-patch-release-notes/) [2](https://www.virten.net/repo/esxiReleases.json) [3](https://endoflife.date/api/v1/products/esxi/) |
| `9.0` | 2025-06-17 | 2027-09-17 | `24755229` to `25953133` | [1](https://esxi-patches.v-front.de/vm-9.0.0.html) [2](https://www.virten.net/repo/esxiReleases.json) [3](https://endoflife.date/api/v1/products/esxi/) |
| `9.1` | 2026-05-12 | 2028-08-12 | `25370933` to `26015476` | [1](https://esxi-patches.v-front.de/vm-9.1.0.html) [2](https://www.virten.net/repo/esxiReleases.json) [3](https://endoflife.date/api/v1/products/esxi/) |

### AIX (`aix`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `7.2.5` | 2020-11-30 | not published | `7200-05-09-2446` to `7200-05-14-2646` | [1](https://esupport.ibm.com/customercare/flrt/liteTable?prodKey=aix) [2](https://www.ibm.com/support/pages/aix-support-lifecycle-information) |
| `7.3.1` | 2022-12-02 | 2025-12-31 | `7300-01-04-2420` | [1](https://esupport.ibm.com/customercare/flrt/liteTable?prodKey=aix) [2](https://www.ibm.com/support/pages/aix-support-lifecycle-information) |
| `7.3.2` | 2023-11-10 | 2026-11-30 | `7300-02-03-2446` to `7300-02-05-2633` | [1](https://esupport.ibm.com/customercare/flrt/liteTable?prodKey=aix) [2](https://www.ibm.com/support/pages/aix-support-lifecycle-information) |
| `7.3.3` | 2024-12-12 | 2027-12-31 | `7300-03-01-2520` to `7300-03-03-2633` | [1](https://esupport.ibm.com/customercare/flrt/liteTable?prodKey=aix) [2](https://www.ibm.com/support/pages/aix-support-lifecycle-information) [3](https://www.ibm.com/support/pages/node/6513320) |
| `7.3.4` | 2025-12-05 | 2028-12-31 | `7300-04-01-2620` to `7300-04-02-2633` | [1](https://esupport.ibm.com/customercare/flrt/liteTable?prodKey=aix) [2](https://www.ibm.com/support/pages/aix-support-lifecycle-information) |
| `7.3.5` | 2026-12-04 | 2029-12-31 | none known, so no machine runs it | [1](https://esupport.ibm.com/customercare/flrt/liteTable?prodKey=aix) [2](https://www.ibm.com/support/pages/aix-support-lifecycle-information) |

- `7.2.5`: IBM has not set an end date yet.
- `7.3.3`: IBM lists 7300-03-02 without a build sequence.
- `7.3.4`: IBM lists 7300-04-00 without a build sequence.
- `7.3.5`: IBM lists 7300-05 without a build sequence, so nothing uses this release yet.

### Oracle Solaris (`solaris`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `11.4` | 2018-08-28 | 2031-11-01 (2037-11-01) | `11.4.66.0.1.164.1` to `11.4.96.0.1.227.1` | [1](https://blogs.oracle.com/solaris/announcing-oracle-solaris-11-4-sru93) [2](https://blogs.oracle.com/solaris/announcing-oracle-solaris-11-4-sru96-cpu) [3](https://blogs.oracle.com/solaris/whats-in-a-uname) [4](http://pkg.oracle.com/solaris/release/) [5](https://www.osnews.com/story/145335/oracle-solaris-11-4-sru93-released/) [6](https://endoflife.date/api/v1/products/oracle-solaris/) |

- `11.4`: SRU 42 to 96 other than these have no build here, since the index of Oracle needs a support contract. The date of SRU 96 can be off by a day.

### FreeBSD (`freebsd`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `13.5` | 2025-03-11 | 2026-04-30 | `13.5-RELEASE-p1` to `13.5-RELEASE-p14` | [1](https://github.com/freebsd/freebsd-src/blob/releng/13.5/UPDATING) [2](https://www.freebsd.org/security/) [3](https://endoflife.date/api/v1/products/freebsd/) |
| `14.3` | 2025-06-10 | 2026-06-30 | `14.3-RELEASE` to `14.3-RELEASE-p16` | [1](https://github.com/freebsd/freebsd-src/blob/releng/14.3/UPDATING) [2](https://www.freebsd.org/security/) [3](https://endoflife.date/api/v1/products/freebsd/) |
| `14.4` | 2026-03-10 | 2026-12-31 | `14.4-RELEASE` to `14.4-RELEASE-p14` | [1](https://github.com/freebsd/freebsd-src/blob/releng/14.4/UPDATING) [2](https://www.freebsd.org/security/) [3](https://endoflife.date/api/v1/products/freebsd/) |
| `14.5` | 2026-09-08 | 2027-06-30 | `14.5-RELEASE` to `14.5-RELEASE-p5` | [1](https://github.com/freebsd/freebsd-src/blob/releng/14.5/UPDATING) [2](https://www.freebsd.org/security/) [3](https://endoflife.date/api/v1/products/freebsd/) |
| `15.0` | 2025-12-02 | 2026-09-30 | `15.0-RELEASE` to `15.0-RELEASE-p14` | [1](https://github.com/freebsd/freebsd-src/blob/releng/15.0/UPDATING) [2](https://www.freebsd.org/security/) [3](https://endoflife.date/api/v1/products/freebsd/) |
| `15.1` | 2026-06-16 | 2027-03-31 | `15.1-RELEASE` to `15.1-RELEASE-p8` | [1](https://github.com/freebsd/freebsd-src/blob/releng/15.1/UPDATING) [2](https://www.freebsd.org/security/) [3](https://endoflife.date/api/v1/products/freebsd/) |
| `15.2` | 2026-12-15 | 2027-09-30 | `15.2-RELEASE` | [1](https://github.com/freebsd/freebsd-src/blob/releng/15.2/UPDATING) [2](https://www.freebsd.org/security/) [3](https://endoflife.date/api/v1/products/freebsd/) |

### OpenBSD (`openbsd`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `7.7` | 2025-04-28 | 2026-05-19 | `GENERIC.MP#625` (amd64), `GENERIC.MP#361` (arm64) | [1](https://cdn.openbsd.org/pub/OpenBSD/7.7/amd64/bsd.mp) [2](https://cdn.openbsd.org/pub/OpenBSD/7.7/arm64/bsd.mp) [3](https://endoflife.date/api/v1/products/openbsd/) |
| `7.8` | 2025-10-22 | 2026-10-20 | `GENERIC.MP#54` (amd64), `GENERIC.MP#38` (arm64) | [1](https://cdn.openbsd.org/pub/OpenBSD/7.8/amd64/bsd.mp) [2](https://cdn.openbsd.org/pub/OpenBSD/7.8/arm64/bsd.mp) [3](https://endoflife.date/api/v1/products/openbsd/) |
| `7.9` | 2026-05-19 | 2027-06-01 | `GENERIC.MP#449` (amd64), `GENERIC.MP#222` (arm64) | [1](https://cdn.openbsd.org/pub/OpenBSD/7.9/amd64/bsd.mp) [2](https://cdn.openbsd.org/pub/OpenBSD/7.9/arm64/bsd.mp) [3](https://endoflife.date/api/v1/products/openbsd/) |
| `8.0` | 2026-10-20 | 2027-11-01 | `GENERIC.MP#84` (amd64), `GENERIC.MP#122` (arm64) | [1](https://cdn.openbsd.org/pub/OpenBSD/8.0/amd64/bsd.mp) [2](https://cdn.openbsd.org/pub/OpenBSD/8.0/arm64/bsd.mp) [3](https://endoflife.date/api/v1/products/openbsd/) |

### XCP-ng (`xcp-ng`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `8.2` | 2020-11-18 | 2025-09-16 | `4.19.0+1` | [1](https://docs.xcp-ng.org/releases/) [2](https://updates.xcp-ng.org/8/8.2/updates/x86_64/) |
| `8.3` | 2024-10-07 | 2028-11-30 | `4.19.0+1` | [1](https://docs.xcp-ng.org/releases/) [2](https://updates.xcp-ng.org/8/8.3/updates/x86_64/) |

### Nutanix AHV (`nutanix_ahv`)

| Version | Released | Support ends | Builds | Sources |
|---------|----------|--------------|--------|---------|
| `20230302` | 2024-10-07 | 2026-10-31 | `20230302.100173` | [1](https://next.nutanix.com/product-updates) [2](https://endoflife.date/api/v1/products/nutanix-aos/) |
| `10.0` | 2024-12-04 | 2026-12-31 | none known, so no machine runs it | [1](https://www.nutanix.com/blog/what-is-new-in-the-latest-ahv-release) [2](https://endoflife.date/api/v1/products/nutanix-aos/) |
| `11.0` | 2025-12-08 | 2028-06-30 | `11.0.1.2` | [1](https://www.nutanix.com/tech-center/blog/nci-75-performance-ahv-for-g2k-scale) [2](https://next.nutanix.com/installation-configuration-23/ahv-not-in-whitelist-45656) [3](https://endoflife.date/api/v1/products/nutanix-aos/) |
| `11.2` | 2026-07-27 | 2028-07-31 | none known, so no machine runs it | [1](https://en.vmik.net/2026/07/ntnx-aos76-ahv112-pc76-release/) [2](https://endoflife.date/api/v1/products/nutanix-aos/) |

- `20230302`: Comes with AOS 6.10, whose dates these are. The date of the build is that of the AOS release, not its own.
- `10.0`: Comes with AOS 7.0, whose dates these are. The date of the build is that of the AOS release, not its own. The point releases are only on the support portal, so nothing uses this release yet.
- `11.0`: Comes with AOS 7.5, whose dates these are. The date of the build is that of the AOS release, not its own.
- `11.2`: Comes with AOS 7.6, whose dates these are. The date of the build is that of the AOS release, not its own. The point releases are only on the support portal, so nothing uses this release yet.

<!-- end of releases -->

## Changing the releases

The file is `internal/datagen/os_releases.json`. Somebody has to update it by hand. Every
value comes from the vendor. When the vendor does not publish one, leave it out and say so
in a `note`. A missing end of support needs none, since the table above shows it. The only
estimates are those that this page asks for. The [format](#the-format-of-the-file) is at
the end of this page.

### Updating the releases

1. For each release, add the builds that came out after the last one in the file, oldest
   first. The `sources` of the release have the pages to look at.
2. Look for [new releases](#adding-a-release), and for dates that have changed.
   [endoflife.date](https://endoflife.date/) gives a quick overview. Where it differs from
   the vendor, the vendor is right.
3. Take out builds that are older than about a year and a half, but leave each release its
   newest one.
4. Set `as_of` to today, also when only one family has changed. Seeds give other machines
   after that.
5. Write the table above again, and run the tests:

   ```sh
   UPDATE_DOCS=1 go test ./internal/datagen -run TestOSReleasesAreDocumented
   go test ./...
   ```

6. Read the diff of this page. Kernel names should look like those before, and their
   numbers go up. Then commit the file and this page together.

| Family | Where to look |
|--------|---------------|
| Ubuntu | [Kernels](https://launchpad.net/ubuntu/+source/linux-meta), [point releases](https://launchpad.net/ubuntu/+source/base-files), [support](https://ubuntu.com/about/release-cycle) |
| Debian | [Kernels by date](https://metasnap.debian.net/), [their names](https://snapshot.debian.org/package/linux-signed-amd64/), [releases](https://www.debian.org/releases/), [long-term support](https://wiki.debian.org/LTS) |
| Red Hat Enterprise Linux | [Advisories for the kernel](https://access.redhat.com/errata-search/), [releases](https://access.redhat.com/articles/red-hat-enterprise-linux-release-dates), [support of minor releases](https://access.redhat.com/support/policy/updates/errata_legacy) |
| Rocky Linux | Packages of the [current](https://dl.rockylinux.org/pub/rocky/) and of [earlier](https://dl.rockylinux.org/vault/rocky/) minor releases, [news](https://rockylinux.org/news) |
| AlmaLinux | Packages of the [current](https://repo.almalinux.org/almalinux/) and of [earlier](https://repo.almalinux.org/vault/) minor releases, [release notes](https://wiki.almalinux.org/release-notes/) |
| CentOS Linux | Nothing changes there any more |
| Fedora | [Kernels](https://bodhi.fedoraproject.org/updates/?packages=kernel), [releases](https://dl.fedoraproject.org/pub/fedora/linux/releases/) |
| Windows Server | [Release information](https://learn.microsoft.com/en-us/windows-server/get-started/windows-server-release-info) |
| Windows 11 | [Release information](https://learn.microsoft.com/en-us/windows/release-health/windows11-release-information) |
| macOS | [Security releases](https://support.apple.com/en-us/100100) |
| ESXi | [Patches](https://esxi-patches.v-front.de/) |
| AIX | [Service packs](https://esupport.ibm.com/customercare/flrt/liteTable?prodKey=aix), [support](https://www.ibm.com/support/pages/aix-support-lifecycle-information) |
| Solaris | [Oracle's blog](https://blogs.oracle.com/solaris/) |
| FreeBSD | [Releases](https://www.freebsd.org/releases/), [security advisories](https://www.freebsd.org/security/) |
| OpenBSD | [Releases](https://cdn.openbsd.org/pub/OpenBSD/), [errata](https://www.openbsd.org/errata.html) |
| XCP-ng | [Releases](https://docs.xcp-ng.org/releases/), [packages](https://updates.xcp-ng.org/8/) |
| Nutanix AHV | The `sources` of its releases. The support portal needs an account |

These are easy to get wrong:

- **Support of Red Hat's minor releases.** An odd one, such as 9.7, ends when the next one
  comes out, and `support_ends` stays `""` until then. An even one, such as 10.2, has
  support for about 24 months, and longer for extra money. Put the first end into
  `support_ends` and the later one into `paid_support_ends`. When Red Hat has published no
  date for the first end, count the 24 months and say so in the `note`. The last minor
  release, such as 8.10, has the support of its major version.
- **Rocky Linux and AlmaLinux** end every minor release when the next one comes out. The
  last one, such as 8.10, has the support of its major version.
- **Kernels of Debian's point releases.** Most kernels are in the archive
  `debian-security`. The one that a release came with, and those of point releases, can be
  in the archive `debian` only. Look in both, and take the earlier date.
- **Dates of FreeBSD's patch releases.** `UPDATING` can be a day early. Take the date that
  the security advisory gives under "Corrected" for the `releng` branch.
- **Files of Windows with an enablement package.** Some releases of Windows, such as 11
  25H2, are an earlier one with a small package that turns features on. `os.version` has the
  new build then, but the files of the system keep the build of the earlier release, with the
  same update number. For such a release, put the build of the earlier one into
  `files_build`, and the support page of the package into the `sources`. That page says
  which versions "share a common core operating system with an identical set of system
  files". When there are several, take the build of the first one. The build of 25H2 is
  26200, but 26H2 has 26100 as well, that of 24H2. 26H1 is a release of its own and has no
  `files_build`. The tests compare the update numbers: releases with the same files have the
  same ones on the same day. So they also find a release that lacks its `files_build`, when
  the file has another one with the same files and a build of the same day.
- **Both architectures.** A kernel with `{arch}` in its name has to exist for amd64 and
  arm64. Otherwise give the build an `arch`.

### Adding a release

1. Add it to its family, in the order of the versions, with its dates and `sources`. For
   Red Hat Enterprise Linux and its rebuilds, also fill in `support_ends` of the minor
   release before it, if that ends now. An Ubuntu without long-term support gets
   `"interim": true`. A new major version of these also needs an entry
   in `lines`, with an end of support. When the vendor has not published that date, count
   the support that it promises for a major version from the day of the release, and add
   the page that says so to the `sources` of the entry.
2. For Linux, FreeBSD, OpenBSD and Solaris, add its programs. Tests fail for each one that
   has no values on the release, and [Adding a release](programs.md#adding-a-release) says
   what to look up.
3. Add its builds. With an empty list, `[]`, the release is in the table, and no machine
   runs it.
4. For Windows, look up whether the release is an earlier one with an enablement package,
   and set [`files_build`](#updating-the-releases) if so.
5. Machines run the new release from then on. For Linux,
   [record its Samba](#recording-samba-values), which a test asks for. For Windows Server,
   check that `notEverywhere` in `domain_type.go` still has the right systems. The
   releases before it stay available through `environment.os_mix`.
6. Go on with step 4 of [updating](#updating-the-releases).

### Recording Samba values

Any environment can have a [Samba domain](environment.md#samba-domains), with any of the
distributions. So the newest release of each needs values that were recorded on a real
domain controller, and a test fails without them. To record a release:

1. Install it on a machine of its own, with the newest updates, and set up a domain with
   `samba-tool domain provision`. Red Hat's packages leave the domain controller out.
   There, build the source package of Rocky Linux with that role.
2. Start the controller, and let it run without clients for some hours.
3. Record what `samba --version` says, the path of the `samba` program, and the systemd
   units of Samba, chrony and the OpenSSH server with their descriptions. Record the
   account that chrony runs as, and whether the OpenSSH server runs without a connection.
   Record the subject, the alternative names, the serial number and the start of the
   certificate in `/var/lib/samba/private/tls/cert.pem`. They are a row of
   `sambaReleases` in `internal/datagen/samba.go`. The version of the OS there is the
   `os.version` of the release, such as `22.04.5`. A new minor or point release needs a
   row of its own, and can share one only when it has the same version of Samba.
4. Record each process of the controller in the order of their start: its name, its
   command line, its parent, its resident and virtual memory, its open files, and its
   processor time and disk traffic per second. They are an entry of `sambaControllers` in
   `generator/hostmetrics/samba_programs.go`, by the name and version of the release. The
   entries there show the form.
5. Add the release to the table of [Samba domains](environment.md#samba-domains), add what
   you recorded to `sambaRecordings` in the tests of both packages, and run
   `go test ./internal/datagen ./generator/hostmetrics`.

### The format of the file

The tests fail when a release has no date or no source, when a major version has no end of
support, when a build is out of order or fits no machine, or when something is newer than
the file.

The file is a list of families, each with its releases from the oldest to the newest, and
each release with its builds. What a build says itself goes before what its release says,
and that goes before what the family says. Only the architectures of a build do not replace
those of its release, but have to be among them.

| Field | Where | Meaning |
|-------|-------|---------|
| `as_of` | file | The day from which ages count |
| `id` | family, line, release | The name in this document |
| `os` | family | The [OS type](datagen.md#the-ostype-set) |
| `name`, `version`, `build`, `description` | family, release, build | What becomes `os.name`, `os.version`, `os.build_id` and `os.description`. A `description` can hold `{version}`, `{build}` and `{label}`, and a `build` can hold `{arch}`. A family has only `name` and `description` of these, and a build only `version` and `build` |
| `files_build` | release | The build that the files of a Windows have, when it is not that of the system. `wel` writes it |
| `build_arch` | family | How the vendor spells an architecture in `{arch}` |
| `arch` | family, release, build | The architectures it runs on, as a list. Without it, amd64 and arm64. A build has a single one, or none when it is for all of its release |
| `released`, `support_ends`, `paid_support_ends` | line, release | Dates such as `2026-12-25`. `support_ends` can be `""`, for a release only, when the vendor has not published it. With a `paid_support_ends`, it cannot. A line always needs a `support_ends`, see [adding a release](#adding-a-release) |
| `lines`, `line` | family, release | Major versions whose minor ones replace each other |
| `order` | family | `released` when versions do not sort by number |
| `interim` | release | A release of Ubuntu between two with long-term support. It never counts as the newest one, so machines run it only when `environment.os_mix` names it |
| `listed_only` | family | Machines run it only when `environment.os_mix` lists it |
| `date`, `label` | build | When it came out, and its name in the `description` |
| `build_unknown` | family | The vendor does not publish build numbers |
| `sources` | line, release | Where the values come from |
| `note` | release | What a reader should know |

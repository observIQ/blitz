package hostmetrics

import (
	"slices"
	"strings"
	"testing"

	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
)

// The packages of each release decide how its programs are started. A command that is
// empty here is one that no record of a real machine has.
func TestLinuxProgramsFitTheRelease(t *testing.T) {
	const (
		issue    = "--issue-file=/etc/issue:/etc/issue.d:/run/issue.d:/usr/lib/issue.d "
		listener = "sshd: /usr/sbin/sshd -D [listener] 0 of 10-100 startups"
		onDemand = "none" // systemd starts it for a connection
		bus      = " --system --address=systemd: --nofork --nopidfile --systemd-activation --syslog-only"
		broker   = "/usr/bin/dbus-broker-launch --scope system --audit"
	)
	for _, tc := range []struct {
		name, version             string
		agetty, udevd, ssh, dbus  string // command lines
		udevdPath, cron, cronPath string
		udevdGroup                string // "" where the old control groups are in use
	}{
		{"Ubuntu", "20.04.6", `/sbin/agetty -o -p -- \u --noclear tty1 linux`, "/lib/systemd/systemd-udevd", listener, "/usr/bin/dbus-daemon" + bus, "/usr/lib/systemd/systemd-udevd", "/usr/sbin/cron -f", "/usr/sbin/cron", ""},
		{"Ubuntu", "22.04.5", `/sbin/agetty -o -p -- \u --noclear tty1 linux`, "/lib/systemd/systemd-udevd", listener, "@dbus-daemon" + bus, "/usr/bin/udevadm", "/usr/sbin/cron -f -P", "/usr/sbin/cron", "systemd-udevd.service"},
		{"Ubuntu", "24.04.3", `/sbin/agetty -o -p -- \u --noclear - linux`, "/usr/lib/systemd/systemd-udevd", onDemand, "@dbus-daemon" + bus, "/usr/bin/udevadm", "/usr/sbin/cron -f -P", "/usr/sbin/cron", "systemd-udevd.service/udev"},
		{"Ubuntu", "25.10", `/sbin/agetty -o -- \u --noreset --noclear - linux`, "/usr/lib/systemd/systemd-udevd", onDemand, "@dbus-daemon" + bus, "/usr/bin/udevadm", "/usr/sbin/cron -f -P", "/usr/sbin/cron", "systemd-udevd.service/udev"},
		{"Ubuntu", "26.04", `/usr/sbin/agetty --noreset --noclear ` + issue + `- linux`, "/usr/lib/systemd/systemd-udevd", onDemand, "@dbus-daemon" + bus, "/usr/bin/udevadm", "/usr/sbin/cron -f -P", "/usr/sbin/cron", "systemd-udevd.service/udev"},
		{"Ubuntu", "26.10", `/usr/sbin/agetty --noreset --noclear - linux`, "/usr/lib/systemd/systemd-udevd", onDemand, broker, "/usr/bin/udevadm", "/usr/sbin/cron -f -P", "/usr/sbin/cron", "systemd-udevd.service/udev"},
		{"Debian GNU/Linux", "11", `/sbin/agetty -o -p -- \u --noclear tty1 linux`, "/lib/systemd/systemd-udevd", listener, "/usr/bin/dbus-daemon" + bus, "/usr/bin/udevadm", "/usr/sbin/cron -f", "/usr/sbin/cron", "systemd-udevd.service"},
		{"Debian GNU/Linux", "12", `/sbin/agetty -o -p -- \u --noclear - linux`, "/lib/systemd/systemd-udevd", listener, "/usr/bin/dbus-daemon" + bus, "/usr/bin/udevadm", "/usr/sbin/cron -f", "/usr/sbin/cron", "systemd-udevd.service"},
		{"Debian GNU/Linux", "13", `/sbin/agetty -o -- \u --noreset --noclear - linux`, "/usr/lib/systemd/systemd-udevd", listener, "/usr/bin/dbus-daemon" + bus, "/usr/bin/udevadm", "/usr/sbin/cron -f", "/usr/sbin/cron", "systemd-udevd.service/udev"},
		{"Red Hat Enterprise Linux", "8.10", `/sbin/agetty -o -p -- \u --noclear tty1 linux`, "/usr/lib/systemd/systemd-udevd", "", "/usr/bin/dbus-daemon" + bus, "/usr/lib/systemd/systemd-udevd", "/usr/sbin/crond -n", "/usr/sbin/crond", ""},
		{"Rocky Linux", "9.6", `/sbin/agetty -o -p -- \u --noclear - linux`, "/usr/lib/systemd/systemd-udevd", listener, broker, "/usr/bin/udevadm", "/usr/sbin/crond -n", "/usr/sbin/crond", "systemd-udevd.service"},
		{"AlmaLinux", "10.0", `/sbin/agetty -o -- \u --noreset --noclear - linux`, "/usr/lib/systemd/systemd-udevd", listener, broker, "/usr/bin/udevadm", "/usr/sbin/crond -n", "/usr/sbin/crond", "systemd-udevd.service/udev"},
		{"Fedora Linux", "42", `/sbin/agetty -o -- \u --noreset --noclear - linux`, "/usr/lib/systemd/systemd-udevd", listener, broker, "/usr/bin/udevadm", "/usr/sbin/crond -n", "/usr/bin/crond", "systemd-udevd.service/udev"},
		{"Fedora Linux", "43", `/sbin/agetty --noreset --noclear ` + issue + `- linux`, "/usr/lib/systemd/systemd-udevd", listener, broker, "/usr/bin/udevadm", "/usr/sbin/crond -n", "/usr/bin/crond", "systemd-udevd.service/udev"},
		{"Fedora Linux", "44", `/usr/sbin/agetty --noreset --noclear ` + issue + `- linux`, "/usr/lib/systemd/systemd-udevd", listener, broker, "/usr/bin/udevadm", "/usr/sbin/crond -n", "/usr/bin/crond", "systemd-udevd.service/udev"},
		{"Fedora Linux", "45", `/usr/sbin/agetty --noreset --noclear - linux`, "/usr/lib/systemd/systemd-udevd", listener, broker, "/usr/bin/udevadm", "/usr/sbin/crond -n", "/usr/bin/crond", "systemd-udevd.service/udev"},
	} {
		t.Run(tc.name+" "+tc.version, func(t *testing.T) {
			s := machineWith("ubuntu", "h", []string{"sshd", "cron", "rsyslog"}, nil)
			s.OSInfo = datagen.OSInfo{Type: datagen.OSLinux, Name: tc.name, Version: tc.version}
			ps := newRig(t, environmentOf(s), s).processes()
			command := func(name string) string { return only(t, ps, name).text("process.command_line") }
			path := func(name string) string { return only(t, ps, name).text("process.executable.path") }
			launcher, cron := "dbus-daemon", "cron"
			if tc.dbus == broker {
				launcher = "dbus-broker-launch"
			}
			if strings.Contains(tc.cron, "crond") {
				cron = "crond"
			}
			require.Equal(t, tc.agetty, command("agetty"))
			require.Equal(t, tc.udevd, command("systemd-udevd"))
			if tc.ssh == onDemand {
				require.Empty(t, named(ps, "sshd"))
			} else {
				require.Equal(t, tc.ssh, command("sshd"))
			}
			require.Equal(t, tc.dbus, command(launcher))
			account := "dbus"
			if s.OSInfo.DebianFamily() {
				account = "messagebus"
			}
			for _, p := range slices.Concat(named(ps, launcher), named(ps, "dbus-broker")) {
				require.Equal(t, account, p.text("process.owner"))
				if tc.udevdGroup != "" {
					unit := map[bool]string{true: "dbus-broker.service", false: "dbus.service"}[tc.dbus == broker]
					require.Equal(t, "0::/system.slice/"+unit, p.text("process.cgroup"))
				}
			}
			require.Equal(t, tc.cron, command(cron))
			require.Equal(t, tc.udevdPath, path("systemd-udevd"))
			require.Equal(t, tc.cronPath, path(cron))
			require.Equal(t, strings.Replace(tc.cronPath, cron, "agetty", 1), path("agetty"))
			group := ""
			if tc.udevdGroup != "" {
				group = "0::/system.slice/" + tc.udevdGroup
			}
			require.Equal(t, group, only(t, ps, "systemd-udevd").text("process.cgroup"))
		})
	}
}

// The hosts of Xen and AHV have dbus-daemon, whatever release of Red Hat they count as.
func TestMessageBusOfHypervisors(t *testing.T) {
	for _, release := range []string{"xen", "ahv"} {
		s := machineWith(release, "h", nil, nil)
		ps := newRig(t, environmentOf(s), s).processes()
		require.Empty(t, named(ps, "dbus-broker"))
		bus := only(t, ps, "dbus-daemon")
		require.Equal(t, "dbus", bus.text("process.owner"))
		require.Empty(t, bus.text("process.command_line"))
	}
}

// TestPagesOfRedHat8 pins that its kernel for arm64 has larger pages than the later ones.
func TestPagesOfRedHat8(t *testing.T) {
	for _, c := range []struct {
		name, version string
		arch          datagen.Arch
		page          int64
	}{
		{"Red Hat Enterprise Linux", "8.10", datagen.ArchARM64, 65536},
		{"Rocky Linux", "8.10", datagen.ArchARM64, 65536},
		{"AlmaLinux", "8.10", datagen.ArchARM64, 65536},
		{"CentOS Linux", "8", datagen.ArchARM64, 65536},
		{"AlmaLinux", "8.10", datagen.ArchAMD64, 4096},
		{"AlmaLinux", "9.6", datagen.ArchARM64, 4096},
	} {
		s := machineWith("rhel", "h", nil, nil)
		s.OSInfo.Name, s.OSInfo.Version, s.Arch = c.name, c.version, c.arch
		var all int64 // the bits that any value has
		for _, p := range newRig(t, environmentOf(s), s).processes() {
			all |= int64(p.values["process.memory.usage"]) | int64(p.values["process.memory.virtual"])
		}
		require.Equalf(t, c.page, all&-all, "%s %s on %s", c.name, c.version, c.arch)
	}
}

// Red Hat 8 is the last release before systemd 243, which raises the limit on process IDs.
func TestProcessIDsFitTheRelease(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		cores         int
		last          int64
	}{
		{"Ubuntu", "20.04.6", 4, 4194303},
		{"Debian GNU/Linux", "11", 4, 4194303},
		{"Red Hat Enterprise Linux", "8.10", 4, 32767},
		{"Rocky Linux", "8.10", 64, 65535},
		{"CentOS Linux", "8", 64, 65535},
		{"AlmaLinux", "9.6", 4, 4194303},
	} {
		t.Run(tc.name+" "+tc.version, func(t *testing.T) {
			r := busyRig(t, datagen.OSInfo{Type: datagen.OSLinux, Name: tc.name, Version: tc.version}, datagen.ArchAMD64, tc.cores, 1)
			r.checkIDs(false)
			require.Equal(t, tc.last, r.machine.host.pids.last)
			r.machine.pid = tc.last - 60
			for range 3 {
				r.restart(datagen.AppPostgreSQL)
				r.checkIDs(true)
			}
			require.Less(t, r.machine.pid, tc.last-60)
		})
	}
}

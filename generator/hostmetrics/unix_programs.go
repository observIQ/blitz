package hostmetrics

import (
	"strconv"

	"github.com/observiq/blitz/internal/datagen"
)

// daemon is a program of one process that takes no notable load.
func daemon(path, owner string, resident float64, args ...string) program {
	return func(*host, load) []processSpec {
		return []processSpec{{
			path: path, args: args, owner: owner, residentMiB: resident, virtualMiB: resident*3 + 8,
			threads: 1, files: 9, idle: work{user: 3e-6, system: 6e-6, write: 4},
		}}
	}
}

// macOSCatalog holds the daemons whose launchd files Apple publishes. launchd
// starts the SSH server only for a connection, and nobody is logged in, so no
// desktop application runs.
var macOSCatalog = &catalog{
	system: []string{"launchd", "syslogd", "configd", "notifyd", "diskarbitrationd"},
	programs: map[string]program{
		"launchd":          daemon("/sbin/launchd", "root", 16),
		"syslogd":          daemon("/usr/sbin/syslogd", "root", 1.8),
		"configd":          daemon("/usr/libexec/configd", "root", 7),
		"notifyd":          daemon("/usr/sbin/notifyd", "root", 0.9),
		"diskarbitrationd": daemon("/usr/libexec/diskarbitrationd", "root", 3),
	},
}

// freeBSDCatalog has no pf: the firewall is in the kernel.
var freeBSDCatalog = &catalog{
	system:     []string{"init", "devd", "syslogd", "cron", "getty"},
	standalone: []string{"sshd"},
	programs: map[string]program{
		"init":    daemon("/sbin/init", "root", 1.2),
		"devd":    daemon("/sbin/devd", "root", 1.6),
		"syslogd": daemon("/usr/sbin/syslogd", "root", 2.7, "-s"),
		"cron":    daemon("/usr/sbin/cron", "root", 2.3, "-s"),
		"ntpd": daemon("/usr/sbin/ntpd", "ntpd", 5.5,
			"-p", "/var/db/ntp/ntpd.pid", "-c", "/etc/ntp.conf", "-f", "/var/db/ntp/ntpd.drift"),
		"getty": func(*host, load) []processSpec {
			var out []processSpec
			for n := range 8 {
				out = append(out, processSpec{
					path: "/usr/libexec/getty", args: []string{"Pc", "ttyv" + strconv.Itoa(n)}, owner: "root",
					residentMiB: 0.95, virtualMiB: 12, threads: 1, files: 4,
				})
			}
			return out
		},
		"sshd": func(*host, load) []processSpec {
			return []processSpec{{
				path: "/usr/sbin/sshd", title: "sshd: /usr/sbin/sshd [listener] 0 of 10-100 startups", owner: "root",
				residentMiB: 8, virtualMiB: 21, threads: 1, files: 7, idle: work{user: 1e-6, system: 1e-6},
			}}
		},
		datagen.AppNginx: func(h *host, _ load) []processSpec {
			p := h.program(datagen.AppNginx)
			return nginxProcesses(h, processSpec{path: p.Path, owner: "root"}, p.Path, p.Account)
		},
		datagen.AppPostgreSQL: func(h *host, l load) []processSpec {
			p := h.program(datagen.AppPostgreSQL)
			return postgresProcesses(h, l, processSpec{path: p.Path, args: []string{"-D", p.Data}, owner: p.Account}, "", p.Major(), false)
		},
	},
}

var aixCatalog = &catalog{
	system:     []string{"init", "syncd", "errdemon", "srcmstr", "cron"},
	standalone: []string{"syslogd", "sshd"},
	programs: map[string]program{
		"init":     daemon("/etc/init", "root", 0.7),
		"syncd":    daemon("/usr/sbin/syncd", "root", 0.5, "60"),
		"errdemon": daemon("/usr/lib/errdemon", "root", 0.8),
		"cron":     daemon("/usr/sbin/cron", "root", 0.7),
		"srcmstr":  daemon("/usr/sbin/srcmstr", "root", 1.3),
		"syslogd":  resourceDaemon("/usr/sbin/syslogd", 0.4),
		"inetd":    resourceDaemon("/usr/sbin/inetd", 1),
		"xntpd":    resourceDaemon("/usr/sbin/xntpd", 1.4),
		"qdaemon":  resourceDaemon("/usr/sbin/qdaemon", 0.6),
		"sshd":     resourceDaemon("/usr/sbin/sshd", 2.6),
		"java": func(*host, load) []processSpec {
			return []processSpec{javaProcess("/usr/java8_64/bin/java", "")}
		},
		"IBM Db2": func(_ *host, l load) []processSpec {
			// The watchdog starts the engine, which starts the processes that
			// check passwords.
			out := []processSpec{
				{name: "db2wdog", owner: "root", noCommand: true, residentMiB: 28, virtualMiB: 60, threads: 5, files: 12, idle: work{user: 1e-5, system: 1e-5}},
				{
					name: "db2sysc", owner: "db2inst1", noCommand: true, parent: 1, residentMiB: 380, share: 0.2, virtualMiB: 900,
					threads: 44 + len(l.clients)*connectionsPerPeer, files: 80,
					idle: work{user: 2e-3, system: 9e-4, write: 1500}, each: work{user: 6e-4, system: 1.5e-4, read: 4096, write: 8192},
				},
			}
			for range 3 {
				out = append(out, processSpec{name: "db2ckpwd", owner: "root", noCommand: true, parent: 2, residentMiB: 9, virtualMiB: 40, threads: 1, files: 8})
			}
			return out
		},
	},
	aliases:  map[string]string{"IBM Java": "java"},
	runtimes: []string{"java"},
}

// resourceDaemon is a daemon under the System Resource Controller. Its
// arguments are in the controller's database, which no source lists.
func resourceDaemon(path string, resident float64) program {
	p := daemon(path, "root", resident)
	return func(h *host, l load) []processSpec {
		out := p(h, l)
		out[0].under, out[0].noCommand = "srcmstr", true
		return out
	}
}

package hostmetrics

import (
	"cmp"
	"strings"

	"github.com/observiq/blitz/internal/datagen"
)

// linuxCatalog returns the catalog of a Linux flavor. The hypervisor hosts run
// the same base system with fewer programs.
func linuxCatalog(os datagen.OSType) *catalog {
	c := &catalog{
		system:   []string{"systemd", "systemd-journald", "systemd-udevd", "dbus", "systemd-logind", "agetty"},
		programs: linuxPrograms,
		aliases: map[string]string{
			"postgresql":                datagen.AppPostgreSQL,
			"docker":                    datagen.AppDocker,
			datagen.AppOpenJDK:          "java",
			datagen.AppNodeJS:           "node",
			datagen.AppApacheHTTPServer: "apache",
			"openstack-nova-compute":    datagen.ProgramNova,
			"samba-ad-dc":               datagen.AppSamba,
			"samba":                     datagen.AppSamba,
			"chrony":                    "chronyd",
			"crond":                     "cron",
			"ssh":                       "sshd",
		},
		runtimes: []string{"java", "node"},
	}
	switch os {
	case datagen.OSXenDom0:
		c.standalone = []string{"xapi", "xenstored", "xenconsoled", "sshd", "chronyd"}
	case datagen.OSNutanixAHV:
		c.standalone = []string{"libvirtd", "sshd", "chronyd"}
	case datagen.OSOpenStackKVM:
		c.standalone = []string{"libvirtd", "nova-compute", "neutron-openvswitch-agent", "sshd", "chronyd"}
		c.collector = "otelcol-contrib"
	default:
		c.standalone = []string{"cron", "rsyslog", "sshd"}
		c.collector = "otelcol-contrib"
	}
	return c
}

var linuxPrograms = map[string]program{
	"systemd":          systemdProcess,
	"systemd-journald": systemdHelper("systemd-journald", "", 14, 4),
	"systemd-udevd":    systemdHelper("systemd-udevd", "udev", 8, 5),
	"systemd-logind":   systemdHelper("systemd-logind", "", 7, 2),
	"dbus":             dbusProcesses,
	"agetty": func(h *host, _ load) []processSpec {
		argv0 := "/sbin/agetty"
		if h.systemd >= 259 {
			argv0 = "/usr/sbin/agetty"
		}
		return []processSpec{{
			path: "/usr/sbin/agetty", argv0: argv0, args: agettyArgs(h.systemd),
			noCommand: h.hypervisor, owner: "root", unit: "system-getty.slice/getty@tty1.service",
			residentMiB: 0.9, virtualMiB: 6, threads: 1, files: 4,
		}}
	},
	"sshd": func(h *host, _ load) []processSpec {
		if h.ubuntu() && h.systemd >= 251 { // since 22.10, ssh.socket starts it for a connection
			return nil
		}
		p := processSpec{
			args:        []string{"-D"},
			residentMiB: 7.5, virtualMiB: 15, threads: 1, files: 7, idle: work{user: 1e-6, system: 1e-6},
		}
		h.installed(&p, datagen.ProgramSSH)
		switch {
		case h.hypervisor:
		case h.redHat && h.systemd < 247:
			p.noCommand = true // Red Hat 8 adds options from the file of its crypto policy
		default:
			p.title = "sshd: /usr/sbin/sshd -D [listener] 0 of 10-100 startups"
		}
		return []processSpec{p}
	},
	"cron": func(h *host, _ load) []processSpec {
		p := processSpec{
			args:        []string{"-f"},
			residentMiB: 0.95, virtualMiB: 9, threads: 1, files: 6, idle: work{user: 2e-6, system: 4e-6},
		}
		switch {
		case h.redHat:
			p.args = []string{"-n"}
		case h.ubuntu() && h.systemd >= 249:
			p.args = []string{"-f", "-P"}
		}
		return h.installed(&p, datagen.ProgramCron)
	},
	"rsyslog": func(h *host, _ load) []processSpec {
		p := processSpec{
			args:        []string{"-n", "-iNONE"},
			residentMiB: 5, virtualMiB: 217, threads: 4, files: 9, idle: work{user: 5e-5, system: 5e-5, write: 180},
		}
		if h.redHat {
			p.args = []string{"-n"}
		}
		return h.installed(&p, datagen.ProgramSyslog)
	},
	"NetworkManager": func(h *host, _ load) []processSpec {
		return h.installed(&processSpec{
			args:        []string{"--no-daemon"},
			residentMiB: 19, virtualMiB: 260, threads: 3, files: 26, idle: work{user: 4e-5, system: 3e-5, write: 20},
		}, datagen.ProgramNetworkManager)
	},
	"prometheus-node-exporter": func(h *host, _ load) []processSpec {
		return h.installed(&processSpec{
			residentMiB: 22, virtualMiB: 1240, threads: 8, files: 11, idle: work{user: 8e-4, system: 6e-4},
		}, datagen.ProgramNodeExporter)
	},
	datagen.AppSamba: samba,
	"chronyd": func(h *host, _ load) []processSpec {
		return h.installed(&processSpec{
			// The options come from a file that the Red Hat packages fill in.
			noCommand: true, residentMiB: 3.5, virtualMiB: 84, threads: 1, files: 8, idle: work{user: 2e-6, system: 4e-6, write: 1},
		}, datagen.ProgramTime)
	},
	datagen.AppNginx: func(h *host, _ load) []processSpec {
		p := h.program(datagen.AppNginx)
		title := p.Path
		if !h.redHat {
			title += " -g daemon on; master_process on;"
		}
		return nginxProcesses(h, processSpec{path: p.Path, owner: "root", unit: p.Unit + ".service"}, title, p.Account)
	},
	"apache": func(h *host, _ load) []processSpec {
		m := processSpec{
			args:        []string{"-k", "start"},
			residentMiB: 6, virtualMiB: 8, threads: 1, files: 9, idle: work{user: 1e-5, system: 2e-5},
		}
		h.installed(&m, datagen.AppApacheHTTPServer)
		worker, children := m.owner, 2
		m.owner = "root"
		switch {
		case h.redHat:
			m.args, children = []string{"-DFOREGROUND"}, 3
		case h.ubuntu() && h.systemd >= 259: // the apachectl of 26.04
			m.args = append(m.args, "-DFOREGROUND")
		}
		out := []processSpec{m}
		for range children {
			c := m
			c.owner, c.parent = worker, 1
			c.residentMiB, c.virtualMiB = 12, 1210
			c.threads, c.files = 27, 14 // ThreadsPerChild 25, the listener and the main thread
			c.idle, c.each = work{user: 1e-5, system: 2e-5}, work{user: 1.4e-4, system: 1.1e-4, read: 512, write: 220}
			out = append(out, c)
		}
		return out
	},
	datagen.AppPostgreSQL: func(h *host, l load) []processSpec {
		p := h.program(datagen.AppPostgreSQL)
		server := processSpec{path: p.Path, args: []string{"-D", p.Data}, owner: p.Account, unit: p.Unit + ".service"}
		if link := "/usr/bin/postmaster"; p.Path == link { // to this file
			server.name, server.argv0, server.path = "postmaster", link, "/usr/bin/postgres"
		}
		if h.redHat {
			return postgresProcesses(h, l, server, "", p.Major(), true)
		}
		// Each cluster has a unit, a directory and a name, as "16/main".
		cluster := strings.TrimPrefix(p.Data, "/var/lib/postgresql/")
		server.args = append(server.args, "-c", "config_file="+p.Config)
		server.unit = "system-postgresql.slice/postgresql@" + strings.Replace(cluster, "/", "-", 1) + ".service"
		return postgresProcesses(h, l, server, cluster+": ", p.Major(), false)
	},
	datagen.AppMySQL: func(h *host, l load) []processSpec {
		p := processSpec{
			residentMiB: 390, virtualMiB: 1800, threads: 38 + len(l.clients)*connectionsPerPeer, files: 60,
			idle: work{user: 1.5e-3, system: 9e-4, write: 700}, each: work{user: 5e-4, system: 1.5e-4, read: 4096, write: 6000},
		}
		if h.redHat {
			p.args = []string{"--basedir=/usr"}
		}
		return h.installed(&p, datagen.AppMySQL)
	},
	datagen.AppRedis: func(h *host, l load) []processSpec {
		address := "127.0.0.1" // what the packages set
		if l.remote {
			address = "*"
		}
		p := processSpec{
			residentMiB: 14, virtualMiB: 66, threads: 5, files: 12, idle: work{user: 6e-4, system: 6e-4}, each: work{user: 2e-5, system: 3e-5},
		}
		h.installed(&p, datagen.AppRedis)
		p.title = p.path + " " + address + ":6379"
		if !h.redHat {
			p.name, p.path = "redis-server", "/usr/bin/redis-check-rdb" // the name is a link to this file
		}
		return []processSpec{p}
	},
	datagen.AppDocker: func(h *host, _ load) []processSpec {
		p := processSpec{
			args:        []string{"-H", "fd://", "--containerd=/run/containerd/containerd.sock"},
			residentMiB: 74, virtualMiB: 2100, threads: 14, files: 26, idle: work{user: 5e-4, system: 4e-4, write: 60},
		}
		if h.id.OSInfo.Name == "Fedora Linux" {
			p.args = append(p.args, "--selinux-enabled", "--userland-proxy-path", "/usr/bin/docker-proxy", "--init-path", "/usr/bin/tini-static")
		}
		return append([]processSpec{{
			path: "/usr/bin/containerd", owner: "root", unit: "containerd.service",
			residentMiB: 42, virtualMiB: 1750, threads: 12, files: 14, idle: work{user: 7e-4, system: 5e-4, write: 30},
		}}, h.installed(&p, datagen.AppDocker)...)
	},
	"kubernetes": func(*host, load) []processSpec {
		return []processSpec{
			{
				path: "/usr/bin/crio", owner: "root", unit: "crio.service",
				residentMiB: 62, virtualMiB: 2300, threads: 16, files: 40,
				idle: work{user: 6e-3, system: 5e-3, write: 900}, each: work{user: 5e-5, system: 8e-5, write: 260},
			},
			{
				path: "/usr/bin/kubelet", args: []string{
					"--bootstrap-kubeconfig=/etc/kubernetes/bootstrap-kubelet.conf", "--kubeconfig=/etc/kubernetes/kubelet.conf",
					"--config=/var/lib/kubelet/config.yaml",
				}, owner: "root", unit: "kubelet.service",
				residentMiB: 96, virtualMiB: 2050, threads: 18, files: 34,
				idle: work{user: 1.4e-2, system: 9e-3, write: 500}, each: work{user: 7e-5, system: 5e-5},
			},
		}
	},
	"java": func(h *host, _ load) []processSpec {
		return []processSpec{javaProcess(h.program(datagen.AppOpenJDK).Path, "myapp.service")}
	},
	"node": func(h *host, _ load) []processSpec {
		return []processSpec{{
			path: h.program(datagen.AppNodeJS).Path, args: []string{"/var/myapp/server.js"}, owner: "myapp", unit: "myapp-node.service",
			residentMiB: 72, virtualMiB: 1030, threads: 11, files: 22,
			idle: work{user: 5e-4, system: 1.5e-4}, each: work{user: 7e-4, system: 1.2e-4, write: 350},
		}}
	},
	"libvirtd": func(h *host, _ load) []processSpec {
		return h.installed(&processSpec{
			args: []string{"--timeout", "120"}, noCommand: h.id.OSInfo.Type == datagen.OSNutanixAHV,
			residentMiB: 32, virtualMiB: 1600, threads: 20, files: 34, idle: work{user: 3e-4, system: 3e-4},
		}, datagen.ProgramLibvirt)
	},
	"nova-compute": func(h *host, _ load) []processSpec {
		return pythonAgent(h, "nova-compute", datagen.ProgramNova)
	},
	"neutron-openvswitch-agent": func(h *host, _ load) []processSpec {
		// The kernel keeps 15 characters of a script's name.
		return pythonAgent(h, "neutron-openvsw", datagen.ProgramNeutron)
	},
	"xapi":        dom0Daemon("/opt/xensource/bin/xapi", 95, 900, 22, 60, 3e-3),
	"xenstored":   dom0Daemon("/usr/sbin/oxenstored", 12, 40, 1, 40, 5e-4),
	"xenconsoled": dom0Daemon("/usr/sbin/xenconsoled", 0.8, 24, 1, 12, 2e-5),
	"otelcol-contrib": func(*host, load) []processSpec {
		return []processSpec{collectorProcess(processSpec{
			path: "/usr/bin/otelcol-contrib", args: []string{"--config=/etc/otelcol-contrib/config.yaml"},
			owner: "otelcol-contrib", unit: "otelcol-contrib.service",
		})}
	},
}

// program returns a program as the machine's distribution installs it.
func (h *host) program(name string) datagen.Program {
	p, _ := datagen.ProgramOf(h.id.OSInfo, h.id.Arch, name)
	return p
}

// installed completes p with the path, account and unit that the distribution gives the
// named program, and returns it.
func (h *host) installed(p *processSpec, name string) []processSpec {
	from := h.program(name)
	p.path, p.owner, p.unit = from.Path, from.Account, from.Unit+".service"
	return []processSpec{*p}
}

func (h *host) ubuntu() bool { return strings.HasPrefix(h.id.OSInfo.Name, "Ubuntu") }

// agettyArgs returns the arguments in getty@.service, on the first terminal.
func agettyArgs(systemd int) []string {
	switch {
	case systemd < 250:
		return []string{"-o", `-p -- \u`, "--noclear", "tty1", "linux"}
	case systemd < 257:
		return []string{"-o", `-p -- \u`, "--noclear", "-", "linux"}
	case systemd < 258:
		return []string{"-o", `-- \u`, "--noreset", "--noclear", "-", "linux"}
	case systemd < 260:
		return []string{"--noreset", "--noclear", "--issue-file=/etc/issue:/etc/issue.d:/run/issue.d:/usr/lib/issue.d", "-", "linux"}
	default:
		return []string{"--noreset", "--noclear", "-", "linux"}
	}
}

func systemdProcess(h *host, _ load) []processSpec {
	p := processSpec{
		path: "/usr/lib/systemd/systemd", argv0: "/sbin/init", owner: "root", unit: "/init.scope",
		residentMiB: 12, virtualMiB: 165, threads: 1, files: 90, idle: work{user: 6e-5, system: 9e-5, write: 40},
	}
	if h.redHat {
		// The initial RAM disk hands over with the number of a file descriptor,
		// which no source fixes.
		p.argv0, p.noCommand = "", true
	}
	return []processSpec{p}
}

func systemdHelper(name, subgroup string, resident float64, files int) program {
	return func(h *host, _ load) []processSpec {
		p := processSpec{
			path: "/usr/lib/systemd/" + name, owner: "root", unit: name + ".service",
			residentMiB: resident, virtualMiB: resident + 24, threads: 1, files: 14 + files, idle: work{user: 1e-5, system: 2e-5},
		}
		if !h.redHat && h.systemd < 255 {
			p.argv0 = "/lib/systemd/" + name
		}
		if name == "systemd-journald" {
			p.idle.write = 260
		}
		if name == "systemd-udevd" && h.systemd >= 247 { // a link to this file since then
			p.name, p.argv0, p.path = name, cmp.Or(p.argv0, p.path), "/usr/bin/udevadm"
		}
		if subgroup != "" && h.systemd >= 254 { // the first with DelegateSubgroup=
			p.unit += "/" + subgroup
		}
		return []processSpec{p}
	}
}

// dbusProcesses returns the message bus: dbus-broker on the Red Hat distributions since 9 and
// on Ubuntu since 26.10, dbus-daemon elsewhere.
func dbusProcesses(h *host, _ load) []processSpec {
	idle := work{user: 2e-5, system: 2e-5}
	if h.hypervisor { // little is known of its programs
		return []processSpec{{
			path: "/usr/bin/dbus-daemon", noCommand: true, owner: "dbus", unit: "dbus.service",
			residentMiB: 4.4, virtualMiB: 9, threads: 1, files: 22, idle: idle,
		}}
	}
	bus := h.program(datagen.ProgramBus)
	if bus.Unit == "dbus-broker" {
		launcher := h.installed(&processSpec{
			args:        []string{"--scope", "system", "--audit"},
			residentMiB: 3.6, virtualMiB: 10, threads: 1, files: 9, idle: work{user: 1e-6, system: 1e-6},
		}, datagen.ProgramBus)
		return append(launcher, processSpec{
			path: "/usr/bin/dbus-broker", noCommand: true, owner: bus.Account, unit: launcher[0].unit, parent: 1,
			residentMiB: 2.4, virtualMiB: 5, threads: 1, files: 24, idle: idle,
		})
	}
	p := processSpec{
		args:        []string{"--system", "--address=systemd:", "--nofork", "--nopidfile", "--systemd-activation", "--syslog-only"},
		residentMiB: 4.4, virtualMiB: 9, threads: 1, files: 22, idle: idle,
	}
	if h.ubuntu() && h.systemd >= 249 {
		p.argv0 = "@dbus-daemon"
	}
	return h.installed(&p, datagen.ProgramBus)
}

// pythonAgent is an OpenStack agent. It is a Python script, and the interpreter
// and options differ between the distributions.
func pythonAgent(h *host, name, program string) []processSpec {
	p := h.program(program)
	return []processSpec{{
		name: name, noCommand: true, owner: p.Account, unit: p.Unit + ".service",
		residentMiB: 135, virtualMiB: 2100, threads: 24, files: 26, idle: work{user: 6e-3, system: 9e-4, write: 220},
	}}
}

func dom0Daemon(path string, resident, virtual float64, threads, files int, cpu float64) program {
	return func(*host, load) []processSpec {
		return []processSpec{{
			path: path, noCommand: true, owner: "root",
			residentMiB: resident, virtualMiB: virtual, threads: threads, files: files, idle: work{user: cpu, system: cpu / 2},
		}}
	}
}

// collectorProcess fills in what the collector uses. It reads the telemetry of
// the other programs, so its load is theirs.
func collectorProcess(p processSpec) processSpec {
	p.residentMiB, p.virtualMiB, p.threads, p.files = 145, 1500, 15, 24
	p.idle, p.each = work{user: 3e-3, system: 2e-3}, work{user: 4e-5, system: 1e-5, read: 300}
	return p
}

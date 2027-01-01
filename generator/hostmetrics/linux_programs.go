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
			"postgresql":                  datagen.AppPostgreSQL,
			"docker":                      "Docker Engine",
			"OpenJDK Runtime Environment": "java",
			"Node.js":                     "node",
			datagen.AppApacheHTTPServer:   "apache",
			"openstack-nova-compute":      "nova-compute",
			"samba-ad-dc":                 datagen.AppSamba,
			"samba":                       datagen.AppSamba,
			"chrony":                      "chronyd",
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
		// Since systemd 250 the unit reads the terminal from standard input.
		line := []string{"--noclear", "tty1"}
		if strings.HasPrefix(h.id.OSInfo.Version, "12") || h.modernRedHat() {
			line = []string{"--noclear", "-"}
		}
		return []processSpec{{
			path: "/usr/sbin/agetty", argv0: "/sbin/agetty", args: append([]string{"-o", `-p -- \u`}, append(line, "linux")...),
			noCommand: !h.slices, owner: "root", unit: "system-getty.slice/getty@tty1.service",
			residentMiB: 0.9, virtualMiB: 6, threads: 1, files: 4,
		}}
	},
	"sshd": func(h *host, _ load) []processSpec {
		p := processSpec{
			path: "/usr/sbin/sshd", args: []string{"-D"}, owner: "root", unit: "ssh.service",
			residentMiB: 7.5, virtualMiB: 15, threads: 1, files: 7, idle: work{user: 1e-6, system: 1e-6},
		}
		if h.redHat {
			p.unit = "sshd.service"
		}
		if h.id.OSInfo.Type != datagen.OSXenDom0 && h.id.OSInfo.Type != datagen.OSNutanixAHV {
			p.title = "sshd: /usr/sbin/sshd -D [listener] 0 of 10-100 startups"
		}
		return []processSpec{p}
	},
	"cron": func(h *host, _ load) []processSpec {
		p := processSpec{
			path: "/usr/sbin/cron", args: []string{"-f"}, owner: "root", unit: "cron.service",
			residentMiB: 0.95, virtualMiB: 9, threads: 1, files: 6, idle: work{user: 2e-6, system: 4e-6},
		}
		switch {
		case h.redHat:
			p.path, p.args, p.unit = "/usr/sbin/crond", []string{"-n"}, "crond.service"
		case strings.HasPrefix(h.id.OSInfo.Name, "Ubuntu"):
			p.args = []string{"-f", "-P"}
		}
		return []processSpec{p}
	},
	"rsyslog": func(h *host, _ load) []processSpec {
		p := processSpec{
			path: "/usr/sbin/rsyslogd", args: []string{"-n", "-iNONE"}, owner: "root", unit: "rsyslog.service",
			residentMiB: 5, virtualMiB: 217, threads: 4, files: 9, idle: work{user: 5e-5, system: 5e-5, write: 180},
		}
		switch {
		case h.redHat:
			p.args = []string{"-n"}
		case strings.HasPrefix(h.id.OSInfo.Name, "Ubuntu"):
			p.owner = "syslog"
		}
		return []processSpec{p}
	},
	"NetworkManager": func(*host, load) []processSpec {
		return []processSpec{{
			path: "/usr/sbin/NetworkManager", args: []string{"--no-daemon"}, owner: "root", unit: "NetworkManager.service",
			residentMiB: 19, virtualMiB: 260, threads: 3, files: 26, idle: work{user: 4e-5, system: 3e-5, write: 20},
		}}
	},
	"prometheus-node-exporter": func(*host, load) []processSpec {
		return []processSpec{{
			path: "/usr/bin/prometheus-node-exporter", owner: "prometheus", unit: "prometheus-node-exporter.service",
			residentMiB: 22, virtualMiB: 1240, threads: 8, files: 11, idle: work{user: 8e-4, system: 6e-4},
		}}
	},
	datagen.AppSamba: samba,
	"chronyd": func(h *host, _ load) []processSpec {
		p := processSpec{
			path: "/usr/sbin/chronyd", owner: "chrony", unit: "chronyd.service",
			// The options come from a file that the Red Hat packages fill in.
			noCommand: true, residentMiB: 3.5, virtualMiB: 84, threads: 1, files: 8, idle: work{user: 2e-6, system: 4e-6, write: 1},
		}
		if !h.redHat {
			p.owner, p.unit = "_chrony", "chrony.service"
		}
		return []processSpec{p}
	},
	datagen.AppNginx: func(h *host, _ load) []processSpec {
		m := processSpec{path: "/usr/sbin/nginx", owner: "root", unit: "nginx.service"}
		if h.redHat {
			return nginxProcesses(h, m, "/usr/sbin/nginx", "nginx")
		}
		return nginxProcesses(h, m, "/usr/sbin/nginx -g daemon on; master_process on;", "www-data")
	},
	"apache": func(h *host, _ load) []processSpec {
		m := processSpec{
			path: "/usr/sbin/apache2", args: []string{"-k", "start"}, owner: "root", unit: "apache2.service",
			residentMiB: 6, virtualMiB: 8, threads: 1, files: 9, idle: work{user: 1e-5, system: 2e-5},
		}
		worker, children := "www-data", 2
		if h.redHat {
			m.path, m.args, m.unit = "/usr/sbin/httpd", []string{"-DFOREGROUND"}, "httpd.service"
			worker, children = "apache", 3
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
		if h.redHat {
			return postgresProcesses(h, l, processSpec{
				path: "/usr/pgsql-16/bin/postgres", args: []string{"-D", "/var/lib/pgsql/16/data/"},
				owner: "postgres", unit: "postgresql-16.service",
			}, "", true)
		}
		return postgresProcesses(h, l, processSpec{
			path:  "/usr/lib/postgresql/16/bin/postgres",
			args:  []string{"-D", "/var/lib/postgresql/16/main", "-c", "config_file=/etc/postgresql/16/main/postgresql.conf"},
			owner: "postgres", unit: "system-postgresql.slice/postgresql@16-main.service",
		}, "16/main: ", false)
	},
	"MySQL": func(h *host, l load) []processSpec {
		const limit = 151 // max_connections
		p := processSpec{
			path: "/usr/sbin/mysqld", owner: "mysql", unit: "mysql.service",
			residentMiB: 390, virtualMiB: 1800, threads: 38 + l.accepted(limit), files: 60, maxClients: limit,
			idle: work{user: 1.5e-3, system: 9e-4, write: 700}, each: work{user: 5e-4, system: 1.5e-4, read: 4096, write: 6000},
		}
		if h.redHat {
			p.unit = "mysqld.service"
		}
		return []processSpec{p}
	},
	"Redis": func(h *host, l load) []processSpec {
		address := "127.0.0.1" // what the packages set
		if l.remote {
			address = "*"
		}
		p := processSpec{
			path: "/usr/bin/redis-server", title: "/usr/bin/redis-server " + address + ":6379", owner: "redis", unit: "redis-server.service",
			residentMiB: 14, virtualMiB: 66, threads: 5, files: 12, maxClients: 10000, idle: work{user: 6e-4, system: 6e-4}, each: work{user: 2e-5, system: 3e-5},
		}
		if h.redHat {
			p.unit = "redis.service"
		} else {
			p.name, p.path = "redis-server", "/usr/bin/redis-check-rdb" // the name is a link to this file
		}
		return []processSpec{p}
	},
	"Docker Engine": func(*host, load) []processSpec {
		return []processSpec{
			{
				path: "/usr/bin/containerd", owner: "root", unit: "containerd.service",
				residentMiB: 42, virtualMiB: 1750, threads: 12, files: 14, idle: work{user: 7e-4, system: 5e-4, write: 30},
			},
			{
				path: "/usr/bin/dockerd", args: []string{"-H", "fd://", "--containerd=/run/containerd/containerd.sock"}, owner: "root", unit: "docker.service",
				residentMiB: 74, virtualMiB: 2100, threads: 14, files: 26, idle: work{user: 5e-4, system: 4e-4, write: 60},
			},
		}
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
	"java": func(*host, load) []processSpec {
		return []processSpec{javaProcess("/usr/lib/jvm/java-17-openjdk/bin/java", "myapp.service")}
	},
	"node": func(*host, load) []processSpec {
		return []processSpec{{
			path: "/usr/bin/node", args: []string{"/var/myapp/server.js"}, owner: "myapp", unit: "myapp-node.service",
			residentMiB: 72, virtualMiB: 1030, threads: 11, files: 22,
			idle: work{user: 5e-4, system: 1.5e-4}, each: work{user: 7e-4, system: 1.2e-4, write: 350},
		}}
	},
	"libvirtd": func(h *host, _ load) []processSpec {
		return []processSpec{{
			path: "/usr/sbin/libvirtd", args: []string{"--timeout", "120"}, noCommand: h.id.OSInfo.Type == datagen.OSNutanixAHV, owner: "root", unit: "libvirtd.service",
			residentMiB: 32, virtualMiB: 1600, threads: 20, files: 34, idle: work{user: 3e-4, system: 3e-4},
		}}
	},
	"nova-compute": func(h *host, _ load) []processSpec {
		unit := "nova-compute.service"
		if h.redHat {
			unit = "openstack-" + unit
		}
		return []processSpec{pythonAgent("nova-compute", "nova", unit)}
	},
	"neutron-openvswitch-agent": func(*host, load) []processSpec {
		// The kernel keeps 15 characters of a script's name.
		return []processSpec{pythonAgent("neutron-openvsw", "neutron", "neutron-openvswitch-agent.service")}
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

// modernRedHat reports a Red Hat release with systemd 250 or later.
func (h *host) modernRedHat() bool { return h.redHat && h.slices }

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
		if !h.redHat {
			p.argv0 = "/lib/systemd/" + name
		}
		if name == "systemd-journald" {
			p.idle.write = 260
		}
		if name == "systemd-udevd" && (!h.redHat || h.modernRedHat()) { // a link to this file, but not in systemd 239
			p.name, p.argv0, p.path = name, cmp.Or(p.argv0, p.path), "/usr/bin/udevadm"
		}
		if subgroup != "" && h.id.OSInfo.Name == "Fedora Linux" { // DelegateSubgroup= is from systemd 254
			p.unit += "/" + subgroup
		}
		return []processSpec{p}
	}
}

// dbusProcesses returns the message bus: dbus-broker on the Red Hat
// distributions since 8, dbus-daemon elsewhere.
func dbusProcesses(h *host, _ load) []processSpec {
	idle := work{user: 2e-5, system: 2e-5}
	if h.modernRedHat() {
		return []processSpec{
			{
				path: "/usr/bin/dbus-broker-launch", args: []string{"--scope", "system", "--audit"}, owner: "dbus", unit: "dbus-broker.service",
				residentMiB: 3.6, virtualMiB: 10, threads: 1, files: 9, idle: work{user: 1e-6, system: 1e-6},
			},
			{
				path: "/usr/bin/dbus-broker", noCommand: true, owner: "dbus", unit: "dbus-broker.service", parent: 1,
				residentMiB: 2.4, virtualMiB: 5, threads: 1, files: 24, idle: idle,
			},
		}
	}
	p := processSpec{
		path:  "/usr/bin/dbus-daemon",
		args:  []string{"--system", "--address=systemd:", "--nofork", "--nopidfile", "--systemd-activation", "--syslog-only"},
		owner: "messagebus", unit: "dbus.service", noCommand: !h.slices,
		residentMiB: 4.4, virtualMiB: 9, threads: 1, files: 22, idle: idle,
	}
	if h.redHat {
		p.owner = "dbus"
	}
	if strings.HasPrefix(h.id.OSInfo.Name, "Ubuntu") {
		p.argv0 = "@dbus-daemon"
	}
	return []processSpec{p}
}

// pythonAgent is an OpenStack agent. It is a Python script, and the interpreter
// and options differ between the distributions.
func pythonAgent(name, owner, unit string) processSpec {
	return processSpec{
		name: name, noCommand: true, owner: owner, unit: unit,
		residentMiB: 135, virtualMiB: 2100, threads: 24, files: 26, idle: work{user: 6e-3, system: 9e-4, write: 220},
	}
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

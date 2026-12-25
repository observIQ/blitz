package hostmetrics

import (
	"context"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

const miB = 1 << 20

var bootTime = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// longAgo is a launch after which the machines have been up for a month.
var longAgo = bootTime.Add(-30 * 24 * time.Hour)

// releases names a release of every OS that has processes.
var releases = map[string]datagen.OSInfo{
	"ubuntu":  {Type: datagen.OSLinux, Name: "Ubuntu", Version: "22.04.5"},
	"debian":  {Type: datagen.OSLinux, Name: "Debian GNU/Linux", Version: "12"},
	"rhel":    {Type: datagen.OSLinux, Name: "Red Hat Enterprise Linux", Version: "9.3"},
	"fedora":  {Type: datagen.OSLinux, Name: "Fedora Linux", Version: "39"},
	"kvm":     {Type: datagen.OSOpenStackKVM, Name: "Red Hat Enterprise Linux", Version: "9.4"},
	"xen":     {Type: datagen.OSXenDom0, Name: "XCP-ng", Version: "8.3"},
	"ahv":     {Type: datagen.OSNutanixAHV, Name: "Nutanix AHV", Version: "20230302.103003"},
	"server":  {Type: datagen.OSWindows, Name: "Microsoft Windows Server 2022"},
	"2016":    {Type: datagen.OSWindows, Name: "Microsoft Windows Server 2016"},
	"desktop": {Type: datagen.OSWindows, Name: "Microsoft Windows 11 Pro"},
	"macos":   {Type: datagen.OSMacOS, Name: "macOS", Version: "14.6.1"},
	"freebsd": {Type: datagen.OSFreeBSD, Name: "FreeBSD", Version: "14.1-RELEASE"},
	"aix":     {Type: datagen.OSAIX, Name: "AIX", Version: "7.3"},
}

// machineWith returns a system with software, by name.
func machineWith(release, hostname string, services, applications []string) *datagen.SystemIdentity {
	s := &datagen.SystemIdentity{
		Hostname: hostname, OSInfo: releases[release], Role: datagen.RoleServer, CPUCores: 8, MemoryMB: 32768,
		Interfaces: []datagen.NetworkInterface{{Name: "eth0", IPv4: "10.0.0." + fmt.Sprint(len(hostname))}},
	}
	for _, name := range services {
		s.Services = append(s.Services, &datagen.ServiceIdentity{Name: name, StartType: datagen.StartAutomatic, BinaryPath: `C:\SQL\sqlservr.exe`})
	}
	for _, name := range applications {
		s.Applications = append(s.Applications, &datagen.ApplicationIdentity{Name: name})
	}
	return s
}

func environmentOf(systems ...*datagen.SystemIdentity) *datagen.Environment {
	return &datagen.Environment{Systems: systems}
}

func bind(env *datagen.Environment, s *datagen.SystemIdentity, typ, application string, perSecond int) {
	env.Bind(datagen.Machine{Identity: s}, datagen.GeneratorBinding{
		Type: typ, Application: application, Workers: perSecond, Rate: time.Second,
	})
}

type rig struct {
	*Generator
	t    *testing.T
	cons *mockMetricConsumer
	r    *rand.Rand
}

// newRig returns a generator of env's machine, with the scrapers that share its
// process table, to scrape by hand.
func newRig(t *testing.T, env *datagen.Environment, s *datagen.SystemIdentity, change ...func(*Config)) *rig {
	t.Helper()
	cons := &mockMetricConsumer{}
	cfg := baseCfg(t, cons)
	cfg.Hostname, cfg.Environment, cfg.Identity, cfg.Seed = "", env, s, 7
	cfg.ScraperNames = []string{"process", "processes", "cpu", "memory"}
	cfg.Launched = longAgo
	for _, c := range change {
		c(&cfg)
	}
	g, err := New(cfg)
	require.NoError(t, err)
	require.NotNil(t, g.machine)
	g.machine.now = func() time.Time { return bootTime }
	return &rig{Generator: g, t: t, cons: cons, r: rand.New(rand.NewSource(1))}
}

// next returns the points of the next scrape.
func (r *rig) next() []embed.MetricPoint {
	r.cons.mu.Lock()
	r.cons.points = nil
	r.cons.mu.Unlock()
	r.scrape(r.r)
	return r.cons.Snapshot()
}

// reading is what one scrape says of one process.
type reading struct {
	resource map[string]any
	start    time.Time
	values   map[string]float64 // by metric and attribute value
}

func (p reading) text(key string) string { s, _ := p.resource[key].(string); return s }
func (p reading) name() string           { return p.text("process.executable.name") }
func (p reading) pid() int64             { return p.resource["process.pid"].(int64) }
func (p reading) cpu() float64 {
	return p.values["process.cpu.time/user"] + p.values["process.cpu.time/system"]
}

func value(p embed.MetricPoint) float64 {
	if p.IntValue != nil {
		return float64(*p.IntValue)
	}
	return *p.DoubleValue
}

func key(p embed.MetricPoint) string {
	name := p.Name
	for _, v := range p.Metadata.Attributes {
		name += "/" + v
	}
	return name
}

// readings groups the points of a scrape by process, in table order.
func readings(points []embed.MetricPoint) []reading {
	var out []reading
	at := map[int64]int{}
	for _, p := range points {
		pid, ok := p.Metadata.Resource["process.pid"].(int64)
		if !ok {
			continue
		}
		i, ok := at[pid]
		if !ok {
			i = len(out)
			at[pid] = i
			out = append(out, reading{resource: p.Metadata.Resource, start: p.Metadata.StartTime, values: map[string]float64{}})
		}
		out[i].values[key(p)] = value(p)
	}
	return out
}

// collected are the attributes of a process that the collector's process scraper sends.
var collected = []string{
	"process.pid", "process.parent_pid", "process.executable.name", "process.executable.path",
	"process.command", "process.command_line", "process.owner", "process.cgroup",
}

// processes returns the processes of the next scrape. None of them, in any test, has an
// attribute that the collector does not send.
func (r *rig) processes() []reading {
	r.t.Helper()
	ps := readings(r.next())
	for _, p := range ps {
		for name := range p.resource {
			if strings.HasPrefix(name, "process.") {
				require.Contains(r.t, collected, name, "the collector does not send it, but %s has it", p.name())
			}
		}
	}
	return ps
}

// named returns the processes whose title, command line or name starts with s.
func named(ps []reading, s string) []reading {
	var out []reading
	for _, p := range ps {
		if strings.HasPrefix(p.text("process.command_line"), s) || p.name() == s {
			out = append(out, p)
		}
	}
	return out
}

func only(t *testing.T, ps []reading, s string) reading {
	t.Helper()
	got := named(ps, s)
	require.Len(t, got, 1, s)
	return got[0]
}

func total(ps []reading, of func(reading) float64) float64 {
	sum := 0.0
	for _, p := range ps {
		sum += of(p)
	}
	return sum
}

// TestProcessScraperIsOptIn pins that an empty selection leaves it out.
func TestProcessScraperIsOptIn(t *testing.T) {
	g, err := New(baseCfg(t, &mockMetricConsumer{}))
	require.NoError(t, err)
	require.Len(t, g.scrapers, 8)
	require.Nil(t, g.machine)
}

// TestProcessMetrics pins the metrics of a process as the collector's process
// scraper has them, and what it cannot read on each OS.
func TestProcessMetrics(t *testing.T) {
	type metric struct {
		unit   string
		kind   embed.MetricType
		double bool
	}
	want := map[string]metric{
		"process.cpu.time/user":         {"s", embed.MetricTypeCounter, true},
		"process.cpu.time/system":       {"s", embed.MetricTypeCounter, true},
		"process.cpu.time/wait":         {"s", embed.MetricTypeCounter, true},
		"process.disk.io/read":          {"By", embed.MetricTypeCounter, false},
		"process.disk.io/write":         {"By", embed.MetricTypeCounter, false},
		"process.memory.usage":          {"By", embed.MetricTypeSum, false},
		"process.memory.virtual":        {"By", embed.MetricTypeSum, false},
		"process.threads":               {"{threads}", embed.MetricTypeSum, false},
		"process.open_file_descriptors": {"{count}", embed.MetricTypeSum, false},
	}
	for release, missing := range map[string][]string{
		"ubuntu": nil, "xen": nil, "aix": nil,
		"server":  {"process.cpu.time/wait"},
		"macos":   {"process.disk.io/read", "process.disk.io/write"},
		"freebsd": {"process.open_file_descriptors"},
	} {
		t.Run(release, func(t *testing.T) {
			s := machineWith(release, "h", nil, nil)
			perProcess := map[int64][]string{}
			for _, p := range newRig(t, environmentOf(s), s).next() {
				pid, ok := p.Metadata.Resource["process.pid"].(int64)
				if !ok {
					continue
				}
				perProcess[pid] = append(perProcess[pid], key(p))
				m := want[key(p)]
				assert.Equal(t, m.unit, p.Unit, key(p))
				assert.Equal(t, m.kind, p.Type, key(p))
				assert.Equal(t, m.double, p.DoubleValue != nil, key(p))
				assert.Equal(t, !m.double, p.IntValue != nil, key(p))
				assert.NotEmpty(t, p.Description, key(p))
				assert.True(t, p.Metadata.StartTime.Before(p.Metadata.Timestamp), "starts before the reading")
				for k := range p.Metadata.Attributes {
					assert.Contains(t, []string{"state", "direction"}, k)
				}
			}
			require.NotEmpty(t, perProcess)
			var names []string
			for name := range want {
				if !slices.Contains(missing, name) {
					names = append(names, name)
				}
			}
			for pid, got := range perProcess {
				require.ElementsMatch(t, names, got, "process %d", pid)
			}
		})
	}
}

// TestMemoryComesInPages pins the size of a page, which is larger on a Mac with Apple
// silicon.
func TestMemoryComesInPages(t *testing.T) {
	for name, c := range map[string]struct {
		release string
		arch    datagen.Arch
		page    int64
	}{
		"macos amd64":  {"macos", datagen.ArchAMD64, 4096},
		"macos arm64":  {"macos", datagen.ArchARM64, 16384},
		"ubuntu arm64": {"ubuntu", datagen.ArchARM64, 4096},
		"rhel 9 arm64": {"rhel", datagen.ArchARM64, 4096},
	} {
		t.Run(name, func(t *testing.T) {
			s := machineWith(c.release, "h", nil, nil)
			s.Arch = c.arch
			var all int64 // the bits that any value has
			for _, p := range newRig(t, environmentOf(s), s).processes() {
				for _, metric := range []string{"process.memory.usage", "process.memory.virtual"} {
					require.Positive(t, p.values[metric], p.name())
					all |= int64(p.values[metric])
				}
			}
			require.Equal(t, c.page, all&-all, "the largest size that all are a multiple of")
		})
	}
}

// TestProcessResource pins the attributes of a process: its own map beside the
// host's, with the types of the semantic conventions.
func TestProcessResource(t *testing.T) {
	s := machineWith("rhel", "h", []string{"sshd", "cron"}, []string{"MySQL"})
	r := newRig(t, environmentOf(s), s)
	before := maps.Clone(r.static.Record())
	ps := r.processes()
	require.Equal(t, before, r.static.Record(), "the shared resource never changes")

	cron := only(t, ps, "crond")
	assert.Equal(t, "h", cron.resource["host.name"])
	assert.Equal(t, "/usr/sbin/crond", cron.resource["process.executable.path"])
	assert.Equal(t, "/usr/sbin/crond", cron.resource["process.command"])
	assert.Equal(t, "/usr/sbin/crond -n", cron.resource["process.command_line"])
	assert.NotContains(t, cron.resource, "process.command_args", "the collector does not send it")
	assert.Equal(t, "root", cron.resource["process.owner"])
	assert.Equal(t, "0::/system.slice/crond.service", cron.resource["process.cgroup"])
	assert.Equal(t, int64(1), cron.resource["process.parent_pid"])
	init := only(t, ps, "systemd")
	assert.Equal(t, int64(1), init.pid())
	assert.Equal(t, int64(0), init.resource["process.parent_pid"])
	assert.Equal(t, "0::/init.scope", init.resource["process.cgroup"])

	pids := map[int64]bool{}
	for _, p := range ps {
		require.False(t, pids[p.pid()], "pid %d twice", p.pid())
		pids[p.pid()] = true
	}
}

// TestProgramsPerRelease pins the documented command line, owner and control
// group of programs on each release, and what a release calls them.
func TestProgramsPerRelease(t *testing.T) {
	linux := []string{"sshd", "cron", "rsyslog", "docker", "NetworkManager", "prometheus-node-exporter", "nginx", "postgresql", "chronyd"}
	apps := []string{datagen.AppNginx, datagen.AppApacheHTTPServer, datagen.AppPostgreSQL, "MySQL", "Docker Engine", "OpenJDK Runtime Environment", "Node.js", "Redis"}
	type program struct{ start, owner, cgroup string }
	for release, tc := range map[string]struct {
		services, applications []string
		want                   []program
	}{
		"ubuntu": {linux, apps, []program{
			{"/sbin/init", "root", "0::/init.scope"},
			{`/sbin/agetty -o -p -- \u --noclear tty1 linux`, "root", "0::/system.slice/system-getty.slice/getty@tty1.service"},
			{"/lib/systemd/systemd-udevd", "root", "0::/system.slice/systemd-udevd.service"},
			{"@dbus-daemon --system --address=systemd: --nofork --nopidfile --systemd-activation --syslog-only", "messagebus", "0::/system.slice/dbus.service"},
			{"/usr/sbin/cron -f -P", "root", "0::/system.slice/cron.service"},
			{"/usr/sbin/rsyslogd -n -iNONE", "syslog", "0::/system.slice/rsyslog.service"},
			{"sshd: /usr/sbin/sshd -D [listener] 0 of 10-100 startups", "root", "0::/system.slice/ssh.service"},
			{"nginx: master process /usr/sbin/nginx -g daemon on; master_process on;", "root", "0::/system.slice/nginx.service"},
			{"/usr/lib/postgresql/16/bin/postgres -D /var/lib/postgresql/16/main -c config_file=/etc/postgresql/16/main/postgresql.conf", "postgres", "0::/system.slice/system-postgresql.slice/postgresql@16-main.service"},
			{"postgres: 16/main: checkpointer", "postgres", "0::/system.slice/system-postgresql.slice/postgresql@16-main.service"},
			{"/usr/bin/dockerd -H fd:// --containerd=/run/containerd/containerd.sock", "root", "0::/system.slice/docker.service"},
			{"/usr/bin/redis-server 127.0.0.1:6379", "redis", "0::/system.slice/redis-server.service"},
			{"/usr/bin/otelcol-contrib --config=/etc/otelcol-contrib/config.yaml", "otelcol-contrib", "0::/system.slice/otelcol-contrib.service"},
			{"chronyd", "_chrony", "0::/system.slice/chrony.service"},
		}},
		"debian": {linux, apps, []program{
			{`/sbin/agetty -o -p -- \u --noclear - linux`, "root", "0::/system.slice/system-getty.slice/getty@tty1.service"},
			{"/usr/sbin/cron -f", "root", "0::/system.slice/cron.service"},
			{"/usr/bin/dbus-daemon --system --address=systemd: --nofork --nopidfile --systemd-activation --syslog-only", "messagebus", "0::/system.slice/dbus.service"},
			{"/usr/sbin/rsyslogd -n -iNONE", "root", "0::/system.slice/rsyslog.service"},
			{"/usr/sbin/mysqld", "mysql", "0::/system.slice/mysql.service"},
		}},
		"fedora": {linux, apps, []program{
			{"/usr/lib/systemd/systemd-udevd", "root", "0::/system.slice/systemd-udevd.service/udev"},
			{"/usr/bin/dbus-broker-launch --scope system --audit", "dbus", "0::/system.slice/dbus-broker.service"},
			{"/usr/sbin/crond -n", "root", "0::/system.slice/crond.service"},
			{"nginx: master process /usr/sbin/nginx", "root", "0::/system.slice/nginx.service"},
			{"/usr/pgsql-16/bin/postgres -D /var/lib/pgsql/16/data/", "postgres", "0::/system.slice/postgresql-16.service"},
			{"postgres: logger", "postgres", "0::/system.slice/postgresql-16.service"},
			{"/usr/sbin/mysqld", "mysql", "0::/system.slice/mysqld.service"},
			{"/usr/bin/redis-server 127.0.0.1:6379", "redis", "0::/system.slice/redis.service"},
		}},
		"kvm": {[]string{"libvirtd", "openstack-nova-compute", "neutron-openvswitch-agent"}, nil, []program{
			{"/usr/sbin/libvirtd --timeout 120", "root", "0::/system.slice/libvirtd.service"},
			{"nova-compute", "nova", "0::/system.slice/openstack-nova-compute.service"},
			{"neutron-openvsw", "neutron", "0::/system.slice/neutron-openvswitch-agent.service"},
		}},
		"xen": {[]string{"xapi", "xenstored", "xenconsoled", "chronyd", "sshd"}, nil, []program{
			{"xapi", "root", ""}, {"oxenstored", "root", ""}, {"xenconsoled", "root", ""}, {"chronyd", "chrony", ""}, {"/usr/sbin/sshd -D", "root", ""},
		}},
		"ahv": {[]string{"libvirtd", "frodo", "chronyd"}, nil, []program{{"libvirtd", "root", ""}, {"chronyd", "chrony", ""}}},
		"server": {
			[]string{"W3SVC", "MSSQLSERVER", "EventLog", "WinRM", "CryptSvc", "wuauserv", "Schedule", "BITS", "Spooler", "WinDefend"},
			[]string{"Microsoft SQL Server 2019", ".NET Runtime 8.0", "Microsoft Exchange Server 2019", "Microsoft SharePoint Server 2019", "Windows Server Backup"},
			[]program{
				{"smss.exe", `NT AUTHORITY\SYSTEM`, ""},
				{`C:\Windows\system32\lsass.exe`, `NT AUTHORITY\SYSTEM`, ""},
				{`C:\Windows\System32\svchost.exe -k LocalServiceNetworkRestricted -p`, `NT AUTHORITY\LOCAL SERVICE`, ""},
				{`C:\Windows\System32\svchost.exe -k NetworkService -p`, `NT AUTHORITY\NETWORK SERVICE`, ""},
				{`C:\Windows\System32\svchost.exe -k netsvcs -p`, `NT AUTHORITY\SYSTEM`, ""},
				{`"C:\Program Files\Microsoft SQL Server\MSSQL15.MSSQLSERVER\MSSQL\Binn\sqlservr.exe" -sMSSQLSERVER`, `NT SERVICE\MSSQLSERVER`, ""},
				{"w3wp.exe", `IIS APPPOOL\DefaultAppPool`, ""},
				{"EdgeTransport.exe", `NT AUTHORITY\NETWORK SERVICE`, ""},
				{"OWSTIMER.EXE", "", ""},
				{"MsMpEng.exe", `NT AUTHORITY\SYSTEM`, ""},
			},
		},
		"2016": {[]string{"MSSQLSERVER", "W32Time"}, nil, []program{
			{`C:\Windows\System32\svchost.exe -k LocalService`, `NT AUTHORITY\LOCAL SERVICE`, ""},
			{`"C:\SQL\sqlservr.exe" -sMSSQLSERVER`, `NT SERVICE\MSSQLSERVER`, ""},
		}},
		"desktop": {[]string{"EventLog", "AudioSrv"}, nil, []program{
			{`C:\Windows\System32\svchost.exe -k LocalServiceNetworkRestricted -p -s EventLog`, `NT AUTHORITY\LOCAL SERVICE`, ""},
			{`C:\Windows\System32\svchost.exe -k LocalServiceNetworkRestricted -p -s AudioSrv`, `NT AUTHORITY\LOCAL SERVICE`, ""},
		}},
		"macos": {[]string{"sshd"}, []string{"Xcode"}, []program{{"/sbin/launchd", "root", ""}, {"/usr/sbin/notifyd", "root", ""}}},
		"freebsd": {[]string{"sshd", "pf", "ntpd", "syslogd"}, []string{datagen.AppNginx, datagen.AppPostgreSQL}, []program{
			{"/usr/sbin/syslogd -s", "root", ""},
			{"/usr/libexec/getty Pc ttyv7", "root", ""},
			{"/usr/sbin/ntpd -p /var/db/ntp/ntpd.pid -c /etc/ntp.conf -f /var/db/ntp/ntpd.drift", "ntpd", ""},
			{"nginx: master process /usr/local/sbin/nginx", "root", ""},
			{"/usr/local/bin/postgres -D /var/db/postgres/data16", "postgres", ""},
		}},
		"aix": {[]string{"srcmstr", "syslogd", "inetd", "xntpd", "qdaemon", "sshd"}, []string{"IBM Db2", "IBM Java"}, []program{
			{"/usr/sbin/syncd 60", "root", ""}, {"syslogd", "root", ""}, {"db2wdog", "root", ""}, {"db2sysc", "db2inst1", ""},
			{"/usr/java8_64/bin/java -jar /var/myapp/myapp.jar", "myapp", ""},
		}},
	} {
		t.Run(release, func(t *testing.T) {
			s := machineWith(release, "h", tc.services, tc.applications)
			ps := newRig(t, environmentOf(s), s).processes()
			for _, w := range tc.want {
				p := only(t, ps, w.start)
				if strings.Contains(w.start, " ") {
					assert.Equal(t, w.start, p.text("process.command_line"))
				}
				assert.Equal(t, w.owner, p.text("process.owner"), w.start)
				assert.Equal(t, w.cgroup, p.text("process.cgroup"), w.start)
			}
			for _, p := range ps {
				assert.Equal(t, p.text("process.command_line") == "", p.text("process.command") == "", p.name())
				for k, v := range p.resource {
					assert.NotEqual(t, "", v, "%s of %s", k, p.name())
				}
				if s.OSInfo.Type == datagen.OSWindows {
					assert.Equal(t, ".exe", strings.ToLower(p.name()[len(p.name())-4:]))
					assert.NotContains(t, p.resource, "process.cgroup")
				}
			}
		})
	}
}

// TestProcessParents pins who starts whom.
func TestProcessParents(t *testing.T) {
	parent := func(t *testing.T, ps []reading, p reading) string {
		t.Helper()
		for _, q := range ps {
			if q.pid() == p.resource["process.parent_pid"].(int64) {
				require.False(t, p.start.Before(q.start), "%s starts after its parent", p.name())
				return q.name()
			}
		}
		return ""
	}
	s := machineWith("ubuntu", "h", nil, []string{datagen.AppNginx, datagen.AppPostgreSQL, datagen.AppApacheHTTPServer})
	ps := newRig(t, environmentOf(s), s).processes()
	workers := named(ps, "nginx: worker process")
	require.Len(t, workers, 8, "one per processor")
	master := only(t, ps, "nginx: master process")
	for _, w := range workers {
		assert.Equal(t, master.pid(), w.resource["process.parent_pid"])
		assert.Equal(t, "www-data", w.text("process.owner"))
	}
	assert.Equal(t, "systemd", parent(t, ps, master))
	server := only(t, ps, "/usr/lib/postgresql")
	for _, c := range named(ps, "postgres: ") {
		assert.Equal(t, server.pid(), c.resource["process.parent_pid"])
	}
	assert.Len(t, named(ps, "apache2"), 3)

	s = machineWith("server", "h", []string{"EventLog"}, nil)
	ps = newRig(t, environmentOf(s), s).processes()
	assert.Equal(t, "services.exe", parent(t, ps, only(t, ps, "svchost.exe")))
	assert.Equal(t, "wininit.exe", parent(t, ps, only(t, ps, "services.exe")))
	assert.Equal(t, int64(4), only(t, ps, "smss.exe").resource["process.parent_pid"])
	assert.Empty(t, parent(t, ps, only(t, ps, "wininit.exe")), "its parent has ended")

	s = machineWith("aix", "h", []string{"syslogd"}, []string{"IBM Db2"})
	ps = newRig(t, environmentOf(s), s).processes()
	assert.Equal(t, "srcmstr", parent(t, ps, only(t, ps, "syslogd")))
	assert.Equal(t, "init", parent(t, ps, only(t, ps, "srcmstr")))
	assert.Equal(t, "db2wdog", parent(t, ps, only(t, ps, "db2sysc")))
}

// TestEveryMachineRunsSmallDaemons pins that some processes stay under 1 MiB.
func TestEveryMachineRunsSmallDaemons(t *testing.T) {
	for release := range releases {
		s := machineWith(release, "h", nil, nil)
		small := 0
		for _, p := range newRig(t, environmentOf(s), s).processes() {
			require.Positive(t, p.values["process.memory.usage"], p.name())
			if p.values["process.memory.usage"] < miB {
				small++
			}
		}
		assert.Positive(t, small, release)
	}
}

// TestSoftwareAppearsOnce pins that a program the machine lists as a service
// and as an application, and that a generator speaks for, runs once.
func TestSoftwareAppearsOnce(t *testing.T) {
	s := machineWith("rhel", "h", []string{"postgresql", "nginx", "docker", "systemd-journald"}, []string{datagen.AppPostgreSQL, datagen.AppNginx, "Docker Engine"})
	env := environmentOf(s)
	bind(env, s, "postgres", datagen.AppPostgreSQL, 1)
	bind(env, s, "nginx", datagen.AppNginx, 1)
	bind(env, s, "f5", datagen.AppNginx, 1)
	ps := newRig(t, env, s).processes()
	for _, start := range []string{"/usr/pgsql-16", "nginx: master", "/usr/bin/dockerd", "systemd-journald"} {
		only(t, ps, start)
	}
	s = machineWith("rhel", "h", []string{"sshd"}, []string{datagen.AppPostgreSQL})
	only(t, newRig(t, environmentOf(s), s).processes(), "/usr/pgsql-16")
}

// TestEveryGeneratorHasAProcess pins that each generator on a machine puts its
// load on the program that would emit the telemetry.
func TestEveryGeneratorHasAProcess(t *testing.T) {
	for _, tc := range []struct{ release, typ, application, process string }{
		{"ubuntu", "postgres", datagen.AppPostgreSQL, "postgres: 16/main: postgres"},
		{"ubuntu", "nginx", datagen.AppNginx, "nginx: worker"},
		{"ubuntu", "f5", datagen.AppNginx, "nginx: worker"},
		{"ubuntu", "apache-common", datagen.AppApacheHTTPServer, "apache2"},
		{"ubuntu", "apache-error", datagen.AppApacheHTTPServer, "apache2"},
		{"ubuntu", "kubernetes", "", "crio"},
		{"ubuntu", "kubernetes", "", "/usr/bin/kubelet"},
		{"ubuntu", "json", "", "/usr/lib/jvm"},
		{"rhel", "filegen", "", "/usr/bin/otelcol-contrib"},
		{"server", "wel", "", `C:\Windows\System32\svchost.exe -k LocalServiceNetworkRestricted`},
		{"desktop", "wel", "", `C:\Windows\System32\svchost.exe -k LocalServiceNetworkRestricted -p -s EventLog`},
		{"server", "traces", "", "dotnet.exe"},
		{"aix", "fix", "", "/usr/java8_64"},
	} {
		t.Run(tc.release+" "+tc.typ+" "+tc.process, func(t *testing.T) {
			apps := []string{datagen.AppNginx, datagen.AppPostgreSQL, datagen.AppApacheHTTPServer, "OpenJDK Runtime Environment", ".NET Runtime 8.0", "IBM Java"}
			spent := func(perSecond int) float64 {
				s := machineWith(tc.release, "h", nil, apps)
				env := environmentOf(s)
				bind(env, s, tc.typ, tc.application, perSecond)
				r := newRig(t, env, s, func(c *Config) { c.Rate = time.Minute })
				before := named(r.processes(), tc.process)
				require.NotEmpty(t, before)
				after := named(r.processes(), tc.process)
				return total(after, reading.cpu) - total(before, reading.cpu)
			}
			slow, fast := spent(100), spent(1000)
			require.Greater(t, fast, 2*slow, "processor time follows the rate")
			require.Positive(t, slow)
		})
	}
}

// TestCustomApplicationLoadGoesToOneRuntime pins which runtime carries the load
// of a generator that names no application.
func TestCustomApplicationLoadGoesToOneRuntime(t *testing.T) {
	s := machineWith("ubuntu", "h", nil, []string{"Node.js", "MySQL"})
	env := environmentOf(s)
	bind(env, s, "json", "", 1000)
	bind(env, s, "hostmetrics", "", 1000)
	r := newRig(t, env, s, func(c *Config) { c.Rate = time.Minute })
	before, after := r.processes(), r.processes()
	rise := func(name string) float64 { return only(t, after, name).cpu() - only(t, before, name).cpu() }
	assert.Greater(t, rise("/usr/bin/node"), 20.0)
	assert.Less(t, rise("/usr/sbin/mysqld"), 1.0, "no generator speaks for it")
	assert.Less(t, rise("/usr/bin/otelcol-contrib"), 5.0, "it reads the logs of one generator, not of hostmetrics itself")

	for _, apps := range [][]string{{"Node.js", "OpenJDK Runtime Environment"}, {"OpenJDK Runtime Environment", "Node.js"}} {
		s = machineWith("ubuntu", "h", nil, apps)
		env = environmentOf(s)
		bind(env, s, "json", "", 1000)
		r = newRig(t, env, s, func(c *Config) { c.Rate = time.Minute })
		before, after = r.processes(), r.processes()
		loaded := map[bool]string{true: "Node.js", false: "OpenJDK Runtime Environment"}[rise("/usr/bin/node") > rise("/usr/lib/jvm")]
		assert.Equal(t, apps[0], loaded, "the one that is installed first")
	}

	s = machineWith("ubuntu", "h", nil, []string{"MySQL"})
	env = environmentOf(s)
	bind(env, s, "json", "", 1000)
	require.Empty(t, named(newRig(t, env, s).processes(), "/usr/bin/node"), "a runtime that the machine lacks stays out")
}

// TestLoadIgnoresTheScrapeRate pins that scraping ten times as often leaves
// what a process uses in a minute the same.
func TestLoadIgnoresTheScrapeRate(t *testing.T) {
	spent := func(rate time.Duration) float64 {
		s := machineWith("rhel", "h", nil, []string{datagen.AppNginx})
		env := environmentOf(s)
		bind(env, s, "nginx", datagen.AppNginx, 2000)
		r := newRig(t, env, s, func(c *Config) { c.Rate = rate })
		before := total(named(r.processes(), "nginx"), reading.cpu)
		var after float64
		for range 10 * time.Minute / rate {
			after = total(named(r.processes(), "nginx"), reading.cpu)
		}
		return after - before
	}
	require.InEpsilon(t, spent(time.Second), spent(time.Minute), 0.05)
}

// TestRelationshipsShowInTheProcesses pins that a client of a database has more
// descriptors, and the database a backend per connection, on one machine and
// between two.
func TestRelationshipsShowInTheProcesses(t *testing.T) {
	const files = "process.open_file_descriptors"
	app := func(related bool) (db, web, client []reading) {
		one := machineWith("ubuntu", "db", nil, []string{datagen.AppPostgreSQL, "Node.js"})
		two := machineWith("ubuntu", "client", nil, []string{"OpenJDK Runtime Environment", "MySQL"})
		env := environmentOf(one, two)
		if related {
			talk := func(from, to datagen.Endpoint) {
				env.Relationships = append(env.Relationships, &datagen.Relationship{Type: datagen.TalksTo, From: from, To: to})
			}
			at := func(host, software string) datagen.Endpoint {
				return datagen.Endpoint{MachineID: "system/" + host, Software: software}
			}
			talk(at("db", "Node.js"), at("db", datagen.AppPostgreSQL))
			talk(at("client", "OpenJDK Runtime Environment"), at("db", datagen.AppPostgreSQL))
			talk(at("db", "Node.js"), at("client", "MySQL"))
			talk(at("client", ""), at("db", ""))
		}
		first := newRig(t, env, one).processes()
		return named(first, "postgres: 16/main: postgres postgres"), named(first, "/usr/bin/node"), newRig(t, env, two).processes()
	}
	db, node, client := app(false)
	dbRelated, nodeRelated, clientRelated := app(true)
	assert.Len(t, dbRelated, len(db)+2*connectionsPerPeer)
	assert.Len(t, named(dbRelated, "postgres: 16/main: postgres postgres [local] idle"), len(db)+connectionsPerPeer)
	assert.Len(t, named(dbRelated, "postgres: 16/main: postgres postgres 10.0.0.6("), connectionsPerPeer)
	assert.Greater(t, nodeRelated[0].values[files], node[0].values[files])
	java := func(ps []reading) float64 { return only(t, ps, "/usr/lib/jvm").values[files] }
	assert.Greater(t, java(clientRelated), java(client))
	threads := func(ps []reading) float64 { return only(t, ps, "/usr/sbin/mysqld").values["process.threads"] }
	assert.Equal(t, threads(client)+connectionsPerPeer, threads(clientRelated), "a thread per connection")
}

// TestExecutablePathIsResolved pins that a program that starts through a symbolic link
// has the name of the link, as the kernel reports it, and the path of the file.
func TestExecutablePathIsResolved(t *testing.T) {
	for _, tc := range []struct{ release, name, path string }{
		{"ubuntu", "systemd-udevd", "/usr/bin/udevadm"},
		{"debian", "systemd-udevd", "/usr/bin/udevadm"},
		{"rhel", "systemd-udevd", "/usr/bin/udevadm"},
		{"fedora", "systemd-udevd", "/usr/bin/udevadm"},
		{"xen", "systemd-udevd", "/usr/lib/systemd/systemd-udevd"},
		{"ahv", "systemd-udevd", "/usr/lib/systemd/systemd-udevd"},
		{"ubuntu", "redis-server", "/usr/bin/redis-check-rdb"},
		{"debian", "redis-server", "/usr/bin/redis-check-rdb"},
		{"rhel", "redis-server", "/usr/bin/redis-server"},
	} {
		s := machineWith(tc.release, "h", nil, []string{"Redis"})
		p := only(t, newRig(t, environmentOf(s), s).processes(), tc.name)
		assert.Equal(t, tc.path, p.text("process.executable.path"), "%s on %s", tc.name, tc.release)
	}
}

// TestCommandsAreThoseOfTheCollector pins that the command and the path are what the
// collector's scraper makes of a command line on each OS.
func TestCommandsAreThoseOfTheCollector(t *testing.T) {
	for _, tc := range []struct {
		release, service, application string
		line, command, path           string
	}{
		{"rhel", "cron", "", "/usr/sbin/crond -n", "/usr/sbin/crond", "/usr/sbin/crond"},
		{"rhel", "", datagen.AppNginx, "nginx: worker process", "nginx: worker process", "/usr/sbin/nginx"},
		{"freebsd", "cron", "", "/usr/sbin/cron -s", "/usr/sbin/cron -s", "/usr/sbin/cron"},
		{"freebsd", "", datagen.AppNginx, "nginx: worker process", "nginx: worker process", "nginx:"},
		{"aix", "", "IBM Java", "/usr/java8_64/bin/java -jar /var/myapp/myapp.jar", "/usr/java8_64/bin/java -jar /var/myapp/myapp.jar", "/usr/java8_64/bin/java"},
		{"macos", "", "", "/sbin/launchd", "/sbin/launchd", "/sbin/launchd"},
		{"server", "", "", "winlogon.exe", "winlogon.exe", `C:\Windows\System32\winlogon.exe`},
		{"server", "", "", `C:\Windows\system32\lsass.exe`, `C:\Windows\system32\lsass.exe`, `C:\Windows\System32\lsass.exe`},
		{"server", "W3SVC", "", `C:\Windows\system32\svchost.exe -k iissvcs`, `C:\Windows\system32\svchost.exe`, `C:\Windows\System32\svchost.exe`},
		{"server", "", ".NET Runtime 8.0", `"C:\Program Files\dotnet\dotnet.exe" helloapp.dll`, `"C:\Program Files\dotnet\dotnet.exe"`, `C:\Program Files\dotnet\dotnet.exe`},
	} {
		t.Run(tc.release+" "+tc.line, func(t *testing.T) {
			s := machineWith(tc.release, "h", nil, nil)
			if tc.service != "" {
				s = machineWith(tc.release, "h", []string{tc.service}, nil)
			} else if tc.application != "" {
				s = machineWith(tc.release, "h", nil, []string{tc.application})
			}
			p := named(newRig(t, environmentOf(s), s).processes(), tc.line)
			require.NotEmpty(t, p)
			assert.Equal(t, tc.line, p[0].text("process.command_line"))
			assert.Equal(t, tc.command, p[0].text("process.command"))
			assert.Equal(t, tc.path, p[0].text("process.executable.path"))
		})
	}
}

// TestServiceWithAnUnpairedQuote pins that the path of a service from another program does
// not have to be well-formed. The collector takes the whole line for the command then.
func TestServiceWithAnUnpairedQuote(t *testing.T) {
	s := machineWith("server", "h", []string{"MSSQLSERVER"}, nil)
	s.Services[0].BinaryPath = `C:\a"b\sqlservr.exe`
	p := only(t, newRig(t, environmentOf(s), s).processes(), "sqlservr.exe")
	require.Equal(t, `"C:\a"b\sqlservr.exe" -sMSSQLSERVER`, p.text("process.command_line"))
	require.Equal(t, p.text("process.command_line"), p.text("process.command"))
}

// TestDatabasesLimitTheirConnections pins that a database has no more connections than it
// accepts by default.
func TestDatabasesLimitTheirConnections(t *testing.T) {
	read := func(clients int) reading {
		db := machineWith("ubuntu", "db", nil, []string{"MySQL"})
		env := environmentOf(db)
		for i := range clients {
			name := fmt.Sprintf("client-%d", i)
			env.Systems = append(env.Systems, machineWith("ubuntu", name, nil, []string{"Node.js"}))
			env.Relationships = append(env.Relationships, &datagen.Relationship{
				Type: datagen.TalksTo, From: datagen.Endpoint{MachineID: "system/" + name, Software: "Node.js"},
				To: datagen.Endpoint{MachineID: "system/db", Software: "MySQL"},
			})
		}
		return only(t, newRig(t, env, db).processes(), "/usr/sbin/mysqld")
	}
	alone, busy := read(0), read(40)
	for _, metric := range []string{"process.threads", "process.open_file_descriptors"} {
		require.InDelta(t, 151, busy.values[metric]-alone.values[metric], 2, metric) // descriptors vary by 2
	}
}

// TestPointsHaveTheirOwnAttributes pins that a consumer can add an attribute to a point.
func TestPointsHaveTheirOwnAttributes(t *testing.T) {
	s := machineWith("rhel", "h", nil, nil)
	r := newRig(t, environmentOf(s), s)
	for _, p := range r.next() {
		require.NotContains(t, p.Metadata.Attributes, "added")
		p.Metadata.Attributes["added"] = "yes"
	}
}

// TestRedisListensForItsClients pins that Redis says that it listens on every address when
// something on another machine connects to it, and else on the loopback address that the
// packages set.
func TestRedisListensForItsClients(t *testing.T) {
	const redis, node = "Redis", "Node.js"
	at := func(host, software string) datagen.Endpoint {
		return datagen.Endpoint{MachineID: "system/" + host, Software: software}
	}
	for name, tc := range map[string]struct {
		relationship *datagen.Relationship
		want         string
	}{
		"client on this machine":  {&datagen.Relationship{Type: datagen.TalksTo, From: at("cache", node), To: at("cache", redis)}, "127.0.0.1:6379"},
		"client on another":       {&datagen.Relationship{Type: datagen.TalksTo, From: at("client", node), To: at("cache", redis)}, "*:6379"},
		"replica that connects":   {&datagen.Relationship{Type: datagen.ReplicatesTo, From: at("cache", redis), To: at("client", redis), OpenedByTarget: true}, "*:6379"},
		"primary that it is with": {&datagen.Relationship{Type: datagen.ReplicatesTo, From: at("client", redis), To: at("cache", redis), OpenedByTarget: true}, "127.0.0.1:6379"},
		"primary that connects":   {&datagen.Relationship{Type: datagen.ReplicatesTo, From: at("client", redis), To: at("cache", redis)}, "*:6379"},
	} {
		t.Run(name, func(t *testing.T) {
			cache := machineWith("ubuntu", "cache", nil, []string{redis, node})
			env := environmentOf(cache, machineWith("ubuntu", "client", nil, []string{redis, node}))
			env.Relationships = []*datagen.Relationship{tc.relationship}
			got := only(t, newRig(t, env, cache).processes(), "/usr/bin/redis-server")
			assert.Equal(t, "/usr/bin/redis-server "+tc.want, got.text("process.command_line"))
		})
	}
}

// TestClientThatIsNoSystem pins that a server names a client by its name when
// that is no system with an address.
func TestClientThatIsNoSystem(t *testing.T) {
	s := machineWith("ubuntu", "db", nil, []string{datagen.AppPostgreSQL})
	env := environmentOf(s)
	env.NetworkSystems = []*datagen.NetworkSystemIdentity{{Hostname: "f5-lb-01"}}
	env.Relationships = []*datagen.Relationship{{
		Type: datagen.TalksTo, From: datagen.Endpoint{MachineID: "network_system/f5-lb-01"},
		To: datagen.Endpoint{MachineID: "system/db", Software: datagen.AppPostgreSQL},
	}}
	require.Len(t, named(newRig(t, env, s).processes(), "postgres: 16/main: postgres postgres f5-lb-01("), connectionsPerPeer)
}

// TestDomainController pins that the directory runs in lsass.exe, which takes
// more than on a member server.
func TestDomainController(t *testing.T) {
	dc := machineWith("server", "dc", []string{"NTDS", "KDC", "Netlogon", "DNS", "DFS", "CertSvc"}, []string{"DNS Server", "Active Directory Domain Services"})
	dc.Role = datagen.RoleDC
	ps := newRig(t, environmentOf(dc), dc).processes()
	for _, name := range []string{"dns.exe", "dfsrs.exe", "certsrv.exe"} {
		only(t, ps, name)
	}
	member := machineWith("server", "h", nil, nil)
	memory := func(ps []reading) float64 {
		return only(t, ps, `C:\Windows\system32\lsass.exe`).values["process.memory.usage"]
	}
	require.Greater(t, memory(ps), 10*memory(newRig(t, environmentOf(member), member).processes()))
}

// TestBrokenRelationshipsAreAnError pins that New reports a graph that cannot
// be built.
func TestBrokenRelationshipsAreAnError(t *testing.T) {
	s := machineWith("ubuntu", "h", nil, nil)
	env := environmentOf(s)
	env.Relationships = []*datagen.Relationship{nil}
	cfg := baseCfg(t, &mockMetricConsumer{})
	cfg.Environment, cfg.Identity, cfg.ScraperNames = env, s, []string{"process"}
	_, err := New(cfg)
	require.ErrorContains(t, err, "relationships[0] is nil")
}

func pointsOf(points []embed.MetricPoint, name string) []embed.MetricPoint {
	return slices.DeleteFunc(slices.Clone(points), func(p embed.MetricPoint) bool { return p.Name != name })
}

func sumOf(points []embed.MetricPoint, name, attribute string) float64 {
	sum := 0.0
	for _, p := range pointsOf(points, name) {
		if attribute == "" || slices.Contains(slices.Collect(maps.Values(p.Metadata.Attributes)), attribute) {
			sum += value(p)
		}
	}
	return sum
}

// TestProcessesAgreeWithTheMachine pins that the system metrics of a scrape and
// its processes tell one story, from an idle machine to one that cannot keep up.
func TestProcessesAgreeWithTheMachine(t *testing.T) {
	apps := []string{datagen.AppNginx, datagen.AppPostgreSQL, "MySQL", "OpenJDK Runtime Environment", "Microsoft SQL Server 2019", "Microsoft Exchange Server 2019", "IBM Db2"}
	for release := range releases {
		for _, size := range []struct{ cores, memoryMB, rate int }{{2, 2048, 1}, {64, 131072, 1}, {2, 2048, 1_000_000}, {64, 256, 1}} {
			t.Run(fmt.Sprintf("%s %d MB %d/s", release, size.memoryMB, size.rate), func(t *testing.T) {
				s := machineWith(release, "h", nil, apps)
				s.CPUCores, s.MemoryMB = size.cores, size.memoryMB
				env := environmentOf(s)
				bind(env, s, "nginx", datagen.AppNginx, size.rate)
				bind(env, s, "json", "", size.rate)
				r := newRig(t, env, s)
				var beforeCPU, beforeBusy float64
				for tick := range 5 {
					points := r.next()
					ps := readings(points)
					resident := total(ps, func(p reading) float64 { return p.values["process.memory.usage"] })
					used := sumOf(points, "system.memory.usage", "used")
					require.LessOrEqual(t, resident, used)
					for _, state := range []string{"used", "free", "cached", "buffered"} {
						require.Positive(t, sumOf(points, "system.memory.usage", state), state)
					}
					require.Equal(t, float64(size.memoryMB)*miB, sumOf(points, "system.memory.usage", ""), "the states add up to the machine's memory")
					require.InDelta(t, used/(float64(size.memoryMB)*miB), sumOf(points, "system.memory.utilization", ""), 1e-9)

					cpu := total(ps, reading.cpu)
					busy := sumOf(points, "system.cpu.time", "user") + sumOf(points, "system.cpu.time", "system")
					all := sumOf(points, "system.cpu.time", "")
					require.LessOrEqual(t, cpu, busy)
					require.Len(t, pointsOf(points, "system.cpu.time"), 5*size.cores)
					if tick > 0 {
						require.InDelta(t, cpu-beforeCPU, busy-beforeBusy, 0.05*float64(size.cores)+0.02*float64(len(ps)))
						require.LessOrEqual(t, cpu-beforeCPU, float64(size.cores)+0.02*float64(len(ps)))
					}
					require.Less(t, busy, all)
					for _, p := range pointsOf(points, "system.cpu.time") {
						require.GreaterOrEqual(t, value(p), 0.0)
					}
					load := sumOf(points, "system.cpu.utilization", "")
					require.True(t, load > 0 && load < 1, load)
					beforeCPU, beforeBusy = cpu, busy

					for _, p := range pointsOf(points, "system.processes.count") {
						if len(p.Metadata.Attributes) == 0 {
							require.EqualValues(t, len(ps), value(p))
						}
					}
					require.EqualValues(t, 2*len(ps), sumOf(points, "system.processes.count", "")+0, "the states and the total")
					for _, p := range ps {
						require.Positive(t, p.values["process.memory.usage"], "%v", p)
						if s.OSInfo.Type != datagen.OSWindows {
							require.GreaterOrEqual(t, p.values["process.memory.virtual"], p.values["process.memory.usage"], p.name())
						}
					}
				}
			})
		}
	}
}

// TestGeneratedFleet pins that the machines of a generated environment fit
// their processes, and that software without one is left out on purpose.
func TestGeneratedFleet(t *testing.T) {
	noProcess := []string{
		"frodo", "pf", "BITS", "sshd", // no source, in the kernel, on demand, and on demand on macOS
		"Windows Server Backup", "Microsoft Visual C++ 2019 Redistributable", "DHCP Server",
		"Remote Server Administration Tools", "Group Policy Management Console",
	}
	seeds := datagen.NewSeedConfig()
	seeds.Shared = 3
	env, err := datagen.GenerateEnvironment(seeds, &datagen.EnvironmentOpts{SystemCount: 400})
	require.NoError(t, err)
	r := rand.New(rand.NewSource(1))
	for _, release := range releases { // the fleet above holds only some of them
		for range 20 {
			s := machineWith(release.Name, "h", nil, nil)
			s.OSInfo = release
			s.Services = datagen.GenerateServicesForSystem(r, release.Type, datagen.RoleServer, "h")
			s.Applications = datagen.GenerateApplicationsForSystem(r, release.Type, datagen.RoleServer, "h", nil)
			env.Systems = append(env.Systems, s)
		}
	}
	for _, s := range env.Systems {
		c := catalogFor(s.OSInfo.Type)
		if c == nil {
			continue
		}
		r := newRig(t, env, s)
		points := r.next()
		ps := readings(points)
		require.LessOrEqual(t, total(ps, func(p reading) float64 { return p.values["process.memory.usage"] }), 0.75*float64(s.MemoryMB)*miB, s.Hostname)
		require.LessOrEqual(t, total(ps, reading.cpu), sumOf(points, "system.cpu.time", ""), s.Hostname)
		var names []string
		for _, service := range s.Services {
			names = append(names, service.Name)
		}
		if s.Role != datagen.RoleWorkstation {
			for _, a := range s.Applications {
				names = append(names, a.Name)
			}
		}
		for _, name := range names {
			if r.machine.member(name) == "" {
				require.Contains(t, noProcess, name, s.OSInfo.Type)
			}
		}
	}
}

// TestCountersNeverFall pins that the counters of a process only grow, and that
// it keeps its start time.
func TestCountersNeverFall(t *testing.T) {
	s := machineWith("fedora", "h", []string{"cron", "rsyslog"}, []string{datagen.AppPostgreSQL, "Redis"})
	env := environmentOf(s)
	bind(env, s, "postgres", datagen.AppPostgreSQL, 50)
	r := newRig(t, env, s)
	before := r.processes()
	for range 50 {
		after := r.processes()
		require.Len(t, after, len(before))
		for i, p := range after {
			require.Equal(t, before[i].resource, p.resource)
			require.Equal(t, before[i].start, p.start)
			for name, v := range p.values {
				if strings.Contains(name, "/") {
					require.GreaterOrEqual(t, v, before[i].values[name], "%s of %s", name, p.name())
				}
			}
		}
		before = after
	}
}

// TestNoProcessStartsInTheFuture pins that the processes of a program, which start
// one after the other, are all there by the time of the scrape.
func TestNoProcessStartsInTheFuture(t *testing.T) {
	s := machineWith("rhel", "h", nil, []string{datagen.AppPostgreSQL})
	r := newRig(t, environmentOf(s), s)
	r.next()
	m := r.machine
	for late := range 40 * time.Millisecond / time.Millisecond {
		at := m.uptime - late*time.Millisecond
		for _, program := range m.software {
			m.start(program, at)
			for _, p := range program.processes {
				require.LessOrEqual(t, p.start, m.uptime, p.spec.executable())
			}
		}
	}
}

// TestSoftwareState pins the one place where software on the machine stops,
// slows down or changes version.
func TestSoftwareState(t *testing.T) {
	s := machineWith("rhel", "h", []string{"postgresql"}, []string{datagen.AppPostgreSQL, datagen.AppNginx})
	env := environmentOf(s)
	bind(env, s, "nginx", datagen.AppNginx, 2000)
	r := newRig(t, env, s, func(c *Config) { c.Rate = time.Minute })
	server := "/usr/pgsql-16"
	first := r.processes()
	old := only(t, first, server)

	r.machine.setState("postgresql", softwareState{Stopped: true})
	r.machine.setState("no such software", softwareState{Stopped: true})
	points := r.next()
	stopped := readings(points)
	require.Empty(t, named(stopped, server), "by the name of the service too")
	require.Empty(t, named(stopped, "postgres: "), "its children go with it")
	require.GreaterOrEqual(t, sumOf(points, "system.cpu.time", "user"), total(first, func(p reading) float64 { return p.values["process.cpu.time/user"] }), "the machine keeps the time they used")

	r.machine.setState(datagen.AppPostgreSQL, softwareState{})
	back := only(t, r.processes(), server)
	require.NotEqual(t, old.pid(), back.pid())
	require.True(t, back.start.After(old.start))
	require.Less(t, back.cpu(), old.cpu())

	r.machine.setState(datagen.AppPostgreSQL, softwareState{Version: "16.2"})
	upgraded := only(t, r.processes(), server)
	require.NotEqual(t, back.pid(), upgraded.pid(), "a new version is a new process")
	require.True(t, upgraded.start.After(back.start))
	r.machine.setState(datagen.AppPostgreSQL, softwareState{Version: "16.2"})
	require.Equal(t, upgraded.pid(), only(t, r.processes(), server).pid(), "the same version again changes nothing")

	workers := func() (cpu, files float64) {
		a, b := named(r.processes(), "nginx: worker"), named(r.processes(), "nginx: worker")
		return total(b, reading.cpu) - total(a, reading.cpu), total(b, func(p reading) float64 { return p.values["process.open_file_descriptors"] })
	}
	cpu, files := workers()
	r.machine.setState(datagen.AppNginx, softwareState{Slowdown: 4})
	slowCPU, slowFiles := workers()
	require.Less(t, slowCPU, cpu/2, "it gets less done")
	require.Greater(t, slowFiles, files, "and requests pile up")

	before := len(r.processes())
	r.machine.setState("systemd", softwareState{Stopped: true})
	require.Len(t, r.processes(), before, "the system itself stays")
}

// TestSharedServiceHost pins that stopping one service leaves the host process
// that it shares with another.
func TestSharedServiceHost(t *testing.T) {
	s := machineWith("server", "h", []string{"WinRM", "CryptSvc"}, nil)
	r := newRig(t, environmentOf(s), s)
	require.Len(t, named(r.processes(), "svchost.exe"), 1)
	r.machine.setState("WinRM", softwareState{Stopped: true})
	require.Len(t, named(r.processes(), "svchost.exe"), 1)
	r.machine.setState("CryptSvc", softwareState{Stopped: true})
	require.Empty(t, named(r.processes(), "svchost.exe"), "gone with its last service")
}

// TestProcessesAreReproducible pins that a seed gives the same tables and
// values, and another seed different ones.
func TestProcessesAreReproducible(t *testing.T) {
	run := func(seed int64) [][]reading {
		s := machineWith("ubuntu", "h", []string{"cron"}, []string{datagen.AppPostgreSQL})
		r := newRig(t, environmentOf(s), s, func(c *Config) { c.Seed = seed })
		return [][]reading{r.processes(), r.processes(), r.processes()}
	}
	require.Equal(t, run(3), run(3))
	require.NotEqual(t, run(3), run(4))
}

// TestProcessesWithoutEnvironment pins the fixed table of a machine that no
// environment describes.
func TestProcessesWithoutEnvironment(t *testing.T) {
	for _, tc := range []struct{ os, process string }{
		{"linux", "sshd"}, {"windows", "spoolsv.exe"}, {"macos", "launchd"}, {"freebsd", "sshd"}, {"aix", "syslogd"},
		{"xen-dom0", "xapi"}, {"nutanix-ahv", "libvirtd"}, {"openstack-kvm", "nova-compute"},
	} {
		run := func() []reading {
			return newRig(t, nil, nil, func(c *Config) { c.OS = tc.os }).processes()
		}
		ps := run()
		only(t, ps, tc.process)
		require.Greater(t, len(ps), 4, tc.os)
		require.Equal(t, ps, run(), tc.os)
	}
	// An identity from the caller brings its own software.
	s := machineWith("rhel", "h", nil, []string{"Redis"})
	ps := newRig(t, nil, s).processes()
	only(t, ps, "/usr/bin/redis-server")
	require.Empty(t, named(ps, "/usr/sbin/crond"))
}

// TestProcessScraperNeedsASupportedOS pins that New refuses the scraper where
// the collector does, and nothing else.
func TestProcessScraperNeedsASupportedOS(t *testing.T) {
	for _, os := range []string{"esxi", "solaris", "openbsd"} {
		cfg := baseCfg(t, &mockMetricConsumer{})
		cfg.OS = os
		_, err := New(cfg)
		require.NoError(t, err)
		cfg.ScraperNames = []string{"process"}
		_, err = New(cfg)
		require.ErrorContains(t, err, "process scraper does not support "+os)
	}
}

// BenchmarkScrapeFleet is one second of 1,000 machines at one scrape a second.
func BenchmarkScrapeFleet(b *testing.B) {
	const hosts = 1000
	env, err := datagen.GenerateEnvironment(datagen.NewSeedConfig(), &datagen.EnvironmentOpts{SystemCount: hosts})
	require.NoError(b, err)
	var gens []*Generator
	for i, s := range env.Systems {
		if catalogFor(s.OSInfo.Type) == nil {
			continue
		}
		cfg := Config{Logger: zapNop, Rate: time.Second, Consumer: discard{}, Environment: env, Identity: s, Seed: int64(i), ScraperNames: []string{"process"}}
		g, err := New(cfg)
		require.NoError(b, err)
		gens = append(gens, g)
	}
	r := rand.New(rand.NewSource(1))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, g := range gens {
			g.scrape(r)
		}
	}
	processes := 0
	for _, g := range gens {
		processes += g.machine.count()
	}
	b.ReportMetric(float64(len(gens)), "hosts")
	b.ReportMetric(float64(processes), "processes")
}

var zapNop = zap.NewNop()

type discard struct{}

func (discard) ConsumeMetrics(context.Context, []embed.MetricPoint) error { return nil }

// The path of a service can be any, as Windows stores it, or none.
func TestSQLServerFromItsService(t *testing.T) {
	const builtIn = `C:\Program Files\Microsoft SQL Server\MSSQL15.MSSQLSERVER\MSSQL\Binn\sqlservr.exe`
	for binary, want := range map[string]string{
		`C:\SQL\sqlservr.exe`:                      `C:\SQL\sqlservr.exe`,
		`"C:\My SQL\sqlservr.exe" -sMSSQLSERVER`:   `C:\My SQL\sqlservr.exe`,
		`C:\My SQL\SQLSERVR.EXE -sMSSQLSERVER`:     `C:\My SQL\SQLSERVR.EXE`,
		`C:\old.exe.d\sqlservr.exe -s MSSQLSERVER`: `C:\old.exe.d\sqlservr.exe`,
		"":     builtIn,
		`""`:   builtIn,
		"none": builtIn,
	} {
		s := machineWith("server", "h", []string{"MSSQLSERVER"}, nil)
		s.Services[0].BinaryPath = binary
		found := 0
		for _, p := range sqlServerProcess(&host{id: s}, load{}) {
			found++
			require.Equal(t, want, p.path, "%q", binary)
			require.Equal(t, `"`+want+`" -sMSSQLSERVER`, p.commandLine)
		}
		require.Equal(t, 1, found)
	}
}

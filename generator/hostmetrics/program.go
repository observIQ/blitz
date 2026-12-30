package hostmetrics

import (
	"slices"
	"strconv"
	"strings"

	"github.com/observiq/blitz/internal/datagen"
)

// The names, paths, arguments, owners and control groups in the program tables
// are those of the real programs. The sizes and costs are not measurements:
// they only have to be plausible beside each other. Those of Samba are
// measurements.

// processSpec describes one process of a program.
type processSpec struct {
	// name is the executable name. Empty takes the last element of path.
	name string
	// path is the executable, with symbolic links resolved. Empty when no source
	// gives it.
	path string
	// args are the arguments after the program itself.
	args []string
	// argv0 replaces path as the first argument.
	argv0 string
	// title is what the process calls itself in place of its arguments.
	title string
	// commandLine replaces the arguments joined by spaces, for Windows, where a
	// process has one string.
	commandLine string
	// noCommand leaves the command line out: it cannot be read, or no source
	// gives it.
	noCommand bool
	owner     string
	// unit is the control group under system.slice.
	unit string
	// parent is the position in the program, from 1, of the process that
	// started this one. 0 is the init process or service manager.
	parent int
	// under is the program whose first process is the parent instead.
	under string
	// orphan marks a process whose parent ended after starting it.
	orphan bool
	// underKernel marks a process that the Windows kernel, process 4, started.
	underKernel bool
	// waits marks a process that only waits for the end of the next one, which it is
	// named after.
	waits bool
	// partial marks a process whose descriptors and disk traffic nobody has recorded.
	partial bool
	// late marks a process that starts for a client, long after the program.
	late bool

	residentMiB float64
	// share is the part of the machine's memory the process takes on top.
	share      float64
	virtualMiB float64
	threads    int
	files      int
	// idle is used every second, and each for every event of the load.
	idle, each work
}

// work is processor time in seconds and disk traffic in bytes.
type work struct {
	user, system float64
	read, write  float64
}

func (w work) add(o work, n float64) work {
	return work{w.user + o.user*n, w.system + o.system*n, w.read + o.read*n, w.write + o.write*n}
}

// load is what the rest of the simulation asks of a program.
type load struct {
	// events is how many events a second its generators emit.
	events float64
	// clients are the addresses of the programs that keep connections to it,
	// one per program, empty for one on the same machine.
	clients []string
	// remote is whether something on another machine connects to it.
	remote bool
	// servers counts the programs that it keeps connections to.
	servers int
}

// connectionsPerPeer is how many connections a client keeps open to a server.
const connectionsPerPeer = 5

// connections is how many connections to other programs are open.
func (l load) connections() int { return (len(l.clients) + l.servers) * connectionsPerPeer }

// host is what the program tables need to know of the machine.
type host struct {
	id *datagen.SystemIdentity
	// netBIOS is the short name of the domain, or "".
	netBIOS string
	cores   int
	// redHat tells the RPM distributions from the Debian ones.
	redHat bool
	// systemd is the major version of systemd.
	systemd int
	// hypervisor tells the hosts of Xen and AHV, of which less is known.
	hypervisor bool
	// slices is set where the unified control group hierarchy is the default.
	slices bool
	// pageSize is what memory comes in, and on Unix block traffic too, in bytes.
	pageSize int64
	pids     pidRange
	// oneBin is set where /usr/sbin is a link to /usr/bin.
	oneBin bool
	// draw returns a number in [0, n).
	draw func(n int) int
}

func newHost(id *datagen.SystemIdentity, cores int, draw func(int) int) *host {
	h := &host{
		id: id, cores: cores, draw: draw,
		redHat:     !id.OSInfo.DebianFamily(),
		pageSize:   pageSizeOf(id),
		hypervisor: id.OSInfo.Type == datagen.OSXenDom0 || id.OSInfo.Type == datagen.OSNutanixAHV,
	}
	if h.hypervisor {
		h.pids = pidsOf(id, cores, false) // with an older systemd
		return h
	}
	h.systemd = h.program(datagen.ProgramJournal).Major()
	h.pids = pidsOf(id, cores, h.systemd >= 243)
	// Ubuntu 20.04 and Red Hat 8 are the last with the old control groups.
	h.slices = h.systemd >= 247
	h.oneBin = id.OSInfo.Name == "Fedora Linux" && h.systemd >= 257 // since Fedora 42
	return h
}

// pidRange is which process IDs a system gives to its programs, apart from process 1. They
// rise, by at most gap steps, from above floor up to last.
type pidRange struct{ floor, last, step, gap int64 }

// pidsOf returns the process IDs of a system. raised tells the Linux releases with systemd
// 243 or later, which allows as many as the kernel can have.
func pidsOf(id *datagen.SystemIdentity, cores int, raised bool) pidRange {
	switch id.OSInfo.Type {
	case datagen.OSWindows: // 0 is the idle process, and 4 the system
		return pidRange{floor: 4, last: 1<<26 - 4, step: 4, gap: 80}
	case datagen.OSAIX: // 26 bits, of which the last is only set in process 1
		return pidRange{floor: 1 << 21, last: 1<<26 - 2, step: 2, gap: 1 << 15}
	case datagen.OSMacOS, datagen.OSFreeBSD:
		// PID_MAX is 99999. macOS begins again at 100. The kernel of FreeBSD has the first.
		return pidRange{floor: 99, last: 99998, step: 1, gap: 60}
	}
	// Linux begins again at RESERVED_PIDS, 300. The first ones are threads of the kernel.
	const usual, most = 1 << 15, 1 << 22
	limit := min(max(usual, 1024*int64(cores)), most)
	switch {
	case id.Arch == datagen.ArchARM32 || id.Arch == datagen.ArchPPC32 || id.Arch == datagen.ArchX86:
		limit = usual
	case raised:
		limit = most
	}
	return pidRange{floor: 299, last: limit - 1, step: 1, gap: 60}
}

// pageSizeOf returns the size of a page of memory. That of Apple silicon is four times the
// usual one, and that of Red Hat 8 and its rebuilds on arm64 sixteen times.
func pageSizeOf(id *datagen.SystemIdentity) int64 {
	if id.Arch == datagen.ArchARM64 {
		switch o := id.OSInfo; {
		case o.Type == datagen.OSMacOS:
			return 16 << 10
		case isRedHat(o.Name) && strings.HasPrefix(o.Version+".", "8."):
			return 64 << 10
		}
	}
	return 4 << 10
}

func isRedHat(name string) bool {
	return name == "Red Hat Enterprise Linux" || name == "Rocky Linux" || name == "AlmaLinux" || name == "CentOS Linux"
}

// program is a program in a table: it returns its processes on h under l.
type program func(h *host, l load) []processSpec

// catalog is what can run on one OS family.
type catalog struct {
	// system lists the programs that every machine runs, in start order. The
	// first cannot stop.
	system []string
	// standalone lists the software of a machine that has no environment.
	standalone []string
	programs   map[string]program
	// aliases maps the names that services, applications and generator types
	// have in the environment to a program.
	aliases map[string]string
	// groups are the service host groups of the services that run in one.
	groups map[string]svchostGroup
	// manager is the executable that starts the programs. Empty means the first
	// process.
	manager string
	// runtimes lists the programs that custom applications run in.
	runtimes []string
	// collector is the program that reads this machine's telemetry, if any.
	collector string
}

// program returns the program a name stands for, or "".
func (c *catalog) program(name string) string {
	if p, ok := c.aliases[name]; ok {
		return p
	}
	if _, ok := c.programs[name]; ok {
		return name
	}
	return ""
}

// catalogFor returns the catalog of an OS, or nil when the collector's process
// scraper does not run there.
func catalogFor(os datagen.OSType) *catalog {
	switch os {
	case datagen.OSLinux, datagen.OSOpenStackKVM, datagen.OSXenDom0, datagen.OSNutanixAHV:
		return linuxCatalog(os)
	case datagen.OSWindows:
		return windowsCatalog
	case datagen.OSMacOS:
		return macOSCatalog
	case datagen.OSFreeBSD:
		return freeBSDCatalog
	case datagen.OSAIX:
		return aixCatalog
	default:
		return nil
	}
}

// executable returns the process's name.
func (p *processSpec) executable() string {
	if p.name != "" {
		return p.name
	}
	return p.path[strings.LastIndexAny(p.path, `/\`)+1:]
}

// argv returns the process's arguments, or nil when they are not known. A
// process that set a title has only that.
func (p *processSpec) argv() []string {
	switch {
	case p.noCommand:
		return nil
	case p.title != "":
		return []string{p.title}
	case p.argv0 != "":
		return slices.Concat([]string{p.argv0}, p.args)
	default:
		return slices.Concat([]string{p.path}, p.args)
	}
}

// postgresProcesses returns the server and its children. Children name
// themselves after the cluster, when it has a name, and what they do.
func postgresProcesses(h *host, l load, server processSpec, cluster string, major int, logger bool) []processSpec {
	backend := func(does string, resident float64, idle work) processSpec {
		return processSpec{
			path: server.path, name: server.name, title: "postgres: " + cluster + does, owner: server.owner, unit: server.unit, parent: 1,
			residentMiB: resident, virtualMiB: server.virtualMiB, threads: 1, files: 12, idle: idle,
		}
	}
	// The other processes that the server starts. Version 10 has other names for them, and
	// those before 13 put three spaces after a name.
	child := func(does string, resident float64, idle work) processSpec {
		switch {
		case major > 10:
		case does == "logical replication launcher":
			does = "bgworker: " + does
		case does == "background writer":
			does = "writer process"
		case does == "walwriter":
			does = "wal writer process"
		default:
			does += " process"
		}
		if major < 13 {
			does += "   "
		}
		return backend(does, resident, idle)
	}
	server.residentMiB, server.virtualMiB = 28, 220
	server.threads, server.files = 1, 24
	server.idle = work{user: 2e-5, system: 2e-5}
	out := []processSpec{server}
	if logger {
		out = append(out, child("logger", 6, work{user: 1e-6, system: 2e-6, write: 20}))
	}
	out = append(out,
		child("checkpointer", 24, work{user: 1e-5, system: 2e-5, write: 2048}),
		child("background writer", 8, work{user: 2e-5, system: 2e-5, write: 512}),
		child("walwriter", 10, work{user: 2e-5, system: 2e-5, write: 1024}),
		child("autovacuum launcher", 9, work{user: 1e-5, system: 1e-5}),
		child("logical replication launcher", 7, work{user: 1e-6, system: 1e-6}),
	)
	if major < 15 {
		out = append(out, child("stats collector", 5, work{user: 1e-5, system: 2e-5, write: 512}))
	}
	if major >= 18 {
		for i := range 3 { // the default of io_workers
			out = append(out, child("io worker "+strconv.Itoa(i), 7, work{user: 1e-6, system: 1e-6}))
		}
	}

	// Every connection has a backend. A few serve the load that comes from
	// machines outside the environment.
	const reserved, limit = 3, 100 // superuser_reserved_connections, max_connections
	var from []string
	for _, c := range l.clients {
		for range connectionsPerPeer {
			from = append(from, clientName(h, c))
		}
	}
	for range 1 + int(min(l.events/25, limit)) {
		from = append(from, "[local]")
	}
	from = from[:min(len(from), limit-reserved)]
	for _, name := range from {
		b := backend("postgres postgres "+name+" idle", 14, work{user: 2e-6, system: 1e-6})
		b.late = true
		b.each = work{user: 6e-4, system: 1.5e-4, read: 4096, write: 8192}
		out = append(out, b)
	}
	return out
}

// clientName is how a PostgreSQL backend names the client it serves.
func clientName(h *host, c string) string {
	if c == "" {
		return "[local]"
	}
	return c + "(" + strconv.Itoa(32768+h.draw(28232)) + ")" // Linux's default ephemeral ports
}

// nginxProcesses returns the master and one worker per processor, as
// worker_processes auto makes.
func nginxProcesses(h *host, master processSpec, title, worker string) []processSpec {
	master.title = "nginx: master process " + title
	master.residentMiB, master.virtualMiB, master.threads, master.files = 2.4, 55, 1, 10
	out := []processSpec{master}
	for range h.cores {
		out = append(out, processSpec{
			path: master.path, title: "nginx: worker process", owner: worker, unit: master.unit, parent: 1,
			residentMiB: 6, virtualMiB: 56, threads: 1, files: 14,
			idle: work{user: 2e-6, system: 2e-6}, each: work{user: 6e-5, system: 9e-5, read: 512, write: 220},
		})
	}
	return out
}

// javaProcess is a custom application in a Java runtime. Its name and account
// are those of the Spring Boot documentation.
func javaProcess(path, unit string) processSpec {
	return processSpec{
		path: path, args: []string{"-jar", "/var/myapp/myapp.jar"}, owner: "myapp", unit: unit,
		residentMiB: 260, share: 0.04, virtualMiB: 6200, threads: 42, files: 130,
		idle: work{user: 1.2e-3, system: 4e-4, write: 60}, each: work{user: 9e-4, system: 1.5e-4, write: 400},
	}
}

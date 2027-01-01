package hostmetrics

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/observiq/blitz/internal/datagen"
)

// What a machine has when its identity does not say.
const (
	defaultCores    = 4
	defaultMemoryMB = 16384
)

const mebibyte = 1 << 20

// machine is the state behind one host's process scraper: its processes and
// what they have used. The cpu, memory and processes scrapers read it too, so
// that one scrape tells one story. Time passes only in advance, in whole scrape
// intervals. So the values of a seed depend on the clock only after a gap, such as
// a time without work.
//
// Only the worker touches it, except through setState.
type machine struct {
	host    *host
	catalog *catalog
	memory  float64 // bytes
	base    map[string]any
	r       *rand.Rand
	now     func() time.Time

	launched time.Time // when it booted

	boot   time.Time
	at     time.Time     // of the current scrape, or zero before the first
	uptime time.Duration // at the current scrape
	behind time.Duration // how far uptime is behind the clock since the first scrape
	pid    int64         // the last one given out
	// taken are the IDs that were in use when those of the system last ran out.
	taken map[int64]bool

	software []*software
	// ended is what the processes that are gone have used.
	ended work
	// weight is the part of the load that each processor takes.
	weight []float64
	busy   float64 // share of the processors in use over the last interval

	mu      sync.Mutex
	pending map[string]softwareState
}

// software is a program on the machine.
type software struct {
	// members are the names it answers to in setState: its own, or those of the
	// services that share a service host.
	members   []string
	build     func() []processSpec
	load      load
	states    map[string]softwareState
	slowdown  float64
	processes []*process
}

// process is a running process.
type process struct {
	spec     *processSpec
	pid      int64
	parent   int64         // the ID of the process that started it, or that took it over
	start    time.Duration // after the machine's boot
	resource map[string]any

	rate     work // per second
	used     work
	size     float64 // part of the memory in its spec that it takes, so that no two workers are equal
	resident float64 // the most that it takes
	open     int     // descriptors, without what comes and goes
	busy     bool    // it takes part in the program's load

	// What the current scrape shows.
	memory, virtual, files int64
}

// newMachine returns the machine of id, which is known to env as identity. base
// is the host's resource, which it copies. It has no processes before the first
// advance.
func newMachine(id, identity *datagen.SystemIdentity, env *datagen.Environment, base map[string]any, launched time.Time, seed int64) (*machine, error) {
	c := catalogFor(id.OSInfo.Type)
	if c == nil {
		return nil, fmt.Errorf("the process scraper does not support %s, as in the collector", id.OSInfo.Type)
	}
	r := rand.New(rand.NewSource(seed ^ 0x70726f63657373)) // #nosec G404 -- seeded for determinism contract
	m := &machine{
		host: newHost(id, cmp.Or(id.CPUCores, defaultCores), r.Intn), catalog: c,
		memory: float64(cmp.Or(id.MemoryMB, defaultMemoryMB)) * mebibyte, base: base,
		r: r, now: time.Now, launched: launched, pending: map[string]softwareState{},
	}
	if launched.IsZero() {
		m.launched = m.now()
	}
	loads, err := m.loads(identity, env)
	if err != nil {
		return nil, err
	}
	m.install(loads, env == nil)

	m.weight = weights(r, m.host.cores)
	return m, nil
}

// startAll fills the machine with the processes of all its software, as they are
// after its uptime.
func (m *machine) startAll() {
	m.pid, m.taken = 0, nil
	at := time.Duration(0)
	for _, s := range m.software {
		// Right after a boot, what would take longer to start is there already.
		m.start(s, min(at, m.uptime))
		at += 200*time.Millisecond + time.Duration(m.r.Int63n(int64(time.Second)))
	}
	m.startLate()
	m.balance()
	for p := range m.all {
		p.used = work{}.add(p.rate, (0.9+0.2*m.r.Float64())*(m.uptime-p.start).Seconds())
	}
}

// reboot lets the machine begin at the given time.
func (m *machine) reboot(at time.Time, interval time.Duration) {
	// The milliseconds that Blitz took to start would change the values of a seed.
	m.boot, m.uptime = at, m.at.Sub(at).Truncate(min(interval, time.Second))
	m.startAll()
	m.busy = kernelShare
	for p := range m.all {
		m.busy += (p.rate.user + p.rate.system) / float64(m.host.cores)
	}
}

// weights returns nearly equal parts of 1.
func weights(r *rand.Rand, n int) []float64 {
	out := make([]float64, n)
	sum := 0.0
	for i := range out {
		out[i] = 0.95 + 0.1*r.Float64()
		sum += out[i]
	}
	for i := range out {
		out[i] /= sum
	}
	return out
}

// member returns the name that a service, application or program has here, or
// "" when it has no process.
func (m *machine) member(name string) string {
	if p := m.catalog.program(name); p != "" {
		return p
	}
	if _, ok := m.catalog.groups[name]; ok {
		return name
	}
	return ""
}

// loads returns what each member of the machine's software has to do.
func (m *machine) loads(identity *datagen.SystemIdentity, env *datagen.Environment) (map[string]*load, error) {
	out := map[string]*load{}
	of := func(name string) *load {
		if name = m.member(name); name == "" {
			return &load{} // nothing that has a process
		}
		if out[name] == nil {
			out[name] = &load{}
		}
		return out[name]
	}
	if env == nil || identity == nil {
		return out, nil
	}

	runtime := "" // the first one installed
	for _, a := range identity.Applications {
		if name := m.member(a.Name); slices.Contains(m.catalog.runtimes, name) {
			runtime = name
			break
		}
	}
	for _, b := range env.GeneratorsOn(datagen.Machine{Identity: identity}) {
		if b.Type == generatorType {
			continue // reading the processes is no work for them
		}
		events := b.EventsPerSecond()
		of(m.catalog.collector).events += events
		switch b.Type {
		case "kubernetes":
			of("kubernetes").events += events
		case "wel":
			of("EventLog").events += events
		case "json", "fix", "traces":
			of(runtime).events += events
		default:
			of(b.Application).events += events
		}
	}

	graph, err := env.RelationshipGraph()
	if err != nil {
		return nil, fmt.Errorf("relationships of the environment: %w", err)
	}
	here := graph.MachineID(identity)
	for r := range graph.From(here, datagen.TalksTo) {
		of(r.From.Software).servers++
	}
	for r := range graph.To(here, datagen.TalksTo) {
		l, address := of(r.To.Software), ""
		if from, ok := graph.Machine(r.From.MachineID); ok && r.From.MachineID != here {
			address, l.remote = addressOf(from), true
		}
		l.clients = append(l.clients, address)
	}
	// Replicas connect to their primary, or the other way round.
	for r := range graph.From(here, datagen.ReplicatesTo) {
		if r.OpenedByTarget {
			of(r.From.Software).remote = true
		}
	}
	for r := range graph.To(here, datagen.ReplicatesTo) {
		if !r.OpenedByTarget {
			of(r.To.Software).remote = true
		}
	}
	return out, nil
}

// addressOf is what a server sees of a client: its address, or its name for a
// machine that is no system.
func addressOf(m datagen.Machine) string {
	if s, ok := m.Identity.(*datagen.SystemIdentity); ok && len(s.Interfaces) > 0 && s.Interfaces[0].IPv4 != "" {
		return s.Interfaces[0].IPv4
	}
	return m.ID[strings.Index(m.ID, "/")+1:]
}

// install lists the software of the machine: the operating system's own, what
// its services, applications and generators name, and the collector that reads
// all this. A machine without an environment or software has a fixed set.
func (m *machine) install(loads map[string]*load, standalone bool) {
	names := slices.Clone(m.catalog.system)
	id := m.host.id
	for _, s := range id.Services {
		names = append(names, s.Name)
	}
	for _, a := range id.Applications {
		names = append(names, a.Name)
	}
	if standalone && len(names) == len(m.catalog.system) {
		names = append(names, m.catalog.standalone...)
	}
	names = append(names, slices.Sorted(maps.Keys(loads))...)
	names = append(names, m.catalog.collector)

	seen := map[string]bool{"": true}
	hosts := map[svchostGroup]*software{}
	for _, name := range names {
		if name = m.member(name); seen[name] {
			continue
		}
		seen[name] = true
		l := load{}
		if loads[name] != nil {
			l = *loads[name]
		}
		group, grouped := m.catalog.groups[name]
		if s := hosts[group]; s != nil {
			s.members = append(s.members, name)
			s.load.events += l.events
			continue
		}
		s := &software{members: []string{name}, load: l, states: map[string]softwareState{}, slowdown: 1}
		if grouped {
			s.build = func() []processSpec { return []processSpec{svchost(m.host, group, name)} }
			if !m.host.splitsServices() {
				hosts[group] = s
			}
		} else {
			program := m.catalog.programs[name]
			s.build = func() []processSpec { return program(m.host, s.load) }
		}
		m.software = append(m.software, s)
	}
}

// all yields every process, in table order.
func (m *machine) all(yield func(*process) bool) {
	for _, s := range m.software {
		for _, p := range s.processes {
			if !yield(p) {
				return // safety net: no caller stops early
			}
		}
	}
}

func (m *machine) count() int {
	n := 0
	for _, s := range m.software {
		n += len(s.processes)
	}
	return n
}

// start starts the processes of s at a time after boot, except the late ones.
func (m *machine) start(s *software, at time.Duration) {
	specs := s.build()
	s.processes = make([]*process, len(specs))
	for i := range specs {
		p := &process{spec: &specs[i], start: at, size: 0.9 + 0.1*m.r.Float64()}
		s.processes[i] = p
		if !p.spec.late {
			m.identify(s, p)
		}
		at = min(at+10*time.Millisecond, m.uptime)
	}
}

// startLate starts what start left out: at some time in the machine's life.
func (m *machine) startLate() {
	type late struct {
		s *software
		p *process
	}
	var all []late
	for _, s := range m.software {
		for _, p := range s.processes {
			if p.pid == 0 {
				p.start += time.Duration(m.r.Float64() * float64(m.uptime-p.start))
				all = append(all, late{s, p})
			}
		}
	}
	slices.SortStableFunc(all, func(a, b late) int { return cmp.Compare(a.p.start, b.p.start) })
	for _, l := range all {
		m.identify(l.s, l.p)
	}
}

// nextPID gives out process IDs in the way of the OS: rising, with gaps left by
// processes that have ended. After the last one it begins again, with those that are free.
func (m *machine) nextPID() int64 {
	ids := m.host.pids
	if m.pid == 0 && m.host.id.OSInfo.Type != datagen.OSWindows {
		m.pid = 1
		return m.pid
	}
	m.pid = max(m.pid, ids.floor) + ids.step*(1+m.r.Int63n(ids.gap))
	for m.pid > ids.last || m.taken[m.pid] {
		if m.pid > ids.last {
			m.pid, m.taken = ids.floor, m.usedPIDs()
		}
		m.pid += ids.step
	}
	return m.pid
}

// usedPIDs are the IDs of all processes and of their parents.
func (m *machine) usedPIDs() map[int64]bool {
	used := map[int64]bool{}
	for _, s := range m.software {
		for _, p := range s.processes {
			if p != nil { // not all processes of a program that starts are there yet
				used[p.pid], used[p.parent] = true, true
			}
		}
	}
	return used
}

// identify gives p its process ID and its resource.
func (m *machine) identify(s *software, p *process) {
	spec := p.spec
	switch {
	case spec.underKernel:
		p.parent = 4
	case spec.orphan:
		p.parent = m.nextPID()
	case spec.parent > 0:
		p.parent = s.processes[spec.parent-1].pid
	default:
		p.parent = m.managerPID(spec.under)
	}
	p.pid = m.nextPID()

	res := make(map[string]any, len(m.base)+9)
	maps.Copy(res, m.base)
	res["process.pid"] = p.pid
	res["process.parent_pid"] = p.parent
	res["process.executable.name"] = spec.executable()
	set := func(key, value string) {
		if value != "" {
			res[key] = value
		}
	}
	path, command, line := spec.collected(m.host.id.OSInfo.Type)
	set("process.executable.path", path)
	set("process.command", command)
	set("process.command_line", line)
	set("process.owner", spec.owner)
	if m.host.slices && spec.unit != "" {
		if strings.HasPrefix(spec.unit, "/") {
			res["process.cgroup"] = "0::" + spec.unit
		} else {
			res["process.cgroup"] = "0::/system.slice/" + spec.unit
		}
	}
	p.resource = res
}

// managerPID returns the process that starts the programs: the first process of
// the named program, the service manager, or process 1. It is 0 for process 1
// itself.
func (m *machine) managerPID(program string) int64 {
	if m.pid == 0 {
		return 0
	}
	for _, s := range m.software {
		if program != "" && s.members[0] == program && len(s.processes) > 0 {
			return s.processes[0].pid
		}
	}
	if m.catalog.manager == "" {
		return 1
	}
	for _, p := range m.software[0].processes {
		if p.spec.executable() == m.catalog.manager {
			return p.pid
		}
	}
	return 1 // safety net: the first program of the catalog has the manager
}

const (
	// noise is how far the use of a processor swings around its mean.
	noise = 0.2
	// maxBusy is the share of the processors that the programs can take, and
	// maxResident the share of the memory.
	maxBusy     = 0.8
	maxResident = 0.75
)

// balance works out what every process uses under the load of its program, and
// keeps the sum within the machine.
func (m *machine) balance() {
	var cpu, small, large float64
	const never = 8 * mebibyte // a process this small keeps its size, unless they alone fill the machine
	for _, s := range m.software {
		type kind struct {
			name   string
			parent int
		}
		alike := map[kind]float64{}
		workers := 0.0
		for _, p := range s.processes {
			if p.busy = p.spec.each != (work{}); p.busy {
				alike[kind{p.spec.executable(), p.spec.parent}]++
				workers++
			}
		}
		for i, p := range s.processes {
			spec := p.spec
			p.rate, p.open = spec.idle, spec.files
			p.resident = p.size * (spec.residentMiB*mebibyte + spec.share*m.memory)
			if p.busy {
				events := s.load.events / s.slowdown / alike[kind{spec.executable(), spec.parent}]
				p.rate = p.rate.add(spec.each, events)
				p.resident *= 1 + 0.5*events/(events+500)
				// Requests in progress hold a descriptor, and longer when the
				// program is slow.
				p.open += int(min(0.02*events*s.slowdown*s.slowdown, 1000))
			}
			switch {
			case spec.late: // it is a connection
			case p.busy:
				p.open += int(float64(s.load.connections(spec.maxClients))/workers + 0.99)
			case workers == 0 && i == 0:
				p.open += s.load.connections(spec.maxClients)
			}
			if most := 0.9 / (1 + noise) * float64(min(spec.threads, m.host.cores)); p.rate.user+p.rate.system > most {
				p.rate = p.rate.slower(most / (p.rate.user + p.rate.system))
			}
			cpu += p.rate.user + p.rate.system
			if p.resident <= never {
				small += p.resident
			} else {
				large += p.resident
			}
		}
	}

	slower := min(1, maxBusy/(1+noise)*float64(m.host.cores)/cpu)
	budget := maxResident * m.memory
	squeezeAll := small > budget/2
	squeeze := min(1, (budget-small)/max(large, 1))
	if squeezeAll {
		squeeze = min(1, budget/(small+large))
	}
	for p := range m.all {
		p.rate = p.rate.slower(slower)
		if squeezeAll || p.resident > never {
			p.resident *= squeeze
		}
		virtual := p.spec.virtualMiB*mebibyte + p.spec.share*m.memory
		if m.host.id.OSInfo.Type != datagen.OSWindows { // which counts only private memory
			virtual = max(virtual, p.resident)
		}
		page := m.host.pageSize
		p.virtual = (int64(virtual) + page - 1) / page * page
	}
}

// slower returns w at a fraction of its pace.
func (w work) slower(f float64) work { return work{}.add(w, f) }

// The processor time that no process has: the kernel's own, and waiting for
// disks, as shares of a processor.
const (
	kernelShare = 0.002
	waitShare   = 0.002
)

// advance lets one scrape interval pass. Every scraper of the scrape reads what
// it leaves.
func (m *machine) advance(interval time.Duration) {
	first, last := m.at.IsZero(), m.at
	m.at = m.now()
	if !first {
		// The time without scrapes counts too. What is left of a whole number of intervals
		// counts the next time.
		m.behind = max(m.behind, -interval) + m.at.Sub(last)
		d := interval * max(1, (m.behind+interval/2)/interval)
		m.behind -= d
		m.pass(d)
	} else if m.launched.After(m.at) { // the clocks of two instances differ
		m.reboot(m.at, interval)
	} else {
		m.reboot(m.launched, interval)
	}
	m.applyStates()
	for p := range m.all {
		p.memory = int64(p.resident*(0.99+0.01*m.r.Float64())) / m.host.pageSize * m.host.pageSize
		p.files = int64(p.open)
		if p.busy {
			p.files += m.r.Int63n(3)
		}
	}
}

// pass lets the processes work for d.
func (m *machine) pass(d time.Duration) {
	m.uptime += d
	seconds := d.Seconds()
	spent := 0.0
	for p := range m.all {
		step := p.rate.slower(seconds * (1 - noise + 2*noise*m.r.Float64()))
		p.used = p.used.add(step, 1)
		spent += step.user + step.system
	}
	m.busy = spent/seconds/float64(m.host.cores) + kernelShare
}

// usedMemory is the memory that the processes and the kernel hold.
func (m *machine) usedMemory() int64 {
	used := int64(0.02*m.memory + min(0.1*m.memory, 100*mebibyte))
	for p := range m.all {
		used += p.memory
	}
	return used
}

// processorTimes returns what each processor has spent since boot, in seconds.
func (m *machine) processorTimes() []processorTime {
	total := m.ended
	for p := range m.all {
		total = total.add(p.used, 1)
	}
	up := m.uptime.Seconds()
	out := make([]processorTime, len(m.weight))
	for i, w := range m.weight {
		t := processorTime{user: total.user * w, system: total.system*w + kernelShare*up, iowait: waitShare * up}
		t.idle = up - t.user - t.system - t.iowait
		out[i] = t
	}
	return out
}

// processorTime is the time of one processor by state.
type processorTime struct{ user, system, idle, iowait float64 }

// softwareState is what a change or a failure does to software. The zero value
// is software that runs as it should.
type softwareState struct {
	// Stopped takes its processes away. When it runs again they are new ones.
	Stopped bool
	// Slowdown is how many times longer it takes for its work. Below 1 counts
	// as 1.
	Slowdown float64
	// Version is what runs now. A change replaces the processes. Empty keeps
	// the version.
	Version string
}

// setState is the one place where something outside changes what runs on the
// machine. name is an application or service of the machine, as in
// datagen.Endpoint.Software. One that has no process here is ignored. The state
// takes effect at the next scrape, for all of that scrape. It is safe for
// concurrent use.
func (m *machine) setState(name string, state softwareState) {
	name = m.member(name)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pending[name] = state
}

// disown gives what s has started in other programs to process 1, as Unix does when s
// ends. Records that were sent keep the maps they have.
func (m *machine) disown(s *software) {
	for p := range m.all {
		if p.spec.under == s.members[0] {
			p.parent = 1
			p.resource = maps.Clone(p.resource)
			p.resource["process.parent_pid"] = p.parent
		}
	}
}

// applyStates carries out what setState asked for.
func (m *machine) applyStates() {
	m.mu.Lock()
	pending := m.pending
	if len(pending) > 0 {
		m.pending = map[string]softwareState{}
	}
	m.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	for i, s := range m.software {
		if i == 0 {
			continue // the operating system itself
		}
		replaced, changed := false, false
		for _, name := range s.members {
			state, ok := pending[name]
			if !ok {
				continue
			}
			changed = true
			old := s.states[name]
			state.Version = cmp.Or(state.Version, old.Version)
			replaced = replaced || state.Version != old.Version
			s.states[name] = state
		}
		if !changed {
			continue
		}
		stopped := true
		s.slowdown = 1
		for _, name := range s.members {
			stopped = stopped && s.states[name].Stopped
			s.slowdown = max(s.slowdown, s.states[name].Slowdown)
		}
		if stopped || replaced {
			for _, p := range s.processes {
				m.ended = m.ended.add(p.used, 1)
			}
			s.processes = nil
			m.disown(s)
		}
		if !stopped && s.processes == nil {
			m.start(s, m.uptime)
		}
	}
	m.startLate()
	m.balance()
}

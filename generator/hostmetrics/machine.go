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

	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/generator/workload"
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

	launched time.Time // when it booted, unless its state says otherwise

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
	// shared is the load that a hardware generator shows, nil without one. The
	// processes rise and fall with it.
	shared *workload.Load

	// hook tells what happens to the machine, and programs what happens to the
	// software on it. Nil and empty when nothing ever does.
	hook     *condition.Hook
	programs []*watched
	state    *condition.State // at the current scrape

	mu      sync.Mutex
	pending map[string]softwareState
}

// software is a program on the machine.
type software struct {
	// members are the names it answers to in setState: its own, or those of the
	// services that share a service host.
	members  []string
	build    func() []processSpec
	load     load
	asked    []float64 // events per second of each member
	states   map[string]softwareState
	slowdown float64
	// attributes are what its state adds to the resource of its processes.
	attributes map[string]any
	// replaced means that new processes have to take the place of the present
	// ones, and restart is since when, if that is known.
	replaced  bool
	restart   time.Time
	processes []*process
}

// process is a running process.
type process struct {
	spec     *processSpec
	pid      int64
	parent   int64          // the ID of the process that started it, or that took it over
	start    time.Duration  // after the machine's boot
	own      map[string]any // its resource, without what the hook adds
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
func newMachine(id, identity *datagen.SystemIdentity, env *datagen.Environment, base map[string]any, hook *condition.Hook, launched time.Time, seed int64) (*machine, error) {
	c := catalogFor(id.OSInfo.Type)
	if c == nil {
		return nil, fmt.Errorf("the process scraper does not support %s, as in the collector", id.OSInfo.Type)
	}
	r := rand.New(rand.NewSource(seed ^ 0x70726f63657373)) // #nosec G404 -- seeded for determinism contract
	m := &machine{
		host: newHost(id, cmp.Or(id.CPUCores, defaultCores), r.Intn), catalog: c,
		memory: float64(cmp.Or(id.MemoryMB, defaultMemoryMB)) * mebibyte, base: base,
		r: r, now: hook.Time, launched: launched, hook: hook, pending: map[string]softwareState{},
	}
	if launched.IsZero() {
		m.launched = m.now()
	}
	if env != nil && env.Domain != nil {
		m.host.netBIOS = env.Domain.NetBIOSName
	}
	loads, err := m.loads(identity, env)
	if err != nil {
		return nil, err
	}
	m.install(loads, env == nil)
	m.watch()

	m.weight = weights(r, m.host.cores)
	return m, nil
}

// startAll fills the machine with the processes of all its software, as they are
// after its uptime.
func (m *machine) startAll() {
	m.pid, m.taken = 0, nil
	at := time.Duration(0)
	for _, s := range m.software {
		s.processes = nil
		if !s.stopped() {
			began := at
			if t := s.started(); !t.IsZero() {
				began = m.sinceBoot(t)
				if !m.state.StartedAt.IsZero() { // which starts it as well, but not all at once
					began = max(began, at)
				}
			}
			// Right after a boot, what would take longer to start is there already.
			m.start(s, min(began, m.uptime))
		}
		s.replaced, s.restart = false, time.Time{}
		at += 200*time.Millisecond + time.Duration(m.r.Int63n(int64(time.Second)))
	}
	m.startLate()
	m.balance()
	for p := range m.all {
		p.used = work{}.add(p.rate, (0.9+0.2*m.r.Float64())*(m.uptime-p.start).Seconds())
	}
	m.dress()
}

// reboot lets the machine begin again, at the given time. Nothing of what it has
// counted is left.
func (m *machine) reboot(at time.Time, interval time.Duration) {
	m.boot, m.uptime, m.behind = at, m.at.Sub(at), 0
	if at.Equal(m.launched) && !slices.ContainsFunc(m.software, func(s *software) bool { return !s.started().IsZero() }) {
		// The milliseconds that Blitz took to start would change the values of a seed.
		m.uptime = m.uptime.Truncate(min(interval, time.Second))
	}
	m.ended = work{}
	m.startAll()
	busy := 0.0
	for p := range m.all {
		busy += p.rate.user + p.rate.system
	}
	m.busy = busy*m.swing()/float64(m.host.cores) + kernelShare
}

// swing is what the hardware's load makes of that of the processes, at most 1.
func (m *machine) swing() float64 {
	if m.shared == nil {
		return 1
	}
	return m.shared.Swing(m.at)
}

// knownBoot returns when the machine booted: as its state says, or else at the
// launch. A program that runs since before that means that the machine did too.
func (m *machine) knownBoot() time.Time {
	if !m.state.StartedAt.IsZero() {
		return m.state.StartedAt
	}
	boot := m.launched
	if boot.After(m.at) { // the clocks of two instances differ
		boot = m.at
	}
	for _, s := range m.software {
		if t := s.started(); !t.IsZero() && t.Before(boot) {
			boot = t
		}
	}
	return boot
}

// sinceBoot is how long after the boot t was, or zero when it was before.
func (m *machine) sinceBoot(t time.Time) time.Duration { return max(0, t.Sub(m.boot)) }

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
	if runtime == "" {
		runtime = m.member(identity.Program()) // IIS, on a server without one
	}
	for _, b := range env.GeneratorsOn(datagen.Machine{Identity: identity}) {
		if b.Type == generatorType || b.Type == "hardware" {
			continue // reading the processes or the hardware is no work for them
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
			s.asked = append(s.asked, l.events)
			continue
		}
		s := &software{members: []string{name}, load: l, asked: []float64{l.events}, states: map[string]softwareState{}, slowdown: 1}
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
		p.parent = m.managerPID(spec.under, p.start)
	}
	p.pid = m.nextPID()
	if spec.parent > 0 && s.processes[spec.parent-1].spec.waits {
		waiter := s.processes[spec.parent-1].resource
		waiter["process.executable.name"] = kernelName(fmt.Sprintf("tfork(%d)", p.pid))
		if title := s.processes[spec.parent-1].spec.title; title != "" {
			title = fmt.Sprintf(title, p.pid)
			waiter["process.command"], waiter["process.command_line"] = title, title
		}
	}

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
	p.own, p.resource = res, res
}

// managerPID returns the process that starts the programs: the first process of
// the named program, the service manager, or process 1. That one has also taken over
// what started before the named program did. It is 0 for process 1 itself.
func (m *machine) managerPID(program string, start time.Duration) int64 {
	if m.pid == 0 {
		return 0
	}
	for _, s := range m.software {
		if program != "" && s.members[0] == program && len(s.processes) > 0 && s.processes[0].start <= start {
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
				events := s.events(m.state.Rate) / s.slowdown / alike[kind{spec.executable(), spec.parent}]
				p.rate = p.rate.add(spec.each, events)
				p.resident *= 1 + 0.5*events/(events+500)
				// Requests in progress hold a descriptor, and longer when the
				// program is slow.
				p.open += int(min(0.02*events*s.slowdown*s.slowdown, 1000))
			}
			// On a machine under strain, the same work takes more of a processor.
			p.rate.user *= m.state.Latency
			p.rate.system *= m.state.Latency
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

// advance lets the time since the last scrape pass. Every scraper of the scrape
// reads what it leaves.
func (m *machine) advance(interval time.Duration) {
	// One moment for all, so that nothing in the state is later than the scrape.
	now := m.now()
	m.catchUp(now, interval)
	before := m.state
	m.follow(func(h *condition.Hook) *condition.State {
		h.Now() // logs an outage
		return h.At(now)
	})
	first := m.at.IsZero()
	m.moveTo(now, interval)
	if !first && m.state.StartedAt.Equal(before.StartedAt) {
		// Whole intervals, so that the milliseconds of a scrape do not change the values of
		// a seed. What is left of them counts the next time.
		m.pass(interval * max(1, (m.behind+interval/2)/interval))
		m.applyStates(m.state != before)
	} else {
		m.takeStates()
		m.reboot(m.knownBoot(), interval)
	}
	for p := range m.all {
		p.memory = int64(p.resident*(0.99+0.01*m.r.Float64())) / m.host.pageSize * m.host.pageSize
		p.files = int64(p.open)
		if p.busy {
			p.files += m.r.Int63n(3)
		}
	}
}

// maxCatchUp is the most steps that catchUp takes.
const maxCatchUp = 1000

// catchUp lets the time pass in which there were no scrapes, because of an outage
// or because the generator had no work. It goes through what happened meanwhile,
// which the counters show afterwards.
func (m *machine) catchUp(now time.Time, interval time.Duration) {
	if m.at.IsZero() {
		return
	}
	missed := (now.Sub(m.at)+interval/2)/interval - 1
	if missed <= 0 || !m.hook.At(now).StartedAt.Equal(m.state.StartedAt) {
		return // after a reboot, nothing of it is left
	}
	step := (missed + maxCatchUp - 1) / maxCatchUp
	for ; missed > 0; missed -= step {
		m.moveTo(m.at.Add(min(step, missed)*interval), interval)
		before := m.state
		m.follow(func(h *condition.Hook) *condition.State { return h.At(m.at) })
		// Up to the clock's time, since rounding may have left the uptime off it.
		// Otherwise a program could start before its own restart.
		if d := m.sinceBoot(m.at) - m.uptime; d > 0 {
			m.pass(d)
		}
		m.applyStates(m.state != before)
	}
}

// moveTo sets the clock of the machine. The time until then has to pass.
func (m *machine) moveTo(at time.Time, interval time.Duration) {
	if !m.at.IsZero() {
		// Scrapes that come early let too much pass, but never more than one interval.
		m.behind = max(m.behind, -interval) + at.Sub(m.at)
	}
	m.at = at
}

// pass lets the processes work for d.
func (m *machine) pass(d time.Duration) {
	m.uptime += d
	m.behind -= d
	seconds, swing := d.Seconds(), m.swing()
	spent := 0.0
	for p := range m.all {
		step := p.rate.slower(seconds * swing * (1 - noise + 2*noise*m.r.Float64()))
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
	// Started is when it last began to run. A change replaces the processes, so
	// a restart between two scrapes is not lost. Zero means that it is not known.
	Started time.Time
	// Pace is a factor on how much work comes in, on top of the machine's rate. Zero
	// counts as 1.
	Pace float64
	// Attributes are resource attributes that its processes have.
	Attributes map[string]any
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
			p.own = maps.Clone(p.own)
			p.own["process.parent_pid"] = p.parent
		}
	}
}

// takeStates updates the software with what setState asked for, and reports
// whether there was anything.
func (m *machine) takeStates() bool {
	m.mu.Lock()
	pending := m.pending
	if len(pending) > 0 {
		m.pending = map[string]softwareState{}
	}
	m.mu.Unlock()
	if len(pending) == 0 {
		return false
	}
	for i, s := range m.software {
		if i > 0 { // the first is the operating system itself
			s.take(pending)
		}
	}
	return true
}

// take updates s with the states of its members.
func (s *software) take(pending map[string]softwareState) {
	restarted := 0
	for _, name := range s.members {
		state, ok := pending[name]
		if !ok {
			continue
		}
		old := s.states[name]
		state.Version = cmp.Or(state.Version, old.Version)
		if state.Version != old.Version {
			s.replaced = true
		}
		if state.Started.IsZero() {
			state.Started = old.Started
		} else if !state.Started.Equal(old.Started) {
			restarted++
			s.restart = state.Started
		}
		s.states[name] = state
	}
	// A shared service host runs on while one of its services restarts.
	s.replaced = s.replaced || restarted == len(s.members)

	s.slowdown, s.attributes = 1, map[string]any{}
	for _, name := range s.members {
		state := s.states[name]
		s.slowdown = max(s.slowdown, state.Slowdown)
		maps.Copy(s.attributes, state.Attributes)
	}
}

// events is how many events per second s has to handle on a machine with the given
// rate. Each member has its own part in them.
func (s *software) events(rate float64) float64 {
	sum := 0.0
	for i, name := range s.members {
		sum += s.asked[i] * cmp.Or(s.states[name].Pace, 1)
	}
	return sum * rate
}

// started returns when s last began to run, or zero when that was with the
// machine. A shared service host did when all of its services did at once.
func (s *software) started() time.Time {
	at := s.states[s.members[0]].Started
	for _, name := range s.members[1:] {
		if !s.states[name].Started.Equal(at) {
			return time.Time{}
		}
	}
	return at
}

// stopped reports whether nothing of s runs.
func (s *software) stopped() bool {
	for _, name := range s.members {
		if !s.states[name].Stopped {
			return false
		}
	}
	return true
}

// applyStates carries out what setState asked for. strained says that the state
// of the machine as a whole is another one too.
func (m *machine) applyStates(strained bool) {
	if !m.takeStates() && !strained {
		return
	}
	if slices.ContainsFunc(m.software, func(s *software) bool { return !s.restart.IsZero() }) {
		// The uptime can be a little behind the clock. A program could then start
		// before its own restart.
		if d := m.sinceBoot(m.at) - m.uptime; d > 0 {
			m.pass(d)
		}
	}
	for _, s := range m.software {
		stopped := s.stopped()
		if stopped || s.replaced {
			for _, p := range s.processes {
				m.ended = m.ended.add(p.used, 1)
			}
			s.processes = nil
			m.disown(s)
		}
		if !stopped && s.processes == nil {
			at := m.uptime
			if !s.restart.IsZero() {
				at = min(at, m.sinceBoot(s.restart))
			}
			m.start(s, at)
		}
		s.replaced, s.restart = false, time.Time{}
	}
	m.startLate()
	m.balance()
	m.dress()
}

// watched is software that the hook tells about.
type watched struct {
	name  string            // for setState
	hooks []*condition.Hook // of the service and the application that it is
	last  []*condition.State
}

// watch finds the software that the hook can tell about, and takes its state
// from the start.
func (m *machine) watch() {
	m.state = m.hook.Now()
	if m.hook == nil {
		return
	}
	byName := map[string]*watched{}
	add := func(software string) {
		name := m.member(software)
		if name == "" {
			return // nothing that has a process
		}
		w := byName[name]
		if w == nil {
			w = &watched{name: name}
			byName[name] = w
			m.programs = append(m.programs, w)
		}
		w.hooks, w.last = append(w.hooks, m.hook.Program(software)), append(w.last, nil)
	}
	for _, s := range m.host.id.Services {
		add(s.Name)
	}
	for _, a := range m.host.id.Applications {
		add(a.Name)
	}
	m.follow((*condition.Hook).Now)
	m.takeStates()
}

// follow reads the state of the machine and its software, and passes on what is
// new.
func (m *machine) follow(read func(*condition.Hook) *condition.State) {
	if m.hook == nil {
		return
	}
	m.state = read(m.hook)
	for _, w := range m.programs {
		changed := false
		for i, h := range w.hooks {
			state := read(h)
			changed = changed || state != w.last[i]
			w.last[i] = state
		}
		if changed {
			m.setState(w.name, w.combine(m.state))
		}
	}
}

// combine returns the state of software on a machine in the given state. That
// one slows down everything, so it is no slowdown of the software. Its rate is no pace
// of the software either.
func (w *watched) combine(machine *condition.State) softwareState {
	out := softwareState{Attributes: map[string]any{}}
	for _, s := range w.last {
		out.Stopped = out.Stopped || s.Stopped
		out.Slowdown = max(out.Slowdown, s.Latency/machine.Latency)
		if s.Rate != machine.Rate {
			out.Pace = s.Rate / machine.Rate
		}
		if s.StartedAt.After(out.Started) {
			out.Started = s.StartedAt
		}
		maps.Copy(out.Attributes, s.Attributes)
		for _, key := range []string{"service.version", "process.runtime.version"} {
			version, _ := s.Attributes[key].(string)
			out.Version += version
		}
	}
	return out
}

// dress puts the attributes of the machine's state, and those of each program's,
// on the processes. Records that were sent keep the maps they have.
func (m *machine) dress() {
	for _, s := range m.software {
		for _, p := range s.processes {
			p.resource = p.own
			if len(m.state.Attributes)+len(s.attributes) > 0 {
				p.resource = maps.Clone(p.own)
				maps.Copy(p.resource, m.state.Attributes)
				maps.Copy(p.resource, s.attributes)
			}
		}
	}
}

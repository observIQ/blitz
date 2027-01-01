package datagen

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand"
	"slices"
	"sort"
	"strconv"
	"time"

	"go.uber.org/zap"
)

// FailureKind is what fails, and how. The set is open: a reader follows a
// failure of a kind it does not know by its other fields.
type FailureKind string

// The kinds of failure.
const (
	// Hardware.
	FailureDisk           FailureKind = "disk"
	FailureMemory         FailureKind = "memory"    // an uncorrectable error, which halts the machine
	FailureProcessor      FailureKind = "processor" // halts the machine as well
	FailureDiskController FailureKind = "disk_controller"
	FailureBattery        FailureKind = "battery"
	FailurePowerSupply    FailureKind = "power_supply"
	FailureFan            FailureKind = "fan"     // of the chassis or of a power supply
	FailureMachine        FailureKind = "machine" // hardware that is no component, such as the mainboard

	// Service.
	FailureCrash       FailureKind = "crash"
	FailureHang        FailureKind = "hang" // its processes stay, and do nothing
	FailureOutOfMemory FailureKind = "out_of_memory"

	// Network.
	FailurePort          FailureKind = "network_port"
	FailureNetworkDevice FailureKind = "network_device"
	FailurePartition     FailureKind = "partition" // the uplink of a rack or datacenter

	// Power.
	FailurePowerFeed FailureKind = "power_feed" // one feed of a rack
	FailureRackPower FailureKind = "rack_power" // every feed of a rack with several
	FailureSitePower FailureKind = "site_power"

	// Dates that nobody kept.
	FailureExpiredCertificate FailureKind = "expired_certificate"
	FailureExpiredCredential  FailureKind = "expired_credential" // #nosec G101 -- the name of a kind of failure
)

// FailureState is what a failure makes of a machine or program.
type FailureState string

const (
	// FailureDown means that it does not run. It starts anew afterwards.
	FailureDown FailureState = "down"
	// FailureUnreachable means that it runs on, but nothing reaches it or comes
	// from it.
	FailureUnreachable FailureState = "unreachable"
	// FailureFailing means that it runs, and that all it is asked for fails.
	FailureFailing FailureState = "failing"
	// FailureDegraded means that it works, but worse. This one does not spread.
	FailureDegraded FailureState = "degraded"
)

// Silent reports whether no telemetry comes from something in the state.
func (s FailureState) Silent() bool { return s == FailureDown || s == FailureUnreachable }

// Failure is something that breaks by itself. What breaks in turn is not in it:
// see Consequences.
type Failure struct {
	ID   string // unique in the environment, such as "failure-2"
	Time time.Time
	Kind FailureKind
	// Subject is what broke, where the other fields do not tell: the rack or site,
	// the name on the certificate, or the Credential.ID.
	Subject string
	// Component is the Component.ID of what broke in the one target, or "" for no
	// component. Feeds are the power feeds that are off. Whether a machine stops for
	// want of either is up to its Hardware, so that is a Consequence.
	Component string
	Feeds     []string
	// Targets are the machines or programs that fail with it directly. Those of
	// a partition still reach each other. For a single power feed they are the
	// machines with a power supply on it.
	Targets []Endpoint
	State   FailureState

	// Lead is how long the failure announces itself before the targets get into State.
	// They are degraded in that time, unless it is that of a Component, which works
	// until it fails.
	Lead time.Duration
	// Lasts is how long they are in State, until the repair.
	Lasts time.Duration
	// The next three hold while the targets are degraded or failing, which they are not
	// yet in the Lead of a Component. Zero means unchanged.
	ErrorShare float64 // of the records, from 0 to 1, on top of the usual errors
	Latency    float64 // factor on how long things take
	Rate       float64 // factor on how often records come

	// Failover is how long it takes what depends on a target to turn to another
	// one that can stand in for it.
	Failover time.Duration
}

// Begin is when the targets get into State.
func (f *Failure) Begin() time.Time { return f.Time.Add(f.Lead) }

// End is when the failure is repaired.
func (f *Failure) End() time.Time { return f.Begin().Add(f.Lasts) }

// PowerLost reports whether the targets are down for want of power, so that not
// even their management controllers run.
func (f *Failure) PowerLost() bool { return f.State == FailureDown && len(f.Feeds) > 0 }

// FailureOpts sets how many failures there are, and their scale. The zero value
// turns them off.
type FailureOpts struct {
	// Count is how many are drawn. Those that a date causes come on top.
	Count int
	// Duration and Period are those of ChangeOpts.
	Duration, Period time.Duration
}

// repairTime is how long a repair takes. The times are lognormally distributed,
// with a median far below the mean.
type repairTime struct{ median, mean time.Duration }

// The times to repair of 22 systems over nine years, by root cause. Schroeder and
// Gibson, "A large-scale study of failures in high-performance computing systems",
// DSN 2006, table 2. The lognormal distribution fits them best, says section 6.
var (
	hardwareRepair = repairTime{64 * time.Minute, 342 * time.Minute}
	softwareRepair = repairTime{33 * time.Minute, 369 * time.Minute}
	networkRepair  = repairTime{70 * time.Minute, 247 * time.Minute}
	powerRepair    = repairTime{269 * time.Minute, 572 * time.Minute} // "environment": power and cooling
)

// maxRepair keeps the far end of the distribution in the range of a Duration.
const maxRepair = 365 * oneDay

func (t repairTime) draw(r *rand.Rand) time.Duration {
	sigma := math.Sqrt(2 * math.Log(float64(t.mean)/float64(t.median)))
	d := float64(t.median) * math.Exp(sigma*r.NormFloat64())
	return time.Duration(min(d, float64(maxRepair))).Truncate(time.Millisecond)
}

// How often things fail in a year. It decides which failure of a class is drawn,
// not how many there are.
const (
	// Backblaze, "Hard Drive Reliability & Test Data", annual rate for 2025: 4,317 of
	// the drives failed in 115,638,676 drive days.
	diskRate = 0.0136
	// Schroeder, Pinheiro and Weber, "DRAM Errors in the Wild", SIGMETRICS 2009,
	// section 3.1: machines with an uncorrectable error, which halts them.
	memoryRate = 0.013
	// Vishwanath and Nagappan, "Characterizing Cloud Computing Hardware
	// Reliability", SoCC 2010, sections 3.1 and 3.2: 8% of the servers fail, 18% of
	// those for another reason than a disk, memory or the RAID controller.
	serverRate = 0.08 * 0.18
	// Gill, Jain and Nagappan, "Understanding Network Failures in Data Centers",
	// SIGCOMM 2011, figure 4 (ToR-1, AggS-1, LB-1) and figure 5 (TRUNK, IX).
	rackSwitchRate   = 0.039
	coreDeviceRate   = 0.111
	loadBalancerRate = 0.214
	rackUplinkRate   = 0.054
	siteUplinkRate   = 0.028

	// These have no source, and are assumptions: that a storage array fails as
	// often as a server, and that all programs fail equally often.
	arrayRate   = serverRate
	programRate = 1
)

const (
	// These have no source either.
	latencyOfRebuild     = 3   // a disk array that rebuilds
	latencyOfFullMemory  = 4   // before a program runs out of it
	rateWithExpiredCert  = 0.1 // the few clients that do not check
	untilOutOfMemory     = 5 * time.Minute
	failoverTime         = 30 * time.Second // Patroni, for one, waits that long by default (ttl)
	maxTogether          = 2                // failures at once
	attemptsPerFailure   = 60
	attemptsInOwnStretch = 20
	fullAfter            = 5 // failures in a row that do not fit: there is no room for more
)

// Why a failure that was drawn cannot happen.
const (
	rejectedOverlap     = "overlap"             // too many failures at once, or one of something that already fails
	rejectedTooBig      = "over_half_the_hosts" // silent
	rejectedUnnoticed   = "unnoticed"           // no host or network device would show it
	rejectedChangeEvent = "change_event"        // one happens to a machine that would be silent
	rejectedNoTime      = "no_time"             // it would not end in time
)

// failureCandidate is a failure that could happen.
type failureCandidate struct {
	rate float64
	Failure
	repair repairTime
}

// failurePlanner draws the failures.
type failurePlanner struct {
	env      *Environment
	now      time.Time
	opts     FailureOpts
	scale    changePlanner // for the lengths, which follow the same rules
	graph    *RelationshipGraph
	layout   *PhysicalLayout
	machines []Machine
	changes  map[string][]*ChangeEvent // by Machine.ID
	classes  [][]failureCandidate
	planned  []*Failure
	classOf  map[*Failure]int // index in classes, of those in planned that have not expired
	goals    []goal           // that the plan meets
	rejected map[string]int
}

func (o FailureOpts) enabled() bool { return o.Count > 0 && o.Duration > 0 }

// assignFailures fills env.Failures, once everything else is there. byInstance are the
// generators of each of env.Partitions, or nothing when they are not known.
func assignFailures(env *Environment, seed int64, now time.Time, opts FailureOpts, logger *zap.Logger, byInstance ...boundGenerators) error {
	if !opts.enabled() {
		return nil
	}
	opts.Period = max(opts.Period, opts.Duration)
	p, err := newFailurePlanner(env, now, opts)
	if err != nil {
		return err
	}
	if len(env.ChangeEvents) == 0 { // or else those renew them in time
		p.expire(seededRNG(seed, "expired"))
	}
	expired := len(p.planned)
	p.draw(seededRNG(seed, "drawn"))
	rejected := maps.Clone(p.rejected) // the log tells why there are too few, not what this tries
	p.reachGenerators(seededRNG(seed, "reach"), expired, bindingsByMachine(env), false)
	if err := p.crossPartitions(seededRNG(seed, "partitions"), expired); err != nil {
		return err // safety net, as there
	}
	for i, bound := range byInstance {
		// One that hits what the instance describes will do, so that the plan keeps some
		// of each class.
		p.reachGenerators(seededRNG(seed, "reach/"+env.Partitions[i].Instance), expired, bound, true)
	}
	p.rejected = rejected

	slices.SortStableFunc(p.planned, func(a, b *Failure) int { return a.Time.Compare(b.Time) })
	for i, f := range p.planned {
		f.ID = "failure-" + strconv.Itoa(i+1)
	}
	env.Failures = p.planned
	if logger != nil {
		drawn := len(p.planned) - expired
		logger.Info("failures drawn", zap.Int("asked", opts.Count), zap.Int("drawn", drawn), zap.Int("expired", expired),
			zap.Duration("duration", opts.Duration), zap.Duration("period", opts.Period))
		if drawn < opts.Count {
			logger.Warn("fewer failures than asked for", zap.Int("asked", opts.Count), zap.Int("drawn", drawn), zap.Any("rejected", p.rejected))
		}
	}
	return nil
}

func newFailurePlanner(env *Environment, now time.Time, opts FailureOpts) (*failurePlanner, error) {
	// Not env's shared graph, so that the environment is the same as without.
	graph, err := NewRelationshipGraph(env)
	if err != nil {
		return nil, err
	}
	layout, err := NewPhysicalLayout(env)
	if err != nil {
		return nil, err
	}
	p := &failurePlanner{
		env: env, now: now, opts: opts, scale: changePlanner{opts: ChangeOpts{Duration: opts.Duration, Period: opts.Period}},
		graph: graph, layout: layout, machines: env.Machines(), changes: map[string][]*ChangeEvent{},
		classOf: map[*Failure]int{}, rejected: map[string]int{},
	}
	for _, c := range env.ChangeEvents {
		p.changes[c.Target.MachineID] = append(p.changes[c.Target.MachineID], c)
	}
	return p, nil
}

// draw plans the failures that chance causes. The classes take turns, so that a
// short run has one of each. By their rates alone it would have only the most
// frequent ones.
func (p *failurePlanner) draw(r *rand.Rand) {
	p.classes = [][]failureCandidate{p.hardware(), p.services(), p.network(), p.power()}
	r.Shuffle(len(p.classes), func(i, j int) { p.classes[i], p.classes[j] = p.classes[j], p.classes[i] }) // #nosec G404
	upTo := make([][]float64, len(p.classes))
	for i, class := range p.classes {
		upTo[i] = ratesUpTo(class)
	}
	inVain := 0 // how many in a row did not fit
	for i := range p.opts.Count {
		if n := len(p.planned); i > 0 && n > 0 && p.drawPartner(r, p.planned[n-1]) {
			inVain = 0
			continue
		}
		before := len(p.planned)
		for turn := range p.classes {
			class := (i + turn) % len(p.classes)
			// A class with nothing to offer leaves its turn to the next one.
			if p.drawFrom(r, p.classes[class], upTo[class], i) {
				p.classOf[p.planned[len(p.planned)-1]] = class
				break
			}
		}
		if inVain++; len(p.planned) > before {
			inVain = 0
		}
		if inVain == fullAfter {
			return // the others would only take time to refuse
		}
	}
}

// drawFrom plans one failure of a class, the i-th of all. It looks for a time in
// that one's stretch of the duration first, and then anywhere. upTo is ratesUpTo of
// the class.
func (p *failurePlanner) drawFrom(r *rand.Rand, class []failureCandidate, upTo []float64, i int) bool {
	if len(class) == 0 {
		return false
	}
	for attempt := range attemptsPerFailure {
		pick := pickByRate(r, upTo)
		f := class[pick].Failure
		f.Targets = slices.Clone(f.Targets)
		f.Lasts = p.length(class[pick].repair.draw(r))
		// Something normal comes before the first failure, to compare with.
		at := r.Float64() // #nosec G404
		if attempt < attemptsInOwnStretch {
			at = (float64(i) + at) / float64(p.opts.Count)
		} else {
			f.Lasts = p.shorter(f.Lasts, attempt-attemptsInOwnStretch, attemptsPerFailure-attemptsInOwnStretch)
		}
		if p.add(f, time.Duration((0.05+float64(0.95*at))*float64(p.opts.Duration))) { // converted as in changePlanner.times
			return true
		}
	}
	return false
}

// ratesUpTo returns the sum of the rates up to and with each candidate. A large fleet
// has a hundred thousand of them, too many to add up for each pick.
func ratesUpTo(candidates []failureCandidate) []float64 {
	out, sum := make([]float64, len(candidates)), 0.0
	for i := range candidates {
		sum += candidates[i].rate
		out[i] = sum
	}
	return out
}

// pickByRate returns the index of a candidate. What fails more often comes up more
// often.
func pickByRate(r *rand.Rand, upTo []float64) int {
	last := len(upTo) - 1
	x := r.Float64() * upTo[last] // #nosec G404
	return sort.Search(last, func(i int) bool { return x < upTo[i] })
}

// length is how long a failure takes here that takes d in a real fleet: as long,
// but at most a tenth of the duration.
func (p *failurePlanner) length(d time.Duration) time.Duration {
	return max(min(d, p.opts.Duration/10).Truncate(time.Millisecond), p.scale.outage(0))
}

// shorter is how long a failure of length d takes when it did not fit: less with each
// attempt, and the shortest there is in the second half of them.
func (p *failurePlanner) shorter(d time.Duration, attempt, attempts int) time.Duration {
	d = min(d, p.opts.Duration/10)
	return p.length(d - d*time.Duration(2*(attempt+1))/time.Duration(attempts))
}

// add plans f for a time after the start, unless something speaks against it.
func (p *failurePlanner) add(f Failure, at time.Duration) bool {
	f.Time = p.now.Add(at.Truncate(time.Millisecond))
	f.Failover = p.scale.outage(failoverTime)
	f.ID = "new"
	if why := p.objection(&f); why != "" {
		p.rejected[why]++
		return false
	}
	f.ID = strconv.Itoa(len(p.planned))
	p.planned = append(p.planned, &f)
	return true
}

// spell is a time in which a machine or program is in a state.
type spell struct {
	Endpoint
	from, until time.Time
}

func silentSpells(failures []*Failure, consequences []Consequence) []spell {
	return spellsOf(FailureState.Silent, failures, consequences)
}

func spellsOf(which func(FailureState) bool, failures []*Failure, consequences []Consequence) []spell {
	var out []spell
	for _, f := range failures {
		if which(f.State) {
			for _, e := range f.Targets {
				out = append(out, spell{e, f.Begin(), f.End()})
			}
		}
	}
	for _, c := range consequences {
		if which(c.State) {
			out = append(out, spell{c.On, c.From, c.Until})
		}
	}
	return out
}

// objection says why f cannot be planned, or "".
func (p *failurePlanner) objection(f *Failure) string {
	if f.End().After(p.now.Add(p.opts.Duration)) {
		return rejectedNoTime
	}
	together := []*Failure{f}
	for _, other := range p.planned {
		if other.Time.Before(f.End()) && f.Time.Before(other.End()) {
			together = append(together, other)
		}
	}
	if len(together) > maxTogether {
		return rejectedOverlap
	}
	alone := cascade(p.graph, together[:1])
	if !p.noticed(f, alone) {
		return rejectedUnnoticed
	}
	if len(together) > 1 {
		other := together[1:]
		if touches(silentSpells(together[:1], alone), other[0]) || touches(silentSpells(other, cascade(p.graph, other)), f) ||
			shareTarget(f, other[0]) && !f.differs(other[0]) {
			return rejectedOverlap
		}
		alone = cascade(p.graph, together)
	}
	spells := silentSpells(together, alone)
	hosts := map[string]bool{}
	for _, s := range spells {
		if m, _ := p.graph.Machine(s.MachineID); s.Software == "" && m.Kind == KindSystem {
			hosts[s.MachineID] = true
		}
	}
	if len(hosts) > max(1, len(p.env.Systems)/2) {
		return rejectedTooBig
	}
	// The clients of a program that reports only errors turn to others too.
	gone := spellsOf(func(s FailureState) bool { return s.Silent() || s == FailureFailing }, together, alone)
	if slices.ContainsFunc(spells, p.changesWhileSilent) || slices.ContainsFunc(gone, p.losesStandIn) {
		return rejectedChangeEvent
	}
	return ""
}

// touches reports whether a target of f is on a machine that is silent at any
// time, or is a program that is.
func touches(spells []spell, f *Failure) bool {
	return slices.ContainsFunc(spells, func(s spell) bool {
		return slices.ContainsFunc(f.Targets, func(e Endpoint) bool {
			return s.MachineID == e.MachineID && (s.Software == "" || s.Software == e.Software)
		})
	})
}

func shareTarget(a, b *Failure) bool {
	return slices.ContainsFunc(a.Targets, func(e Endpoint) bool { return slices.Contains(b.Targets, e) })
}

// meets reports whether a change event happens during the spell.
func (s spell) meets(c *ChangeEvent) bool { return c.Time.Before(s.until) && !c.End().Before(s.from) }

// changesWhileSilent reports whether a change event happens to something while it is
// silent. It could not.
func (p *failurePlanner) changesWhileSilent(s spell) bool {
	return slices.ContainsFunc(p.changes[s.MachineID], func(c *ChangeEvent) bool {
		return s.meets(c) && (s.Software == "" || c.Target.Software == "" || c.Target.Software == s.Software)
	})
}

// losesStandIn reports whether a change event takes down what could stand in for
// something that is gone. The consequences would not tell the whole story.
func (p *failurePlanner) losesStandIn(s spell) bool {
	if len(p.changes) == 0 {
		return false
	}
	for r := range p.graph.To(s.MachineID, DependsOn) {
		if s.Software != "" && r.To != s.Endpoint {
			continue
		}
		for other := range p.graph.From(r.From.MachineID, DependsOn) {
			if other.From != r.From || other.Requirement != r.Requirement {
				continue
			}
			for _, c := range p.changes[other.To.MachineID] {
				if c.Outage > 0 && s.meets(c) && (c.Target.Software == "" || c.Target.Software == other.To.Software) {
					return true
				}
			}
		}
	}
	return false
}

// noticed reports whether f shows in what a generator can describe: a host, a
// program that logs, a network device that falls silent, or the parts of any
// machine.
func (p *failurePlanner) noticed(f *Failure, consequences []Consequence) bool {
	if f.takesParts() {
		return true // a hardware generator can describe any machine
	}
	return slices.ContainsFunc(f.Targets, func(e Endpoint) bool { return p.describable(e, f.State) }) ||
		slices.ContainsFunc(consequences, func(c Consequence) bool { return !c.Failover && p.describable(c.On, c.State) })
}

// describable reports whether a generator can describe e, and show that it is in a
// state.
func (p *failurePlanner) describable(e Endpoint, state FailureState) bool {
	m, _ := p.graph.Machine(e.MachineID)
	switch {
	case m.Kind == KindNetworkSystem:
		return state.Silent()
	case m.Kind != KindSystem:
		return false
	default:
		return e.Software == "" || slices.Contains(configurable, e.Software) || databaseClients[e.Software] != nil
	}
}

// inDatacenter reports whether m is a host other than somebody's own computer,
// for which the rates of server hardware hold.
func inDatacenter(m Machine) bool {
	s, ok := m.Identity.(*SystemIdentity)
	return ok && s.Role != RoleWorkstation
}

// hardware returns what can fail in the machines of a datacenter.
func (p *failurePlanner) hardware() []failureCandidate {
	var out []failureCandidate
	for _, m := range p.machines {
		on := []Endpoint{{MachineID: m.ID}}
		if m.Kind != KindSystem || inDatacenter(m) {
			for _, how := range failingParts {
				out = append(out, p.parts(m, how)...)
			}
		}
		switch {
		case inDatacenter(m):
			out = append(out, failureCandidate{serverRate, Failure{Kind: FailureMachine, Targets: on, State: FailureDown}, hardwareRepair})
		case m.Kind == KindStorageSystem:
			out = append(out, failureCandidate{arrayRate, Failure{Kind: FailureMachine, Targets: on, State: FailureDown}, hardwareRepair})
		}
	}
	return out
}

func (p *failurePlanner) services() []failureCandidate {
	fails := map[string]bool{appExchange: true}
	for _, app := range configurable {
		fails[app] = true
	}
	for app := range databaseClients {
		fails[app] = true
	}
	for _, d := range slices.Concat(databases, caches) {
		fails[d.app] = true
	}
	var out []failureCandidate
	for _, m := range p.machines {
		s, ok := m.Identity.(*SystemIdentity)
		if !ok || !inDatacenter(m) {
			continue
		}
		for _, app := range s.Applications {
			if !fails[app.Name] {
				continue
			}
			on := []Endpoint{{m.ID, app.Name}}
			lead := p.scale.outage(untilOutOfMemory)
			out = append(out,
				failureCandidate{programRate, Failure{Kind: FailureCrash, Targets: on, State: FailureDown}, softwareRepair},
				failureCandidate{programRate, Failure{Kind: FailureHang, Targets: on, State: FailureUnreachable}, softwareRepair},
				failureCandidate{programRate, Failure{Kind: FailureOutOfMemory, Targets: on, State: FailureDown, Lead: lead, Latency: latencyOfFullMemory}, softwareRepair})
		}
	}
	return out
}

func (p *failurePlanner) network() []failureCandidate {
	var out []failureCandidate
	for _, m := range p.machines {
		on := []Endpoint{{MachineID: m.ID}}
		out = append(out, p.parts(m, failingPorts)...)
		if id, ok := m.Identity.(*NetworkSystemIdentity); ok {
			rate := coreDeviceRate
			switch {
			case id.LoadBalancing != nil:
				rate = loadBalancerRate
			case modelMounts[id.Model].mount != inRack:
				rate = rackSwitchRate
			}
			out = append(out, failureCandidate{rate, Failure{Kind: FailureNetworkDevice, Targets: on, State: FailureDown}, networkRepair})
		}
	}
	partition := func(rate float64, place PhysicalLocation) {
		// One machine alone is the business of its own link.
		if in := p.wholeIn(place); len(in) > 1 {
			out = append(out, failureCandidate{rate, Failure{Kind: FailurePartition, Subject: place.String(), Targets: in, State: FailureUnreachable}, networkRepair})
		}
	}
	p.racks(func(place PhysicalLocation, _ []string) { partition(rackUplinkRate, place) })
	var datacenters []PhysicalLocation
	for _, s := range p.env.Sites {
		for _, d := range s.Datacenters {
			datacenters = append(datacenters, PhysicalLocation{Site: s.Name, Datacenter: d.Name})
		}
	}
	if len(datacenters) > 1 {
		for _, place := range datacenters {
			partition(siteUplinkRate, place)
		}
	}
	return out
}

// power returns what can cut the power. One feed only takes it from the supplies on
// it. The feeds of a rack also go together, since what is behind them is often one
// and the same, and then nothing in the rack has any.
func (p *failurePlanner) power() []failureCandidate {
	var out []failureCandidate
	kinds := map[FailureKind]float64{}
	add := func(f Failure) {
		if len(f.Targets) > 0 {
			kinds[f.Kind]++
			out = append(out, failureCandidate{0, f, powerRepair})
		}
	}
	atSite, onFeed := map[string][]string{}, p.env.MachinesByFeed()
	p.racks(func(place PhysicalLocation, feeds []string) {
		for _, feed := range feeds {
			var on []Endpoint
			for _, id := range onFeed[feed] {
				on = append(on, Endpoint{MachineID: id})
			}
			add(Failure{Kind: FailurePowerFeed, Feeds: []string{feed}, Targets: on, State: FailureDegraded})
		}
		if len(feeds) > 1 {
			add(Failure{Kind: FailureRackPower, Subject: place.String(), Feeds: feeds, Targets: p.wholeIn(place), State: FailureDown})
		}
		atSite[place.Site] = append(atSite[place.Site], feeds...)
	})
	for _, s := range p.env.Sites {
		if len(s.Datacenters) > 0 { // a field site has no supply of its own in the layout
			add(Failure{Kind: FailureSitePower, Subject: s.Name, Feeds: atSite[s.Name], Targets: p.wholeIn(PhysicalLocation{Site: s.Name}), State: FailureDown})
		}
	}
	// No source tells how often each happens, so they are equally likely. By their
	// numbers, a large fleet would hardly ever lose a site.
	for i := range out {
		out[i].rate = 1 / kinds[out[i].Kind]
	}
	return out
}

// racks visits every rack in the order of the sites, with its power feeds.
func (p *failurePlanner) racks(visit func(PhysicalLocation, []string)) {
	inRooms := func(at PhysicalLocation, rooms []*Room) {
		for _, room := range rooms {
			for _, row := range room.Rows {
				for _, rack := range row.Racks {
					at.Room, at.Row, at.Rack = room.Name, row.Name, rack.Name
					visit(at, rack.PowerFeeds)
				}
			}
		}
	}
	for _, s := range p.env.Sites {
		for _, d := range s.Datacenters {
			inRooms(PhysicalLocation{Site: s.Name, Datacenter: d.Name}, d.Rooms)
		}
		inRooms(PhysicalLocation{Site: s.Name}, s.Rooms)
	}
}

// wholeIn returns the machines that are in a place with all they consist of. An
// object store goes on without the nodes in one of its racks.
func (p *failurePlanner) wholeIn(place PhysicalLocation) []Endpoint {
	var out []Endpoint
	for _, m := range p.layout.MachinesIn(place) {
		if at := m.Location(); at != nil && slices.Contains(at.places(), place) {
			out = append(out, Endpoint{MachineID: m.ID})
		}
	}
	return out
}

// expire plans what happens on the dates that nobody keeps. Like the failures
// that are drawn, there are at most Count: the first ones to come.
func (p *failurePlanner) expire(r *rand.Rand) {
	type expiry struct {
		after time.Duration
		Failure
	}
	var all []expiry
	plan := func(due time.Time, f Failure) {
		if after := due.Sub(p.now); after >= 0 && after < p.opts.Period {
			all = append(all, expiry{after, f})
		}
	}
	for _, c := range p.env.Certificates {
		m, _ := p.graph.Machine(c.MachineID)
		f := Failure{Kind: FailureExpiredCertificate, Subject: c.Cert.SubjectCN, Targets: []Endpoint{{c.MachineID, c.Application}}}
		switch {
		case c.Application != "":
			// It runs, and few clients still talk to it.
			f.State, f.Rate = FailureDegraded, rateWithExpiredCert
		case m.Kind == KindObjectStore:
			// Its nodes run on as well. Programs do check, so all they ask for fails.
			f.State, f.Rate = FailureFailing, rateWithExpiredCert
		default:
			continue // a domain controller's, which only sign-in by smart card needs
		}
		plan(c.Cert.ValidTo, f)
	}
	accounts := map[string]*ServiceAccount{}
	for _, a := range p.env.ServiceAccounts {
		if a.Kind == ServiceAccountDomainUser && len(a.Applications) > 0 {
			accounts[a.Name] = a
		}
	}
	for _, c := range p.env.Credentials {
		a := accounts[c.Account]
		if a == nil || c.Kind != CredentialServiceAccountPassword {
			continue
		}
		f := Failure{Kind: FailureExpiredCredential, Subject: c.ID, State: FailureDown} // it cannot start again
		for _, host := range a.Hosts {
			for _, app := range a.Applications {
				f.Targets = append(f.Targets, Endpoint{systemID(host), app})
			}
		}
		plan(c.DueAt, f)
	}
	slices.SortStableFunc(all, func(a, b expiry) int { return cmp.Compare(a.after, b.after) })
	for _, e := range all {
		if len(p.planned) == p.opts.Count {
			return
		}
		e.Lasts = p.length(softwareRepair.draw(r))
		p.add(e.Failure, p.scale.compress(e.after))
	}
}

// ValidateFailures reports the first failure of env that is out of order,
// happens to something env does not have, or has a value that makes no sense.
func ValidateFailures(env *Environment) error {
	if len(env.Failures) == 0 {
		return nil
	}
	exists, ids, machines := endpointCheck(env), map[string]bool{}, map[string]Machine{}
	for _, m := range env.Machines() {
		machines[m.ID] = m
	}
	parts := map[string]map[string]bool{} // component IDs by machine, of those asked for
	has := func(id, component string) bool {
		if parts[id] == nil {
			parts[id] = map[string]bool{}
			for _, h := range machines[id].Hardware() {
				for _, c := range h.Components {
					parts[id][c.ID] = true
				}
			}
		}
		return parts[id][component]
	}
	check := func(f *Failure) error {
		switch {
		case f.ID == "":
			return errors.New("has no ID")
		case ids[f.ID]:
			return fmt.Errorf("has the ID %q of another", f.ID)
		case f.Kind == "":
			return errors.New("has no kind")
		case len(f.Targets) == 0:
			return errors.New("has no target")
		case f.State != FailureDown && f.State != FailureUnreachable && f.State != FailureFailing && f.State != FailureDegraded:
			return fmt.Errorf("has the unknown state %q", f.State)
		case f.Lead < 0 || f.Failover < 0:
			return errors.New("has a negative lead or failover")
		case f.Lasts <= 0:
			return errors.New("does not last")
		}
		if err := checkTime(f.Time); err != nil {
			return err
		}
		ids[f.ID] = true
		for _, e := range f.Targets {
			if err := exists(e); err != nil {
				return err
			}
		}
		if slices.Contains(f.Feeds, "") {
			return errors.New("names a power feed without a name")
		}
		if f.Component != "" {
			on := f.Targets[0]
			if len(f.Targets) > 1 || on.Software != "" {
				return fmt.Errorf("needs one machine for the component %q", f.Component)
			}
			if !has(on.MachineID, f.Component) {
				return fmt.Errorf("names the component %q, which %q does not have", f.Component, on.MachineID)
			}
		}
		return checkFactors(f.ErrorShare, f.Rate, f.Latency)
	}
	for i, f := range env.Failures {
		if f == nil {
			return fmt.Errorf("failures[%d] is nil", i)
		}
		if err := check(f); err != nil {
			return fmt.Errorf("failures[%d] %w", i, err)
		}
		if i > 0 && f.Time.Before(env.Failures[i-1].Time) {
			return fmt.Errorf("failures[%d] is before the one it follows", i)
		}
	}
	return nil
}

package datagen

import (
	"maps"
	"math/rand"
	"slices"
	"time"
)

// FailureReach is what a failure in the partitions of other instances does in the
// partition of one.
type FailureReach struct {
	*Failure
	// Instances speak for the targets. A failure of a whole site can have several.
	Instances []string
	// On are the machines and programs that fail or get worse in turn, each once and
	// in order of time. After them come those that go on, but notice it as clients: they
	// call a database or cache that is slow or fails or, when the environment has
	// traffic, talk to something that is gone or slow. Described are those that show it in
	// the records of a generator of this instance, connections aside.
	On, Described []Endpoint
	// From and Until are when the first of that begins and the last ends.
	From, Until time.Time
}

// trouble is what the clients of on could notice. What fails can be slow first and
// then gone.
type trouble struct {
	on                  Endpoint
	from, until         time.Time
	gone, failing, slow bool
}

// troubles returns those of what f hits and of its consequences, in that order.
func troubles(f *Failure, consequences []Consequence) []trouble {
	var out []trouble
	for _, e := range f.Targets {
		t := trouble{on: e, from: f.Begin(), until: f.End(), gone: f.State.Silent()}
		worse := trouble{on: e, from: f.Begin(), until: f.End(), failing: f.ErrorShare > 0 || f.State == FailureFailing, slow: f.Latency > 0}
		if f.Lead > 0 && f.Component == "" { // a component works until it fails
			worse.from, worse.failing = f.Time, f.ErrorShare > 0
			if t.gone {
				worse.until = f.Begin()
			}
			out = append(out, worse)
		}
		if !t.gone {
			t.failing, t.slow = f.ErrorShare > 0 || f.State == FailureFailing, f.Latency > 0
		}
		out = append(out, t)
	}
	for _, c := range consequences {
		gone := c.State.Silent()
		out = append(out, trouble{on: c.On, from: c.From, until: c.Until, gone: gone, failing: !gone && c.ErrorShare > 0, slow: !gone && c.Latency > 0})
	}
	return out
}

// clientsOf returns what notices t. The calling ones are the programs that ask t.on
// first for their database or cache, and have no other when it is gone. The talking
// ones open connections to it, which show only when env has traffic.
func (g *RelationshipGraph) clientsOf(env *Environment, t trouble) (calling, talking []Endpoint) {
	hit := func(e Endpoint) bool { return e.MachineID == t.on.MachineID && g.within(e, t.on) }
	for r := range g.To(t.on.MachineID, DependsOn) {
		if r.Requirement != RequirementDatabase && r.Requirement != RequirementCache || !hit(r.To) {
			continue
		}
		servers := g.Servers(r.From, r.Requirement)
		if servers[0] == r.To && (t.failing || t.slow || t.gone && !slices.ContainsFunc(servers, func(e Endpoint) bool { return !hit(e) })) {
			calling = append(calling, r.From)
		}
	}
	if env.Traffic != nil && (t.gone || t.slow) {
		for r := range g.To(t.on.MachineID, TalksTo) {
			if hit(r.To) {
				talking = append(talking, r.From)
			}
		}
	}
	return calling, talking
}

// within reports whether e is whole, or runs in it. A service is its application.
func (g *RelationshipGraph) within(e, whole Endpoint) bool {
	return whole.Software == "" || g.program(e) == g.program(whole)
}

// Servers returns what can meet a requirement of a program, in the order in which it
// asks them. Those that stand by come last.
func (g *RelationshipGraph) Servers(program Endpoint, requirement string) []Endpoint {
	var active, standby []Endpoint
	for r := range g.From(program.MachineID, DependsOn) {
		switch {
		case r.From != program || r.Requirement != requirement:
		case r.Standby:
			standby = append(standby, r.To)
		default:
			active = append(active, r.To)
		}
	}
	return append(active, standby...)
}

// FailuresReaching returns the failures that hit nothing in the partition of
// instance themselves, but make something there fail in turn or trouble a client there.
// consequences are those of Consequences.
func FailuresReaching(env *Environment, instance string, consequences []Consequence) ([]FailureReach, error) {
	partitions, err := NewPartitionMap(env)
	if err != nil {
		return nil, err
	}
	g, err := env.RelationshipGraph()
	if err != nil {
		return nil, err
	}
	bound := bindingsByMachine(env)
	var out []FailureReach
	for _, f := range env.Failures {
		x := FailureReach{Failure: f, Instances: partitions.Owners(f.Targets)}
		if slices.Contains(x.Instances, instance) {
			continue
		}
		add := func(e Endpoint, from, until time.Time) {
			if partitions.Owner(e.MachineID) != instance {
				return
			}
			if len(x.On) == 0 || from.Before(x.From) {
				x.From = from
			}
			if until.After(x.Until) {
				x.Until = until
			}
			if !slices.Contains(x.On, e) {
				x.On = append(x.On, e)
			}
		}
		caused := slices.DeleteFunc(slices.Clone(consequences), func(c Consequence) bool { return !slices.Contains(c.Causes, f.ID) })
		for _, c := range caused {
			add(c.On, c.From, c.Until)
			if slices.Contains(x.On, c.On) && !slices.Contains(x.Described, c.On) && bound.showsAny(c) {
				x.Described = append(x.Described, c.On)
			}
		}
		for _, t := range troubles(f, caused) {
			calling, talking := g.clientsOf(env, t)
			for _, e := range calling {
				add(e, t.from, t.until)
				if slices.Contains(x.On, e) && !slices.Contains(x.Described, e) && bound.showsCalls(e) {
					x.Described = append(x.Described, e)
				}
			}
			for _, e := range talking {
				add(e, t.from, t.until)
			}
		}
		if len(x.On) > 0 {
			out = append(out, x)
		}
	}
	return out, nil
}

// ChangeReach is what a change event in the partition of another instance does in
// the partition of one.
type ChangeReach struct {
	*ChangeEvent
	// Instance speaks for the target.
	Instance string
	// Peers do the target's work meanwhile, and Clients miss it. Described are the peers
	// that a generator of this instance describes, and the clients whose calls to the
	// target one tells of.
	Peers, Clients, Described []Endpoint
}

// ChangesReaching returns the change events of other partitions that something in
// the partition of instance notices. The clients are the programs that the target
// serves as a database or cache, which notice when it gets slow or fails, or is down
// while they have no other. When env has traffic and the target is down or slow, they are
// all that open connections to it.
func ChangesReaching(env *Environment, instance string) ([]ChangeReach, error) {
	partitions, err := NewPartitionMap(env)
	if err != nil || len(env.ChangeEvents) == 0 {
		return nil, err
	}
	g, err := env.RelationshipGraph()
	if err != nil {
		return nil, err
	}
	bound := bindingsByMachine(env)
	var out []ChangeReach
	for _, c := range env.ChangeEvents {
		x := ChangeReach{ChangeEvent: c, Instance: partitions.Owner(c.Target.MachineID)}
		if x.Instance == instance {
			continue
		}
		add := func(to *[]Endpoint, e Endpoint) {
			if partitions.Owner(e.MachineID) == instance && !slices.Contains(*to, e) {
				*to = append(*to, e)
			}
		}
		for _, e := range c.Peers {
			add(&x.Peers, e)
		}
		calling, talking := g.clientsOf(env, trouble{on: c.Target, gone: c.Outage > 0, failing: c.ErrorShare > 0, slow: c.Latency > 0})
		for _, e := range slices.Concat(calling, talking) {
			add(&x.Clients, e)
		}
		calling = slices.DeleteFunc(calling, func(e Endpoint) bool { return !slices.Contains(x.Clients, e) || !bound.showsCalls(e) })
		if len(x.Peers)+len(x.Clients) > 0 {
			x.Described = bound.describedOf(slices.Concat(x.Peers, calling))
			out = append(out, x)
		}
	}
	return out, nil
}

// showsAny reports whether the records of a generator show c at all.
func (b boundGenerators) showsAny(c Consequence) bool {
	return b.showsSilence(c.On, c.State, c.PowerLost) || slices.ContainsFunc(b[c.On.MachineID].generators, func(g GeneratorBinding) bool {
		return g.speaksFor(c.On) && (c.State.Silent() || c.Rate > 0 || g.ShowsErrors && c.ErrorShare > 0 || g.ShowsLatency && c.Latency > 0)
	})
}

// showsCalls reports whether the records of a generator tell of the calls of a program
// to its database and cache.
func (b boundGenerators) showsCalls(program Endpoint) bool {
	return slices.ContainsFunc(b[program.MachineID].generators, func(g GeneratorBinding) bool { return g.ShowsCalls && g.speaksFor(program) })
}

// speaksFor reports whether the records are about how e works.
func (g GeneratorBinding) speaksFor(e Endpoint) bool {
	return !g.ShowsComponents && (e.Software == "" || e.Software == g.Program)
}

// describedOf returns those of es that a generator describes, each once.
func (b boundGenerators) describedOf(es []Endpoint) []Endpoint {
	var out []Endpoint
	for _, e := range es {
		if !slices.Contains(out, e) && slices.ContainsFunc(b[e.MachineID].generators, func(g GeneratorBinding) bool { return g.speaksFor(e) }) {
			out = append(out, e)
		}
	}
	return out
}

// Owners returns the instances that speak for the machines of es, each once.
func (p *PartitionMap) Owners(es []Endpoint) []string {
	var out []string
	for _, e := range es {
		if owner := p.Owner(e.MachineID); !slices.Contains(out, owner) {
			out = append(out, owner)
		}
	}
	return out
}

// bindEach returns the machines that bind gives generators to in each partition, in the
// order of env.Partitions, and leaves nothing bound.
func (e *Environment) bindEach(bind func(*Environment) error) ([]boundGenerators, error) {
	var out []boundGenerators
	for _, p := range e.Partitions {
		if err := e.SpeakFor(p.Instance); err != nil {
			return nil, err // safety net: only partitions that make no sense do that
		}
		_ = bind(e) // that instance reports it, see EnvironmentOpts.Bind
		out = append(out, bindingsByMachine(e))
		e.unbind()
	}
	return out, nil
}

// unbind undoes SpeakFor, Bind and every choice of a machine.
func (e *Environment) unbind() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hostPicks, e.devicePicks, e.machinePicks, e.bindings, e.own, e.instance = nil, nil, nil, nil, nil, ""
}

// crossPartitions tries to make one failure stop something in the partition of another
// instance than its own, if none does. It takes the place of a drawn one, from
// first on in p.planned, or comes on top when there are fewer than asked for. A few plans
// have no room for one.
func (p *failurePlanner) crossPartitions(r *rand.Rand, first int) error {
	if len(p.env.Partitions) < 2 {
		return nil
	}
	partitions, err := NewPartitionMap(p.env)
	if err != nil {
		return err // safety net: addPartitions has just made them
	}
	// Whatever another instance's machines depend on directly.
	needed := map[string]bool{}
	for dep := range p.graph.All() {
		if dep.Type == DependsOn && partitions.Owner(dep.From.MachineID) != partitions.Owner(dep.To.MachineID) {
			needed[dep.To.MachineID] = true
		}
	}
	p.meet(r, first, goal{
		upstream: p.upstreamOf(maps.Keys(needed)),
		met: func(failures []*Failure, consequences []Consequence) (secondBest, best map[string]bool) {
			return map[string]bool{}, p.crossing(partitions, failures, consequences)
		},
	})
	return nil
}

// crossing returns the IDs of the failures that clearly show in the partition of
// another instance: a machine or program that a generator can describe falls silent
// there, or at least half of its requests fail.
func (p *failurePlanner) crossing(partitions *PartitionMap, failures []*Failure, consequences []Consequence) map[string]bool {
	out, from := map[string]bool{}, map[string][]string{}
	for _, f := range failures {
		from[f.ID] = partitions.Owners(f.Targets)
	}
	for _, c := range consequences {
		if c.Failover || !c.State.Silent() && c.ErrorShare < errorsThatShow || !p.describable(c.On, c.State) {
			continue
		}
		for _, id := range c.Causes {
			if !slices.Contains(from[id], partitions.Owner(c.On.MachineID)) {
				out[id] = true
			}
		}
	}
	return out
}

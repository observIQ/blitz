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
	// in order of time. Described are those that a generator of this instance
	// describes.
	On, Described []Endpoint
	// From and Until are when the first of that begins and the last ends.
	From, Until time.Time
}

// FailuresReaching returns the failures that hit nothing in the partition of
// instance themselves, but make something there fail in turn. consequences are
// those of Consequences.
func FailuresReaching(env *Environment, instance string, consequences []Consequence) ([]FailureReach, error) {
	partitions, err := NewPartitionMap(env)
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
		for _, c := range consequences {
			if partitions.Owner(c.On.MachineID) != instance || !slices.Contains(c.Causes, f.ID) {
				continue
			}
			if len(x.On) == 0 || c.From.Before(x.From) {
				x.From = c.From
			}
			if c.Until.After(x.Until) {
				x.Until = c.Until
			}
			if !slices.Contains(x.On, c.On) {
				x.On = append(x.On, c.On)
			}
		}
		if len(x.On) > 0 {
			x.Described = bound.describedOf(x.On)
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
	// Peers do the target's work meanwhile, and Clients miss it. Described are those
	// of both that a generator of this instance describes.
	Peers, Clients, Described []Endpoint
}

// ChangesReaching returns the change events of other partitions that something in
// the partition of instance notices. The clients are the programs whose database or
// cache the target is and, when env has traffic, all that open connections to it.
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
		if c.Outage > 0 {
			hit := func(e Endpoint) bool { return c.Target.Software == "" || g.program(c.Target) == g.program(e) }
			for r := range g.To(c.Target.MachineID, DependsOn) {
				if (r.Requirement == RequirementDatabase || r.Requirement == RequirementCache) && !r.Standby && hit(r.To) {
					add(&x.Clients, r.From)
				}
			}
			if env.Traffic != nil {
				for r := range g.To(c.Target.MachineID, TalksTo) {
					if hit(r.To) {
						add(&x.Clients, r.From)
					}
				}
			}
		}
		if len(x.Peers)+len(x.Clients) > 0 {
			x.Described = bound.describedOf(slices.Concat(x.Peers, x.Clients))
			out = append(out, x)
		}
	}
	return out, nil
}

// describedOf returns those of es that a generator describes, each once.
func (b boundGenerators) describedOf(es []Endpoint) []Endpoint {
	var out []Endpoint
	for _, e := range es {
		if !slices.Contains(out, e) && slices.ContainsFunc(b[e.MachineID].generators, func(g GeneratorBinding) bool { return e.Software == "" || e.Software == g.Program }) {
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

// crossPartitions makes one failure stop something in the partition of another
// instance than its own, if none does. It takes the place of a drawn one, from
// first on in p.planned.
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

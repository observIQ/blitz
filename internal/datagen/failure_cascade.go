package datagen

import (
	"cmp"
	"reflect"
	"slices"
	"strconv"
	"time"
)

// Consequence is what failures do to something that did not fail itself.
type Consequence struct {
	From, Until time.Time
	On          Endpoint
	State       FailureState
	ErrorShare  float64 // these are as in Failure
	Latency     float64
	Rate        float64

	// Requirement is what On misses, and Lost are the targets of it that do not
	// work or that On does not reach.
	Requirement string
	Lost        []Endpoint
	// Parts are the failed components and power feeds that On, a machine, cannot run
	// or be reached without. Lost is empty then.
	Parts []string
	// PowerLost means that no power reaches On.
	PowerLost bool
	// Failover means that others stand in for the lost ones, and that On is
	// turning to them.
	Failover bool
	// Causes are the Failure.IDs of the failures behind it.
	Causes []string
	// Combined means that none of the causes would do alone. Otherwise each would.
	Combined bool
}

// Consequences returns what env's failures do to the machines and programs that
// depend on the failed ones, in order of time. It follows from the environment
// alone, so instances that share one agree.
func Consequences(env *Environment) ([]Consequence, error) {
	if len(env.Failures) == 0 {
		return nil, nil
	}
	g, err := env.RelationshipGraph()
	if err != nil {
		return nil, err
	}
	return cascade(g, env.Failures), nil
}

const (
	// These have no source.
	latencyWithoutStorage = 8   // a hypervisor waits for its disks
	latencyWithoutCache   = 3   // every read goes to the database
	errorsWithoutDomain   = 0.1 // new sign-ins fail, open sessions go on
	errorsWhenDegraded    = 0.3
	// rateWithoutService is how much work a program does that nobody reaches and
	// that cannot reach what it needs.
	rateWithoutService = 0.1
)

// symptom is how something suffers from a requirement that is not met.
type symptom struct {
	state               FailureState
	errorShare, latency float64
}

func symptomOf(requirement string, effect FailureEffect, on Endpoint) symptom {
	switch {
	case requirement == RequirementNetwork, requirement == RequirementWAN:
		return symptom{state: FailureUnreachable}
	case requirement == RequirementCluster && effect == EffectDown:
		return symptom{state: FailureDown}
	case requirement == RequirementStorage && on.Software != "":
		return symptom{state: FailureDown} // a database stops without its files
	case requirement == RequirementStorage:
		return symptom{state: FailureFailing, errorShare: 1, latency: latencyWithoutStorage}
	case effect == EffectDown:
		return symptom{state: FailureFailing, errorShare: 1}
	case requirement == RequirementCache:
		return symptom{state: FailureDegraded, latency: latencyWithoutCache}
	case requirement == RequirementDirectory:
		return symptom{state: FailureDegraded, errorShare: errorsWithoutDomain}
	default:
		return symptom{state: FailureDegraded, errorShare: errorsWhenDegraded}
	}
}

// need identifies a requirement.
type need struct {
	on          Endpoint
	requirement string
}

// finding is something that suffers from the failures of one moment.
type finding struct {
	need
	symptom
	rate     float64
	lost     []Endpoint
	failover bool

	parts     []string // of a machine that its hardware stops
	powerLost bool
}

// cascade returns the consequences of failures. The set of failures that hold
// changes when one begins or ends. In between it finds what all of them do
// together, since that is what decides whether redundancy is enough.
func cascade(g *RelationshipGraph, failures []*Failure) []Consequence {
	var spreading []*Failure
	var bounds []time.Time
	for _, f := range failures {
		if f.spreads() || f.takesParts() {
			spreading = append(spreading, f)
			bounds = append(bounds, f.Begin(), f.End())
		}
	}
	slices.SortFunc(bounds, time.Time.Compare)
	bounds = slices.CompactFunc(bounds, time.Time.Equal)

	type which struct {
		need
		failover bool
	}
	alone := map[*Failure]map[which]bool{} // what each does by itself
	for _, f := range spreading {
		alone[f] = map[which]bool{}
		for _, x := range suffering(g, []*Failure{f}) {
			alone[f][which{x.need, x.failover}] = true
		}
	}

	var out []Consequence
	open := map[which]int{}          // the latest in out
	before := map[which][]Endpoint{} // lost in the stretch before this one
	turned := map[which]time.Time{}  // when it has turned to others
	holding := holdingAt(spreading)
	for i := range len(bounds) - 1 {
		from, until := bounds[i], bounds[i+1]
		active := holding(from)
		now := map[which][]Endpoint{}
		for _, x := range suffering(g, active) {
			key := which{x.need, x.failover}
			now[key] = x.lost
			c := Consequence{
				From: from, Until: until, On: x.on, State: x.state, ErrorShare: x.errorShare, Latency: x.latency, Rate: x.rate,
				Requirement: x.requirement, Lost: x.lost, Failover: x.failover, Parts: x.parts, PowerLost: x.powerLost,
			}
			failover := time.Duration(0)
			for _, f := range active {
				failover = max(failover, f.Failover)
				if alone[f][key] {
					c.Causes = append(c.Causes, f.ID)
				}
			}
			if c.Causes == nil {
				c.Combined = true
				for _, f := range active {
					c.Causes = append(c.Causes, f.ID)
				}
			}
			if x.failover {
				if slices.ContainsFunc(x.lost, func(e Endpoint) bool { return !slices.Contains(before[key], e) }) {
					turned[key] = from.Add(failover)
				}
				if !turned[key].After(from) {
					continue
				}
				if turned[key].Before(until) {
					c.Until = turned[key]
				}
			}
			if n, ok := open[key]; ok && out[n].Until.Equal(from) {
				longer, joined := out[n], c
				longer.Until, joined.From = c.Until, out[n].From
				if reflect.DeepEqual(longer, joined) {
					out[n] = longer
					continue
				}
			}
			open[key] = len(out)
			out = append(out, c)
		}
		before = now
	}
	slices.SortStableFunc(out, func(a, b Consequence) int { return a.From.Compare(b.From) })
	return out
}

// holdingAt returns a function that returns the failures that hold at a time, in the
// order of failures. Each call must be for the same time as the one before or a later one.
func holdingAt(failures []*Failure) func(time.Time) []*Failure {
	var waiting, active []int // indexes, so that not every call reads all failures
	for i := range failures {
		waiting = append(waiting, i)
	}
	slices.SortStableFunc(waiting, func(a, b int) int { return failures[a].Begin().Compare(failures[b].Begin()) })
	return func(at time.Time) []*Failure {
		for len(waiting) > 0 && !failures[waiting[0]].Begin().After(at) {
			active, waiting = append(active, waiting[0]), waiting[1:]
		}
		active = slices.DeleteFunc(active, func(i int) bool { return !failures[i].End().After(at) })
		slices.Sort(active)
		var out []*Failure
		for _, i := range active {
			out = append(out, failures[i])
		}
		return out
	}
}

// suffering returns what suffers while all of the failures hold: first the machines
// that lack parts of their own, then what does not get what it needs, then what
// fails among machines that are cut off, then what turns to others.
func suffering(g *RelationshipGraph, failures []*Failure) []finding {
	var out []finding
	var spreading []*Failure
	for _, f := range failures {
		if f.spreads() {
			spreading = append(spreading, f)
		}
	}
	// A machine that its hardware stops is like one that failed itself.
	for _, s := range stoppedByParts(g, failures) {
		out = append(out, finding{need: s.need, symptom: symptom{state: s.state}, parts: s.parts, powerLost: s.powerLost})
		spreading = append(spreading, &Failure{State: s.state, Targets: []Endpoint{s.on}})
	}
	if failures = spreading; len(failures) == 0 {
		return nil
	}

	var failed []Endpoint
	for _, f := range failures {
		failed = append(failed, f.Targets...)
	}
	impacts := g.Affected(failed...)

	gone := map[Endpoint]bool{} // for whoever depends on it
	var order []string          // machines that have something gone
	inOrder := map[string]bool{}
	lose := func(e Endpoint) {
		e = g.program(e)
		gone[e] = true
		if !inOrder[e.MachineID] {
			inOrder[e.MachineID] = true
			order = append(order, e.MachineID)
		}
	}
	isGone := func(e Endpoint) bool { return gone[e] || gone[Endpoint{MachineID: e.MachineID}] }
	silent := map[string]bool{} // machines
	var cuts [][]string         // machines that something cuts off together
	for _, f := range failures {
		var cut []string
		for _, e := range f.Targets {
			lose(e)
			if e.Software == "" && f.State.Silent() {
				silent[e.MachineID] = true
				if f.State == FailureUnreachable {
					cut = append(cut, e.MachineID)
				}
			}
		}
		if len(cut) > 0 {
			cuts = append(cuts, cut)
		}
	}
	for _, i := range impacts {
		if i.Effect != EffectDown {
			continue
		}
		lose(i.On)
		if s := symptomOf(i.Requirement, i.Effect, i.On); i.On.Software == "" && s.state.Silent() {
			silent[i.On.MachineID] = true
			if s.state == FailureUnreachable {
				cuts = append(cuts, []string{i.On.MachineID})
			}
		}
	}

	unmet := map[need]bool{}
	told := map[need]int{} // indexes in out
	for _, i := range impacts {
		n, s := need{i.On, i.Requirement}, symptomOf(i.Requirement, i.Effect, i.On)
		unmet[n] = true
		if silent[i.On.MachineID] && (i.On.Software != "" || !s.state.Silent()) {
			continue // nobody can tell
		}
		told[n] = len(out)
		out = append(out, finding{need: n, symptom: s, lost: lostTargets(g, n, func(e Endpoint) bool { return !isGone(e) })})
	}
	for _, island := range islandsOf(cuts) {
		for _, x := range cutOff(g, island, failures) {
			if i, ok := told[x.need]; ok {
				// A cluster that would fail anyway. Here it also misses the nodes that
				// still work out of its reach.
				out[i].lost = x.lost
				continue
			}
			out = append(out, x)
		}
	}

	seen := map[need]bool{}
	for _, id := range order {
		for r := range g.To(id, DependsOn) {
			n := need{r.From, r.Requirement}
			if seen[n] || unmet[n] || !isGone(r.To) || isGone(r.From) || silent[r.From.MachineID] {
				continue
			}
			seen[n] = true
			if x, ok := turning(g, n, r.Effect, isGone); ok {
				out = append(out, x)
			}
		}
	}
	return out
}

// islandsOf returns the machines that still reach each other when all of cuts hold:
// those that are in the same ones. So each machine is on one island, however many
// failures cut it off.
func islandsOf(cuts [][]string) [][]string {
	in := map[string]string{} // the numbers of the cuts, by machine
	var ids []string
	for n, cut := range cuts {
		for _, id := range cut {
			if in[id] == "" {
				ids = append(ids, id)
			}
			in[id] += strconv.Itoa(n) + " "
		}
	}
	var islands [][]string
	index := map[string]int{}
	for _, id := range ids {
		i, ok := index[in[id]]
		if !ok {
			i = len(islands)
			index[in[id]] = i
			islands = append(islands, nil)
		}
		islands[i] = append(islands[i], id)
	}
	return islands
}

// program returns the application that e is a service of, or else e.
func (g *RelationshipGraph) program(e Endpoint) Endpoint {
	if app, ok := g.same[e]; ok {
		return app
	}
	return e
}

// lostTargets returns the targets of a requirement that do not work.
func lostTargets(g *RelationshipGraph, n need, works func(Endpoint) bool) []Endpoint {
	var out []Endpoint
	for r := range g.From(n.on.MachineID, DependsOn) {
		if r.From == n.on && r.Requirement == n.requirement && !works(r.To) {
			out = append(out, r.To)
		}
	}
	return out
}

// cutOff returns what fails among machines that reach only each other. Nothing
// comes from them meanwhile, but their counters show it afterwards. So it leaves
// out what costs them only a function.
func cutOff(g *RelationshipGraph, island []string, failures []*Failure) []finding {
	inside := map[string]bool{}
	for _, id := range island {
		inside[id] = true
	}
	gone := map[Endpoint]bool{}
	for _, f := range failures {
		// Being cut off as well is no reason to fail here.
		for _, e := range f.Targets {
			if f.State != FailureUnreachable || e.Software != "" {
				gone[g.program(e)] = true
			}
		}
	}
	isGone := func(e Endpoint) bool { return gone[e] || gone[Endpoint{MachineID: e.MachineID}] }
	works := func(e Endpoint) bool { return inside[e.MachineID] && !isGone(e) }

	var out []finding
	for found := true; found; {
		found = false
		for _, id := range island {
			working, checked := map[need]int{}, map[need]bool{}
			for r := range g.From(id, DependsOn) {
				if works(r.To) {
					working[need{r.From, r.Requirement}]++
				}
			}
			for r := range g.From(id, DependsOn) {
				n := need{r.From, r.Requirement}
				if checked[n] || r.Effect != EffectDown || isGone(r.From) || working[n] >= r.Needed {
					continue
				}
				checked[n] = true
				s := symptomOf(r.Requirement, r.Effect, r.From)
				if s.state == FailureUnreachable {
					continue // it is cut off, which is why it is here
				}
				x := finding{need: n, symptom: s, lost: lostTargets(g, n, works)}
				if s.state == FailureFailing {
					x.rate = rateWithoutService
				}
				out = append(out, x)
				gone[r.From], found = true, true
			}
		}
	}
	return out
}

// turning returns what happens to one that loses a target while others stand in
// for it, until it has turned to those. It returns false when it notices nothing.
func turning(g *RelationshipGraph, n need, effect FailureEffect, isGone func(Endpoint) bool) (finding, bool) {
	if n.requirement == RequirementNetwork || n.requirement == RequirementCluster {
		return finding{}, false // these use all of their targets at once and need no time to turn
	}
	x := finding{need: n, symptom: symptomOf(n.requirement, effect, n.on), failover: true}
	targets, hasStandby, lostActive := 0, false, false
	for r := range g.From(n.on.MachineID, DependsOn) {
		if r.From != n.on || r.Requirement != n.requirement {
			continue
		}
		targets++
		hasStandby = hasStandby || r.Standby
		if isGone(r.To) {
			x.lost = append(x.lost, r.To)
			lostActive = lostActive || !r.Standby
		}
	}
	if hasStandby {
		return x, lostActive
	}
	// All are in use, so only the requests to the lost ones suffer.
	x.symptom = symptom{state: FailureDegraded, errorShare: cmp.Or(x.errorShare, 1) * float64(len(x.lost)) / float64(targets)}
	return x, true
}

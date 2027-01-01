package datagen

import (
	"cmp"
	"iter"
	"maps"
	"math/rand"
	"slices"
	"strconv"
	"time"
)

const (
	// errorsThatShow is the share of failing requests that nobody overlooks.
	errorsThatShow = 0.5
	// attemptsToReach is how many times are tried for a failure that shows in the
	// records of a generator, in place of each other one.
	attemptsToReach = 30
)

// FailuresOnGenerators returns the IDs of env's failures that show clearly in the
// records of a bound generator (see Environment.Bind), in order of time: what it
// describes falls silent, or at least half of its requests fail, by the failure
// itself or as one of consequences, which are those of Consequences. For a
// generator that shows components, one of them fails or loses its power.
func FailuresOnGenerators(env *Environment, consequences []Consequence) []string {
	direct, inTurn := bindingsByMachine(env).reachedBy(env.Failures, consequences)
	var out []string
	for _, f := range env.Failures {
		if direct[f.ID] || inTurn[f.ID] {
			out = append(out, f.ID)
		}
	}
	return out
}

// boundGenerators holds the machines with generators by Machine.ID.
type boundGenerators map[string]boundMachine

type boundMachine struct {
	generators []GeneratorBinding
	controller bool // its hardware is still watched when it is down
}

func bindingsByMachine(env *Environment) boundGenerators {
	out := boundGenerators{}
	for _, m := range env.Machines() {
		if on := env.GeneratorsOn(m); len(on) > 0 {
			out[m.ID] = boundMachine{on, slices.ContainsFunc(m.Hardware(), func(h *Hardware) bool { return h.ManagementController != "" })}
		}
	}
	return out
}

// shows reports whether the records of a generator that describes a machine or
// program show that e is in a state, and showsSilence whether those about the
// components of the machine do.
func (b boundGenerators) shows(e Endpoint, state FailureState, errorShare float64) bool {
	return slices.ContainsFunc(b[e.MachineID].generators, func(g GeneratorBinding) bool {
		return g.speaksFor(e) && (state.Silent() || g.ShowsErrors && errorShare >= errorsThatShow)
	})
}

func (b boundGenerators) showsSilence(e Endpoint, state FailureState, powerLost bool) bool {
	return e.Software == "" && b.showsComponents(e) && (state == FailureUnreachable || state == FailureDown && (powerLost || !b[e.MachineID].controller))
}

func (b boundGenerators) showsComponents(e Endpoint) bool {
	return slices.ContainsFunc(b[e.MachineID].generators, func(g GeneratorBinding) bool { return g.ShowsComponents })
}

// reachedBy returns the IDs of the failures that show in what they hit, and of
// those that show because something else failed. Turning to a standby is too short
// to count, and a machine that its own component stops is hit itself. For a generator
// that shows components, one that fails or loses its power is what there is to see,
// so that is in the second group, and the silence of all of them in the first.
func (b boundGenerators) reachedBy(failures []*Failure, consequences []Consequence) (direct, inTurn map[string]bool) {
	direct, inTurn = map[string]bool{}, map[string]bool{}
	own := map[string]Endpoint{} // the machine whose component a failure is
	for _, f := range failures {
		share := f.ErrorShare
		if f.State == FailureFailing {
			share = cmp.Or(share, 1)
		}
		if f.Component != "" {
			own[f.ID] = f.Targets[0]
		}
		for _, e := range f.Targets {
			switch {
			case (f.Component != "" || !f.spreads() && f.takesParts()) && b.showsComponents(e):
				inTurn[f.ID] = true
			case b.shows(e, f.State, share), b.showsSilence(e, f.State, f.PowerLost()):
				direct[f.ID] = true
			}
		}
	}
	for _, c := range consequences {
		if c.Failover {
			continue
		}
		visible, silence := b.shows(c.On, c.State, c.ErrorShare), b.showsSilence(c.On, c.State, c.PowerLost)
		for _, id := range c.Causes {
			switch {
			case visible && own[id] != c.On:
				inTurn[id] = true
			case visible || silence:
				direct[id] = true
			}
		}
	}
	return direct, inTurn
}

// reachGenerators makes one failure show in the records of the generators in bound, if
// none does because something else failed. A failure that shows only because it hits
// what a generator describes is the second choice, or as good with either.
func (p *failurePlanner) reachGenerators(r *rand.Rand, first int, bound boundGenerators, either bool) {
	if len(bound) > 0 {
		p.meet(r, first, goal{upstream: p.upstreamOf(maps.Keys(bound)), met: bound.reachedBy, either: either})
	}
}

// goal is something that at least one of the failures has to do.
type goal struct {
	// upstream are the IDs of the machines whose failure could do it.
	upstream map[string]bool
	// met returns the IDs of the failures that do it, the second-best ones apart.
	met func([]*Failure, []Consequence) (secondBest, best map[string]bool)
	// either means that the second-best ones are as good. Then what counts instead is
	// that the new failure is of the same class as the one that it replaces.
	either bool
}

// metBy returns the IDs of all the failures that do it.
func (g goal) metBy(failures []*Failure, consequences []Consequence) map[string]bool {
	out, best := g.met(failures, consequences)
	maps.Copy(out, best)
	return out
}

// meet replaces one drawn failure, from first on in p.planned, by one that meets
// the goal, or adds one when there is room, unless one does already. The others stay,
// and so does what meets the goals before this one, unless the new failure meets them
// too. When there is none, the plan stays as it is.
func (p *failurePlanner) meet(r *rand.Rand, first int, g goal) {
	number(p.planned) // an earlier goal may have taken one out
	consequences := cascade(p.graph, p.planned)
	direct, inTurn := g.met(p.planned, consequences)
	if len(inTurn) > 0 || g.either && len(direct) > 0 {
		p.goals = append(p.goals, g)
		return
	}
	var before []map[string]bool // what meets each of p.goals
	for _, other := range p.goals {
		before = append(before, other.metBy(p.planned, consequences))
	}

	type choice struct {
		failureCandidate
		class int
		order float64
		meets []bool // each of p.goals, by itself
	}
	var choices, later []choice
	for class, candidates := range p.classes {
		total := 0.0
		for _, c := range candidates {
			total += c.rate
		}
		for _, c := range candidates {
			// The smallest of exponential times is a pick by weight.
			order := r.ExpFloat64() * total / c.rate // #nosec G404
			if slices.ContainsFunc(c.Targets, func(e Endpoint) bool { return g.upstream[e.MachineID] }) {
				choices = append(choices, choice{c, class, order, nil})
			}
		}
	}
	slices.SortStableFunc(choices, func(a, b choice) int { return cmp.Compare(a.order, b.order) })

	drawn := slices.Clone(p.planned[first:])
	use := func(c choice, sameClass bool) bool {
		// One that shows already goes last, and one of the same class first, so that
		// there is still one of each.
		rank := func(f *Failure) int {
			n := 0
			if direct[f.ID] {
				n += 2
			}
			if p.classOf[f] != c.class {
				n++
			}
			return n
		}
		slices.SortStableFunc(drawn, func(a, b *Failure) int { return cmp.Compare(rank(a), rank(b)) })
		places := slices.DeleteFunc(slices.Clone(drawn), func(f *Failure) bool {
			if sameClass && p.classOf[f] != c.class {
				return true
			}
			for i, by := range before {
				if len(by) == 1 && by[f.ID] && !c.meets[i] {
					return true // nothing else meets that goal
				}
			}
			return false
		})
		if !p.replaceOneOf(r, places, len(p.planned)-first < p.opts.Count, c.failureCandidate, g) {
			return false
		}
		p.classOf[p.planned[len(p.planned)-1]] = c.class
		maps.DeleteFunc(p.classOf, func(f *Failure, _ int) bool { return !slices.Contains(p.planned, f) })
		return true
	}
	for _, c := range choices {
		f := c.Failure
		f.ID, f.Time, f.Lasts = "new", p.now, time.Second
		alone := []*Failure{&f}
		consequences := cascade(p.graph, alone)
		d, t := g.met(alone, consequences)
		if !d[f.ID] && !t[f.ID] {
			continue
		}
		for _, other := range p.goals {
			c.meets = append(c.meets, len(other.metBy(alone, consequences)) > 0)
		}
		if (t[f.ID] || g.either) && use(c, g.either) {
			return
		}
		if d[f.ID] || g.either {
			later = append(later, c)
		}
	}
	if len(direct) > 0 {
		p.goals = append(p.goals, g)
		return
	}
	for _, c := range later {
		if use(c, false) {
			return
		}
	}
}

// replaceOneOf plans c in place of the first of drawn that makes room for it, or
// on top of them when there is room for more. It records g when it and every goal before
// it are met then, and otherwise tries on: what fails together can do something else than
// each alone.
func (p *failurePlanner) replaceOneOf(r *rand.Rand, drawn []*Failure, room bool, c failureCandidate, g goal) bool {
	all := p.planned
	places := drawn
	if room {
		places = append([]*Failure{nil}, drawn...)
	}
	for _, old := range places {
		p.planned = slices.DeleteFunc(slices.Clone(all), func(f *Failure) bool { return f == old })
		for attempt := range attemptsToReach {
			f := c.Failure
			f.Targets = slices.Clone(f.Targets)
			f.Lasts = p.length(c.repair.draw(r))
			at := time.Duration((0.05 + float64(0.95*r.Float64())) * float64(p.opts.Duration)) // #nosec G404 -- converted as in changePlanner.times
			switch {
			case attempt == 0 && old != nil:
				at = old.Time.Sub(p.now)
			case attempt >= attemptsToReach/2:
				f.Lasts = p.shorter(f.Lasts, attempt-attemptsToReach/2, attemptsToReach-attemptsToReach/2)
			}
			if p.add(f, at) {
				if p.meetsAll(g) {
					p.goals = append(p.goals, g)
					return true
				}
				break
			}
		}
	}
	p.planned = all
	number(all)
	return false
}

// meetsAll reports whether the plan meets g and every goal before it.
func (p *failurePlanner) meetsAll(g goal) bool {
	number(p.planned)
	consequences := cascade(p.graph, p.planned)
	return !slices.ContainsFunc(append(slices.Clone(p.goals), g), func(g goal) bool { return len(g.metBy(p.planned, consequences)) == 0 })
}

// number gives the failures IDs of their own while the plan is made.
func number(failures []*Failure) {
	for i, f := range failures {
		f.ID = strconv.Itoa(i)
	}
}

// upstreamOf returns the IDs of the given machines, and of all that they depend on.
func (p *failurePlanner) upstreamOf(ids iter.Seq[string]) map[string]bool {
	out := map[string]bool{}
	var queue []string
	visit := func(id string) {
		if !out[id] {
			out[id] = true
			queue = append(queue, id)
		}
	}
	for id := range ids {
		visit(id)
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for r := range p.graph.From(id, DependsOn) {
			visit(r.To.MachineID)
		}
	}
	return out
}

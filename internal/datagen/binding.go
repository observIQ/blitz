package datagen

import (
	"slices"
	"time"
)

// GeneratorRef names one configured generator entry: its key (the generator
// type) and its position among entries of that key.
type GeneratorRef struct {
	Key     string
	Ordinal int
}

// GeneratorBinding describes a configured generator bound to a machine.
type GeneratorBinding struct {
	// Type is the generator type, such as "postgres".
	Type string
	// Ordinal is the entry's position among entries of its type, so Type and
	// Ordinal together identify one entry.
	Ordinal int
	// Application is the application on the machine that the generator speaks
	// for (one of the machine's Applications), or "" when it names none.
	Application string
	// Program is the software on the machine whose state shows in the records: the
	// Application, or the runtime of the user's own program. "" means only what
	// happens to the whole machine does.
	Program string
	// ShowsErrors means that some records of the generator report a failure, so
	// that more of them can.
	ShowsErrors bool
	// ShowsComponents means that the records are about the components of the machine.
	// They go on without its operating system when it has a management controller.
	ShowsComponents bool
	// Workers and Rate are the generator's configured load: each of Workers
	// emits once every Rate.
	Workers int
	Rate    time.Duration
	// Share is the part of the load that comes from this machine, for a
	// generator that describes more than one. 0 means all of it.
	Share float64
}

// EventsPerSecond is how many events a second the generator emits from this
// machine.
func (b GeneratorBinding) EventsPerSecond() float64 {
	if b.Rate <= 0 {
		return 0
	}
	events := float64(b.Workers) / b.Rate.Seconds()
	if b.Share > 0 {
		events *= b.Share
	}
	return events
}

// Bind records that generator b runs on m. As in GeneratorsOn, only m's
// Identity counts.
func (e *Environment) Bind(m Machine, b GeneratorBinding) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.bindings == nil {
		e.bindings = map[any][]GeneratorBinding{}
	}
	e.bindings[m.Identity] = append(e.bindings[m.Identity], b)
}

// GeneratorsOn returns the generators bound to m in the order they were bound,
// which is config order. m comes from Machines, or is a Machine holding only an
// Identity. That is one of the environment's own pointers, not a copy of the
// machine. The result is the caller's to keep, and the call is safe for
// concurrent use.
func (e *Environment) GeneratorsOn(m Machine) []GeneratorBinding {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.bindings[m.Identity])
}

// Placement is a group of generators that share one system.
type Placement struct {
	Requirement HostRequirement
	Members     []GeneratorRef
}

// Place gives every placement a system of its own that meets its requirement,
// so a later SystemFor for a member returns it. Call it before resolving any
// other entry, so none of them takes a system first. When no assignment suits
// all of them it changes nothing and returns the first placement left without
// a system, otherwise -1.
func (e *Environment) Place(placements []Placement) (unplaced int) {
	// Each placement tries its candidates in order, starting where its position
	// falls, and may move an earlier one to another candidate (augmenting paths
	// for bipartite matching).
	candidates := make([][]*SystemIdentity, len(placements))
	for i, p := range placements {
		fits, built := e.hostsFor(p.Requirement)
		if len(fits) > 0 {
			at := firstChoice("", i, len(fits))
			fits = slices.Concat(fits[at:], fits[:at])
		}
		candidates[i] = append(fits, built...)
	}
	holder := map[*SystemIdentity]int{}
	var assign func(i int, tried map[*SystemIdentity]bool) bool
	assign = func(i int, tried map[*SystemIdentity]bool) bool {
		for _, s := range candidates[i] {
			if _, taken := holder[s]; !taken {
				holder[s] = i
				return true
			}
		}
		for _, s := range candidates[i] {
			if tried[s] {
				continue
			}
			tried[s] = true
			if assign(holder[s], tried) {
				holder[s] = i
				return true
			}
		}
		return false
	}
	for i := range placements {
		if !assign(i, map[*SystemIdentity]bool{}) {
			return i
		}
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	for s, i := range holder {
		for _, m := range placements[i].Members {
			e.hostPicks.set(m.Key, m.Ordinal, s)
		}
	}
	return -1
}

// picks records selections by key and ordinal.
type picks[T any] map[string]map[int]T

func (p *picks[T]) set(key string, ordinal int, v T) {
	if *p == nil {
		*p = picks[T]{}
	}
	if (*p)[key] == nil {
		(*p)[key] = map[int]T{}
	}
	(*p)[key][ordinal] = v
}

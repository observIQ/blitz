package traffic

import (
	"slices"
	"sort"
	"time"

	"github.com/observiq/blitz/internal/datagen"
)

// Outcome is what came of an attempt to connect.
type Outcome uint8

const (
	// Connected is a connection that the server took.
	Connected Outcome = iota
	// Refused means that the server is up, but the software is not.
	Refused
	// TimedOut means that nothing answered.
	TimedOut
)

// phase is a time in which nothing changes for a route.
type phase struct {
	from time.Time // zero for the first
	// up is whether the client is, and server the target it uses.
	up      bool
	server  int
	outcome Outcome
	rate    int64 // factor on the exchanges, in fixed point
	latency int64 // factor on how long they take, in fixed point

	// since is when the present connections could begin at the earliest, and until
	// when they end at the latest. Zero means that there is no such time.
	since, until time.Time

	// mapper is the state of the endpoint mapper, which RPC asks for the port first. In
	// Windows it is a service of its own, so it has the state of the machine. Samba is its
	// own mapper. It has no since.
	mapper *phase
}

// timeline is what happens to the ends of a route.
type timeline struct {
	revision uint64
	phases   []phase
}

// phases returns the timeline of r. It is worked out once, and again after other
// effects have taken the place of the present ones.
func (r *route) phases() []phase {
	revision := r.clientHook.Revision()
	if t := r.timeline.Load(); t != nil && t.revision == revision {
		return t.phases
	}
	t := &timeline{revision: revision, phases: r.follow()}
	r.timeline.Store(t)
	return t.phases
}

func (r *route) follow() []phase {
	at := append([]time.Time{r.launched}, r.clientHook.Changes()...)
	at = append(at, r.peers.Link.Changes()...)
	for i, h := range r.peers.Servers {
		at = append(at, h.Changes()...)
		at = append(at, r.servers[i].hook.Changes()...)
	}
	slices.SortFunc(at, time.Time.Compare)
	at = slices.CompactFunc(at, time.Time.Equal)

	out := []phase{r.phaseAt(at[0].Add(-1))}
	out[0].from = time.Time{}
	for _, t := range at {
		p, last := r.phaseAt(t), out[len(out)-1]
		p.since = last.since
		if p.up != last.up || p.server != last.server || p.outcome != last.outcome {
			p.since = t
		}
		out = append(out, p)
	}
	for i := len(out) - 2; i >= 0; i-- {
		if next := out[i+1]; next.since.Equal(out[i].since) {
			out[i].until = next.until
		} else {
			out[i].until = next.from
		}
		// The present connections to the mapper go on until the client or the machine is gone.
		m, next := out[i].mapper, out[i+1].mapper
		if next.up && next.server == m.server && next.outcome == m.outcome {
			m.until = next.until
		} else {
			m.until = next.from
		}
	}
	return out
}

func (r *route) phaseAt(t time.Time) phase {
	client := r.clientHook.At(t)
	i, server := r.peers.At(t)
	p := phase{from: t, up: !client.Absent && !t.Before(r.launched), server: i, rate: fixed(client.Rate), latency: min(fixed(server.Latency), datagen.MaxFactor*one)}
	if !server.Absent { // else it says nothing about how often clients try
		p.rate = times(p.rate, fixed(server.Rate))
	}
	p.rate = min(p.rate, datagen.MaxFactor*one)
	machine := r.servers[i].hook.At(t)
	switch {
	case machine.Absent, server.Absent && !server.Stopped:
		p.outcome = TimedOut // off, cut off or hung
	case server.Absent:
		p.outcome = Refused
	}
	mapper := p
	if r.servers[i].windows {
		mapper.outcome, mapper.latency = Connected, min(fixed(machine.Latency), datagen.MaxFactor*one)
		if machine.Absent {
			mapper.outcome = TimedOut
		}
	}
	p.mapper = &mapper
	return p
}

// fixed returns f, which is not negative, in fixed point. The conversion keeps the
// compiler from fusing the two operations, which would round in another way on some
// architectures.
func fixed(f float64) int64 { return int64(float64(min(f, 1<<20)*one) + 0.5) }

// phaseAt returns the phase that t is in.
func phaseAt(phases []phase, t time.Time) *phase {
	return &phases[max(0, sort.Search(len(phases), func(i int) bool { return phases[i].from.After(t) })-1)]
}

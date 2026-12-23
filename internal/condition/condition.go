// Package condition tells a generator what state its machine is in: whether it
// is up, slower or faster than usual, failing more often, or running something
// new.
//
// A Set holds the effects of whatever happens to the simulated machines. Each
// generator has a Hook into it and asks for the State at the moment it needs it.
// Nothing is pushed to a generator. The state depends only on the effects and
// the time, so instances that have the same effects agree.
//
// A nil Set and a nil Hook are valid. They say that nothing ever happens, and
// cost a nil check.
package condition

import (
	"cmp"
	"maps"
	"math/rand"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/datagen"
	"go.uber.org/zap"
)

// Effect is something that holds for a machine, or a program on it, from one
// moment to another.
type Effect struct {
	// Target is what it holds for. Without a Software it is the machine with
	// every program on it.
	Target datagen.Endpoint
	// From is when it begins. A zero Until means that it never ends.
	From, Until time.Time

	// Absent means that nothing comes from the target, because it does not run.
	// When that ends, it has just started.
	Absent bool
	// Isolated means that an absent target runs on, cut off from the network. It
	// comes back as it was.
	Isolated bool
	// Rate multiplies how often records come. Zero means unchanged.
	Rate float64
	// ErrorShare is the share of the records, from 0 to 1, that fail on top of
	// the usual ones.
	ErrorShare float64
	// Latency multiplies how long things take. Zero means unchanged.
	Latency float64
	// Attributes are resource attributes that every record has. They replace the
	// ones the machine had, apart from service.name and service.version (see
	// resource.StaticResources).
	Attributes map[string]string
}

// State is what holds at one moment. Treat it as read-only: it is shared.
type State struct {
	Absent bool
	// Stopped means that it is absent because it does not run.
	Stopped    bool
	Rate       float64
	ErrorShare float64
	Latency    float64
	Attributes map[string]any
	// StartedAt is when it last began to run again, or zero before the first
	// time. For a machine that is its last boot. For a program it is its last
	// start, with or without the machine.
	StartedAt time.Time
}

var normal = &State{Rate: 1, Latency: 1}

// Fails draws whether the next record is one of the additional failures. It
// takes nothing from r when there are none, so seeded output stays the same.
func (s *State) Fails(r *rand.Rand) bool {
	return s.ErrorShare > 0 && r.Float64() < s.ErrorShare // #nosec G404
}

// Stretch returns how long something takes that normally takes d.
func (s *State) Stretch(d time.Duration) time.Duration {
	if s.Latency == 1 {
		return d
	}
	return time.Duration(float64(d) * s.Latency)
}

// maxDraws bounds Draw. The generators' own shares of failures are above 2%, so
// 500 draws practically always find one.
const maxDraws = 500

// Draw returns a random record from draw. When s says that the record fails, it
// draws until failed accepts one.
func Draw[T any](s *State, r *rand.Rand, draw func() T, failed func(T) bool) T {
	v := draw()
	if s.Fails(r) {
		for i := 0; i < maxDraws && !failed(v); i++ {
			v = draw()
		}
	}
	return v
}

// segment is a stretch of time in which one state holds, up to the next one.
type segment struct {
	from  time.Time // zero for the first
	state *State
}

// Set holds the effects on all machines, and the hooks into them. It is safe for
// concurrent use.
type Set struct {
	logger *zap.Logger
	clock  clockwork.Clock

	mu      sync.Mutex          // guards the fields below
	effects map[string][]Effect // by Target.MachineID, since each hook needs those of one machine
	hooks   map[datagen.Endpoint]*Hook
}

// NewSet returns a set with the given effects, or nil when there are none. The
// clock decides what time it is for all of them.
func NewSet(logger *zap.Logger, clock clockwork.Clock, effects []Effect) *Set {
	if len(effects) == 0 {
		return nil
	}
	return &Set{logger: logger, clock: clock, effects: byMachine(effects), hooks: map[datagen.Endpoint]*Hook{}}
}

// byMachine returns a copy of the effects on each machine.
func byMachine(effects []Effect) map[string][]Effect {
	out := slices.Clone(effects)
	for i := range out {
		out[i].Attributes = maps.Clone(out[i].Attributes)
	}
	// In order of time, so that what begins later wins.
	slices.SortStableFunc(out, func(a, b Effect) int { return a.From.Compare(b.From) })
	on := map[string][]Effect{}
	for _, e := range out {
		on[e.Target.MachineID] = append(on[e.Target.MachineID], e)
	}
	return on
}

// Hook returns the hook for a machine, or for a program on it. Call it while
// setting up, not for each record.
func (s *Set) Hook(e datagen.Endpoint) *Hook {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.hooks[e]
	if !ok {
		h = &Hook{set: s, target: e}
		h.compile(s.effects[e.MachineID])
		s.hooks[e] = h
	}
	return h
}

// Replace puts other effects in place of the present ones, for every hook. A
// generator that is waiting notices within a second.
func (s *Set) Replace(effects []Effect) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.effects = byMachine(effects)
	for _, h := range s.hooks {
		h.compile(s.effects[h.target.MachineID])
	}
}

// Hook is a generator's view of one machine, or of one program on it. It is safe
// for concurrent use, and reading it takes no lock.
type Hook struct {
	set      *Set
	target   datagen.Endpoint
	segments atomic.Pointer[[]segment]
	down     atomic.Bool // the outage has been logged
}

// Program returns the hook for a program on the hook's machine. As with
// Set.Hook, call it while setting up.
func (h *Hook) Program(name string) *Hook {
	if h == nil {
		return nil
	}
	return h.set.Hook(datagen.Endpoint{MachineID: h.target.MachineID, Software: name})
}

// Now returns the state at this moment.
func (h *Hook) Now() *State {
	if h == nil {
		return normal
	}
	segments := *h.segments.Load()
	i := indexAt(segments, h.set.clock.Now())
	state := segments[i].state
	if down := state.Absent; down != h.down.Load() && h.down.CompareAndSwap(!down, down) {
		h.logTransition(segments, i)
	}
	return state
}

// Time returns the present time of the clock that the state follows.
func (h *Hook) Time() time.Time {
	if h == nil {
		return time.Now()
	}
	return h.set.clock.Now()
}

// At returns the state at t, which may be over or still to come.
func (h *Hook) At(t time.Time) *State {
	if h == nil {
		return normal
	}
	segments := *h.segments.Load()
	return segments[indexAt(segments, t)].state
}

// Booted returns when the machine that h is for last booted, as of t: at its last
// reboot, or when Blitz was launched. For a program it is when that last started.
// It is never after t, so an uptime is never negative.
func (h *Hook) Booted(t, launched time.Time) time.Time {
	if at := h.At(t).StartedAt; !at.IsZero() {
		return at
	}
	if launched.After(t) {
		return t
	}
	return launched
}

// DownForGood reports whether the target is down and never comes back.
func (h *Hook) DownForGood() bool {
	if h == nil {
		return false
	}
	segments := *h.segments.Load()
	return downUntil(segments, indexAt(segments, h.set.clock.Now())) == len(segments)
}

// downUntil is the index of the first segment from i on in which the target is
// up, or the number of segments when there is none.
func downUntil(segments []segment, i int) int {
	for i < len(segments) && segments[i].state.Absent {
		i++
	}
	return i
}

func (h *Hook) logTransition(segments []segment, i int) {
	fields := []zap.Field{zap.String("machine", h.target.MachineID)}
	if h.target.Software != "" {
		fields = append(fields, zap.String("software", h.target.Software))
	}
	switch end := downUntil(segments, i); {
	case end == i:
		h.set.logger.Info("simulated outage ended", fields...)
	case end == len(segments):
		h.set.logger.Info("simulated outage began, with no end", fields...)
	default:
		h.set.logger.Info("simulated outage began", append(fields, zap.Time("until", segments[end].from))...)
	}
}

// indexAt is the segment that t is in.
func indexAt(segments []segment, t time.Time) int {
	if len(segments) == 1 {
		return 0
	}
	return max(0, sort.Search(len(segments), func(i int) bool { return segments[i].from.After(t) })-1)
}

// compile works out the states from the effects on the hook's machine, which are in
// order of time.
func (h *Hook) compile(effects []Effect) {
	var hits []Effect
	var bounds []time.Time
	for _, e := range effects {
		onIt := e.Target.Software == "" || e.Target.Software == h.target.Software
		if !onIt || !e.Until.IsZero() && !e.Until.After(e.From) {
			continue
		}
		hits = append(hits, e)
		bounds = append(bounds, e.From)
		if !e.Until.IsZero() {
			bounds = append(bounds, e.Until)
		}
	}
	slices.SortFunc(bounds, time.Time.Compare)
	bounds = slices.CompactFunc(bounds, time.Time.Equal)

	segments := []segment{{state: normal}}
	var started time.Time
	var holding []Effect // in order of From, as effects are
	for _, from := range bounds {
		holding = slices.DeleteFunc(holding, func(e Effect) bool { return !e.Until.IsZero() && !e.Until.After(from) })
		for len(hits) > 0 && !hits[0].From.After(from) {
			holding, hits = append(holding, hits[0]), hits[1:]
		}
		state := combine(holding)
		if last := segments[len(segments)-1].state; last.Stopped && !state.Stopped {
			started = from
		}
		state.StartedAt = started
		segments = append(segments, segment{from, state})
	}
	h.segments.Store(&segments)
}

// combine is what effects that hold at once amount to.
func combine(effects []Effect) *State {
	s := &State{Rate: 1, Latency: 1}
	for _, e := range effects {
		s.Absent = s.Absent || e.Absent
		s.Stopped = s.Stopped || e.Absent && !e.Isolated
		s.Rate *= cmp.Or(e.Rate, 1)
		s.Latency *= cmp.Or(e.Latency, 1)
		s.ErrorShare = max(s.ErrorShare, e.ErrorShare)
		for k, v := range e.Attributes {
			if s.Attributes == nil {
				s.Attributes = map[string]any{}
			}
			s.Attributes[k] = v
		}
	}
	s.Rate, s.Latency = min(s.Rate, datagen.MaxFactor), min(s.Latency, datagen.MaxFactor)
	return s
}

// Peers are the machines or programs that can each serve the same purpose, the
// preferred one first, such as a database and its standby.
type Peers []*Hook

// StateAt returns the state at t of the first one that is up then, or that of the
// last one when all are down. Without any it is the normal state.
func (p Peers) StateAt(t time.Time) *State {
	state := normal
	for _, h := range p {
		if state = h.At(t); !state.Absent {
			break
		}
	}
	return state
}

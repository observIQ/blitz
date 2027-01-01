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

	// PowerLost means that no power reaches the target machine. It is absent, and
	// so is its management controller.
	PowerLost bool
	// Component is the ID of a datagen.Component of the target machine. The effect
	// then holds for that component only: Health tells how it is, and no other
	// field but the times counts.
	Component string
	Health    Health
	// Feed is the ID of a power feed that gives no power. The effect then says only
	// that, to a machine with a power supply on the feed. Whether the machine stops
	// (see datagen.Hardware.Runs and Powered) takes another effect.
	Feed string
}

// Health is the state of a component that is not as it should be. The values are
// those of hw.state in the OpenTelemetry hardware conventions, from the best to
// the worst.
type Health string

// The states of such a component.
const (
	HealthDegraded         Health = "degraded"
	HealthPredictedFailure Health = "predicted_failure"
	HealthFailed           Health = "failed"
)

// better reports whether h is a better state than o.
func (h Health) better(o Health) bool {
	order := []Health{HealthDegraded, HealthPredictedFailure, HealthFailed}
	return slices.Index(order, h) < slices.Index(order, o)
}

// State is what holds at one moment. Treat it as read-only: it is shared.
type State struct {
	Absent bool
	// Stopped means that it is absent because it does not run.
	Stopped bool
	// Isolated means that nothing gets from the machine to the network, whether it
	// runs or not. PowerLost means that it has no power at all.
	Isolated   bool
	PowerLost  bool
	Rate       float64
	ErrorShare float64
	Latency    float64
	Attributes map[string]any
	// StartedAt is when it last began to run again, or zero before the first
	// time. For a machine that is its last boot. For a program it is its last
	// start, with or without the machine.
	StartedAt time.Time

	// Components has the components that are not as they should be, by ID, and
	// Feeds the power feeds that are off.
	Components map[string]Health
	Feeds      map[string]bool
}

// ComponentFailed reports whether the component has failed. With FeedFailed it
// answers what datagen.Hardware.Runs and Powered ask.
func (s *State) ComponentFailed(id string) bool { return s.Components[id] == HealthFailed }

// FeedFailed reports whether the power feed is off.
func (s *State) FeedFailed(id string) bool { return s.Feeds[id] }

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

	revision atomic.Uint64 // rises with each Replace, once all hooks have the new effects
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
	s.revision.Add(1)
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

// Changes returns the moments when the state becomes another, in order. They hold
// until Revision returns another number.
func (h *Hook) Changes() []time.Time {
	if h == nil {
		return nil
	}
	var at []time.Time
	for _, s := range (*h.segments.Load())[1:] {
		at = append(at, s.from)
	}
	return at
}

// Revision counts how often Set.Replace has put other effects in place. Read it
// before what depends on the effects.
func (h *Hook) Revision() uint64 {
	if h == nil {
		return 0
	}
	return h.set.revision.Load()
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
func (h *Hook) DownForGood() bool { return h.silentForGood((*State).silent) }

// silentForGood reports whether silent holds now and always will.
func (h *Hook) silentForGood(silent func(*State) bool) bool {
	if h == nil {
		return false
	}
	segments := *h.segments.Load()
	return silentUntil(segments, indexAt(segments, h.set.clock.Now()), silent) == len(segments)
}

// silent reports whether no records come from the machine itself, and unreachable
// whether none come from its management controller either.
func (s *State) silent() bool      { return s.Absent }
func (s *State) unreachable() bool { return s.PowerLost || s.Isolated }

// History calls visit for each stretch of time in which one state held, up to the
// present. The first one has always been, so its from is zero. An effect without a
// beginning is in it.
func (h *Hook) History(visit func(from, to time.Time, s *State)) {
	now := h.Time()
	if h == nil {
		visit(time.Time{}, now, normal)
		return
	}
	segments := *h.segments.Load()
	last := indexAt(segments, now)
	for i, s := range segments[:last+1] {
		to := now
		if i < last {
			to = segments[i+1].from
		}
		if to.IsZero() {
			continue // no time passed before an effect without a beginning
		}
		visit(s.from, to, s.state)
	}
}

// silentUntil is the index of the first segment from i on in which silent does
// not hold, or the number of segments when there is none.
func silentUntil(segments []segment, i int, silent func(*State) bool) int {
	for i < len(segments) && silent(segments[i].state) {
		i++
	}
	return i
}

func (h *Hook) logTransition(segments []segment, i int) {
	fields := []zap.Field{zap.String("machine", h.target.MachineID)}
	if h.target.Software != "" {
		fields = append(fields, zap.String("software", h.target.Software))
	}
	switch end := silentUntil(segments, i, (*State).silent); {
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
		switch {
		case e.Component != "":
			if s.Components == nil {
				s.Components = map[string]Health{}
			}
			if old, ok := s.Components[e.Component]; !ok || old.better(e.Health) {
				s.Components[e.Component] = e.Health
			}
			continue
		case e.Feed != "":
			if s.Feeds == nil {
				s.Feeds = map[string]bool{}
			}
			s.Feeds[e.Feed] = true
			continue
		}
		s.Absent = s.Absent || e.Absent || e.PowerLost
		s.Stopped = s.Stopped || e.Absent && !e.Isolated || e.PowerLost
		s.Isolated = s.Isolated || e.Absent && e.Isolated
		s.PowerLost = s.PowerLost || e.PowerLost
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

// Peers are the machines or programs that can each serve the same purpose, such
// as a database and its standby. The zero value is one that always works.
type Peers struct {
	Servers []*Hook // the preferred one first
	// Link is the way to them. While it is absent, whoever uses them reaches
	// none, although one may be up: it has not turned to the standby yet.
	Link *Hook
}

// Link is the target that stands for the way from a program to the servers that meet
// one of its requirements, for Peers.Link and the effects on it.
func Link(from datagen.Endpoint, requirement string) datagen.Endpoint {
	return datagen.Endpoint{MachineID: from.MachineID, Software: from.Software + "\x00" + requirement}
}

// StateAt returns the state at t of the first one that is up then, or that of the
// last one when all are down. While the link is down it is that of the link.
// Without any it is the normal state.
func (p Peers) StateAt(t time.Time) *State {
	if state := p.Link.At(t); state.Absent {
		return state
	}
	_, state := p.first(t)
	return state
}

// At returns which one of Servers is asked at a time, and its state: the one that
// StateAt tells of, or the preferred one while the link is down.
func (p Peers) At(t time.Time) (int, *State) {
	if p.Link.At(t).Absent {
		return 0, p.Servers[0].At(t)
	}
	return p.first(t)
}

func (p Peers) first(t time.Time) (int, *State) {
	i, state := 0, normal
	for n, h := range p.Servers {
		if i, state = n, h.At(t); !state.Absent {
			break
		}
	}
	return i, state
}

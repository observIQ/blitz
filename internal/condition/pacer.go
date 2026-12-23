package condition

import (
	"math"
	"time"

	"github.com/jonboulle/clockwork"
)

// recheck is the longest a Pacer waits before it looks at the schedule again,
// so that a replaced one takes effect even in a long interval.
const recheck = time.Second

// tolerance is how much of an interval may be missing when it counts as over. It
// covers rounding.
const tolerance = time.Microsecond

// Source is a machine or program that a generator speaks for.
type Source struct {
	Hook *Hook
	// Share is its part of the generator's records.
	Share float64
	// Steady means that a changed rate does not matter, only an outage does. A
	// scrape interval is like that.
	Steady bool
	// OutOfBand means that the records come from the machine's management
	// controller. It goes on while the machine is stopped, as long as it has power
	// and a way to the network.
	OutOfBand bool
}

// DownForGood reports whether nothing ever comes from the source again.
func (s Source) DownForGood() bool { return s.Hook.silentForGood(s.silent) }

func (s Source) silent(state *State) bool {
	if s.OutOfBand {
		return state.unreachable()
	}
	return state.Absent
}

// speed is how fast the source gets through an interval in a state.
func (s Source) speed(state *State) float64 {
	switch {
	case s.silent(state):
		return 0
	case s.Steady:
		return s.Share
	default:
		return s.Share * state.Rate
	}
}

// Pacer times a worker's records. An interval passes faster or slower with the
// machine's rate, and stands still while the machine is down. So an outage or a
// slowdown counts from its first moment, however long the interval is, and an
// outage shorter than the interval still delays the next record by its length.
//
// It belongs to one goroutine.
type Pacer struct {
	sources []Source // empty when no source has a hook
	clock   clockwork.Clock
	last    time.Time
	left    time.Duration // of the interval, at the normal rate
}

// NewPacer returns a pacer for a generator that speaks for the given sources,
// whose shares add up to 1.
func NewPacer(sources ...Source) *Pacer {
	p := &Pacer{}
	for _, s := range sources {
		if s.Hook != nil {
			p.sources, p.clock = sources, s.Hook.set.clock
		}
	}
	return p
}

// Hooked reports whether any source has a hook. Without one the pacer adds
// nothing to a plain timer.
func (p *Pacer) Hooked() bool { return p.clock != nil }

// Start begins an interval of d, and returns how long to wait before calling
// Ready.
func (p *Pacer) Start(d time.Duration) time.Duration {
	if !p.Hooked() {
		return d
	}
	p.last, p.left = p.clock.Now(), d
	return p.wait()
}

// Again is Start for the interval that follows directly on the one that is over.
// It makes up for a late call.
func (p *Pacer) Again(d time.Duration) time.Duration {
	if !p.Hooked() {
		return d
	}
	p.left = max(0, p.left+d)
	return p.wait()
}

// Ready reports whether the interval is over and the generator can send. If not,
// it returns how long to wait before asking again.
func (p *Pacer) Ready() (time.Duration, bool) {
	if !p.Hooked() {
		return 0, true
	}
	now := p.clock.Now()
	speed := 0.0
	p.walk(p.last, func(from, to time.Time, v float64) bool {
		speed = v
		over := to.After(now)
		if over {
			to = now
		}
		p.left -= time.Duration(float64(to.Sub(from)) * v)
		return !over
	})
	p.last = now
	for _, s := range p.sources {
		s.Hook.Now() // logs an outage, during which nobody else asks
	}
	if speed > 0 && p.left <= tolerance {
		return 0, true
	}
	return p.wait(), false
}

// wait is how long the rest of the interval takes, at most recheck.
func (p *Pacer) wait() time.Duration {
	left, wait := float64(p.left), time.Duration(0)
	p.walk(p.last, func(from, to time.Time, speed float64) bool {
		length := to.Sub(from)
		if speed > 0 && left <= float64(length)*speed {
			wait += time.Duration(math.Ceil(max(0, left) / speed))
			return false
		}
		if length >= recheck {
			wait = recheck
			return false
		}
		left -= float64(length) * speed
		wait += length
		return wait < recheck
	})
	return min(max(wait, 1), recheck)
}

// walk calls visit for each stretch of time from t on in which the speed stays
// the same, until visit returns false. The last stretch is as long as a duration
// can be.
func (p *Pacer) walk(t time.Time, visit func(from, to time.Time, speed float64) bool) {
	for {
		speed, to := 0.0, t.Add(math.MaxInt64)
		for _, s := range p.sources {
			if s.Hook == nil {
				speed += s.speed(normal)
				continue
			}
			segments := *s.Hook.segments.Load()
			i := indexAt(segments, t)
			speed += s.speed(segments[i].state)
			if i+1 < len(segments) && segments[i+1].from.Before(to) {
				to = segments[i+1].from
			}
		}
		if !visit(t, to, speed) {
			return
		}
		t = to
	}
}

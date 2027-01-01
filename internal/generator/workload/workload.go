// Package workload is how busy the simulated machines are. Everything that shows
// the load of a machine takes it from here, so that high CPU utilization and high
// power draw fall together.
package workload

import (
	"hash/fnv"
	"math/rand"
	"time"

	"github.com/observiq/blitz/internal/condition"
)

// periods and heights are the waves that the load is made of: the day, and the
// shorter ups and downs of any machine. They and the mean are assumptions, chosen
// to be plausible.
var (
	periods = [...]time.Duration{24 * time.Hour, 47 * time.Minute, 7 * time.Minute}
	heights = [...]float64{0.12, 0.05, 0.03}
)

// Load is how busy one machine is over time. It depends only on the machine and
// the time, so that every process that asks gets the same answer, to the last bit. That
// is why each product is converted before it is added to something: otherwise the
// compiler may fuse the two operations, which rounds in another way, and only does so
// on some architectures.
type Load struct {
	mean, peak float64
	phases     [len(periods)]time.Duration
}

// Of returns the load of the machine with a datagen.Machine.ID.
func Of(machineID string) *Load {
	h := fnv.New64a()
	_, _ = h.Write([]byte(machineID))
	r := rand.New(rand.NewSource(int64(h.Sum64()))) // #nosec G115 G404 -- any seed does, and it has to be the same everywhere
	l := &Load{mean: 0.3 + float64(0.2*r.Float64())}
	l.peak = l.mean
	for i, p := range periods {
		l.phases[i] = time.Duration(r.Int63n(int64(p)))
		l.peak += heights[i]
	}
	return l
}

// At returns the share of its capacity that the machine uses at t, from 0 to 1, in
// state s.
func (l *Load) At(t time.Time, s *condition.State) float64 { return l.wave(t) * l.factor(s) }

// Between returns the integral of At over a time in which s holds, in seconds.
func (l *Load) Between(from, to time.Time, s *condition.State) float64 {
	sum := float64(l.mean * to.Sub(from).Seconds())
	for i, p := range periods {
		sum += float64(heights[i] * (area(l.along(i, to), p) - area(l.along(i, from), p)))
	}
	return sum * l.factor(s)
}

// Swing returns the load at t as a share of the highest that the machine has in a
// normal state.
func (l *Load) Swing(t time.Time) float64 { return l.wave(t) / l.peak }

// factor is what a state does to the load. Work that takes longer keeps the
// machine busier. It never exceeds the capacity, and is the same all the time that
// the state holds, which Between relies on.
func (l *Load) factor(s *condition.State) float64 {
	if s.Stopped {
		return 0
	}
	return min(s.Rate*s.Latency, 1/l.peak)
}

func (l *Load) wave(t time.Time) float64 {
	v := l.mean
	for i, p := range periods {
		v += float64(heights[i] * triangle(l.along(i, t), p))
	}
	return v
}

// along is how far wave i is into its period at t.
func (l *Load) along(i int, t time.Time) time.Duration {
	p := periods[i]
	d := time.Duration(t.UnixNano()%int64(p)) + l.phases[i]
	return (d + p) % p
}

// triangle is a wave of period p that falls from 1 to -1 and rises again. Unlike a
// sine it is the same on every architecture.
func triangle(at, p time.Duration) float64 {
	x := float64(at) / float64(p)
	if x < 0.5 {
		return 1 - float64(4*x)
	}
	return float64(4*x) - 3
}

// area is the integral of triangle from the start of a period, in seconds. Over a
// whole period it is 0.
func area(at, p time.Duration) float64 {
	x := float64(at) / float64(p)
	if x < 0.5 {
		return float64((x - float64(2*x*x)) * p.Seconds())
	}
	return float64((float64(2*x*x) - float64(3*x) + 1) * p.Seconds())
}

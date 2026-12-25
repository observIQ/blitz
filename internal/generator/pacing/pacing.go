// Package pacing paces generator workers between writes.
package pacing

import (
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/observiq/blitz/internal/condition"
)

// Backoff is the time between a worker's writes. It follows the state of the
// machine that the generator describes (see condition.Pacer).
type Backoff struct {
	*backoff.ExponentialBackOff
	follower
	pacer *condition.Pacer
}

// NewWriteBackoff paces a generator worker: rate between writes, growing
// exponentially to 5s (or rate, when longer) while writes fail, never giving
// up. It starts from rate; setting InitialInterval alone would leave the
// first interval at the library's 500ms default. The hook is that of the
// generator's machine, or nil.
func NewWriteBackoff(rate time.Duration, hook *condition.Hook) *Backoff {
	b := &Backoff{
		ExponentialBackOff: backoff.NewExponentialBackOff(),
		pacer:              condition.NewPacer(condition.Source{Hook: hook, Share: 1}),
	}
	b.MaxElapsedTime = 0
	b.setRate(rate)
	return b
}

func (b *Backoff) setRate(rate time.Duration) {
	b.InitialInterval = rate
	b.MaxInterval = max(5*time.Second, rate)
	b.Reset()
}

// NextBackOff returns how long to set the worker's timer to. Call Hold when it
// fires.
func (b *Backoff) NextBackOff() time.Duration {
	return b.pacer.Start(b.ExponentialBackOff.NextBackOff())
}

// Hold reports whether the machine has nothing to send yet although the timer
// fired, because it is down or slower than usual. It then sets the timer again.
// Call it before a permit is taken from a count, since a record that never
// comes must not hold one.
func (b *Backoff) Hold(timer interface{ Reset(time.Duration) bool }) bool {
	wait, ready := b.pacer.Ready()
	if !ready {
		timer.Reset(wait)
	}
	return !ready
}

// Ticker is a time.Ticker that follows the state of machines, for a generator
// that sends at a fixed rate.
type Ticker struct {
	C     <-chan time.Time
	Stop  func()
	plain *time.Ticker // nil with a hook
	timer *time.Timer  // nil without one
	pacer *condition.Pacer
	follower
}

// NewTicker returns a ticker for a generator that speaks for the given sources,
// whose shares add up to 1. Without a hook it is a plain time.Ticker.
func NewTicker(rate time.Duration, sources ...condition.Source) *Ticker {
	t := &Ticker{follower: follower{rate: rate}, pacer: condition.NewPacer(sources...)}
	if !t.pacer.Hooked() {
		t.plain = time.NewTicker(rate)
		t.C, t.Stop = t.plain.C, t.plain.Stop
		return t
	}
	t.timer = time.NewTimer(t.pacer.Start(rate))
	t.C, t.Stop = t.timer.C, func() { t.timer.Stop() }
	return t
}

// restart begins an interval at the present rate.
func (t *Ticker) restart() {
	if t.plain != nil {
		t.plain.Reset(t.rate)
		return
	}
	t.timer.Reset(t.pacer.Start(t.rate))
}

// Hold is Backoff.Hold for a ticker. Call it once after every tick, since it
// also arms the next one.
func (t *Ticker) Hold() bool {
	if t.timer == nil {
		return false
	}
	wait, ready := t.pacer.Ready()
	if ready {
		wait = t.pacer.Again(t.rate)
	}
	t.timer.Reset(wait)
	return !ready
}

// AwaitWake parks a worker until wait closes (a released permit went back to
// the pool, or the tracker was reset) or stop closes, and reports whether to
// keep going. A wake is not a write failure, so the backoff restarts at the
// rate.
func AwaitWake(stop, wait <-chan struct{}, bo *Backoff, timer interface{ Reset(time.Duration) bool }) bool {
	select {
	case <-stop:
		return false
	case <-wait:
		bo.Reset()
		timer.Reset(bo.NextBackOff())
		return true
	}
}

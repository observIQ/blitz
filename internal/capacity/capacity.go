// Package capacity finds out how much a Splunk HEC endpoint takes. It raises the number
// of workers of the HEC output in small steps, reads the throughput of each, and stops
// when that no longer rises, when HEC acknowledges much less than it accepts, at the
// first failed request, or at a limit of the user.
package capacity

import (
	"cmp"
	"context"
	"math"
	"slices"
	"time"

	"github.com/jonboulle/clockwork"
	"go.uber.org/zap"
)

const (
	// samplesPerStep is how often the counts are read within Options.Step.
	samplesPerStep = 50
	// minRequests is how many answers a stable reading needs at least.
	minRequests = 20
	// maxStretch is how many times Options.Step a reading can take before it counts
	// although it is not stable.
	maxStretch = 3
	// stableWithin is how far the two halves of a stable reading are apart at most.
	stableWithin = 0.10
	// plateauSteps with less than plateauGain more than before are a plateau. They add
	// a sixth or more to the workers, so a rate that still rises gains far more, and
	// noise of a few percent does not look like a rise.
	plateauSteps = 3
	plateauGain  = 0.05
	// behindFactor is how much faster than it acknowledges HEC has to accept, to call
	// it behind.
	behindFactor = 1.25
	// minWaiting is the share of their time that workers wait for HEC when HEC is the
	// limit, and minIdleCPU the share of the CPUs that Blitz then leaves free.
	minWaiting = 0.80
	minIdleCPU = 0.10
	// maxGap is how many times the workers of a completed step a refused one can have,
	// for the completed one to count as the limit.
	maxGap = 1.10
	// share is the part of the capacity to recommend. shareSlack allows for noise.
	share      = 0.70
	shareSlack = 1.02
	// minShare is the least that still passes for about the share.
	minShare = 0.60
	// patience is how long the end waits for requests and acknowledgments, and how
	// long a generator has for its first event.
	patience = 30 * time.Second
)

// Options are what a measurement needs.
type Options struct {
	Clock  clockwork.Clock
	Logger *zap.Logger
	// Meter is the one that the output asks.
	Meter *Meter
	// SetWorkers changes the workers of the output.
	SetWorkers func(int) error
	// Quiet slows the generator down, once nothing is sent anymore.
	Quiet func()
	// CPU returns the CPU time that Blitz left free and that it could have had, in
	// seconds since its start.
	CPU func() (idle, total float64)

	MaxWorkers int
	// Step is how long a reading takes at least.
	Step    time.Duration
	MaxTime time.Duration

	Acknowledged bool
	Gzip         bool
}

// Run measures until something ends it. When ctx ends, it stops too. It returns once the
// last requests had time to be answered. What was sent is not in the report yet, see
// Report.Finish.
func Run(ctx context.Context, o Options) Report {
	r := Report{Acknowledged: o.Acknowledged, Gzip: o.Gzip, Steps: []Step{}}
	start := o.Clock.Now()
	for workers := 1; ; workers = nextWorkers(workers, o.MaxWorkers) {
		r.LastWorkers = workers
		step, ok := o.read(ctx, start, workers)
		if !ok {
			break
		}
		r.Steps = append(r.Steps, step)
		o.Logger.Info("Measured a step", zap.Int("workers", workers), zap.Float64("eventsPerSecond", math.Round(step.EventsPerSecond)),
			zap.Float64("bytesPerSecond", math.Round(step.BytesPerSecond)), zap.Bool("stable", step.Stable))
		switch {
		case o.Acknowledged && step.AcceptedPerSecond > behindFactor*step.EventsPerSecond:
			o.Meter.Stop(StopBehind, "")
		case plateau(r.Steps):
			o.Meter.Stop(StopPlateau, "")
		case workers >= o.MaxWorkers:
			o.Meter.Stop(StopWorkers, "")
		default:
			continue
		}
		break
	}
	r.Seconds = o.Clock.Since(start).Seconds()
	r.StopReason, r.StopDetail = o.Meter.Stopped()
	o.Logger.Info("The measurement has ended", zap.String("reason", string(r.StopReason)), zap.String("detail", r.StopDetail))
	o.Quiet()
	switch r.StopReason {
	case StopOverload, StopError, StopSignal:
		// Leave HEC alone. The shutdown still waits for the requests on their way.
	default:
		o.drain(ctx)
	}

	if len(r.Steps) == 0 {
		return r
	}
	r.Capacity = capacityOf(r.Steps)
	r.Recommendation = recommend(r.Steps, r.Capacity.EventsPerSecond)
	switch r.StopReason {
	case StopBehind:
	case StopOverload:
		// The limit is between the last step and the one that was refused.
		r.LowerBound = float64(r.LastWorkers) > maxGap*float64(r.Steps[len(r.Steps)-1].Workers)
	case StopPlateau:
		r.BlitzLimited = r.Steps[len(r.Steps)-1].BlitzLimited
		r.LowerBound = r.BlitzLimited
	default:
		r.BlitzLimited = r.Steps[len(r.Steps)-1].BlitzLimited
		r.LowerBound = true
	}
	return r
}

// Finish adds what was sent in all, once the output has stopped.
func (r *Report) Finish(m *Meter) {
	t := m.Totals()
	r.Sent, r.Confirmed, r.Skipped = t.Sent, t.Confirmed, t.Skipped
}

// nextWorkers returns the workers of the next step: one more, or up to 10% more. So a
// HEC that refuses at some point is loaded only a little over its capacity, and the step
// before is close to it.
func nextWorkers(n, most int) int { return min(n+max(1, n/10), most) }

// sample is the state at one moment of a reading.
type sample struct {
	at time.Time
	Totals
	idle, total float64
}

// read holds a number of workers until the reading is stable. It is not ok if the
// measurement ends before that.
//
// Requests on their way at a change are not cut off. So the reading leaves out the time
// until HEC has confirmed as many events as it had taken at the change, because what is
// confirmed after that comes from this step.
func (o *Options) read(ctx context.Context, start time.Time, workers int) (Step, bool) {
	from, before := o.Clock.Now(), o.Meter.Totals()
	if err := o.SetWorkers(workers); err != nil {
		o.Meter.Stop(StopError, err.Error())
		return Step{}, false
	}
	var window []sample
	var settled time.Time
	for {
		select {
		case <-ctx.Done():
			o.Meter.Stop(StopSignal, "")
			return Step{}, false
		case <-o.Meter.Done():
			return Step{}, false
		case <-o.Clock.After(o.Step / samplesPerStep):
		}
		s := sample{at: o.Clock.Now(), Totals: o.Meter.Totals()}
		s.idle, s.total = o.CPU()
		if s.at.Sub(start) >= o.MaxTime {
			o.Meter.Stop(StopTime, "")
			return Step{}, false
		}
		if len(window) == 0 {
			if s.Sent.Events == 0 && s.at.Sub(from) >= patience {
				o.Meter.Stop(StopError, "the generator made no events")
				return Step{}, false
			}
			if s.at.Sub(from) < o.Step/5 || s.Confirmed.Events <= before.Accepted.Events {
				continue
			}
			settled = s.at
		}
		window = append(window, s)
		for len(window) > 2 && s.at.Sub(window[1].at) >= o.Step && s.Requests-window[1].Requests >= minRequests {
			window = window[1:]
		}
		stable := s.at.Sub(window[0].at) >= o.Step && s.Requests-window[0].Requests >= minRequests && steady(window)
		// While HEC answers nothing there is no rate. It goes on, or a timeout ends it.
		moved := s.Accepted.Events > window[0].Accepted.Events && s.Confirmed.Events > window[0].Confirmed.Events
		if stable || moved && s.at.Sub(settled) >= maxStretch*o.Step {
			step := reading(window, workers)
			step.Stable = stable
			return step, true
		}
	}
}

// drain waits a while for the answers and acknowledgments that are still to come.
func (o *Options) drain(ctx context.Context) {
	for end := o.Clock.Now().Add(patience); o.Clock.Now().Before(end); {
		if t := o.Meter.Totals(); t.Open == 0 && t.Confirmed == t.Accepted {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-o.Clock.After(o.Step / samplesPerStep):
		}
	}
}

func confirmed(s sample) float64 { return float64(s.Confirmed.Events) }
func accepted(s sample) float64  { return float64(s.Accepted.Events) }

// steady reports whether both halves of the window have about the same rate.
func steady(window []sample) bool {
	middle := len(window) / 2
	first, second := slope(window[:middle+1], confirmed), slope(window[middle:], confirmed)
	return first+second > 0 && math.Abs(first-second) <= stableWithin*(first+second)/2
}

// slope returns the rate of a count by least squares. Batches and acknowledgments come
// in jumps, and the difference of the two ends would depend on where those fall.
func slope(window []sample, count func(sample) float64) float64 {
	n := float64(len(window))
	var meanT, meanC float64
	for _, s := range window {
		meanT += s.at.Sub(window[0].at).Seconds() / n
		meanC += (count(s) - count(window[0])) / n
	}
	var both, square float64
	for _, s := range window {
		t := s.at.Sub(window[0].at).Seconds() - meanT
		both += t * (count(s) - count(window[0]) - meanC)
		square += t * t
	}
	if square == 0 {
		return 0 // Safety net: a window has more than one sample.
	}
	return both / square
}

// reading turns a window into a step.
func reading(window []sample, workers int) Step {
	first, last := window[0], window[len(window)-1]
	step := Step{Workers: workers, EventsPerSecond: slope(window, confirmed), AcceptedPerSecond: slope(window, accepted)}
	busy, seconds := (last.Busy - first.Busy).Seconds(), last.at.Sub(first.at).Seconds()
	step.Waiting = busy / (seconds * float64(workers))
	step.BlitzLimited = step.Waiting < minWaiting
	// The runtime counts the CPU time at each garbage collection.
	if total := last.total - first.total; total > 0 && (last.idle-first.idle)/total < minIdleCPU {
		step.BlitzLimited = true
	}
	// Neither is 0, see read.
	taken, requests := last.Accepted.minus(first.Accepted), last.Requests-first.Requests
	perEvent := step.EventsPerSecond / float64(taken.Events)
	step.BytesPerSecond, step.WireBytesPerSecond = perEvent*float64(taken.Bytes), perEvent*float64(taken.WireBytes)
	step.RequestSeconds = busy / float64(requests)
	step.Request = Volume{Events: taken.Events / requests, Bytes: taken.Bytes / requests, WireBytes: taken.WireBytes / requests}
	return step
}

// plateau reports whether the last steps have brought next to nothing.
func plateau(steps []Step) bool {
	split := len(steps) - plateauSteps
	if split < 1 {
		return false
	}
	return highest(steps[split:]) < (1+plateauGain)*highest(steps[:split])
}

func highest(steps []Step) (rate float64) {
	for _, s := range steps {
		rate = max(rate, s.EventsPerSecond)
	}
	return rate
}

// capacityOf returns the step in the middle of those near the highest rate. The highest
// itself would be the luckiest reading of a plateau.
func capacityOf(steps []Step) *Step {
	var top []Step
	for _, s := range steps {
		if s.EventsPerSecond >= (1-plateauGain)*highest(steps) {
			top = append(top, s)
		}
	}
	if len(top) == 0 {
		return nil
	}
	slices.SortStableFunc(top, func(a, b Step) int { return cmp.Compare(a.EventsPerSecond, b.EventsPerSecond) })
	return &top[(len(top)-1)/2]
}

// recommend returns the load for the share of a capacity: the last step before the
// rate goes above it.
func recommend(steps []Step, capacity float64) *Recommendation {
	target := share * capacity
	var best *Recommendation
	for _, s := range steps {
		if s.AcceptedPerSecond > target*shareSlack {
			break
		}
		best = &Recommendation{
			Workers: s.Workers, EventsPerSecond: s.AcceptedPerSecond,
			RequestEvents: s.Request.Events, RequestBytes: s.Request.Bytes, RequestWireBytes: s.Request.WireBytes,
		}
	}
	if best != nil {
		return best
	}
	// One worker is too much already, so its requests have to be smaller.
	first := steps[0]
	part := target / first.AcceptedPerSecond
	scale := func(n int64) int64 { return max(1, int64(math.Round(part*float64(n)))) }
	return &Recommendation{
		Workers: 1, EventsPerSecond: target, Estimate: true,
		RequestEvents: scale(first.Request.Events), RequestBytes: scale(first.Request.Bytes), RequestWireBytes: scale(first.Request.WireBytes),
	}
}

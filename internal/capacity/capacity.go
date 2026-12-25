// Package capacity finds out how much the target of an output takes. It raises the load
// in small steps, reads the throughput of each, and stops when that no longer rises, when
// the target acknowledges much less than it accepts, at the first failed request, or at a
// limit of the user.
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
	// a sixth or more to the workers, or 15% or more to the rate of the generator, so a
	// rate that still rises gains far more, and noise of a few percent does not look like
	// a rise.
	plateauSteps = 3
	plateauGain  = 0.05
	// behindFactor is how much faster than it acknowledges a target has to accept, to
	// call it behind.
	behindFactor = 1.25
	// minWaiting is the share of their time that workers wait for the target when that is
	// the limit, and minIdleCPU the share of the CPUs that Blitz then leaves free.
	minWaiting = 0.80
	minIdleCPU = 0.10
	// minHeld is the share for a single sender whose writes take fullFactor times as long
	// as at a low load, or longer. Then a buffer is full, and the target is busy also while
	// Blitz makes the next record. Without the wait Blitz would be twice as fast or more.
	minHeld    = 0.50
	fullFactor = 2.0
	// maxGap is how many times the load of a completed step a refused one can have, for
	// the completed one to count as the limit.
	maxGap = 1.10
	// keptShare is the part of a rate that Blitz has to send at least to have kept it.
	keptShare = 0.90
	// firstRate is the first rate of a generator, in records per second.
	firstRate = 10
	// A single sender gets fullShare of its time more to do with each step. That is
	// minGrowth more load than before at least, and maxGrowth at most.
	fullShare = 0.05
	minGrowth = 0.05
	maxGrowth = 9.0
	// slowerFactor is how much longer than at a low load the requests of a single sender
	// take when the target is the limit, and not the time that each request needs anyway.
	slowerFactor = 1.25
	// scrapePatience is how long to wait for a scrape. Prometheus scrapes once a minute
	// or more often, unless told otherwise.
	scrapePatience = 2 * time.Minute
	// share is the part of the capacity to recommend. shareSlack allows for noise.
	share      = 0.70
	shareSlack = 1.02
	// minShare is the least that still passes for about the share.
	minShare = 0.60
	// patience is how long the end waits for requests and acknowledgments, how long a
	// generator has for its first event, and how long a write may hang.
	patience = 30 * time.Second
)

// Options are what a measurement needs.
type Options struct {
	Clock  clockwork.Clock
	Logger *zap.Logger
	// Meter is the one that the output asks.
	Meter *Meter
	// Output describes the output.
	Output Traits
	// SetWorkers changes the load of the output itself, by workers or by scrape.
	SetWorkers func(int) error
	// SetRate changes how many records the generator makes in a second, for a load by
	// rate. It returns false if the generator then goes as fast as it can.
	SetRate func(perSecond float64) (paced bool, err error)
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
	r := Report{Traits: o.Output, Proof: o.Output.Proof, Meaning: o.Output.Meaning, Records: o.Output.Records,
		Acknowledged: o.Acknowledged, Gzip: o.Gzip, Steps: []Step{}}
	o.Logger.Info("The measurement has begun")
	start := o.Clock.Now()
	load := o.firstLoad()
	for {
		r.last = load
		if o.Output.Load == ByWorkers {
			r.LastWorkers = int(load)
		}
		step, ok := o.step(ctx, start, &r)
		if !ok {
			break
		}
		r.Steps = append(r.Steps, step)
		o.Logger.Info("Measured a step", zap.Int("workers", step.Workers), zap.Float64("eventsPerSecond", math.Round(step.EventsPerSecond)),
			zap.Float64("bytesPerSecond", math.Round(step.BytesPerSecond)), zap.Bool("stable", step.Stable))
		switch {
		case o.Acknowledged && step.AcceptedPerSecond > behindFactor*step.EventsPerSecond:
			o.Meter.Stop(StopBehind, "")
		case o.Output.Load != ByScrape && plateau(r.Steps):
			o.Meter.Stop(StopPlateau, "")
		case o.Output.Load == ByWorkers && step.Workers >= o.MaxWorkers:
			o.Meter.Stop(StopWorkers, "")
		default:
			load = o.nextLoad(load, step)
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
		// Leave the target alone. The shutdown still waits for the requests on their way.
	default:
		o.drain(ctx)
	}

	if len(r.Steps) > 0 {
		o.conclude(&r)
	}
	return r
}

// conclude says what the steps and the reason for the end show, and not more. There has to
// be a step.
func (o *Options) conclude(r *Report) {
	last := r.Steps[len(r.Steps)-1]
	// What was written says something about the target only if that held Blitz back.
	written := r.Proof == ProofWritten
	steps := r.Steps
	if written && !last.BlitzLimited {
		// The faster ones before only filled a buffer.
		steps = slices.DeleteFunc(slices.Clone(steps), func(s Step) bool { return s.BlitzLimited })
	}
	r.Capacity = capacityOf(steps)
	if o.Output.Load == ByScrape || r.StopReason == StopOverload {
		// It has the most series, or it is the highest load that the target took.
		r.Capacity = &last
	}
	if !written || !last.BlitzLimited {
		r.Recommendation = o.recommend(r.Steps, *r.Capacity)
	}
	switch {
	case !r.Proof.hasTarget():
		r.LowerBound = r.StopReason != StopPlateau
	case r.StopReason == StopBehind:
	case r.StopReason == StopOverload:
		// The limit is between the last step and the one that was refused. The rest is for
		// rounding. Without a pace, nobody knows how much was refused.
		r.LowerBound = r.last > maxGap*last.load*(1+1e-9)
		if written && last.BlitzLimited {
			r.LowerBound = true
			r.BlitzLimited = o.Output.Load == ByScrape || !o.couldRise(last)
		}
	case r.StopReason == StopPlateau:
		r.BlitzLimited = last.BlitzLimited
		r.SenderLimited = !r.BlitzLimited && o.Output.OneSender && !slower(r.Steps)
		r.LowerBound = r.BlitzLimited || r.SenderLimited
	default:
		r.BlitzLimited = last.BlitzLimited && !o.couldRise(last)
		r.LowerBound = true
	}
}

// couldRise reports whether Blitz has sent all that the step asked for, so that a next one
// would have sent more. Workers get as much as Blitz can make.
func (o *Options) couldRise(step Step) bool {
	switch o.Output.Load {
	case ByRate:
		return step.paced && step.EventsPerSecond >= keptShare*step.load
	case ByScrape:
		return true
	default:
		return false
	}
}

// slower reports whether requests take longer now than at a low load. The last step asked
// for more than the capacity, so a target that is the limit is slow there for certain.
// The step of the capacity can be just below the limit.
func slower(steps []Step) bool {
	return steps[len(steps)-1].RequestSeconds >= slowerFactor*quickest(steps)
}

// quickest returns the shortest mean time of a request.
func quickest(steps []Step) float64 {
	least := steps[0].RequestSeconds
	for _, s := range steps {
		least = min(least, s.RequestSeconds)
	}
	return least
}

// Finish adds what was sent in all, once the output has stopped.
func (r *Report) Finish(m *Meter) {
	t := m.Totals()
	r.Sent, r.Confirmed, r.Skipped = t.Sent, t.Confirmed, t.Skipped
}

func (o *Options) firstLoad() float64 {
	if o.Output.Load == ByRate {
		return firstRate
	}
	return 1
}

// nextLoad returns the load after this one, with which the step was measured.
func (o *Options) nextLoad(load float64, step Step) float64 {
	switch o.Output.Load {
	case ByRate:
		return load * growth(step.used)
	case ByScrape:
		return math.Max(load+1, math.Floor(load*growth(step.used)))
	default:
		return float64(nextWorkers(int(load), o.MaxWorkers))
	}
}

// growth returns the factor for the load of a single sender that uses this share of its
// time. A target that is nearly full gets a little more, and one that has next to
// nothing to do gets a lot more.
func growth(used float64) float64 {
	return 1 + min(max(fullShare/max(used, 1e-9), minGrowth), maxGrowth)
}

// setLoad changes the load to r.last.
func (o *Options) setLoad(r *Report) error {
	if o.Output.Load != ByRate {
		return o.SetWorkers(int(r.last))
	}
	paced, err := o.SetRate(r.last)
	if !paced {
		r.last = math.Inf(1)
	}
	return err
}

// step measures the load r.last.
func (o *Options) step(ctx context.Context, start time.Time, r *Report) (step Step, ok bool) {
	load, from, before := r.last, o.Clock.Now(), o.Meter.Totals()
	if err := o.setLoad(r); err != nil {
		o.Meter.Stop(StopError, err.Error())
		return Step{}, false
	}
	if o.Output.Load == ByScrape {
		step, ok = o.fetch(ctx, start, from, r)
	} else {
		step, ok = o.read(ctx, start, from, before, r)
	}
	step.load, step.paced = load, !math.IsInf(r.last, 1)
	return step, ok
}

// nextWorkers returns the workers of the next step: one more, or up to 10% more. So a
// target that refuses at some point is loaded only a little over its capacity, and the step
// before is close to it.
func nextWorkers(n, most int) int { return min(n+max(1, n/10), most) }

// sample is the state at one moment of a reading.
type sample struct {
	at time.Time
	Totals
	idle, total float64
}

// read holds a load until the reading is stable. It is not ok if the measurement ends
// before that. From is when the load began, and before are the counts of that moment.
//
// Requests on their way at a change are not cut off. So the reading leaves out the time
// until the target has confirmed as many events as it had taken at the change, because
// what is confirmed after that comes from this step.
func (o *Options) read(ctx context.Context, start, from time.Time, before Totals, r *Report) (Step, bool) {
	var window []sample
	var settled time.Time
	answered, answeredAt := before.Requests, from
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
		if s.Requests != answered || s.Open == 0 {
			answered, answeredAt = s.Requests, s.at
		}
		if o.Output.Proof == ProofWritten && s.at.Sub(answeredAt) >= patience {
			// A write to a pipe or a disk can wait forever.
			o.Meter.Stop(StopOverload, "nothing could be written for "+patience.String())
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
		// While the target answers nothing there is no rate. It goes on, or a timeout ends
		// it.
		moved := s.Accepted.Events > window[0].Accepted.Events && s.Confirmed.Events > window[0].Confirmed.Events
		if stable || moved && s.at.Sub(settled) >= maxStretch*o.Step {
			step := o.reading(window, max(1, r.LastWorkers), r.Steps)
			step.Stable = stable
			return step, true
		}
	}
}

// fetch waits until the target has read a response of this step. It is not ok if the
// measurement ends before that.
func (o *Options) fetch(ctx context.Context, start, from time.Time, r *Report) (Step, bool) {
	for {
		select {
		case <-ctx.Done():
			o.Meter.Stop(StopSignal, "")
			return Step{}, false
		case <-o.Meter.Done():
			return Step{}, false
		case f := <-o.Meter.fetched:
			if f.Load < int(r.last) {
				continue // It began before the change.
			}
			r.TimeoutSeconds, r.TimeoutAssumed = f.Timeout.Seconds(), f.Assumed
			took := max(f.Took, time.Microsecond).Seconds()
			perSecond := func(n int64) float64 { return float64(n) / took }
			step := Step{
				Workers: 1, EventsPerSecond: perSecond(f.Size.Events), AcceptedPerSecond: perSecond(f.Size.Events),
				BytesPerSecond: perSecond(f.Size.Bytes), WireBytesPerSecond: perSecond(f.Size.WireBytes),
				RequestSeconds: took, Request: f.Size, Waiting: 1 - f.Making.Seconds()/took, Stable: true,
				used: took / f.Timeout.Seconds(),
			}
			step.BlitzLimited = step.Waiting < minWaiting
			return step, true
		case <-o.Clock.After(o.Step / samplesPerStep):
		}
		now := o.Clock.Now()
		switch {
		case now.Sub(start) >= o.MaxTime:
			o.Meter.Stop(StopTime, "")
		case now.Sub(from) >= scrapePatience && o.Meter.Totals().Open == 0:
			o.Meter.Stop(StopError, "nobody has scraped Blitz for "+scrapePatience.String())
		default:
			continue
		}
		return Step{}, false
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

// reading turns a window into a step. Earlier are the steps before it.
func (o *Options) reading(window []sample, workers int, earlier []Step) Step {
	first, last := window[0], window[len(window)-1]
	step := Step{Workers: workers, EventsPerSecond: slope(window, confirmed), AcceptedPerSecond: slope(window, accepted)}
	busy, seconds := (last.Busy - first.Busy).Seconds(), last.at.Sub(first.at).Seconds()
	step.Waiting = busy / (seconds * float64(workers))
	if o.Output.Proof == ProofWritten {
		// Most writes only fill a buffer. That takes time too, but the target is no part
		// of it.
		step.Waiting = min(1, (last.Held-first.Held).Seconds()/(seconds*float64(workers)))
	}
	step.used = step.Waiting
	// Requests is not 0, see read.
	requests := last.Requests - first.Requests
	step.RequestSeconds = busy / float64(requests)
	step.BlitzLimited = step.Waiting < minWaiting && !o.full(step, earlier)
	// The runtime counts the CPU time at each garbage collection.
	if total := last.total - first.total; total > 0 && (last.idle-first.idle)/total < minIdleCPU {
		step.BlitzLimited = true
	}
	if !o.Output.Proof.hasTarget() {
		// It is always Blitz, and nothing else is measured.
		step.Waiting, step.used, step.BlitzLimited = 0, 0, false
	}
	// The events are not 0, see read.
	taken := last.Accepted.minus(first.Accepted)
	perEvent := step.EventsPerSecond / float64(taken.Events)
	step.BytesPerSecond, step.WireBytesPerSecond = perEvent*float64(taken.Bytes), perEvent*float64(taken.WireBytes)
	step.Request = Volume{Events: taken.Events / requests, Bytes: taken.Bytes / requests, WireBytes: taken.WireBytes / requests}
	return step
}

// full reports whether the buffer in front of the target is full, so that the target is the
// limit even if Blitz needs much of the time for its own work.
func (o *Options) full(step Step, earlier []Step) bool {
	return o.Output.Load == ByRate && o.Output.Proof == ProofWritten && len(earlier) > 0 &&
		step.Waiting >= minHeld && step.RequestSeconds >= fullFactor*quickest(earlier)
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

// recommend returns the load for the share of a capacity, or nil if the result says
// nothing about the target.
func (o *Options) recommend(steps []Step, capacity Step) *Recommendation {
	part := func(n int64) int64 { return int64(math.Round(share * float64(n))) }
	size := capacity.Request
	switch {
	case !o.Output.Proof.hasTarget():
		return nil
	case o.Output.Load == ByScrape:
		return &Recommendation{RequestEvents: part(size.Events), RequestBytes: part(size.Bytes), RequestWireBytes: part(size.WireBytes), Estimate: true}
	case o.Output.Load == ByRate || o.Output.Proof != ProofConfirmed:
		// There are no workers to set, or nobody confirmed that they are of use.
		return &Recommendation{
			EventsPerSecond: share * capacity.EventsPerSecond, Estimate: true,
			RequestEvents: size.Events, RequestBytes: size.Bytes, RequestWireBytes: size.WireBytes,
		}
	default:
		return recommend(steps, capacity.EventsPerSecond)
	}
}

// recommend returns the last step before the rate goes above the share of a capacity.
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

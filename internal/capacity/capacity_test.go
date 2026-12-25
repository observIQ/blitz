package capacity

import (
	"bytes"
	"context"
	"errors"
	"math/rand"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// target is an endpoint and the workers that send to it, on a fake clock.
type target struct {
	limit    float64       // events per second
	latency  time.Duration // of a request without a queue
	noise    float64       // how much the time of a request varies, as a share
	indexed  float64       // events per second that are acknowledged, 0 for all at once
	ackDelay time.Duration
	pause    time.Duration // what a worker needs between two requests
	busyCPU  bool
	silent   bool                   // the generator makes nothing
	failAt   int                    // the number of workers at which a request fails
	fail     func(m *Meter)         // how it fails
	hiccup   func(now float64) bool // the server stands still

	batch   int64
	workers atomic.Int64
	setErr  error
	quiet   atomic.Bool
}

type flight struct {
	due     time.Time
	open    bool
	settles time.Time
}

const simTick = 5 * time.Millisecond

// measure runs a whole measurement against the target.
func (s *target) measure(t *testing.T, change func(*Options, context.CancelFunc)) Report {
	t.Helper()
	if s.batch == 0 {
		s.batch = 100
	}
	clock := clockwork.NewFakeClock()
	start := clock.Now()
	m := NewMeter(1<<40, clock)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	o := Options{
		Clock: clock, Logger: zap.NewNop(), Meter: m, MaxWorkers: 64, Step: 10 * time.Second, MaxTime: 30 * time.Minute,
		Output:     Traits{Proof: ProofConfirmed, Records: "events"},
		SetWorkers: func(n int) error { s.workers.Store(int64(n)); return s.setErr },
		Quiet:      func() { s.quiet.Store(true) },
		CPU: func() (idle, total float64) {
			total = clock.Since(start).Seconds()
			if s.busyCPU {
				return total * 0.05, total
			}
			return total / 2, total
		},
	}
	if change != nil {
		change(&o, cancel)
	}
	done := make(chan Report, 1)
	go func() { done <- Run(ctx, o) }()

	v := Volume{Events: s.batch, Bytes: s.batch * 200, WireBytes: s.batch * 50}
	rng := rand.New(rand.NewSource(1)) // #nosec G404 -- a simulation
	flights := make([]flight, 64)
	next, indexedTo := start, start
	type pending struct {
		at     time.Time
		settle func(error)
	}
	var acks []pending
	for range int((2 * time.Hour) / simTick) {
		waiting, stop := context.WithTimeout(t.Context(), 10*time.Millisecond)
		for clock.BlockUntilContext(waiting, 1) != nil {
			select {
			case r := <-done:
				stop()
				return r
			default:
			}
			stop()
			waiting, stop = context.WithTimeout(t.Context(), 10*time.Millisecond)
		}
		stop()
		clock.Advance(simTick)
		now := clock.Now()
		if s.hiccup != nil && s.hiccup(now.Sub(start).Seconds()) {
			next = now
			continue
		}
		workers := int(s.workers.Load())
		for i := range flights {
			f := &flights[i]
			if now.Before(f.due) {
				continue
			}
			if f.open {
				f.open = false
				if s.failAt > 0 && workers >= s.failAt {
					s.fail(m)
					continue
				}
				settle := m.Accept(v)
				if s.indexed > 0 || s.ackDelay > 0 {
					if indexedTo.Before(now) {
						indexedTo = now
					}
					if s.indexed > 0 {
						indexedTo = indexedTo.Add(time.Duration(float64(s.batch) / s.indexed * 1e9))
					}
					acks = append(acks, pending{indexedTo.Add(s.ackDelay), settle})
				} else {
					settle(nil)
				}
				if s.pause > 0 {
					f.due = now.Add(s.pause)
					continue
				}
			}
			if i >= workers || s.silent || !m.Begin(v) {
				continue
			}
			if next.Before(now) {
				next = now
			}
			if s.limit > 0 {
				next = next.Add(time.Duration(float64(s.batch) / s.limit * 1e9))
			}
			took := float64(s.latency) * (1 + s.noise*(2*rng.Float64()-1))
			f.open, f.due = true, next.Add(time.Duration(took))
		}
		// Acknowledgments come once a second, as Blitz asks for them.
		if now.Sub(start)%time.Second == 0 {
			var left []pending
			for _, p := range acks {
				if p.at.After(now) {
					left = append(left, p)
				} else {
					p.settle(nil)
				}
			}
			acks = left
		}
	}
	require.Fail(t, "the measurement never ended")
	return Report{}
}

func TestRunFindsTheLimit(t *testing.T) {
	for name, s := range map[string]*target{
		"steady":           {limit: 20000, latency: 50 * time.Millisecond},
		"noisy":            {limit: 20000, latency: 50 * time.Millisecond, noise: 0.8},
		"one worker does":  {limit: 1500, latency: 20 * time.Millisecond},
		"slow requests":    {limit: 500, latency: 900 * time.Millisecond, noise: 0.3},
		"many workers":     {limit: 40000, latency: 60 * time.Millisecond, noise: 0.2},
		"late but steady":  {limit: 20000, latency: 50 * time.Millisecond, ackDelay: 17 * time.Second},
		"stands still now": {limit: 20000, latency: 50 * time.Millisecond, hiccup: func(now float64) bool { return now > 30 && now < 34 }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := s.measure(t, func(o *Options, _ context.CancelFunc) { o.Acknowledged = s.ackDelay > 0 })
			require.Equal(t, StopPlateau, r.StopReason, "%+v", r)
			require.InEpsilon(t, s.limit, r.Capacity.EventsPerSecond, 0.10, "%+v", r)
			require.InEpsilon(t, s.limit*200, r.Capacity.BytesPerSecond, 0.10)
			require.InEpsilon(t, s.limit*50, r.Capacity.WireBytesPerSecond, 0.10)
			require.False(t, r.LowerBound)
			require.False(t, r.BlitzLimited)
			require.LessOrEqual(t, r.Recommendation.EventsPerSecond, 0.72*r.Capacity.EventsPerSecond)
			require.True(t, s.quiet.Load())
		})
	}
}

// TestRunMarksAStepWithFewAnswers pins that the mark on a step does not claim a rate that
// varied, when there were only too few answers to tell.
func TestRunMarksAStepWithFewAnswers(t *testing.T) {
	s := &target{latency: 2500 * time.Millisecond}
	r := s.measure(t, func(o *Options, _ context.CancelFunc) { o.MaxWorkers = 1 })
	require.Len(t, r.Steps, 1)
	require.False(t, r.Steps[0].Stable)
	var b bytes.Buffer
	require.NoError(t, r.WriteText(&b))
	require.Contains(t, b.String(), "* During this step the rate varied by more than 10%, or fewer than 20 requests were completed.\n")
}

// TestRunSitsOutAPause pins that a step does not end while the target answers nothing, since
// its rate would be 0 and look like the end of the rise.
func TestRunSitsOutAPause(t *testing.T) {
	s := &target{limit: 20000, latency: 50 * time.Millisecond, hiccup: func(now float64) bool { return now > 0.21 && now < 20 }}
	r := s.measure(t, func(o *Options, _ context.CancelFunc) { o.Step = time.Second })
	require.Equal(t, StopPlateau, r.StopReason)
	require.InEpsilon(t, s.limit, r.Capacity.EventsPerSecond, 0.10, "%+v", r)
	for _, step := range r.Steps {
		require.Positive(t, step.EventsPerSecond)
	}
}

// Without acknowledgment, a request can be taken and not counted as confirmed yet at the
// moment of a sample. That is not indexing.
func TestOnlyIndexingFallsBehind(t *testing.T) {
	s := &target{latency: 20 * time.Millisecond, indexed: 12000}
	r := s.measure(t, nil)
	require.NotEqual(t, StopBehind, r.StopReason)
}

func TestRunStopsWhenIndexingFallsBehind(t *testing.T) {
	s := &target{latency: 20 * time.Millisecond, indexed: 12000}
	r := s.measure(t, func(o *Options, _ context.CancelFunc) { o.Acknowledged = true })
	require.Equal(t, StopBehind, r.StopReason)
	require.InEpsilon(t, 12000, r.Capacity.EventsPerSecond, 0.10)
	require.Greater(t, r.Steps[len(r.Steps)-1].AcceptedPerSecond, 14000.0)
	require.False(t, r.LowerBound)
}

func TestRunSaysWhenBlitzIsTheLimit(t *testing.T) {
	cpu := &target{limit: 20000, latency: 50 * time.Millisecond, busyCPU: true}
	r := cpu.measure(t, nil)
	require.True(t, r.BlitzLimited)
	require.True(t, r.LowerBound)

	slow := &target{latency: 5 * time.Millisecond, pause: 60 * time.Millisecond}
	r = slow.measure(t, func(o *Options, _ context.CancelFunc) { o.MaxWorkers = 5 })
	require.Equal(t, StopWorkers, r.StopReason)
	require.True(t, r.BlitzLimited)
	require.True(t, r.LowerBound)
}

func TestRunStopsAtTheFirstFailure(t *testing.T) {
	s := &target{latency: 50 * time.Millisecond, failAt: 12, fail: func(m *Meter) { m.Fail(true, "busy") }}
	r := s.measure(t, nil)
	require.Equal(t, StopOverload, r.StopReason)
	require.Equal(t, "busy", r.StopDetail)
	require.Len(t, r.Steps, 11)
	require.Equal(t, 11, r.Capacity.Workers)
	require.Equal(t, 12, r.LastWorkers)
	require.False(t, r.LowerBound)
	require.Equal(t, 7, r.Recommendation.Workers, "7 of 11 is 64%%, and 8 would be 73%%")

	s = &target{latency: 50 * time.Millisecond, failAt: 3, fail: func(m *Meter) { m.Fail(true, "busy") }}
	r = s.measure(t, nil)
	require.Equal(t, 2, r.Capacity.Workers)
	require.True(t, r.LowerBound, "it could be anywhere up to 3 workers")

	s = &target{latency: 50 * time.Millisecond, failAt: 3, fail: func(m *Meter) { m.Fail(false, "no route") }}
	r = s.measure(t, nil)
	require.Equal(t, StopError, r.StopReason)
	require.True(t, r.LowerBound, "it does not say what the target takes")

	s = &target{latency: 50 * time.Millisecond, failAt: 1, fail: func(m *Meter) { m.Fail(true, "busy") }}
	r = s.measure(t, nil)
	require.Nil(t, r.Capacity)
	require.Nil(t, r.Recommendation)
	require.Empty(t, r.Steps)
}

// TestRunReportsTheStepBeforeARefusal has steps so small that several are near the highest
// rate. The target took all of the last one, so that is the capacity.
func TestRunReportsTheStepBeforeARefusal(t *testing.T) {
	for _, failAt := range []int{18, 19, 20} {
		s := &target{latency: 50 * time.Millisecond, noise: 0.8, failAt: failAt, fail: func(m *Meter) { m.Fail(true, "busy") }}
		r := s.measure(t, nil)
		require.Equal(t, StopOverload, r.StopReason)
		require.Equal(t, failAt-1, r.Capacity.Workers, "%+v", r.Steps)
		require.False(t, r.LowerBound)
	}
}

func TestRunStopsForTheUser(t *testing.T) {
	steady := func() *target { return &target{latency: 50 * time.Millisecond} }
	r := steady().measure(t, func(o *Options, _ context.CancelFunc) { o.MaxTime = 40 * time.Second })
	require.Equal(t, StopTime, r.StopReason)
	require.InDelta(t, 40, r.Seconds, 1)
	require.True(t, r.LowerBound)
	require.Len(t, r.Steps, 3)

	r = steady().measure(t, func(o *Options, cancel context.CancelFunc) {
		set := o.SetWorkers
		o.SetWorkers = func(n int) error {
			if n == 3 {
				cancel()
			}
			return set(n)
		}
	})
	require.Equal(t, StopSignal, r.StopReason)
	require.Len(t, r.Steps, 2)

	r = steady().measure(t, func(o *Options, _ context.CancelFunc) { o.MaxWorkers = 1 })
	require.Equal(t, StopWorkers, r.StopReason)

	// The end waits for the acknowledgments that are still to come.
	var m *Meter
	late := &target{latency: 50 * time.Millisecond, ackDelay: 5 * time.Second}
	late.measure(t, func(o *Options, _ context.CancelFunc) { m, o.Acknowledged, o.MaxTime = o.Meter, true, 50*time.Second })
	r.Finish(m)
	require.Positive(t, r.Sent.Events)
	require.Equal(t, r.Sent, r.Confirmed)

	// They never come, and the user does not wait for them.
	late = &target{latency: 50 * time.Millisecond, ackDelay: 25 * time.Second}
	r = late.measure(t, func(o *Options, cancel context.CancelFunc) {
		o.Acknowledged, o.MaxTime = true, 50*time.Second
		quiet := o.Quiet
		o.Quiet = func() { quiet(); cancel() }
	})
	require.Equal(t, StopTime, r.StopReason)
}

func TestRunWithoutAnything(t *testing.T) {
	r := (&target{silent: true, latency: time.Second}).measure(t, nil)
	require.Equal(t, StopError, r.StopReason)
	require.Contains(t, r.StopDetail, "generator")
	require.Less(t, r.Seconds, 60.0)

	r = (&target{latency: time.Second, setErr: errors.New("it has stopped")}).measure(t, nil)
	require.Equal(t, StopError, r.StopReason)
	require.Contains(t, r.StopDetail, "it has stopped")
}

func TestNextWorkers(t *testing.T) {
	var all []int
	for n := 1; n < 64; n = nextWorkers(n, 64) {
		all = append(all, n)
		if n >= 10 {
			require.LessOrEqual(t, float64(nextWorkers(n, 1000)), 1.1*float64(n))
		}
	}
	require.Equal(t, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 22, 24, 26, 28, 30, 33, 36, 39, 42, 46, 50, 55, 60}, all)
}

func steps(rates ...float64) (all []Step) {
	for i, r := range rates {
		all = append(all, Step{Workers: i + 1, EventsPerSecond: r, AcceptedPerSecond: r, Request: Volume{Events: 100, Bytes: 20000, WireBytes: 5000}})
	}
	return all
}

func TestPlateau(t *testing.T) {
	for _, c := range []struct {
		rates []float64
		want  bool
	}{
		{[]float64{10}, false},
		{[]float64{10, 10, 10}, false},
		{[]float64{10, 10, 10, 10}, true},
		{[]float64{10, 20, 30, 40, 50}, false},
		{[]float64{10, 20, 30, 31, 30}, false},
		{[]float64{10, 20, 30, 31, 30, 31}, true},
		{[]float64{10, 20, 30, 25, 20, 15}, true},
		{[]float64{10, 20, 30, 20, 30, 33}, false},
	} {
		require.Equal(t, c.want, plateau(steps(c.rates...)), "%v", c.rates)
	}
}

func TestCapacityIsTypicalOfTheTop(t *testing.T) {
	require.Equal(t, 100.0, capacityOf(steps(50, 100, 98, 104)).EventsPerSecond, "the middle of the plateau")
	require.Equal(t, 100.0, capacityOf(steps(50, 100, 70, 40)).EventsPerSecond, "not what came after it")
	require.Nil(t, capacityOf(nil))
}

func TestRecommendation(t *testing.T) {
	r := recommend(steps(25, 50, 75, 100, 100, 100, 100), 100)
	require.Equal(t, Recommendation{Workers: 2, RequestEvents: 100, RequestBytes: 20000, RequestWireBytes: 5000, EventsPerSecond: 50}, *r)
	// With more workers it was slower, which is not the way to 70%.
	require.Equal(t, 1, recommend(steps(60, 100, 65), 100).Workers)
	r = recommend(steps(100, 100, 100, 100), 100)
	require.Equal(t, Recommendation{Workers: 1, RequestEvents: 70, RequestBytes: 14000, RequestWireBytes: 3500, EventsPerSecond: 70, Estimate: true}, *r)
}

func TestMeter(t *testing.T) {
	clock := clockwork.NewFakeClock()
	m := NewMeter(1000, clock)
	v := Volume{Events: 4, Bytes: 400, WireBytes: 100}
	require.True(t, m.Begin(v))
	clock.Advance(time.Second)
	require.True(t, m.Begin(v))
	clock.Advance(time.Second)
	settle := m.Accept(v)
	settle(nil)
	require.Equal(t, Totals{
		Sent: Volume{8, 800, 200}, Accepted: v, Confirmed: v, Requests: 1, Open: 1, Busy: 3 * time.Second,
	}, m.Totals())
	m.Skip()
	require.EqualValues(t, 1, m.Totals().Skipped)

	require.False(t, m.Begin(v), "it would go over the limit")
	require.EqualValues(t, 800, m.Totals().Sent.Bytes)
	<-m.Done()
	reason, _ := m.Stopped()
	require.Equal(t, StopData, reason)
	require.False(t, m.Begin(Volume{Events: 1, Bytes: 1}), "it has stopped")
	m.Fail(true, "late")
	reason, _ = m.Stopped()
	require.Equal(t, StopData, reason, "the first reason stays")
	require.Zero(t, m.Totals().Open)
}

func TestMeterCountsTheLargerSize(t *testing.T) {
	m := NewMeter(100, clockwork.NewFakeClock())
	require.False(t, m.Begin(Volume{Events: 1, Bytes: 90, WireBytes: 101}), "gzip can make a request larger")
	m = NewMeter(100, clockwork.NewFakeClock())
	require.True(t, m.Begin(Volume{Events: 1, Bytes: 100, WireBytes: 60}))
}

func TestLostAcknowledgmentIsOverload(t *testing.T) {
	m := NewMeter(1000, clockwork.NewFakeClock())
	v := Volume{Events: 4, Bytes: 400, WireBytes: 100}
	require.True(t, m.Begin(v))
	m.Accept(v)(errors.New("not acknowledged"))
	reason, detail := m.Stopped()
	require.Equal(t, StopOverload, reason)
	require.Equal(t, "not acknowledged", detail)
	require.Zero(t, m.Totals().Confirmed)
}

func TestReportText(t *testing.T) {
	text := func(r Report) string {
		var b bytes.Buffer
		require.NoError(t, r.WriteText(&b))
		return strings.Join(strings.Fields(b.String()), " ")
	}
	s := steps(25000, 50000, 75000, 100000, 100000)
	for i := range s {
		s[i].BytesPerSecond, s[i].WireBytesPerSecond, s[i].Stable = s[i].EventsPerSecond*200, s[i].EventsPerSecond*50, i != 1
	}
	r := Report{
		Traits: Traits{
			Title: "Tests", Proof: ProofConfirmed, BatchSetting: "output.batch", SizeSetting: "output.size",
			Advice: func(rec Recommendation) []string { return []string{"use " + workers(rec.Workers)} },
		},
		Proof: ProofConfirmed, Records: "events", Meaning: "events that were accepted",
		StopReason: StopPlateau, Capacity: &s[3], Steps: s, Recommendation: recommend(s, 100000), Gzip: true,
		Sent: Volume{Events: 10, Bytes: 2e9, WireBytes: 5e8}, Confirmed: Volume{Events: 9}, Skipped: 3,
	}
	out := text(r)
	for _, want := range []string{
		"100000 events/s", "20 MB/s", "5 MB/s compressed", "Counted: events that were accepted Confirmed: yes", "Stopped because: throughput stopped rising",
		"2 workers, requests of 100 events (5000 bytes compressed)", "use 2 workers", "the rate varied by more than 10%", "3 events were too large for output.size", "2 GB",
	} {
		require.Contains(t, out, want)
	}
	require.NotContains(t, out, "at least")

	r.Acknowledged, r.LowerBound, r.BlitzLimited, r.Gzip, r.StopReason, r.StopDetail = true, true, true, false, StopError, "no route"
	r.Recommendation.Estimate = true
	out = text(r)
	for _, want := range []string{"at least 100000", "Blitz itself was the limit", "(20000 bytes)", "error: no route", "Measure again with output.batch 100", "1 of the events were not acknowledged"} {
		require.Contains(t, out, want)
	}
	r.Recommendation = &Recommendation{Workers: 1, RequestEvents: 100, EventsPerSecond: 50000}
	out = text(r)
	require.Contains(t, out, "of it: 1 worker, requests")
	require.Contains(t, out, "50% of the capacity. One worker more was above 70%. For a closer result")
	r.StopReason, r.BlitzLimited, r.LastWorkers = StopOverload, false, 6
	require.Contains(t, text(r), "between 5 and 6 workers. For a closer result, measure again with a smaller output.batch.")
	r.StopReason = StopTime
	require.Contains(t, text(r), "had not stopped rising")

	r.StopReason, r.SenderLimited = StopPlateau, true
	require.Contains(t, text(r), "one at a time was the limit, and the target may take more. For a closer result, measure again with a larger output.batch.")

	out = text(Report{StopReason: StopOverload, StopDetail: "busy"})
	require.Contains(t, out, "No step was completed")
	require.Contains(t, out, "overload: busy")
	require.Error(t, r.WriteText(failingWriter{}))
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("full") }

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{
		"1": 1, "500B": 500, "2KB": 2000, "10MB": 1e7, "1.5GB": 15e8, "3 TB": 3e12, "2gib": 2 << 30, "1MiB": 1 << 20, "4KiB": 4096, "1TiB": 1 << 40,
	} {
		got, err := ParseSize(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got, in)
	}
	for _, in := range []string{"", "GB", "-1GB", "0", "1PB", "ten", "NaN", "NaN ", "nan MB", "Inf", "Inf ", "1e30", "0.1B"} {
		_, err := ParseSize(in)
		require.Error(t, err, in)
	}
}

func TestSize(t *testing.T) {
	for n, want := range map[float64]string{
		0: "0 bytes", 999: "999 bytes", 1000: "1 KB", 1234: "1.23 KB", 12.34e6: "12.3 MB", 99.96e6: "100 MB", 999.4e6: "999 MB",
		999.6e6: "999.6 MB", 999.96e6: "1000 MB", 1e9: "1 GB", 9999.4e9: "9999 GB", 9999.6e9: "9999.6 GB", 12345e9: "12345 GB",
	} {
		require.Equal(t, want, size(n))
	}
}

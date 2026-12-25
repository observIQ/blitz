package capacity

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestProbe(t *testing.T) {
	var p Probe
	v := Volume{Events: 1, Bytes: 10, WireBytes: 10}
	calls := 0
	write := func() error { calls++; return nil }
	var settled []error
	settle := func(err error) { settled = append(settled, err) }
	require.NoError(t, p.Write(v, settle, write))
	require.Equal(t, 1, calls)
	require.ErrorIs(t, p.Write(v, settle, func() error { return io.EOF }), io.EOF)
	require.Equal(t, []error{nil, io.EOF}, settled)
	p.Unreachable(io.EOF)

	clock := clockwork.NewFakeClock()
	m := NewMeter(25, clock)
	p.Measure(m)
	require.NoError(t, p.Write(v, settle, func() error { clock.Advance(20 * time.Microsecond); return write() }))
	require.Zero(t, m.Totals().Held, "it only filled a buffer")
	require.NoError(t, p.Write(v, settle, func() error { clock.Advance(3 * time.Millisecond); return write() }))
	require.Equal(t, Totals{
		Sent: Volume{2, 20, 20}, Accepted: Volume{2, 20, 20}, Confirmed: Volume{2, 20, 20}, Requests: 2,
		Busy: 3*time.Millisecond + 20*time.Microsecond, Held: 3 * time.Millisecond,
	}, m.Totals())
	require.NoError(t, p.Write(v, settle, write), "the data limit")
	require.Equal(t, 3, calls, "nothing is written after the end")
	require.Equal(t, []error{nil, io.EOF, nil, nil, ErrEnded}, settled)

	for want, err := range map[StopReason]error{StopError: io.EOF, StopOverload: os.ErrDeadlineExceeded} {
		m := NewMeter(100, clock)
		p.Measure(m)
		require.ErrorIs(t, p.Write(v, settle, func() error { return err }), err)
		reason, detail := m.Stopped()
		require.Equal(t, want, reason)
		require.Equal(t, err.Error(), detail)
		require.Zero(t, m.Totals().Accepted)
		require.Equal(t, err, settled[len(settled)-1])
	}
	m = NewMeter(100, clock)
	p.Measure(m)
	p.Unreachable(errors.New("no route"))
	reason, detail := m.Stopped()
	require.Equal(t, StopError, reason)
	require.Equal(t, "no route", detail)
}

// single is a target behind an output with one sender, on a fake clock.
type single struct {
	traits  Traits
	limit   float64                 // records per second that the target takes, 0 for all
	latency time.Duration           // of each request
	work    time.Duration           // what Blitz itself needs between two requests
	buffer  time.Duration           // how long the target can go on with what it holds
	most    float64                 // what the generator can make in a second
	batch   int64                   // records in a request
	refuse  bool                    // over the limit, instead of waiting
	stall   int64                   // the records after which nothing goes on
	unpaced float64                 // the rate from which on the generator is not paced
	change  func(*Options)          //
	scrape  func(copies int) *Fetch // what a scraper reads every second
}

func (s *single) measure(t *testing.T) Report {
	t.Helper()
	clock := clockwork.NewFakeClock()
	start := clock.Now()
	m := NewMeter(1<<50, clock)
	rate, copies := make(chan float64, 1), make(chan int, 1)
	o := Options{
		Clock: clock, Logger: zap.NewNop(), Meter: m, Output: s.traits, MaxWorkers: 64, Step: 10 * time.Second, MaxTime: 30 * time.Minute,
		SetWorkers: func(n int) error { copies <- n; return nil },
		SetRate: func(r float64) (bool, error) {
			paced := s.unpaced == 0 || r < s.unpaced
			if !paced {
				r = s.most
			}
			rate <- min(r, s.most)
			return paced, nil
		},
		Quiet: func() {},
		CPU:   func() (idle, total float64) { total = clock.Since(start).Seconds(); return total / 2, total },
	}
	if s.change != nil {
		s.change(&o)
	}
	done := make(chan Report, 1)
	go func() { done <- Run(t.Context(), o) }()

	v := Volume{Events: s.batch, Bytes: s.batch * 100, WireBytes: s.batch * 100}
	var now, made, waiting, open, load float64 // seconds, and records
	var due, turn, began, ready float64
	var size int
	for range int(2 * time.Hour / simTick) {
		for blocked := false; !blocked; {
			ctx, stop := context.WithTimeout(t.Context(), 10*time.Millisecond)
			blocked = clock.BlockUntilContext(ctx, 1) == nil
			stop()
			select {
			case r := <-done:
				return r
			default:
			}
		}
		select {
		case load = <-rate:
		case size = <-copies:
		default:
		}
		clock.Advance(simTick)
		now += simTick.Seconds()
		if s.scrape != nil {
			if int(now/simTick.Seconds()+0.5)%200 == 0 && size > 0 {
				if f := s.scrape(size); f == nil {
					m.Stop(StopOverload, "not read")
				} else {
					f.Load = size
					m.Fetched(*f)
				}
			}
			continue
		}
		// The generator does not go on while the queue is full.
		waiting = min(waiting+load*simTick.Seconds(), float64(20*s.batch))
		for {
			if open > 0 {
				if now < due || s.stall > 0 && int64(made) >= s.stall {
					break
				}
				// The probe says what a write had to wait.
				m.held(time.Duration((due - began) * 1e9))
				m.Accept(v)(nil)
				made += float64(s.batch)
				open, ready = 0, now+s.work.Seconds()
			}
			if waiting < float64(s.batch) || now < ready || !m.Begin(v) {
				break
			}
			waiting -= float64(s.batch)
			open, began = 1, now
			turn = max(turn, now-max(0.02, s.buffer.Seconds()))
			if s.limit > 0 {
				turn += float64(s.batch) / s.limit
			}
			if s.refuse && turn > now+0.1 {
				m.Fail(true, "busy")
				break
			}
			due = now + s.latency.Seconds()
			if !s.refuse {
				due = max(due, turn)
			}
		}
	}
	require.Fail(t, "the measurement never ended")
	return Report{}
}

// The capacity can come from a step just below the limit, where requests are still quick.
// These are the last steps of a run against a target that takes 4000 a second.
func TestSlowerLooksAboveTheLimit(t *testing.T) {
	require.True(t, slower([]Step{
		{EventsPerSecond: 3800, RequestSeconds: 0.0063}, {EventsPerSecond: 3989, RequestSeconds: 0.0062},
		{EventsPerSecond: 3948, RequestSeconds: 0.0107}, {EventsPerSecond: 3996, RequestSeconds: 0.0249}, {EventsPerSecond: 4009, RequestSeconds: 0.0249},
	}))
	require.False(t, slower([]Step{
		{EventsPerSecond: 800, RequestSeconds: 0.020}, {EventsPerSecond: 990, RequestSeconds: 0.021}, {EventsPerSecond: 1000, RequestSeconds: 0.020},
	}))
}

func TestRunByRate(t *testing.T) {
	confirmed := Traits{Load: ByRate, Proof: ProofConfirmed, OneSender: true}
	t.Run("slows down", func(t *testing.T) {
		r := (&single{traits: confirmed, limit: 3000, latency: 10 * time.Millisecond, most: 1e6, batch: 100}).measure(t)
		require.Equal(t, StopPlateau, r.StopReason, "%+v", r)
		require.InEpsilon(t, 3000, r.Capacity.EventsPerSecond, 0.10)
		require.False(t, r.LowerBound, "%+v", r)
		require.Zero(t, r.LastWorkers)
		require.Zero(t, r.Recommendation.Workers, "there are none to set")
		require.InEpsilon(t, 2100, r.Recommendation.EventsPerSecond, 0.10)
	})
	t.Run("refuses", func(t *testing.T) {
		r := (&single{traits: confirmed, limit: 6000, latency: 10 * time.Millisecond, most: 1e6, batch: 100, refuse: true}).measure(t)
		require.Equal(t, StopOverload, r.StopReason, "%+v", r)
		require.InEpsilon(t, 6000, r.Capacity.EventsPerSecond, 0.10)
		require.False(t, r.LowerBound, "%+v", r)
	})
	t.Run("refuses once the generator is not paced", func(t *testing.T) {
		r := (&single{traits: confirmed, limit: 6000, latency: 10 * time.Millisecond, most: 1e6, batch: 100, refuse: true, unpaced: 3000}).measure(t)
		require.Equal(t, StopOverload, r.StopReason, "%+v", r)
		require.Less(t, r.Capacity.EventsPerSecond, 3000.0)
		require.True(t, r.LowerBound, "nobody knows which rate was refused: %+v", r)
	})
	t.Run("the user stops it at a low rate", func(t *testing.T) {
		s := &single{traits: confirmed, latency: time.Millisecond, most: 1e6, batch: 1, change: func(o *Options) { o.MaxTime = 25 * time.Second }}
		r := s.measure(t)
		require.Equal(t, StopTime, r.StopReason, "%+v", r)
		require.True(t, r.LowerBound)
		require.False(t, r.BlitzLimited, "it was not asked for more: %+v", r)
	})
	t.Run("one sender is the limit", func(t *testing.T) {
		r := (&single{traits: confirmed, latency: 50 * time.Millisecond, most: 1e6, batch: 100}).measure(t)
		require.Equal(t, StopPlateau, r.StopReason, "%+v", r)
		require.True(t, r.SenderLimited)
		require.True(t, r.LowerBound)
		require.False(t, r.BlitzLimited)
	})
	t.Run("the generator is the limit", func(t *testing.T) {
		r := (&single{traits: confirmed, latency: 5 * time.Millisecond, most: 2000, batch: 100, unpaced: 1500}).measure(t)
		require.Equal(t, StopPlateau, r.StopReason, "%+v", r)
		require.True(t, r.BlitzLimited, "%+v", r)
		require.True(t, r.LowerBound)
		require.False(t, r.SenderLimited)
	})
	t.Run("only sent", func(t *testing.T) {
		r := (&single{traits: Traits{Load: ByRate, Proof: ProofSent}, latency: 5 * time.Millisecond, most: 2000, batch: 10}).measure(t)
		require.Equal(t, StopPlateau, r.StopReason, "%+v", r)
		require.InEpsilon(t, 2000, r.Capacity.EventsPerSecond, 0.10)
		require.Nil(t, r.Recommendation, "nobody confirmed anything")
		require.False(t, r.BlitzLimited)
		require.False(t, r.LowerBound)
	})
	t.Run("a write never ends", func(t *testing.T) {
		r := (&single{traits: Traits{Load: ByRate, Proof: ProofWritten}, limit: 3000, most: 1e6, batch: 100, stall: 20000}).measure(t)
		require.Equal(t, StopOverload, r.StopReason, "%+v", r)
		require.Contains(t, r.StopDetail, "nothing could be written for 30s")
	})
	t.Run("the rate cannot change", func(t *testing.T) {
		s := &single{traits: confirmed, most: 1, batch: 1, change: func(o *Options) {
			o.SetRate = func(float64) (bool, error) { return true, errors.New("it has stopped") }
		}}
		r := s.measure(t)
		require.Equal(t, StopError, r.StopReason)
		require.Contains(t, r.StopDetail, "it has stopped")
	})
}

func TestWrittenCountsOnlyWaiting(t *testing.T) {
	written := Traits{Load: ByRate, Proof: ProofWritten}
	r := (&single{traits: written, limit: 3000, most: 1e6, batch: 100}).measure(t)
	require.InEpsilon(t, 3000, r.Capacity.EventsPerSecond, 0.10)
	require.False(t, r.LowerBound, "%+v", r)
	require.True(t, r.Recommendation.Estimate)
	require.Zero(t, r.Recommendation.Workers)

	// It takes everything at once, so only the generator is measured.
	r = (&single{traits: written, most: 5000, batch: 10}).measure(t)
	require.True(t, r.BlitzLimited, "%+v", r)
	require.True(t, r.LowerBound)
}

// TestWrittenNamesTheTargetNextToASlowBlitz has a target that holds Blitz back, although
// Blitz also needs a good part of the time for its own work, such as on a busy machine. A
// full buffer shows in writes that wait longer than at a low load.
func TestWrittenNamesTheTargetNextToASlowBlitz(t *testing.T) {
	written := Traits{Load: ByRate, Proof: ProofWritten}
	for name, c := range map[string]struct {
		s     single
		rate  float64
		blitz bool
	}{
		// A write of 100 has its turn every 100 ms.
		"a full buffer, little work":    {single{limit: 1000, buffer: time.Second, work: 10 * time.Millisecond}, 1000, false},
		"a full buffer, more work":      {single{limit: 1000, buffer: time.Second, work: 25 * time.Millisecond}, 1000, false},
		"a full buffer, much work":      {single{limit: 1000, buffer: time.Second, work: 40 * time.Millisecond}, 1000, false},
		"the buffer is hardly full":     {single{limit: 1000, buffer: time.Second, work: 80 * time.Millisecond}, 1000, true},
		"every write takes its time":    {single{latency: 60 * time.Millisecond, work: 40 * time.Millisecond}, 1000, true},
		"every write is quick":          {single{work: 100 * time.Millisecond}, 1000, true},
		"only the writes take any time": {single{latency: 100 * time.Millisecond}, 1000, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c.s.traits, c.s.most, c.s.batch = written, 1e6, 100
			r := c.s.measure(t)
			require.Equal(t, StopPlateau, r.StopReason, "%+v", r)
			require.InEpsilon(t, c.rate, r.Capacity.EventsPerSecond, 0.10, "%+v", r)
			require.Equal(t, c.blitz, r.BlitzLimited, "%+v", r)
			require.Equal(t, c.blitz, r.LowerBound, "%+v", r)
		})
	}
}

// limit is what held the last step back.
type limit string

const (
	byTarget limit = "target"
	byBlitz  limit = "blitz"
	bySender limit = "sender"
)

// pace is how a load by rate came about.
type pace string

const (
	kept    pace = "kept"    // Blitz sent what the step asked for
	behind  pace = "behind"  // and here less
	unpaced pace = "unpaced" // as fast as it could
)

// gap is how much more load than the last completed step the one after it had.
type gap string

const (
	small    gap = "small"
	large    gap = "large"
	anything gap = "unknown" // because it was not paced
)

// TestWhatAReportClaims goes through every way in which a measurement can end. Each has
// exactly one row, and the report claims no more than was measured.
func TestWhatAReportClaims(t *testing.T) {
	type (
		loads  = []LoadKind
		proofs = []Proof
		stops  = []StopReason
		limits = []limit
		paces  = []pace
		gaps   = []gap
	)
	users := stops{StopError, StopData, StopTime, StopWorkers, StopSignal}
	rows := []struct {
		name string
		// What a row leaves out makes no difference to it.
		loads  loads
		proofs proofs
		stops  stops
		limits limits
		paces  paces
		gaps   gaps

		exact, blitz, sender, advice bool
		says, not                    string
	}{
		{name: "the speed of Blitz", proofs: proofs{ProofSent, ProofGenerated}, stops: stops{StopPlateau}, exact: true, not: "lower bound"},
		{name: "a speed that still rose", proofs: proofs{ProofSent, ProofGenerated}, stops: append(stops{StopOverload}, users...), says: "the rate had not stopped rising"},

		{name: "indexing", proofs: proofs{ProofConfirmed}, stops: stops{StopBehind}, exact: true, advice: true, not: "lower bound"},
		{name: "a plateau of the target", proofs: proofs{ProofConfirmed, ProofWritten}, stops: stops{StopPlateau}, limits: limits{byTarget}, exact: true, advice: true, not: "lower bound"},
		{name: "a plateau of the sender", stops: stops{StopPlateau}, limits: limits{bySender}, sender: true, advice: true, says: "sending one at a time was the limit"},
		{name: "confirmed, a plateau of Blitz", proofs: proofs{ProofConfirmed}, stops: stops{StopPlateau}, limits: limits{byBlitz}, blitz: true, advice: true, says: "Blitz itself was the limit"},
		{name: "written, a plateau of Blitz", proofs: proofs{ProofWritten}, stops: stops{StopPlateau}, limits: limits{byBlitz}, blitz: true, says: "Blitz itself was the limit"},

		{name: "confirmed, refused a little more", proofs: proofs{ProofConfirmed}, stops: stops{StopOverload}, gaps: gaps{small}, exact: true, advice: true, not: "The limit is"},
		{name: "confirmed, refused far more", proofs: proofs{ProofConfirmed}, stops: stops{StopOverload}, gaps: gaps{large}, advice: true, says: "The limit is"},
		{name: "confirmed, refused an unknown rate", proofs: proofs{ProofConfirmed}, stops: stops{StopOverload}, gaps: gaps{anything}, advice: true, says: "as fast as Blitz can go"},
		{name: "written, refused a little more", proofs: proofs{ProofWritten}, stops: stops{StopOverload}, limits: limits{byTarget}, gaps: gaps{small}, exact: true, advice: true, not: "The limit is"},
		{name: "written, refused far more", proofs: proofs{ProofWritten}, stops: stops{StopOverload}, limits: limits{byTarget}, gaps: gaps{large}, advice: true, says: "The limit is"},
		{name: "written, refused an unknown rate", proofs: proofs{ProofWritten}, stops: stops{StopOverload}, limits: limits{byTarget}, gaps: gaps{anything}, advice: true, says: "as fast as Blitz can go"},
		{name: "a stall after Blitz filled a buffer", loads: loads{ByWorkers, ByRate}, proofs: proofs{ProofWritten}, stops: stops{StopOverload}, limits: limits{byBlitz}, paces: paces{behind, unpaced}, blitz: true, says: "had not held Blitz back", not: "may take more"},
		{name: "a stall after a low rate", loads: loads{ByRate}, proofs: proofs{ProofWritten}, stops: stops{StopOverload}, limits: limits{byBlitz}, paces: paces{kept}, says: "had not held Blitz back", not: "may take more"},
		{name: "a scrape that Blitz made slow", loads: loads{ByScrape}, stops: stops{StopOverload}, limits: limits{byBlitz}, blitz: true, says: "Blitz itself was the limit"},

		{name: "ended early", proofs: proofs{ProofConfirmed, ProofWritten}, stops: users, limits: limits{byTarget}, advice: true, says: "had not stopped rising"},
		{name: "confirmed, ended early, a slow Blitz", loads: loads{ByWorkers, ByRate}, proofs: proofs{ProofConfirmed}, stops: users, limits: limits{byBlitz}, paces: paces{behind, unpaced}, blitz: true, advice: true, says: "Blitz itself was the limit"},
		{name: "confirmed, ended at a low rate", loads: loads{ByRate}, proofs: proofs{ProofConfirmed}, stops: users, limits: limits{byBlitz}, paces: paces{kept}, advice: true, says: "had not stopped rising", not: "Blitz itself"},
		{name: "written, ended early, a slow Blitz", loads: loads{ByWorkers, ByRate}, proofs: proofs{ProofWritten}, stops: users, limits: limits{byBlitz}, paces: paces{behind, unpaced}, blitz: true, says: "Blitz itself was the limit"},
		{name: "written, ended at a low rate", loads: loads{ByRate}, proofs: proofs{ProofWritten}, stops: users, limits: limits{byBlitz}, paces: paces{kept}, says: "The target did not hold Blitz back, so there is no recommendation", not: "Blitz itself"},
		{name: "a scrape, ended early", loads: loads{ByScrape}, stops: users, limits: limits{byBlitz}, says: "so there is no recommendation", not: "Blitz itself was"},
	}
	possible := func(load LoadKind, proof Proof, stop StopReason, by limit, p pace, g gap) bool {
		switch {
		case load == ByScrape && (proof != ProofWritten || stop == StopPlateau),
			stop == StopBehind && proof != ProofConfirmed,                                        // nothing else is acknowledged
			stop == StopWorkers && load != ByWorkers,                                             //
			by == bySender && (load != ByRate || proof != ProofConfirmed || stop != StopPlateau), // it only counts there
			by == byBlitz && !proof.hasTarget(),                                                  // it is always Blitz
			load != ByRate && p != behind,                                                        // there is no rate to keep
			stop == StopPlateau && p == kept,                                                     // the rate would have risen
			stop != StopOverload && g != small,                                                   // nothing was refused
			(p == unpaced || g == anything) && load != ByRate, p == unpaced && stop == StopOverload && g != anything:
			return false
		}
		return true
	}
	used := map[string]int{}
	check := func(load LoadKind, proof Proof, stop StopReason, by limit, p pace, g gap) {
		o := &Options{Output: Traits{Load: load, Proof: proof, OneSender: by == bySender}, MaxWorkers: 64}
		r := Report{Traits: o.Output, Proof: proof, Records: "lines", StopReason: stop}
		for i, rate := range []float64{100, 700, 1000, 1010, 1020, 1015} {
			step := Step{Workers: i + 10, EventsPerSecond: rate, AcceptedPerSecond: rate, BytesPerSecond: rate, RequestSeconds: 0.1, Request: Volume{100, 100, 100},
				Waiting: 0.9, Stable: true, BlitzLimited: by == byBlitz, load: float64(i + 10), paced: p != unpaced}
			if load == ByRate {
				step.load = rate
				if p == behind {
					step.load = 2 * rate
				}
			}
			if by == byTarget && i > 2 {
				step.RequestSeconds = 1
			}
			r.Steps = append(r.Steps, step)
		}
		last := r.Steps[len(r.Steps)-1]
		r.last = map[gap]float64{small: 1.05, large: 1.5, anything: math.Inf(1)}[g] * last.load
		r.LastWorkers = int(last.load) + 1
		o.conclude(&r)

		combination := fmt.Sprintf("load %d, %s, %s, limit %s, pace %s, gap %s", load, proof, stop, by, p, g)
		found := 0
		for _, row := range rows {
			if !within(row.loads, load) || !within(row.proofs, proof) || !within(row.stops, stop) || !within(row.limits, by) || !within(row.paces, p) || !within(row.gaps, g) {
				continue
			}
			found++
			used[row.name]++
			var b strings.Builder
			r.text(&b)
			what := row.name + ": " + combination + "\n" + b.String()
			assert.Equal(t, row.exact, !r.LowerBound, "exact, %s", what)
			assert.Equal(t, row.exact, !strings.Contains(b.String(), "at least "), "at least, %s", what)
			assert.Equal(t, row.blitz, r.BlitzLimited, "limited by Blitz, %s", what)
			assert.Equal(t, row.sender, r.SenderLimited, "limited by the sender, %s", what)
			assert.Equal(t, row.advice, r.Recommendation != nil, "recommendation, %s", what)
			assert.Contains(t, b.String(), row.says, what)
			if row.not != "" {
				assert.NotContains(t, b.String(), row.not, what)
			}
		}
		assert.Equal(t, 1, found, "rows for %s", combination)
	}
	for _, load := range (loads{ByWorkers, ByRate, ByScrape}) {
		for _, proof := range (proofs{ProofConfirmed, ProofWritten, ProofSent, ProofGenerated}) {
			for _, stop := range append(stops{StopPlateau, StopBehind, StopOverload}, users...) {
				for _, by := range (limits{byTarget, byBlitz, bySender}) {
					for _, p := range (paces{kept, behind, unpaced}) {
						for _, g := range (gaps{small, large, anything}) {
							if possible(load, proof, stop, by, p, g) {
								check(load, proof, stop, by, p, g)
							}
						}
					}
				}
			}
		}
	}
	require.Len(t, used, len(rows), "a row without a combination")
}

// within reports whether list has v, or is nil and so has everything.
func within[T comparable](list []T, v T) bool { return list == nil || slices.Contains(list, v) }

// TestWrittenLeavesOutFullBuffers has a disk whose cache takes the first steps at the speed
// of Blitz. The capacity is what the disk takes after that.
func TestWrittenLeavesOutFullBuffers(t *testing.T) {
	r := Report{Proof: ProofWritten, StopReason: StopPlateau, Steps: []Step{
		{EventsPerSecond: 500, BlitzLimited: true}, {EventsPerSecond: 5000, BlitzLimited: true}, {EventsPerSecond: 4000, BlitzLimited: true},
		{EventsPerSecond: 1010}, {EventsPerSecond: 990}, {EventsPerSecond: 1000},
	}}
	o := &Options{Output: Traits{Load: ByRate, Proof: ProofWritten}}
	o.conclude(&r)
	require.Equal(t, 1000.0, r.Capacity.EventsPerSecond)
	require.InDelta(t, 700, r.Recommendation.EventsPerSecond, 0.01)
	require.False(t, r.LowerBound)

	// A target that confirmed them did take the faster ones.
	r.Proof, o.Output.Proof = ProofConfirmed, ProofConfirmed
	o.conclude(&r)
	require.Equal(t, 5000.0, r.Capacity.EventsPerSecond)
}

func TestRunByScrape(t *testing.T) {
	traits := Traits{Load: ByScrape, Proof: ProofWritten, Records: "series"}
	const timeout = 10 * time.Second
	read := func(perSecond float64, making float64) func(int) *Fetch {
		return func(copies int) *Fetch {
			n := int64(copies) * 200
			took := time.Duration(float64(n) / perSecond * float64(time.Second))
			if took > timeout {
				return nil
			}
			return &Fetch{Size: Volume{n, n * 100, n * 10}, Took: took, Making: time.Duration(making * float64(took)), Timeout: timeout}
		}
	}
	r := (&single{traits: traits, scrape: read(20000, 0.05)}).measure(t)
	require.Equal(t, StopOverload, r.StopReason, "%+v", r)
	require.InEpsilon(t, 200000, r.Capacity.Request.Events, 0.10)
	require.False(t, r.LowerBound, "%+v", r)
	require.False(t, r.BlitzLimited)
	require.InEpsilon(t, 0.7*float64(r.Capacity.Request.Events), r.Recommendation.RequestEvents, 0.01)
	require.Equal(t, 10.0, r.TimeoutSeconds)
	require.False(t, r.TimeoutAssumed)

	r = (&single{traits: traits, scrape: read(20000, 0.5)}).measure(t)
	require.True(t, r.BlitzLimited, "%+v", r)
	require.True(t, r.LowerBound)

	s := &single{traits: traits, scrape: read(20000, 0), change: func(o *Options) { o.MaxTime = 3 * time.Second }}
	r = s.measure(t)
	require.Equal(t, StopTime, r.StopReason)
	require.True(t, r.LowerBound)

	s = &single{traits: traits, batch: 1}
	r = s.measure(t)
	require.Equal(t, StopError, r.StopReason)
	require.Contains(t, r.StopDetail, "nobody has scraped Blitz for 2m0s")
	require.Nil(t, r.Capacity)

	s = &single{traits: traits, batch: 1, change: func(o *Options) {
		o.SetWorkers = func(int) error { return errors.New("it has stopped") }
	}}
	require.Equal(t, StopError, s.measure(t).StopReason)
}

func TestGrowth(t *testing.T) {
	require.InDelta(t, 10, growth(0), 1e-9)
	require.InDelta(t, 1.5, growth(0.1), 1e-9)
	require.InDelta(t, 1.05, growth(1), 1e-9)
	require.InDelta(t, 1.05, growth(3), 1e-9)
}

// TestReadingTellsWhoWaits pins whose limit a step has shown, for each kind of proof.
func TestReadingTellsWhoWaits(t *testing.T) {
	start := time.Now()
	reading := func(p Proof, busy, held time.Duration) Step {
		var window []sample
		for i := range int64(11) {
			done := Volume{i * 10, i * 100, i * 100}
			window = append(window, sample{at: start.Add(time.Duration(i) * time.Second), Totals: Totals{
				Accepted: done, Confirmed: done, Requests: i, Busy: time.Duration(i) * busy, Held: time.Duration(i) * held,
			}})
		}
		return (&Options{Output: Traits{Proof: p}}).reading(window, 1, nil)
	}
	for name, c := range map[string]struct {
		proof      Proof
		busy, held time.Duration
		waiting    float64
		blitz      bool
	}{
		"answers":        {ProofConfirmed, 900 * time.Millisecond, 0, 0.9, false},
		"quick answers":  {ProofConfirmed, 100 * time.Millisecond, 0, 0.1, true},
		"a full buffer":  {ProofWritten, 900 * time.Millisecond, 850 * time.Millisecond, 0.85, false},
		"many writes":    {ProofWritten, 900 * time.Millisecond, 0, 0, true},
		"sent":           {ProofSent, 100 * time.Millisecond, 0, 0, false},
		"only generated": {ProofGenerated, 100 * time.Millisecond, 0, 0, false},
	} {
		step := reading(c.proof, c.busy, c.held)
		require.InDelta(t, c.waiting, step.Waiting, 0.001, name)
		require.InDelta(t, c.waiting, step.used, 0.001, name)
		require.Equal(t, c.blitz, step.BlitzLimited, name)
		require.InDelta(t, 10, step.EventsPerSecond, 0.001, name)
	}
}

// TestFullBuffer pins when a wait of less than 80% still names the target.
func TestFullBuffer(t *testing.T) {
	before := []Step{{RequestSeconds: 0.2}, {RequestSeconds: 0.1}, {RequestSeconds: 0.3}}
	written := Traits{Load: ByRate, Proof: ProofWritten}
	for name, c := range map[string]struct {
		traits        Traits
		waiting, took float64
		before        []Step
		full          bool
	}{
		"held":             {written, 0.5, 0.2, before, true},
		"hardly held":      {written, 0.49, 0.2, before, false},
		"as quick as ever": {written, 0.7, 0.19, before, false},
		"the first step":   {written, 0.7, 0.2, nil, false},
		"answers":          {Traits{Load: ByRate, Proof: ProofConfirmed}, 0.7, 0.2, before, false},
		"many workers":     {Traits{Load: ByWorkers, Proof: ProofWritten}, 0.7, 0.2, before, false},
	} {
		o := &Options{Output: c.traits}
		require.Equal(t, c.full, o.full(Step{Waiting: c.waiting, RequestSeconds: c.took}, c.before), name)
	}
}

// TestFetchLeavesOutTheLastStep pins that a scrape from before a change does not count.
func TestFetchLeavesOutTheLastStep(t *testing.T) {
	clock := clockwork.NewFakeClock()
	o := Options{Clock: clock, Meter: NewMeter(1, clock), Step: time.Second, MaxTime: time.Hour}
	for _, load := range []int{4, 5} {
		o.Meter.Fetched(Fetch{Load: load, Size: Volume{int64(load), 1, 1}, Took: time.Second, Timeout: 10 * time.Second, Assumed: true})
	}
	r := Report{last: 5}
	step, ok := o.fetch(t.Context(), clock.Now(), clock.Now(), &r)
	require.True(t, ok)
	require.EqualValues(t, 5, step.Request.Events)
	require.True(t, r.TimeoutAssumed)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, ok = o.fetch(ctx, clock.Now(), clock.Now(), &r)
	require.False(t, ok)
	reason, _ := o.Meter.Stopped()
	require.Equal(t, StopSignal, reason)
}

func TestFetchedNeverBlocks(_ *testing.T) {
	m := NewMeter(1, clockwork.NewFakeClock())
	for range 100 {
		m.Fetched(Fetch{})
	}
}

// TestReportSaysWhatWasProved pins the plain words for each kind of proof.
func TestReportSaysWhatWasProved(t *testing.T) {
	text := func(r Report) string {
		var b strings.Builder
		r.text(&b)
		return strings.Join(strings.Fields(b.String()), " ")
	}
	s := steps(1000, 2000, 2000, 2000, 2000)
	rate := &Recommendation{EventsPerSecond: 1400, Estimate: true}
	base := Report{Records: "lines", Meaning: "lines of the test", StopReason: StopPlateau, Capacity: &s[1], Steps: s, Sent: Volume{Events: 777}, Confirmed: Volume{Events: 770}}

	r := base
	r.Traits, r.Proof, r.Recommendation = Traits{Title: "T", Load: ByRate}, ProofConfirmed, rate
	out := text(r)
	require.Contains(t, out, "Capacity: 2000 lines/s")
	require.Contains(t, out, "with requests of 100 lines, one at a time")
	require.Contains(t, out, "Confirmed: yes")
	require.Contains(t, out, "at most 1400 lines/s")
	require.NotContains(t, out, "check at the target")
	require.NotContains(t, out, "worker")

	r.Proof = ProofWritten
	out = text(r)
	require.Contains(t, out, "Capacity: 2000 lines/s")
	require.Contains(t, out, "Confirmed: no, only written")
	require.Contains(t, out, "check at the target")
	require.Contains(t, out, "7 of the lines were not written")
	r.BlitzLimited, r.LowerBound = true, true
	require.Contains(t, text(r), "this is how fast Blitz fills buffers, not what the target takes")
	r.BlitzLimited, r.StopReason = false, StopOverload
	require.Contains(t, text(r), "somewhere above that")
	r.StopReason, r.Traits.Load, r.LowerBound = StopPlateau, ByWorkers, false
	require.Contains(t, text(r), "Capacity: 2000 lines/s, 0 bytes/s with 2 workers Counted")

	r = base
	r.Traits, r.Proof = Traits{Title: "T", Load: ByRate}, ProofSent
	out = text(r)
	require.Contains(t, out, "Speed of Blitz: 2000 lines/s")
	require.Contains(t, out, "Confirmed: no, only sent. Lost packets are not visible to Blitz")
	require.Contains(t, out, "Compare with what the target has counted: Blitz sent 777 lines")
	require.NotContains(t, out, "Recommended")
	require.NotContains(t, out, "Capacity:")
	require.NotContains(t, out, "waiting")
	r.LowerBound = true
	require.Contains(t, text(r), "the rate had not stopped rising")
	r.Proof = ProofGenerated
	require.Contains(t, text(r), "Confirmed: no, nothing was sent")

	r = base
	r.Traits, r.Proof, r.TimeoutSeconds, r.TimeoutAssumed = Traits{Title: "T", Load: ByScrape}, ProofWritten, 10, true
	r.Recommendation = &Recommendation{RequestEvents: 70}
	out = text(r)
	require.Contains(t, out, "Capacity: 100 lines in one scrape, 20 KB in 0.0 s, with a scrape timeout of 10 s, which is assumed")
	require.Contains(t, out, "at most 70 lines in one scrape")
	require.Contains(t, out, "scrape time")
	r.TimeoutAssumed = false
	require.NotContains(t, text(r), "assumed")
}

// TestReportSaysHowMuchWritesWaited pins that a report does not deny a wait that its own
// table shows.
func TestReportSaysHowMuchWritesWaited(t *testing.T) {
	const filled = "how fast Blitz fills buffers"
	for waiting, want := range map[float64]bool{0.05: true, 0.75: false} {
		step := Step{EventsPerSecond: 10, Waiting: waiting}
		var b strings.Builder
		require.NoError(t, Report{Proof: ProofWritten, BlitzLimited: true, LowerBound: true, Capacity: &step, Steps: []Step{step}}.WriteText(&b))
		require.Contains(t, b.String(), "Blitz itself was the limit")
		require.Equal(t, want, strings.Contains(b.String(), filled), b.String())
	}
}

package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/control"
	"go.uber.org/zap"
)

// finiteCount is one count that a run has to deliver.
type finiteCount struct {
	// entry names the generators: entry whose count it is. It is empty for the count
	// of the run, and for that of the only generator.
	entry   string
	tracker *count.Tracker
	sources *count.Sources
	drawn   bool // something takes permits from it
}

func newFiniteCount(entry string, n int) *finiteCount {
	return &finiteCount{entry: entry, tracker: count.NewTracker(int64(n)), sources: &count.Sources{}}
}

// finiteCounts are the counts of one run: either the run-level generator.count
// alone, or one for each generator that has a count. They are set up before the run
// starts. From then on they are safe for concurrent use.
type finiteCounts struct {
	run *finiteCount // the run-level one, or nil
	all []*finiteCount

	// mu makes a reset of all counts one step for those who look at them. It is
	// taken before the locks of the trackers.
	mu sync.Mutex
}

// limitRun makes n the count of the whole run.
func (c *finiteCounts) limitRun(n int) {
	c.run = newFiniteCount("", n)
	c.all = []*finiteCount{c.run}
}

// forEntry returns the count for a generator whose own is n, or nil for none. The
// count of the run takes precedence.
func (c *finiteCounts) forEntry(entry string, n int) *finiteCount {
	if c.run != nil {
		return c.run
	}
	if n <= 0 {
		return nil
	}
	own := newFiniteCount(entry, n)
	c.all = append(c.all, own)
	return own
}

// dropUnused leaves out the counts that nothing draws from, since they would keep the
// run from ending. If there are no others, they stay, and the run goes on until it is
// stopped.
func (c *finiteCounts) dropUnused(logger *zap.Logger) {
	if len(c.all) == 0 {
		return
	}
	if !slices.ContainsFunc(c.all, func(f *finiteCount) bool { return f.drawn }) {
		logger.Warn("nothing in this configuration counts towards generator.count, so blitz runs until it is stopped")
		return
	}
	c.all = slices.DeleteFunc(c.all, func(f *finiteCount) bool {
		if !f.drawn {
			logger.Warn("the generator of this entry makes nothing, so its count is ignored", zap.String("entry", f.entry))
		}
		return !f.drawn
	})
}

// delivered returns the number of records of all counts in this cycle.
func (c *finiteCounts) delivered() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	var n int64
	for _, f := range c.all {
		n += f.tracker.Emitted()
	}
	return n
}

// reset starts every count over.
func (c *finiteCounts) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, f := range c.all {
		f.tracker.Reset()
	}
}

// status returns the state of every count.
func (c *finiteCounts) status() []control.CountStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	var all []control.CountStatus
	for _, f := range c.all {
		entry, _, _ := strings.Cut(f.entry, " ") // Without the type.
		all = append(all, control.CountStatus{Entry: entry, Count: f.tracker.Count(), Delivered: f.tracker.Emitted()})
	}
	return all
}

// countRound is the time between two resets, for one that waits for the counts.
type countRound struct {
	counts *finiteCounts
	over   <-chan struct{} // closed by the next reset
	waits  []countWait
}

type countWait struct {
	*finiteCount
	done    <-chan struct{}
	stuck   error           // why nothing makes records for it anymore, or nil
	drained <-chan struct{} // set with stuck, closed when no record is on its way
}

// round returns the present round. There has to be a count.
func (c *finiteCounts) round() *countRound {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := &countRound{counts: c, over: c.all[0].tracker.ResumeC()}
	for _, f := range c.all {
		r.waits = append(r.waits, countWait{finiteCount: f, done: f.tracker.Done()})
	}
	return r
}

// wait returns once each count is reached, or out of reach with no record on its way.
// It also returns when the round is over or ctx is cancelled.
func (r *countRound) wait(ctx context.Context, look <-chan time.Time) {
	for i := 0; i < len(r.waits); {
		select {
		case <-ctx.Done():
			return
		case <-r.over:
			return
		case <-look:
			r.findStuck()
		case <-r.waits[i].done:
			i++
		case <-r.waits[i].drained:
			i++
		}
	}
}

// findStuck looks for counts that nothing can reach anymore, and starts no further
// record for them.
func (r *countRound) findStuck() {
	r.counts.mu.Lock()
	defer r.counts.mu.Unlock()
	if isClosed(r.over) {
		return // Drain would be for the next round.
	}
	for i := range r.waits {
		w := &r.waits[i]
		if w.stuck != nil || isClosed(w.done) {
			continue
		}
		if w.stuck = w.sources.Stuck(); w.stuck != nil {
			w.drained = w.tracker.Drain()
		}
	}
}

// result returns an error that names the counts that were not reached, once wait has
// returned. It is not ok if the round is over, since the counts have started again.
func (r *countRound) result() (ok bool, missed error) {
	r.counts.mu.Lock()
	defer r.counts.mu.Unlock()
	if isClosed(r.over) {
		return false, nil
	}
	for _, w := range r.waits {
		if isClosed(w.done) { // also when the records on their way were enough
			continue
		}
		err := fmt.Errorf("%d of %d records delivered, %w", w.tracker.Emitted(), w.tracker.Count(), w.stuck)
		if w.entry != "" {
			err = fmt.Errorf("%s: %w", w.entry, err)
		}
		if missed != nil {
			err = fmt.Errorf("%w; %w", missed, err)
		}
		missed = err
	}
	return true, missed
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// waitForFinish blocks until the run should shut down: ctx is cancelled, or, in exit
// mode, every count is reached. In idle mode it keeps waiting through count-reached
// and restart cycles until ctx ends.
//
// When nothing can reach a count anymore, no further record is started for it, and
// the other counts go on. Unless the records on their way are enough, the wait then
// ends with an error. In idle mode the error is logged, and a reset starts over.
//
// waiting, if set, runs each time the wait has taken the channels of a round, so a
// test can land a reset strictly after that.
func waitForFinish(ctx context.Context, logger *zap.Logger, clock clockwork.Clock, counts *finiteCounts, onFinish string, waiting func()) error {
	if len(counts.all) == 0 {
		<-ctx.Done()
		return nil
	}
	look := clock.NewTicker(time.Second)
	defer look.Stop()
	for {
		round := counts.round()
		if waiting != nil {
			waiting()
		}
		round.wait(ctx, look.Chan())
		if ctx.Err() != nil {
			return nil
		}
		ok, missed := round.result()
		if !ok {
			continue
		}
		if onFinish != "idle" {
			if missed == nil {
				logger.Info("Generation count reached, exiting")
			}
			return missed
		}
		if missed != nil {
			logger.Error("Generation count can never be reached, idling", zap.Error(missed))
		} else {
			logger.Info("Generation count reached, idling (SIGUSR1 or blitz control restart starts it over)")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-round.over:
			logger.Info("Generation restarted")
		}
	}
}

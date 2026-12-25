package pacing

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/observiq/blitz/internal/condition"
)

// Load is how much a generator sends: how many workers it has, and the time between
// the records of each. Both can change while the generator runs. It is safe for
// concurrent use.
//
// A change never interrupts a worker in the middle of a record, so none is lost and
// no permit of a count stays out. A worker too many pauses instead of ending. When it
// is needed again, it goes on where it stopped, so a seeded one does not repeat its
// records and a session keeps its sequence numbers.
type Load struct {
	mu       sync.Mutex
	workers  int
	rate     time.Duration
	fixed    string        // why the number of workers cannot change, or empty
	changed  chan struct{} // closed by the next change
	launch   func(id int)  // nil until Start
	launched int           // workers with a goroutine; those from workers on pause
	report   func(workers int)
	stopped  bool
}

var errStopped = errors.New("the generator has stopped")

// NewLoad returns the load that a generator starts with.
func NewLoad(workers int, rate time.Duration) *Load {
	return &Load{workers: workers, rate: rate, changed: make(chan struct{})}
}

// FixWorkers makes the number of workers final. The reason completes the sentence
// "the number of workers cannot change, because".
func (l *Load) FixWorkers(reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fixed = reason
}

// Start launches the workers, with IDs from 0 on, and later those that a change adds.
// It calls report with their number, now and whenever that changes. Both functions
// must not use l themselves.
func (l *Load) Start(launch func(id int), report func(workers int)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.launch, l.report = launch, report
	l.spawn()
}

// spawn launches the workers that are missing. The caller holds l.mu.
func (l *Load) spawn() {
	for ; l.launched < l.workers; l.launched++ {
		l.launch(l.launched)
	}
	l.report(l.workers)
}

// Stop ends all changes, so that no worker starts anymore. It does not stop those that
// run.
func (l *Load) Stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = true
}

// Get returns the present load.
func (l *Load) Get() (workers int, rate time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.workers, l.rate
}

// Check returns why Set would refuse this load, or nil.
func (l *Load) Check(workers int, rate time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.check(workers, rate)
}

func (l *Load) check(workers int, rate time.Duration) error {
	switch {
	case l.stopped:
		return errStopped
	case rate <= 0:
		return fmt.Errorf("rate must be positive, got %v", rate)
	case workers < 1:
		return fmt.Errorf("workers must be 1 or greater, got %d", workers)
	case workers != l.workers && l.fixed != "":
		return fmt.Errorf("the number of workers cannot change, because %s", l.fixed)
	}
	return nil
}

// Set changes the load. A worker that waits for its next record starts that wait again
// at the new rate.
func (l *Load) Set(workers int, rate time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.check(workers, rate); err != nil {
		return err
	}
	if workers == l.workers && rate == l.rate {
		return nil
	}
	other := workers != l.workers
	l.workers, l.rate = workers, rate
	close(l.changed)
	l.changed = make(chan struct{})
	if other && l.launch != nil {
		l.spawn()
	}
	return nil
}

// follower is a worker's view of the load. The zero value is that of a load that never
// changes. It belongs to one goroutine.
type follower struct {
	load    *Load
	id      int
	workers int
	rate    time.Duration
	changed <-chan struct{}
}

func (l *Load) follow(id int) follower {
	f := follower{load: l, id: id}
	f.look()
	if id >= f.workers {
		// A change came before the worker did. It has to pause first.
		pause := make(chan struct{})
		close(pause)
		f.changed = pause
	}
	return f
}

func (f *follower) look() {
	f.load.mu.Lock()
	defer f.load.mu.Unlock()
	f.workers, f.rate, f.changed = f.load.workers, f.load.rate, f.load.changed
}

// Changed is closed when the load has changed. Call Adapt then.
func (f *follower) Changed() <-chan struct{} { return f.changed }

// Workers returns the number of workers as of the last Adapt.
func (f *follower) Workers() int { return f.workers }

// Rate returns the time between two records as of the last Adapt.
func (f *follower) Rate() time.Duration { return f.rate }

// adapt takes over the present load, and pauses while the worker is one too many. The
// worker's timer has to start again if restart is true. It is not ok once stop closes.
func (f *follower) adapt(stop <-chan struct{}) (restart, ok bool) {
	rate := f.rate
	for f.look(); f.id >= f.workers; f.look() {
		restart = true
		select {
		case <-stop:
			return false, false
		case <-f.changed:
		}
	}
	return restart || f.rate != rate, true
}

// Backoff is NewWriteBackoff for a worker that follows the load.
func (l *Load) Backoff(id int, hook *condition.Hook) *Backoff {
	f := l.follow(id)
	b := NewWriteBackoff(f.rate, hook)
	b.follower = f
	return b
}

// Adapt takes over a changed load, and sets the timer again if it has to. It blocks
// while the worker is one too many, and returns false once stop closes. The worker must
// not hold a permit.
func (b *Backoff) Adapt(stop <-chan struct{}, timer interface{ Reset(time.Duration) bool }) bool {
	restart, ok := b.adapt(stop)
	if restart {
		b.setRate(b.rate)
		timer.Reset(b.NextBackOff())
	}
	return ok
}

// Ticker is NewTicker for a worker that follows the load.
func (l *Load) Ticker(id int, sources ...condition.Source) *Ticker {
	f := l.follow(id)
	t := NewTicker(f.rate, sources...)
	t.follower = f
	return t
}

// Adapt is Backoff.Adapt for a ticker.
func (t *Ticker) Adapt(stop <-chan struct{}) bool {
	restart, ok := t.adapt(stop)
	if restart {
		t.restart()
	}
	return ok
}

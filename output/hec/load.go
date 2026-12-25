package hec

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/observiq/blitz/internal/capacity"
)

// load is what can change while the output runs. It is safe for concurrent use.
//
// Like that of a generator, a worker too many pauses instead of ending. It first sends
// the events it has, and goes on asking for the acknowledgment of those it sent, since
// only its own channel can.
type load struct {
	mu        sync.Mutex
	workers   int
	batchSize int
	changed   chan struct{} // closed by the next change
	stopping  chan struct{} // closed by Stop
	stopped   bool
	// meter is nil unless the output measures the capacity of HEC.
	meter atomic.Pointer[capacity.Meter]
}

func newLoad(workers, batchSize int) *load {
	return &load{workers: workers, batchSize: batchSize, changed: make(chan struct{}), stopping: make(chan struct{})}
}

// loadView is the load as a worker has last seen it.
type loadView struct {
	workers   int
	batchSize int
	changed   <-chan struct{}
}

func (l *load) view() loadView {
	l.mu.Lock()
	defer l.mu.Unlock()
	return loadView{workers: l.workers, batchSize: l.batchSize, changed: l.changed}
}

func (l *load) check(workers, batchSize int) error {
	switch {
	case l.stopped:
		return errors.New("the output has stopped")
	case workers < 1:
		return fmt.Errorf("workers must be 1 or greater, got %d", workers)
	case batchSize < 0:
		return fmt.Errorf("batchSize cannot be negative, got %d", batchSize)
	}
	return nil
}

// Load returns the present number of workers and events in a batch.
func (h *HEC) Load() (workers, batchSize int) {
	v := h.load.view()
	return v.workers, v.batchSize
}

// CheckLoad returns why SetLoad would refuse this load, or nil.
func (h *HEC) CheckLoad(workers, batchSize int) error {
	h.load.mu.Lock()
	defer h.load.mu.Unlock()
	return h.load.check(workers, batchSize)
}

// SetLoad changes the number of workers and the batch size while the output runs. No
// event is lost. A worker that has more events than the new batch size sends them as
// one last batch.
func (h *HEC) SetLoad(workers, batchSize int) error {
	h.load.mu.Lock()
	defer h.load.mu.Unlock()
	if err := h.load.check(workers, batchSize); err != nil {
		return err
	}
	var added []*worker
	for id := len(h.workers); id < workers; id++ {
		w, err := newWorker(id, h)
		if err != nil {
			return fmt.Errorf("create worker %d: %w", id, err) // Safety net: newWorker does not fail.
		}
		added = append(added, w)
	}
	h.workers = append(h.workers, added...)
	h.load.workers, h.load.batchSize = workers, batchSize
	close(h.load.changed)
	h.load.changed = make(chan struct{})
	for _, w := range added {
		go w.run()
	}
	h.metrics.recordActiveWorkers(context.Background(), int64(workers))
	return nil
}

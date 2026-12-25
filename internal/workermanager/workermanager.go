// Package workermanager provides a robust worker management system with graceful reconnection
// and exponential backoff for handling network operations that may fail.
package workermanager

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cenkalti/backoff/v4"
	"go.uber.org/zap"
)

// WorkerManager manages worker goroutines with graceful reconnection
type WorkerManager struct {
	logger        *zap.Logger
	ctx           context.Context
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	workerFunc    func(id int)
	workerCount   int // guarded by mu, as is stopped
	stopped       bool
	activeWorkers int
	mu            sync.RWMutex
}

// NewWorkerManager creates a new worker manager. It runs workerFunc again, after a delay,
// each time that it returns before Stop.
func NewWorkerManager(logger *zap.Logger, workerCount int, workerFunc func(id int)) *WorkerManager {
	ctx, cancel := context.WithCancel(context.Background())

	return &WorkerManager{
		logger:      logger,
		ctx:         ctx,
		cancel:      cancel,
		workerFunc:  workerFunc,
		workerCount: workerCount,
	}
}

// Start starts the worker manager and spawns initial workers
func (wm *WorkerManager) Start() {
	wm.mu.Lock()
	defer wm.mu.Unlock()
	wm.logger.Info("Starting worker manager", zap.Int("target_workers", wm.workerCount))

	for i := 0; i < wm.workerCount; i++ {
		wm.startWorker(i)
	}
}

// ErrStopped says that there can be no more workers.
var ErrStopped = errors.New("the output has stopped")

// Raise starts workers until there are n. It never stops one, because that could still
// have records of its own.
func (wm *WorkerManager) Raise(n int) error {
	wm.mu.Lock()
	defer wm.mu.Unlock()
	switch {
	case wm.stopped:
		return ErrStopped
	case n < wm.workerCount:
		return fmt.Errorf("there are %d workers, and they cannot become fewer", wm.workerCount)
	}
	for ; wm.workerCount < n; wm.workerCount++ {
		wm.startWorker(wm.workerCount)
	}
	return nil
}

// Stop stops the worker manager and waits for all workers to finish. It does not interrupt
// workerFunc, and a worker that has not run yet still runs once, since it may have to send
// what is queued. So workerFunc has to end by itself when the output stops, also when it
// only begins then.
func (wm *WorkerManager) Stop() {
	wm.logger.Info("Stopping worker manager")
	wm.mu.Lock()
	wm.stopped = true // Before Wait, so that no worker starts during it.
	wm.mu.Unlock()
	wm.cancel()
	wm.wg.Wait()
	wm.logger.Info("Worker manager stopped")
}

// startWorker starts a single worker with graceful reconnection. The caller holds mu.
func (wm *WorkerManager) startWorker(id int) {
	wm.activeWorkers++
	wm.wg.Add(1)
	go wm.runWorker(id)
}

// runWorker runs a worker at least once, and again with exponential backoff until Stop
func (wm *WorkerManager) runWorker(id int) {
	defer wm.wg.Done()
	defer func() {
		wm.mu.Lock()
		wm.activeWorkers--
		wm.mu.Unlock()
	}()

	backoffPolicy := backoff.NewExponentialBackOff(
		backoff.WithInitialInterval(100*time.Millisecond),
		backoff.WithMaxInterval(30*time.Second),
		backoff.WithMaxElapsedTime(0), // No max elapsed time - retry forever
		backoff.WithMultiplier(2),
		backoff.WithRandomizationFactor(0.1),
	)

	for {
		wm.workerFunc(id)

		// A worker that returns after Stop has not failed. Before that, it has.
		if wm.ctx.Err() == nil {
			delay := backoffPolicy.NextBackOff()
			wm.logger.Warn("Worker failed, retrying with backoff",
				zap.Int("worker_id", id),
				zap.Duration("delay", delay))
			select {
			case <-wm.ctx.Done():
			case <-time.After(delay):
			}
		}

		// Only a repeat depends on this, not the first run.
		if wm.ctx.Err() != nil {
			wm.logger.Info("Worker exiting - context cancelled", zap.Int("worker_id", id))
			return
		}
	}
}

// GetActiveWorkerCount returns the current number of active workers
func (wm *WorkerManager) GetActiveWorkerCount() int {
	wm.mu.RLock()
	defer wm.mu.RUnlock()
	return wm.activeWorkers
}

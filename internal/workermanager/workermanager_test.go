package workermanager

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestStopDoesNotLogWorkerFailure(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)

	started := make(chan struct{})
	var wm *WorkerManager
	wm = NewWorkerManager(zap.New(core), 1, func(int) {
		close(started)
		<-wm.ctx.Done()
	})
	wm.Start()
	<-started
	wm.Stop()

	require.Empty(t, logs.All())
}

// Stop can come before a worker has run at all, and what is queued then is its to send.
func TestAStartedWorkerRunsOnce(t *testing.T) {
	ids := make(chan int, 10)
	wm := NewWorkerManager(zap.NewNop(), 2, func(id int) { ids <- id })
	wm.cancel()
	wm.Start()
	require.NoError(t, wm.Raise(3))
	wm.Stop()
	close(ids)
	var ran []int
	for id := range ids {
		ran = append(ran, id)
	}
	require.ElementsMatch(t, []int{0, 1, 2}, ran)
}

func TestStopEndsTheWaitForARepeat(t *testing.T) {
	core, _ := observer.New(zap.WarnLevel)
	var wm *WorkerManager
	// The hook runs in the worker, after it has failed and before it waits.
	logger := zap.New(core, zap.Hooks(func(zapcore.Entry) error {
		wm.cancel()
		return nil
	}))
	runs := make(chan int, 10)
	wm = NewWorkerManager(logger, 1, func(id int) { runs <- id })
	wm.Start()
	wm.wg.Wait()
	require.Len(t, runs, 1)
}

func TestRaise(t *testing.T) {
	ids := make(chan int, 10)
	var wm *WorkerManager
	wm = NewWorkerManager(zap.NewNop(), 2, func(id int) {
		ids <- id
		<-wm.ctx.Done()
	})
	wm.Start()
	require.NoError(t, wm.Raise(4))
	require.NoError(t, wm.Raise(4))
	require.ErrorContains(t, wm.Raise(3), "fewer")
	require.Equal(t, 4, wm.GetActiveWorkerCount())
	require.ElementsMatch(t, []int{0, 1, 2, 3}, []int{<-ids, <-ids, <-ids, <-ids})
	wm.Stop()
	require.ErrorIs(t, wm.Raise(5), ErrStopped)
	require.Empty(t, ids)
	require.Zero(t, wm.GetActiveWorkerCount())
}

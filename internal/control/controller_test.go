package control

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/observiq/blitz/internal/generator/pacing"
)

// batches is an output that only keeps its load.
type batches struct {
	mu                 sync.Mutex
	workers, batchSize int
	broken             error // of SetLoad
	inside, overlaps   atomic.Int32
}

func (b *batches) Load() (int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.workers, b.batchSize
}

func (b *batches) CheckLoad(_, batchSize int) error {
	if batchSize < 0 {
		return errors.New("too small")
	}
	return nil
}

func (b *batches) SetLoad(workers, batchSize int) error {
	if b.inside.Add(1) > 1 {
		b.overlaps.Add(1)
	}
	defer b.inside.Add(-1)
	runtime.Gosched() // gives another request the chance to interfere
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.broken == nil {
		b.workers, b.batchSize = workers, batchSize
	}
	return b.broken
}

// run is a Blitz with two generators and two outputs.
type run struct {
	*Controller
	load       *pacing.Load
	out        *batches
	logs       *observer.ObservedLogs
	restarts   int
	restartErr error
	file       map[string]Change // what Reload finds
	fileErr    error
}

func newRun() *run {
	core, logs := observer.New(zap.InfoLevel)
	r := &run{load: pacing.NewLoad(2, time.Second), out: &batches{workers: 1, batchSize: 100}, logs: logs}
	r.load.Start(func(int) {}, func(int) {})
	r.Controller = New(Options{
		Logger: zap.New(core),
		Generators: []Entry{
			{Name: "generators[0]", Type: "json", Target: Generator(r.load)},
			{Name: "generators[1]", Type: "nop", Fixed: "it makes nothing"},
		},
		Outputs: []Entry{
			{Name: "outputs[0]", Type: "hec", Target: Output(r.out)},
			{Name: "outputs[1]", Type: "tcp", Fixed: "only hec can"},
		},
		Counts:  func() []CountStatus { return []CountStatus{{Entry: "generators[0]", Count: 5, Delivered: 3}} },
		Restart: func() error { r.restarts++; return r.restartErr },
		Reload:  func() (map[string]Change, error) { return r.file, r.fileErr },
	})
	return r
}

// requireLoad checks the load of both entries that have one.
func (r *run) requireLoad(t *testing.T, workers int, rate time.Duration, outWorkers, batchSize int) {
	t.Helper()
	require.Equal(t, Load{Workers: workers, Rate: rate}, Generator(r.load).Load())
	require.Equal(t, Load{Workers: outWorkers, BatchSize: batchSize}, Output(r.out).Load())
}

func ptr[T any](v T) *T { return &v }

func TestStatus(t *testing.T) {
	require.Equal(t, Status{
		Generators: []EntryStatus{
			{Entry: "generators[0]", Type: "json", Workers: ptr(2), Rate: "1s"},
			{Entry: "generators[1]", Type: "nop", Fixed: "it makes nothing"},
		},
		Outputs: []EntryStatus{
			{Entry: "outputs[0]", Type: "hec", Workers: ptr(1), BatchSize: ptr(100)},
			{Entry: "outputs[1]", Type: "tcp", Fixed: "only hec can"},
		},
		Counts: []CountStatus{{Entry: "generators[0]", Count: 5, Delivered: 3}},
	}, newRun().Status())
}

func TestChange(t *testing.T) {
	r := newRun()
	status, err := r.Change(map[string]Change{"generators[0]": {Rate: ptr(time.Millisecond)}, "outputs[0]": {Workers: ptr(4)}})
	require.NoError(t, err)
	require.Equal(t, "1ms", status.Generators[0].Rate)
	r.requireLoad(t, 2, time.Millisecond, 4, 100)
	_, err = r.Change(map[string]Change{"generators[0]": {Workers: ptr(maxWorkers)}, "outputs[0]": {BatchSize: ptr(7)}})
	require.NoError(t, err)
	r.requireLoad(t, maxWorkers, time.Millisecond, 4, 7)
	require.Equal(t, 4, r.logs.FilterMessage("The load has changed").Len())
	_, err = r.Change(map[string]Change{"generators[0]": {Workers: ptr(maxWorkers)}})
	require.NoError(t, err)
	require.Equal(t, 4, r.logs.Len(), "nothing has changed this time")
}

func TestRefusedChangeChangesNothing(t *testing.T) {
	const others = " For anything else, change the configuration and restart Blitz"
	good := Change{Workers: ptr(3)}
	for want, changes := range map[string]map[string]Change{
		"the request names no entry": {},
		`there is no entry "generator", this run has generators[0], generators[1], outputs[0], outputs[1]`:            {"generator": good},
		"plugins[0]: the rate of a plugin cannot change while Blitz runs. Change the configuration and restart Blitz": {"plugins[0]": {Rate: ptr(time.Second)}},
		"generators[1] (nop): it makes nothing":                                                           {"generators[1]": good},
		"outputs[1] (tcp): only hec can":                                                                  {"outputs[1]": good},
		"outputs[0] (hec): the request names no setting, it can be workers or batchSize":                  {"outputs[0]": {}},
		"outputs[0] (hec): rate cannot change while Blitz runs, only workers and batchSize can." + others: {"outputs[0]": {Rate: ptr(time.Second)}},
		"outputs[0] (hec): too small":                                                                     {"outputs[0]": {BatchSize: ptr(-1)}},
		"outputs[0]: at most 10000 workers can be asked for, got 10001":                                   {"outputs[0]": {Workers: ptr(maxWorkers + 1)}},
	} {
		r := newRun()
		if len(changes) > 0 {
			changes["generators[0]"] = good // It comes first, and does not happen either.
		}
		_, err := r.Change(changes)
		require.EqualError(t, err, want)
		r.requireLoad(t, 2, time.Second, 1, 100)
		require.Equal(t, 1, r.logs.FilterMessage("Refused to change the load, nothing has changed").Len())
	}
	r := newRun()
	_, err := r.Change(map[string]Change{"generators[0]": {BatchSize: ptr(3)}})
	require.EqualError(t, err, "generators[0] (json): batchSize cannot change while Blitz runs, only workers and rate can."+others)
	_, err = r.Change(map[string]Change{"generators[0]": {Rate: ptr(time.Duration(0))}})
	require.EqualError(t, err, "generators[0] (json): rate must be positive, got 0s")
	r.requireLoad(t, 2, time.Second, 1, 100)

	r.out.broken = errors.New("the output has stopped")
	_, err = r.Change(map[string]Change{"outputs[0]": good})
	require.EqualError(t, err, "outputs[0]: the output has stopped")
}

func TestRestart(t *testing.T) {
	r := newRun()
	status, err := r.Restart()
	require.NoError(t, err)
	require.Len(t, status.Counts, 1)
	require.Equal(t, 1, r.restarts)
	require.Equal(t, 1, r.logs.FilterMessage("The generation count starts over").Len())
	r.restartErr = errors.New("no count")
	_, err = r.Restart()
	require.EqualError(t, err, "no count")
	require.Equal(t, 1, r.logs.FilterMessage("Refused to restart the count, nothing has changed").Len())
}

func TestReload(t *testing.T) {
	r := newRun()
	_, err := r.Change(map[string]Change{"generators[0]": {Workers: ptr(9)}, "outputs[0]": {BatchSize: ptr(9)}})
	require.NoError(t, err)
	// More workers than a request could ask for, as at the start.
	r.file = map[string]Change{"generators[0]": ChangeGenerator(maxWorkers+1, time.Minute), "outputs[0]": ChangeOutput(2, 50)}
	_, err = r.Reload()
	require.NoError(t, err)
	r.requireLoad(t, maxWorkers+1, time.Minute, 2, 50)
	require.Equal(t, 1, r.logs.FilterMessage("The configuration is reloaded").Len())

	r.fileErr = errors.New("bad file")
	_, err = r.Reload()
	require.EqualError(t, err, "bad file")
	r.requireLoad(t, maxWorkers+1, time.Minute, 2, 50)
	require.Equal(t, 1, r.logs.FilterMessage("Refused to reload the configuration, nothing has changed").Len())

	r.file, r.fileErr = nil, nil
	_, err = r.Reload()
	require.NoError(t, err, "a run may have no entry that can change")
}

// TestRequestsAreAppliedOneAfterTheOther pins that the two entries of one change are never
// mixed with those of another.
func TestRequestsAreAppliedOneAfterTheOther(t *testing.T) {
	r := newRun()
	var all sync.WaitGroup
	for n := 1; n <= 8; n++ {
		all.Go(func() {
			for range 50 {
				status, err := r.Change(map[string]Change{"generators[0]": {Workers: ptr(n)}, "outputs[0]": {Workers: ptr(n)}})
				if err != nil || *status.Generators[0].Workers != n || *status.Outputs[0].Workers != n {
					r.out.overlaps.Add(1)
				}
			}
		})
	}
	all.Wait()
	require.Zero(t, r.out.overlaps.Load())
}

package hec

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// ackSplunk takes every request, and says that it indexed one when it is asked and
// confirm is set.
type ackSplunk struct {
	mu       sync.Mutex
	next     int64
	batches  []int // the number of events of each request
	channels map[string]int
	events   map[string]int
	open     int // requests in progress
	most     int // at the same time
	confirm  bool
	hold     chan struct{} // if set, every request waits for it to close
}

func (s *ackSplunk) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.URL.Path == ackEndpoint {
		var req ackRequest
		_ = json.Unmarshal(body, &req)
		s.mu.Lock()
		defer s.mu.Unlock()
		answer := ackResponse{Acks: map[string]bool{}}
		for _, id := range req.Acks {
			answer.Acks[fmt.Sprint(id)] = s.confirm
		}
		_ = json.NewEncoder(w).Encode(answer)
		return
	}
	s.mu.Lock()
	hold := s.hold
	s.open++
	s.most = max(s.most, s.open)
	s.mu.Unlock()
	if hold != nil {
		<-hold
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open--
	n := 0
	for dec := json.NewDecoder(bytes.NewReader(body)); dec.More(); n++ {
		var e hecEvent
		if dec.Decode(&e) != nil {
			break
		}
		s.events[fmt.Sprint(e.Event)]++
	}
	s.batches = append(s.batches, n)
	s.channels[r.Header.Get("X-Splunk-Request-Channel")]++
	s.next++
	id := s.next
	_ = json.NewEncoder(w).Encode(hecResponse{Text: "Success", AckID: &id})
}

func (s *ackSplunk) look(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

func newSplunk(t *testing.T) (*ackSplunk, string) {
	t.Helper()
	s := &ackSplunk{channels: map[string]int{}, events: map[string]int{}, confirm: true}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	return s, server.URL
}

func (s *ackSplunk) seen() (batches []int) {
	s.look(func() { batches = append(batches, s.batches...) })
	return batches
}

// TestSetLoadBatchSize pins that a changed batch size counts from the next event on,
// and that a smaller one sends what waits already.
func TestSetLoadBatchSize(t *testing.T) {
	splunk, url := newSplunk(t)
	h := newDeliveryHEC(t, url, false, WithBatchSize(10), WithBatchTimeout(time.Hour))
	defer func() { _ = h.Stop(context.Background()) }()
	write := func(n int) {
		for range n {
			require.NoError(t, h.WriteLog(context.Background(), output.LogRecord{Message: "x"}))
		}
	}
	write(5)
	require.Eventually(t, func() bool { return len(h.dataChan) == 0 }, 5*time.Second, time.Millisecond)
	require.NoError(t, h.SetLoad(1, 3))
	require.Eventually(t, func() bool { return len(splunk.seen()) == 1 }, 5*time.Second, time.Millisecond)
	require.Equal(t, []int{5}, splunk.seen(), "in one last batch")
	write(6)
	require.Eventually(t, func() bool { return len(splunk.seen()) == 3 }, 5*time.Second, time.Millisecond)
	require.Equal(t, []int{5, 3, 3}, splunk.seen())
	require.NoError(t, h.SetLoad(1, 20))
	write(20)
	require.Eventually(t, func() bool { return len(splunk.seen()) == 4 }, 5*time.Second, time.Millisecond)
	require.Equal(t, []int{5, 3, 3, 20}, splunk.seen())
	workers, size := h.Load()
	require.Equal(t, []int{1, 20}, []int{workers, size})
}

// TestSetLoadWorkers pins how many requests are on their way at the same time, and that
// the workers that come back after a pause use the channels they had.
func TestSetLoadWorkers(t *testing.T) {
	splunk, url := newSplunk(t)
	h := newDeliveryHEC(t, url, true, WithBatchTimeout(time.Hour), WithACKPollInterval(time.Hour))
	defer func() { _ = h.Stop(context.Background()) }()
	parallel := func(want int) {
		t.Helper()
		hold := make(chan struct{})
		release := sync.OnceFunc(func() {
			splunk.look(func() { splunk.hold = nil })
			close(hold)
		})
		defer release()
		splunk.look(func() { splunk.hold, splunk.most = hold, 0 })
		for range 8 {
			require.NoError(t, h.WriteLog(context.Background(), output.LogRecord{Message: "x"}))
		}
		open := func() (n int) {
			splunk.look(func() { n = splunk.open })
			return n
		}
		require.Eventually(t, func() bool { return open() == want }, 5*time.Second, time.Millisecond)
		require.Never(t, func() bool { return open() > want }, 50*time.Millisecond, time.Millisecond)
		before := len(splunk.seen())
		release()
		require.Eventually(t, func() bool { return len(splunk.seen()) == before+8 }, 5*time.Second, time.Millisecond)
	}
	parallel(1)
	require.NoError(t, h.SetLoad(4, 1))
	parallel(4)
	require.NoError(t, h.SetLoad(2, 1))
	parallel(2)
	require.NoError(t, h.SetLoad(4, 1))
	parallel(4)
	splunk.look(func() { require.LessOrEqual(t, len(splunk.channels), 4) })
}

// TestSetLoadKeepsWhatWaitsForAnACK pins that a worker that pauses still confirms its
// batches, so nothing is sent again.
func TestSetLoadKeepsWhatWaitsForAnACK(t *testing.T) {
	splunk, url := newSplunk(t)
	splunk.confirm = false
	h := newDeliveryHEC(t, url, true, WithWorkers(4), WithBatchSize(5), WithBatchTimeout(time.Hour), WithACKPollInterval(5*time.Millisecond))
	defer func() { _ = h.Stop(context.Background()) }()
	tracker := count.NewTracker(33)
	for i := range 33 { // so that some worker has a part of a batch
		p, _, ok := tracker.Acquire()
		require.True(t, ok)
		require.NoError(t, h.WriteLog(count.WithPermit(context.Background(), p), output.LogRecord{Message: fmt.Sprint(i)}))
		p.Commit()
	}
	require.Eventually(t, func() bool { return len(h.dataChan) == 0 }, 5*time.Second, time.Millisecond)
	require.NoError(t, h.SetLoad(1, 1))
	require.Eventually(t, func() bool {
		sent := 0
		for _, n := range splunk.seen() {
			sent += n
		}
		return sent == 33
	}, 5*time.Second, time.Millisecond)
	require.Zero(t, tracker.Emitted())
	splunk.look(func() { splunk.confirm = true })
	select {
	case <-tracker.Done():
	case <-time.After(5 * time.Second):
		require.Fail(t, "not all are confirmed", "%d", tracker.Emitted())
	}
	splunk.look(func() {
		require.Len(t, splunk.events, 33)
		for event, n := range splunk.events {
			require.Equal(t, 1, n, "event %s", event)
		}
	})
}

// TestAPausedWorkerSendsWhatItHas pins that events do not wait for the end of a pause.
func TestAPausedWorkerSendsWhatItHas(t *testing.T) {
	splunk, url := newSplunk(t)
	h := newDeliveryHEC(t, url, false, WithBatchSize(1000), WithBatchTimeout(time.Hour))
	defer func() { _ = h.Stop(context.Background()) }()
	require.Eventually(t, func() bool {
		// Either worker can take the event. The one that stays keeps it.
		require.NoError(t, h.SetLoad(2, 1000))
		require.NoError(t, h.WriteLog(context.Background(), output.LogRecord{Message: "x"}))
		for len(h.dataChan) > 0 {
			runtime.Gosched()
		}
		require.NoError(t, h.SetLoad(1, 1000))
		return len(splunk.seen()) > 0
	}, 5*time.Second, 5*time.Millisecond)
}

// TestSetLoadWhileEventsArrive changes the load over and over during a run.
func TestSetLoadWhileEventsArrive(t *testing.T) {
	splunk, url := newSplunk(t)
	h := newDeliveryHEC(t, url, true, WithBatchTimeout(5*time.Millisecond), WithACKPollInterval(5*time.Millisecond))
	const events = 2000
	tracker := count.NewTracker(events)
	var writers sync.WaitGroup
	for w := range 4 {
		writers.Go(func() {
			for i := range events / 4 {
				p, _, _ := tracker.Acquire()
				if h.WriteLog(count.WithPermit(context.Background(), p), output.LogRecord{Message: fmt.Sprint(w, " ", i)}) == nil {
					p.Commit()
				}
			}
		})
	}
	for i := 0; ; i++ {
		require.NoError(t, h.SetLoad(1+i%5, i%7*10))
		select {
		case <-tracker.Done():
		case <-time.After(time.Millisecond):
			require.Less(t, i, 20000, "%d events delivered", tracker.Emitted())
			continue
		}
		break
	}
	writers.Wait()
	require.NoError(t, h.Stop(context.Background()))
	splunk.look(func() { require.Len(t, splunk.events, events) })
	require.EqualValues(t, events, tracker.Emitted())
}

// TestStopWithPausedWorkers pins that Stop ends those too, and that nothing changes
// after it.
func TestStopWithPausedWorkers(t *testing.T) {
	_, url := newSplunk(t)
	reader := sdkmetric.NewManualReader()
	h := newDeliveryHEC(t, url, true, WithWorkers(3), WithTelemetry(embed.TelemetrySettings{
		MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
	}))
	active := func() int64 {
		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(context.Background(), &rm))
		for _, scope := range rm.ScopeMetrics { // in no fixed order
			for _, m := range scope.Metrics {
				if m.Name == "blitz.output.active_workers" {
					return m.Data.(metricdata.Gauge[int64]).DataPoints[0].Value
				}
			}
		}
		return -1
	}
	require.EqualValues(t, 3, active())
	require.NoError(t, h.SetLoad(1, 1))
	require.EqualValues(t, 1, active())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, h.WriteLog(ctx, output.LogRecord{Message: "last"}))
	require.NoError(t, h.Stop(ctx))
	require.NoError(t, ctx.Err(), "a worker did not end")
	require.EqualValues(t, 0, active())
	require.EqualError(t, h.SetLoad(2, 1), "the output has stopped")
}

func TestSetLoadRefuses(t *testing.T) {
	_, url := newSplunk(t)
	h := newDeliveryHEC(t, url, false)
	defer func() { _ = h.Stop(context.Background()) }()
	require.EqualError(t, h.SetLoad(0, 1), "workers must be 1 or greater, got 0")
	require.EqualError(t, h.CheckLoad(1, -1), "batchSize cannot be negative, got -1")
	workers, size := h.Load()
	require.Equal(t, []int{1, 1}, []int{workers, size})
}

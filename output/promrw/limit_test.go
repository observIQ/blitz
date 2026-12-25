package promrw

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang/snappy"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/output"
	"github.com/prometheus/prometheus/prompb"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// limitedRemoteWrite is a remote-write endpoint that takes only so many series in a
// second.
type limitedRemoteWrite struct {
	capacitytest.Schedule
	base   time.Duration
	refuse bool // answer 429 over the limit instead of waiting

	taken, disorder atomic.Int64
	refused         atomic.Int64
	newest          map[string]int64 // by series. There is one request at a time.
	active          atomic.Int64
	together        atomic.Int64
}

func (s *limitedRemoteWrite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.active.Add(1) > 1 {
		s.together.Add(1)
	}
	defer s.active.Add(-1)
	body, _ := io.ReadAll(r.Body)
	raw, err := snappy.Decode(nil, body)
	var req prompb.WriteRequest
	if err != nil || req.Unmarshal(raw) != nil {
		http.Error(w, "bad", http.StatusBadRequest)
		return
	}
	n := len(req.Timeseries)
	wait := s.Take(n)
	if s.refuse && wait > 20*time.Millisecond { // A longer burst would lift a short step.
		s.refused.Add(1)
		http.Error(w, "too much", http.StatusTooManyRequests)
		return
	} else if s.refuse {
		wait = 0
	}
	<-time.After(max(0, wait) + s.base)
	for _, series := range req.Timeseries {
		key, at := fmt.Sprint(series.Labels), series.Samples[0].Timestamp
		if at < s.newest[key] {
			s.disorder.Add(1)
		}
		s.newest[key] = at
	}
	s.taken.Add(int64(n))
}

func TestCapacityLimit(t *testing.T) {
	measured := func(t *testing.T, s *limitedRemoteWrite, batch int) capacity.Report {
		s.newest = map[string]int64{}
		o, err := New("http://memory/", "1.0", batch, 0, 50*time.Millisecond, 5*time.Second, nil, embed.TelemetrySettings{}, zap.NewNop())
		require.NoError(t, err)
		o.client.Transport = &http.Transport{DialContext: capacitytest.ServeHTTP(t, s).DialContext}
		start, n, one := time.Now(), 0, int64(1)
		// As a scrape of a host does, it makes many samples at once.
		r := capacitytest.Run{Output: o, Write: func(ctx context.Context) error {
			for range 20 {
				n++
				if err := o.WriteMetric(ctx, output.MetricRecord{Name: "load", Type: output.MetricTypeGauge, IntValue: &one, Metadata: output.MetricPointMetadata{
					Timestamp: start.Add(time.Duration(n) * time.Microsecond), Attributes: map[string]string{"series": strconv.Itoa(n % 1000)},
				}}); err != nil {
					return err
				}
			}
			return nil
		}}.Measure(t)
		require.Zero(t, s.disorder.Load(), "the samples of a series stay in order")
		require.Zero(t, s.together.Load(), "one request at a time")
		require.Equal(t, s.taken.Load(), r.Confirmed.Events)
		return r
	}
	capacitytest.InBubble(t, "slows down", func(t *testing.T) {
		s := &limitedRemoteWrite{Schedule: capacitytest.Schedule{Limit: 4000}, base: 5 * time.Millisecond}
		r := measured(t, s, 100)
		capacitytest.RequireLimit(t, s.Limit, capacity.ProofConfirmed, r)
		require.False(t, r.SenderLimited)
	})
	capacitytest.InBubble(t, "refuses", func(t *testing.T) {
		// One sender could send 20000.
		s := &limitedRemoteWrite{Schedule: capacitytest.Schedule{Limit: 7000}, base: 5 * time.Millisecond, refuse: true}
		r := measured(t, s, 100)
		capacitytest.RequireLimit(t, s.Limit, capacity.ProofConfirmed, r)
		require.Equal(t, capacity.StopOverload, r.StopReason)
		require.Contains(t, r.StopDetail, "429")
		require.EqualValues(t, 1, s.refused.Load(), "it is not sent again")
	})
	capacitytest.InBubble(t, "one sender is the limit", func(t *testing.T) {
		r := measured(t, &limitedRemoteWrite{base: 20 * time.Millisecond}, 20)
		require.True(t, r.SenderLimited, "%+v", r)
		require.True(t, r.LowerBound)
	})
}

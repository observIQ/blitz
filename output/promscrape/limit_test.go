package promscrape

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// slowConn is a connection that reads at the limit of a schedule for bytes.
type slowConn struct {
	net.Conn
	*capacitytest.Schedule
}

func (c slowConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b[:min(len(b), 4096)])
	if wait := c.Take(n); wait > 0 {
		<-time.After(wait)
	}
	return n, err
}

// scraper fetches the metrics of Blitz as Prometheus does.
type scraper struct {
	bytes   capacitytest.Schedule
	timeout time.Duration
	silent  bool // it does not tell its timeout

	failed atomic.Int64
	series atomic.Int64 // of the last response
}

func (s *scraper) run(ctx context.Context, dial func(ctx context.Context, network, address string) (net.Conn, error)) {
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		return slowConn{conn, &s.bytes}, err
	}}}
	for ctx.Err() == nil {
		if n, err := s.scrape(ctx, client, "http://memory/metrics"); err == nil {
			s.series.Store(n)
		} else if errors.Is(err, context.DeadlineExceeded) {
			s.failed.Add(1)
		}
		select {
		case <-time.After(50 * time.Millisecond):
		case <-ctx.Done():
		}
	}
}

func (s *scraper) scrape(ctx context.Context, client *http.Client, url string) (series int64, err error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	if !s.silent {
		req.Header.Set("X-Prometheus-Scrape-Timeout-Seconds", fmt.Sprint(s.timeout.Seconds()))
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, err
	}
	for line := range bytes.Lines(body) {
		if line[0] != '#' && !bytes.HasPrefix(line, []byte("target_info")) {
			series++
		}
	}
	return series, nil
}

func TestCapacityLimit(t *testing.T) {
	// Outside the bubble, since the output waits for clients of the system too.
	o, err := New("127.0.0.1:0", "/metrics", false, time.Minute, embed.TelemetrySettings{}, zap.NewNop())
	require.NoError(t, err)
	synctest.Test(t, func(t *testing.T) {
		// 250 kB fit in one scrape.
		s := &scraper{bytes: capacitytest.Schedule{Limit: 250e3}, timeout: time.Second}
		n, one := 0, int64(1)
		write := func(ctx context.Context) error {
			n++
			return o.WriteMetric(ctx, output.MetricRecord{Name: "load", Type: output.MetricTypeGauge, IntValue: &one,
				Metadata: output.MetricPointMetadata{Attributes: map[string]string{"series": strconv.Itoa(n % 100)}}})
		}
		for range 100 {
			require.NoError(t, write(t.Context()))
		}
		ctx, cancel := context.WithCancel(t.Context())
		target, ended := capacitytest.ServeHTTP(t, o.srv.Handler).DialContext, make(chan struct{})
		go func() {
			defer close(ended)
			s.run(ctx, target)
		}()
		defer func() {
			cancel()
			<-ended // A bubble cannot end while something sleeps in it.
		}()
		r := capacitytest.Run{Output: o, Write: write}.Measure(t)
		require.InEpsilon(t, 250e3, r.Capacity.Request.Bytes, 0.10, "%+v", r)
		require.Equal(t, capacity.StopOverload, r.StopReason)
		require.Equal(t, capacity.ProofWritten, r.Proof)
		require.Equal(t, 1.0, r.TimeoutSeconds)
		require.False(t, r.TimeoutAssumed)
		require.False(t, r.LowerBound, "%+v", r)
		require.Equal(t, s.series.Load(), r.Capacity.Request.Events, "the last scrape that the scraper has read")
		require.LessOrEqual(t, s.failed.Load(), int64(1))
		require.InEpsilon(t, 0.7*float64(r.Capacity.Request.Events), r.Recommendation.RequestEvents, 0.01)
	})
}

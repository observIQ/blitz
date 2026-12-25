package promscrape

import (
	"bufio"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
)

// measuredOutput has a gauge, a second one with a label, and a histogram of 4 series.
func measuredOutput(t *testing.T, limit int64) (*Output, *capacity.Meter) {
	t.Helper()
	o := newTestOutput(t)
	m := capacity.NewMeter(limit, clockwork.NewRealClock())
	o.Measure(m)
	return o, m
}

func fill(t *testing.T, o *Output) {
	t.Helper()
	v := 0.5
	for _, r := range []output.MetricRecord{
		{Name: "a", Type: embed.MetricTypeGauge, DoubleValue: &v},
		{Name: "b", Type: embed.MetricTypeGauge, DoubleValue: &v, Metadata: output.MetricPointMetadata{Attributes: map[string]string{"x": "y"}}},
		{Name: "c", Type: embed.MetricTypeHistogram, HistogramBucketBounds: []float64{1}, HistogramBucketCounts: []uint64{1, 1}, HistogramCount: 2, HistogramSum: 3},
	} {
		require.NoError(t, o.WriteMetric(t.Context(), r))
	}
}

func fetch(t *testing.T, o *Output, headers map[string]string) (status int, body string, header http.Header) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+o.Addr()+"/metrics", nil)
	require.NoError(t, err)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var r io.Reader = resp.Body
	if resp.Header.Get("Content-Encoding") == "gzip" {
		r, err = gzip.NewReader(resp.Body)
		require.NoError(t, err)
	}
	b, err := io.ReadAll(r)
	require.NoError(t, err)
	return resp.StatusCode, string(b), resp.Header
}

func seriesIn(body string) (n int64) {
	for line := range strings.Lines(body) {
		if !strings.HasPrefix(line, "#") {
			n++
		}
	}
	return n
}

func TestMeasuredScrape(t *testing.T) {
	o, m := measuredOutput(t, 1<<30)
	// A scrape is over when the next one can have its turn. The client has read all of it a
	// little before that.
	ended := func(requests int64) {
		require.Eventually(t, func() bool { return m.Totals().Requests == requests && len(o.turn) == 0 }, 30*time.Second, time.Millisecond)
	}
	status, body, _ := fetch(t, o, nil)
	require.Equal(t, http.StatusOK, status)
	require.Empty(t, body)
	require.Zero(t, m.Totals().Requests, "there is no series yet")

	fill(t, o)
	require.NoError(t, o.RaiseLoad(8)) // All three twice, and two of them again.
	status, body, header := fetch(t, o, map[string]string{"Accept-Encoding": "identity"})
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, header.Get("Content-Type"), "text/plain")
	require.EqualValues(t, 14, seriesIn(body))
	require.Contains(t, body, `b{blitz_copy="1",`)
	require.Contains(t, body, `blitz_copy="2"`)
	require.NotContains(t, body, `blitz_copy="3"`)
	require.NotContains(t, body, `blitz_copy="0"`)
	n := int64(len(body))
	ended(1)
	require.Equal(t, capacity.Volume{Events: 14, Bytes: n, WireBytes: n}, m.Totals().Confirmed)

	require.NoError(t, o.RaiseLoad(300))
	_, body, _ = fetch(t, o, map[string]string{"Accept-Encoding": "gzip"})
	require.EqualValues(t, 600, seriesIn(body))
	ended(2)
	totals := m.Totals()
	require.EqualValues(t, int64(len(body)), totals.Confirmed.Bytes-n)
	require.Less(t, totals.Confirmed.WireBytes-n, int64(len(body)/5))

	m.Stop(capacity.StopTime, "")
	status, _, _ = fetch(t, o, nil)
	require.Equal(t, http.StatusServiceUnavailable, status)
	require.NoError(t, o.Stop(t.Context()))
	require.Error(t, o.RaiseLoad(301))
}

func TestMeasuredScrapeKeepsTheDataLimit(t *testing.T) {
	o, m := measuredOutput(t, 100)
	fill(t, o)
	status, _, _ := fetch(t, o, nil)
	require.Equal(t, http.StatusServiceUnavailable, status)
	reason, _ := m.Stopped()
	require.Equal(t, capacity.StopData, reason)
	require.Zero(t, m.Totals().Sent)
}

// TestScraperThatDoesNotRead pins the timeout of the header, and that nobody else can
// disturb the measurement.
func TestScraperThatDoesNotRead(t *testing.T) {
	for name, act := range map[string]func(net.Conn){
		"waits":     func(net.Conn) {},
		"goes away": func(c net.Conn) { _ = c.(*net.TCPConn).SetLinger(0); _ = c.Close() },
		"asks again": func(c net.Conn) {
			_, _ = fmt.Fprint(c, "GET /metrics HTTP/1.1\r\n\r\n")
			_, _ = io.Copy(io.Discard, c)
			_ = c.(*net.TCPConn).CloseWrite()
		},
	} {
		t.Run(name, func(t *testing.T) {
			o, m := measuredOutput(t, 1<<30)
			fill(t, o)
			conn, err := net.Dial("tcp", o.Addr())
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			timeout := time.Minute // Those that go away end it at once.
			if name == "waits" {
				timeout = 500 * time.Millisecond
			}
			start := time.Now()
			_, _ = fmt.Fprintf(conn, "GET /metrics HTTP/1.1\r\nHost: x\r\n%s: %v\r\n\r\n", timeoutHeader, timeout.Seconds())
			_, err = bufio.NewReaderSize(conn, 16).ReadString('\n')
			require.NoError(t, err)
			if name == "waits" {
				status, _, _ := fetch(t, o, nil)
				require.Equal(t, http.StatusServiceUnavailable, status, "another scraper")
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
				defer cancel()
				_ = o.Stop(ctx)
				if open := m.Totals().Open; time.Since(start) < timeout { // A busy computer can take longer.
					require.EqualValues(t, 1, open)
				}
			}
			act(conn)
			select {
			case <-m.Done():
			case <-time.After(30 * time.Second):
				t.Fatal("the measurement goes on")
			}
			reason, detail := m.Stopped()
			require.Equal(t, capacity.StopOverload, reason)
			require.Contains(t, detail, "a scrape of 6 series was not read within its timeout of "+timeout.String())
			if name == "waits" {
				require.GreaterOrEqual(t, time.Since(start), timeout-10*time.Millisecond)
			}
		})
	}
}

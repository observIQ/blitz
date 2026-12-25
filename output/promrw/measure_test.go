package promrw

import (
	"bufio"
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// TestMeasuredWritesWait pins that a full buffer holds the generator back in a
// measurement, and that nothing is dropped.
func TestMeasuredWritesWait(t *testing.T) {
	s := &scriptedReceiver{release: make(chan struct{})}
	server := httptest.NewServer(http.HandlerFunc(s.handler))
	defer server.Close()
	o, err := newWithClock(server.URL, "1.0", 2, 4, 0, 5*time.Second, nil, embed.TelemetrySettings{}, zap.NewNop(), clockwork.NewRealClock())
	require.NoError(t, err)
	m := capacity.NewMeter(1<<30, clockwork.NewRealClock())
	o.Measure(m)

	written := make(chan struct{}, 20)
	go func() {
		for i := range 20 {
			if o.WriteMetric(context.Background(), gaugeAt(int64(i), nil)) == nil {
				written <- struct{}{}
			}
		}
	}()
	// Two are on their way, and four wait.
	require.Eventually(t, func() bool { return len(written) == 6 }, waitFor, tick)
	require.Never(t, func() bool { return len(written) > 6 }, 50*time.Millisecond, tick)
	require.Zero(t, m.Totals().Confirmed.Events)

	// A writer that waits can give up.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, o.WriteMetric(ctx, gaugeAt(0, nil)), context.Canceled)

	close(s.release)
	require.Eventually(t, func() bool { return len(written) == 20 }, waitFor, tick)
	require.NoError(t, o.Stop(t.Context()))
	require.EqualValues(t, 20, m.Totals().Confirmed.Events)
	require.EqualValues(t, 1, s.peak.Load())
	require.ErrorIs(t, o.WriteMetric(t.Context(), gaugeAt(0, nil)), errStopped)
}

func TestMeasuredWritesEnd(t *testing.T) {
	for name, end := range map[string]func(*Output, *capacity.Meter) error{
		"with the measurement": func(_ *Output, m *capacity.Meter) error { m.Stop(capacity.StopTime, ""); return nil },
		"with the output":      func(o *Output, _ *capacity.Meter) error { go stopNow(o); return errStopped },
	} {
		t.Run(name, func(t *testing.T) {
			s := &scriptedReceiver{release: make(chan struct{})}
			server := httptest.NewServer(http.HandlerFunc(s.handler))
			defer server.Close()
			defer close(s.release)
			o, err := newWithClock(server.URL, "1.0", 1, 1, 0, 5*time.Second, nil, embed.TelemetrySettings{}, zap.NewNop(), clockwork.NewRealClock())
			require.NoError(t, err)
			defer stopNow(o)
			m := capacity.NewMeter(1<<30, clockwork.NewRealClock())
			o.Measure(m)
			require.NoError(t, o.WriteMetric(t.Context(), gaugeAt(0, nil)))
			require.Eventually(t, func() bool { return s.count() == 1 }, waitFor, tick)
			require.NoError(t, o.WriteMetric(t.Context(), gaugeAt(1, nil)))
			waits := make(chan error, 1)
			ctx, p := counttest.Held(t)
			go func() { waits <- o.WriteMetric(ctx, gaugeAt(2, nil)) }()
			require.Never(t, func() bool { return len(waits) > 0 }, 30*time.Millisecond, tick)
			want := end(o, m)
			select {
			case err := <-waits:
				require.ErrorIs(t, err, want)
			case <-time.After(waitFor):
				t.Fatal("the writer still waits")
			}
			if want == nil {
				p.Commit()
				require.True(t, counttest.Settled(p))
				require.False(t, p.Delivered(), "it was not sent")
			}
		})
	}
}

// acceptAll is a target that takes every request, without a connection.
type acceptAll struct{}

func (acceptAll) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: http.NoBody}, nil
}

// TestAWaitingWriterIsNotLeftToTheTimer pins that a writer whose family does not fit gets
// the sender to send what is buffered, although that is less than a batch.
func TestAWaitingWriterIsNotLeftToTheTimer(t *testing.T) {
	histogram := output.MetricRecord{
		Name: "rpc.duration", Unit: "s", Type: output.MetricTypeHistogram, // 5 series
		HistogramCount: 6, HistogramSum: 4.2,
		HistogramBucketBounds: []float64{0.1, 1}, HistogramBucketCounts: []uint64{1, 2, 3},
		Metadata: output.MetricPointMetadata{Timestamp: time.Unix(1700000000, 0)},
	}
	const writers, rounds = 2, 6
	for _, timeout := range []time.Duration{0, time.Hour} {
		for batch := 1; batch <= 10; batch++ {
			for buffered := batch; buffered <= batch+5; buffered++ {
				t.Run(fmt.Sprintf("timeout %s batch %d buffer %d", timeout, batch, buffered), func(t *testing.T) {
					o, err := New("http://target", "1.0", batch, buffered, timeout, 5*time.Second, nil, embed.TelemetrySettings{}, zap.NewNop())
					require.NoError(t, err)
					defer stopNow(o)
					o.client.Transport = acceptAll{}
					m := capacity.NewMeter(1<<30, clockwork.NewRealClock())
					o.Measure(m)

					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					defer cancel()
					written := make(chan error, writers)
					for range writers {
						go func() {
							var err error
							for i := range rounds {
								for j := range i {
									err = cmp.Or(err, o.WriteMetric(ctx, gaugeAt(int64(j), nil)))
								}
								err = cmp.Or(err, o.WriteMetric(ctx, histogram))
							}
							written <- err
						}()
					}
					for range writers {
						require.NoError(t, <-written, "the writer waits for the timer")
					}
					require.NoError(t, o.Stop(ctx))
					reason, detail := m.Stopped()
					require.Empty(t, detail, reason)
					require.EqualValues(t, writers*(15+rounds*5), m.Totals().Confirmed.Events, "nothing is dropped")
				})
			}
		}
	}
}

// TestMeasuredLatencyKeepsNanoseconds pins that a measurement records the latency as
// exactly as a normal run does.
func TestMeasuredLatencyKeepsNanoseconds(t *testing.T) {
	clk := clockwork.NewFakeClock()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		clk.Advance(1500 * time.Nanosecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	reader := sdkmetric.NewManualReader()
	tel := embed.TelemetrySettings{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))}
	o, err := newWithClock(server.URL, "1.0", 1, 0, 0, 5*time.Second, nil, tel, zap.NewNop(), clk)
	require.NoError(t, err)
	o.Measure(capacity.NewMeter(1<<30, clk))
	require.NoError(t, o.WriteMetric(t.Context(), gaugeAt(1, nil)))
	require.NoError(t, o.Stop(t.Context()))

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	var latencies []float64
	for _, sm := range rm.ScopeMetrics {
		for _, metric := range sm.Metrics {
			if metric.Name == "blitz.output.prometheus_remote_write.post_latency" {
				for _, dp := range metric.Data.(metricdata.Histogram[float64]).DataPoints {
					latencies = append(latencies, dp.Sum)
				}
			}
		}
	}
	require.Equal(t, []float64{0.0015}, latencies)
}

// TestMeasuredRefusals pins which answers mean that the endpoint is full, and that
// nothing is sent again.
func TestMeasuredRefusals(t *testing.T) {
	for status, want := range map[int]capacity.StopReason{
		http.StatusTooManyRequests: capacity.StopOverload, http.StatusServiceUnavailable: capacity.StopOverload, http.StatusGatewayTimeout: capacity.StopOverload,
		http.StatusBadRequest: capacity.StopError, http.StatusInternalServerError: capacity.StopError,
	} {
		s := &scriptedReceiver{script: []int{status}}
		server := httptest.NewServer(http.HandlerFunc(s.handler))
		o := newTestOutput(t, server.URL, 1, 0, clockwork.NewRealClock())
		m := capacity.NewMeter(1<<30, clockwork.NewRealClock())
		o.Measure(m)
		require.NoError(t, o.WriteMetric(t.Context(), gaugeAt(0, nil)))
		<-m.Done()
		require.NoError(t, o.WriteMetric(t.Context(), gaugeAt(1, nil)))
		require.NoError(t, o.Stop(t.Context()))
		reason, _ := m.Stopped()
		require.Equal(t, want, reason, status)
		require.Equal(t, 1, s.count())
		server.Close()
	}
}

// TestErrorsHaveNoCredentials pins that neither the logs nor a report repeat what the
// configuration keeps secret.
func TestErrorsHaveNoCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, _ := r.BasicAuth()
		http.Error(w, user+" "+password+" "+r.URL.RawQuery+" "+r.Header.Get("X-Key"), http.StatusBadRequest)
	}))
	defer server.Close()
	closed := httptest.NewServer(nil)
	closed.Close()
	for _, url := range []string{server.URL, closed.URL} {
		core, logs := observer.New(zap.DebugLevel)
		o, err := newWithClock(strings.Replace(url, "://", "://someone:hidden-password@", 1)+"/write?key=hidden-key", "1.0", 1, 0, 0, time.Second,
			map[string]string{"X-Key": "Bearer hidden-token"}, embed.TelemetrySettings{}, zap.New(core), clockwork.NewRealClock())
		require.NoError(t, err)
		m := capacity.NewMeter(1<<30, clockwork.NewRealClock())
		o.Measure(m)
		require.NoError(t, o.WriteMetric(t.Context(), gaugeAt(0, nil)))
		<-m.Done()
		require.NoError(t, o.Stop(t.Context()))
		_, detail := m.Stopped()
		require.NotEmpty(t, logs.All())
		for _, entry := range logs.All() {
			for _, field := range entry.Context {
				if err, ok := field.Interface.(error); ok {
					detail += err.Error()
				}
			}
		}
		require.NotContains(t, detail, "hidden")
		require.Contains(t, detail, "promrw")
	}
}

// TestAnAnswerIsReportedWithoutCredentials pins that no form of a credential stays that
// an endpoint can repeat, and no part of one where the answer is cut.
func TestAnAnswerIsReportedWithoutCredentials(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte("someone:hidden/password"))
	token := strings.Repeat("hidden-token", 1000)
	for name, tc := range map[string]struct {
		user    *url.Userinfo
		headers map[string]string
		answer  string
		want    string
	}{
		"the header made from the URL": {
			user: url.UserPassword("someone", "hidden/password"), answer: "got Basic " + encoded, want: "got Basic ***",
		},
		"a user name that is the key": {
			user: url.User("hidden-key"), answer: "no hidden-key in Basic " + base64.StdEncoding.EncodeToString([]byte("hidden-key:")), want: "no *** in Basic ***",
		},
		"a configured header": {
			headers: map[string]string{"Authorization": "basic  " + encoded},
			answer:  encoded + ", someone:hidden/password, hidden/password", want: "***, ***, ***",
		},
		"a header that is not base64": {
			headers: map[string]string{"Authorization": "Basic hidden!"}, answer: "bad hidden!", want: "bad ***",
		},
		"a secret in another": {
			headers: map[string]string{"X-A": "hidden", "X-B": "hidden-more", "X-C": "a-hidden-more-b"},
			answer:  "a-hidden-more-b hidden-more hidden", want: "*** *** ***",
		},
		"a secret in JSON": {
			headers: map[string]string{"X-Key": `hidden"&key`}, answer: `{"key":"hidden\"\u0026key"}`, want: `{"key":"***"}`,
		},
		"a secret where the text is cut": {
			headers: map[string]string{"Authorization": "Bearer hidden-token"},
			answer:  strings.Repeat("x", 505) + "hidden-token and more", want: strings.Repeat("x", 505) + "*** and",
		},
		"a secret where reading ends": {
			headers: map[string]string{"Authorization": "Bearer " + token},
			answer:  strings.Repeat(token+" ", 10), want: strings.TrimSpace(strings.Repeat("*** ", maxDrain/(len(token)+1))),
		},
		"a character where the text is cut": {
			answer: strings.Repeat("x", 511) + "\u20ac", want: strings.Repeat("x", 511),
		},
		"nothing to hide": {
			headers: map[string]string{"X-Scope-OrgID": "1"}, answer: "out of order sample 1\n", want: "out of order sample 1",
		},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, tc.answer)
			}))
			defer server.Close()
			endpoint, err := url.Parse(server.URL)
			require.NoError(t, err)
			endpoint.User = tc.user
			o, err := New(endpoint.String(), "1.0", 1, 0, 0, 5*time.Second, tc.headers, embed.TelemetrySettings{}, nil)
			require.NoError(t, err)
			defer func() { require.NoError(t, o.Stop(t.Context())) }()
			require.EqualError(t, o.post(nil), "promrw: endpoint returned 400: "+tc.want)
		})
	}
}

// TestAnEchoIsReportedWithoutCredentials pins the same for an endpoint that does not
// speak HTTP, whose answer is in the error of the client.
func TestAnEchoIsReportedWithoutCredentials(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		line, _ := bufio.NewReader(conn).ReadString('\n')
		_, _ = io.WriteString(conn, line)
	}()
	o, err := New("http://"+listener.Addr().String()+"/write?key=hidden-key", "1.0", 1, 0, 0, 5*time.Second, nil, embed.TelemetrySettings{}, nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, o.Stop(t.Context())) }()
	err = o.post(nil)
	require.ErrorContains(t, err, "malformed HTTP")
	require.NotContains(t, err.Error(), "hidden")
}

func TestRecordsAfterTheEnd(t *testing.T) {
	s := &scriptedReceiver{}
	server := httptest.NewServer(http.HandlerFunc(s.handler))
	defer server.Close()
	ended := capacitytest.NewEnded()
	o, err := newWithClock(server.URL, "1.0", 1, 0, 0, 5*time.Second, nil, ended.Tel, ended.Logger, clockwork.NewRealClock())
	require.NoError(t, err)
	ended.Require(t, o, func(ctx context.Context) error { return o.WriteMetric(ctx, gaugeAt(0, nil)) }, func() { require.NoError(t, o.Stop(t.Context())) },
		"blitz.output.entries_received")
	require.Zero(t, s.count())
}

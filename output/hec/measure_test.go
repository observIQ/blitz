package hec

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

const measuredToken = "measured-secret"

// measured sends events in batches of 2 to a handler, with a meter.
func measured(t *testing.T, limit int64, events int, handler http.HandlerFunc, opts ...Option) (*capacity.Meter, *observer.ObservedLogs) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	host, port, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	require.NoError(t, err)
	core, logs := observer.New(zapcore.DebugLevel)
	h, err := New(zap.New(core), append([]Option{
		WithHost(host), WithPort(port), WithToken(measuredToken), WithEnableTLS(false), WithEnableACK(false), WithBatchSize(2), WithWorkers(1),
	}, opts...)...)
	require.NoError(t, err)
	m := capacity.NewMeter(limit, clockwork.NewRealClock())
	h.Measure(m)
	for range events {
		require.NoError(t, h.WriteLog(t.Context(), output.LogRecord{Message: "a line of the log"}))
	}
	require.NoError(t, h.Stop(context.Background()))
	return m, logs
}

func TestMeterSeesEveryRequest(t *testing.T) {
	var got, wire atomic.Int64
	handler := func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.Add(1)
		wire.Add(int64(len(b)))
		_, _ = w.Write([]byte(`{"text":"Success","code":0}`))
	}
	for _, compression := range []string{"none", "gzip"} {
		got.Store(0)
		wire.Store(0)
		m, _ := measured(t, 1<<30, 6, handler, WithCompression(compression))
		totals := m.Totals()
		require.EqualValues(t, 3, totals.Requests)
		require.EqualValues(t, 6, totals.Sent.Events)
		require.Equal(t, wire.Load(), totals.Sent.WireBytes)
		require.Equal(t, compression == "none", totals.Sent.Bytes == totals.Sent.WireBytes)
		require.Equal(t, totals.Sent, totals.Accepted)
		require.Equal(t, totals.Sent, totals.Confirmed)
		require.Positive(t, totals.Busy)
		reason, _ := m.Stopped()
		require.Empty(t, reason)
	}
}

func TestNothingLeavesAfterTheMeterStops(t *testing.T) {
	const accepted = `{"text":"Success","code":0}`
	for name, c := range map[string]struct {
		status int
		body   string
		limit  int64
		want   capacity.StopReason
		detail string
	}{
		"data":        {200, accepted, 10, capacity.StopData, ""},
		"busy":        {503, `{"text":"Server is busy","code":9}`, 1 << 30, capacity.StopOverload, "Server is busy"},
		"429":         {429, `slow down`, 1 << 30, capacity.StopOverload, "429"},
		"proxy":       {503, `sorry`, 1 << 30, capacity.StopOverload, "503"},
		"nearly full": {200, `{"text":"Queue is nearing capacity","code":24}`, 1 << 30, capacity.StopOverload, "nearing capacity"},
		"full, echo":  {200, `{"text":"Queue is full for ` + measuredToken + `","code":24}`, 1 << 30, capacity.StopOverload, "full for [token]"},
		"index":       {400, `{"text":"Incorrect index","code":7}`, 1 << 30, capacity.StopError, "Incorrect index"},
		"echo":        {400, `{"text":"no such token ` + measuredToken + `","code":4}`, 1 << 30, capacity.StopError, "no such token [token]"},
	} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int64
			m, logs := measured(t, c.limit, 20, func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			})
			reason, detail := m.Stopped()
			require.Equal(t, c.want, reason)
			require.Contains(t, detail, c.detail)
			require.Zero(t, m.Totals().Open)
			if c.want == capacity.StopData {
				require.Zero(t, requests.Load())
			} else {
				require.EqualValues(t, 1, requests.Load())
			}
			for _, e := range logs.All() {
				for _, f := range e.Context {
					require.NotContains(t, f.String, measuredToken)
					if err, ok := f.Interface.(error); ok {
						require.NotContains(t, err.Error(), measuredToken)
					}
				}
			}
		})
	}
}

func TestTimeoutIsOverload(t *testing.T) {
	require.True(t, transportError(context.DeadlineExceeded).overload)
	require.False(t, transportError(io.ErrUnexpectedEOF).overload)
}

func TestMeterCountsAcknowledgedEventsOnly(t *testing.T) {
	serve := func(eventAnswer, ackAnswer string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == ackEndpoint {
				_, _ = w.Write([]byte(ackAnswer))
				return
			}
			_, _ = w.Write([]byte(eventAnswer))
		}
	}
	ack := []Option{WithEnableACK(true), WithACKPollInterval(time.Hour), WithACKTimeout(time.Hour), WithMaxRetries(0)}

	m, _ := measured(t, 1<<30, 2, serve(`{"text":"Success","code":0,"ackId":5}`, `{"acks":{"5":true}}`), ack...)
	require.EqualValues(t, 2, m.Totals().Confirmed.Events)

	m, _ = measured(t, 1<<30, 2, serve(`{"text":"Success","code":0,"ackId":5}`, `{"acks":{"5":false}}`), ack...)
	require.EqualValues(t, 2, m.Totals().Accepted.Events)
	require.Zero(t, m.Totals().Confirmed.Events)

	m, _ = measured(t, 1<<30, 2, serve(`{"text":"Success","code":0}`, `{}`), ack...)
	reason, detail := m.Stopped()
	require.Equal(t, capacity.StopError, reason)
	require.Contains(t, detail, "acknowledgment")
	require.Zero(t, m.Totals().Confirmed.Events, "accepted is not indexed")
}

func TestMeterCountsWhatIsTooLarge(t *testing.T) {
	m, _ := measured(t, 1<<30, 3, func(http.ResponseWriter, *http.Request) {}, WithMaxContentLength(10))
	require.EqualValues(t, 3, m.Totals().Skipped)
	require.Zero(t, m.Totals().Sent)
}

// TestNoPayloadIsKeptWithoutRetries pins that batches that are never sent again do not
// fill the memory while they wait for their acknowledgment.
func TestNoPayloadIsKeptWithoutRetries(t *testing.T) {
	for retries, kept := range map[int]bool{0: false, 1: true} {
		w := &worker{cfg: Config{maxRetries: retries}, tracker: newACKTracker()}
		w.await(7, []byte("payload"), nil)
		require.Equal(t, kept, w.tracker.pending[7].payload != nil)
	}
}

func TestACKEnabled(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		want   bool
		err    string
	}{
		"on":          {200, `{"acks":{"0":false}}`, true, ""},
		"off":         {400, `{"text":"ACK is disabled","code":14}`, false, ""},
		"unknown":     {404, `not found`, false, ""},
		"other 200":   {200, `<html>`, false, ""},
		"wrong token": {403, `{"text":"Invalid token ` + measuredToken + `","code":4}`, false, "Invalid token [token]"},
		"no login":    {401, ``, false, "401"},
		"busy":        {503, `{"text":"Server is busy","code":9}`, false, "Server is busy"},
		"throttled":   {429, ``, false, "429"},
		"an event":    {400, `{"text":"Event field is required","code":12}`, false, ""},
		"no channel":  {400, `{"text":"Data channel is missing","code":10}`, false, "Data channel is missing"},
		"token off":   {400, `{"text":"Token is disabled","code":22}`, false, "Token is disabled"},
		"other 400":   {400, `<html>`, false, "400"},
		"failed":      {500, `{"text":"Internal server error","code":8}`, false, "Internal server error"},
		"no server":   {502, `<html>`, false, "502"},
		"no answer":   {504, ``, false, "504"},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if r.URL.Path != ackEndpoint || r.Header.Get("Authorization") != "Splunk "+measuredToken ||
					r.Header.Get("X-Splunk-Request-Channel") == "" || !bytes.Equal(b, []byte(`{"acks":[0]}`)) {
					w.WriteHeader(http.StatusTeapot)
					return
				}
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer server.Close()
			client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} // #nosec G402 -- a test server
			on, err := ACKEnabled(t.Context(), client, server.URL, measuredToken)
			require.Equal(t, c.want, on)
			if c.err == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, c.err)
			require.NotContains(t, err.Error(), measuredToken)
		})
	}
	_, err := ACKEnabled(t.Context(), http.DefaultClient, "http://127.0.0.1:1", measuredToken)
	require.Error(t, err)
	_, err = ACKEnabled(t.Context(), http.DefaultClient, "http://bad host", measuredToken)
	require.Error(t, err)
}

// TestAdvice pins the settings for the exporter of the collector.
func TestAdvice(t *testing.T) {
	rec := capacity.Recommendation{Workers: 2, RequestEvents: 100, RequestBytes: 20000, RequestWireBytes: 5000}
	for compression, want := range map[string][]string{
		"gzip": {"disable_compression: false", "max_content_length_logs: 6250", "num_consumers: 2", "min_size: 100", "max_size: 100"},
		"none": {"disable_compression: true", "max_content_length_logs: 25000"},
	} {
		h, err := New(zap.NewNop(), WithHost("127.0.0.1"), WithPort("1"), WithToken("x"), WithCompression(compression), WithEnableACK(compression == "gzip"))
		require.NoError(t, err)
		traits := h.CapacityTraits()
		advice := strings.Join(traits.Advice(rec), "\n")
		for _, line := range want {
			require.Contains(t, advice, line)
		}
		require.Equal(t, compression == "gzip", strings.Contains(traits.Meaning, "acknowledged as indexed"))
		require.NoError(t, h.RaiseLoad(3))
		workers, _ := h.Load()
		require.Equal(t, 3, workers)
		require.NoError(t, h.Stop(context.Background()))
	}
}

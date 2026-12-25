package hec

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
)

// hecRequest is one event request as it arrived.
type hecRequest struct {
	header http.Header
	body   []byte
}

// recordingServer answers each event request with status and resp, and keeps
// the requests.
type recordingServer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []hecRequest
}

func newRecordingServer(t *testing.T, status int, resp string) *recordingServer {
	t.Helper()
	s := &recordingServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == ackEndpoint {
			_, _ = io.WriteString(w, `{"acks":{}}`)
			return
		}
		s.mu.Lock()
		s.reqs = append(s.reqs, hecRequest{header: r.Header.Clone(), body: body})
		s.mu.Unlock()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, resp)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *recordingServer) requests() []hecRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]hecRequest(nil), s.reqs...)
}

func gunzip(t *testing.T, body []byte) []byte {
	t.Helper()
	r, err := gzip.NewReader(bytes.NewReader(body))
	require.NoError(t, err)
	raw, err := io.ReadAll(r)
	require.NoError(t, err)
	return raw
}

// messages returns the raw events of an uncompressed body, in order.
func messages(t *testing.T, raw []byte) []string {
	t.Helper()
	var got []string
	dec := json.NewDecoder(bytes.NewReader(raw))
	for dec.More() {
		var e hecEvent
		require.NoError(t, dec.Decode(&e))
		got = append(got, e.Event.(string))
	}
	return got
}

// meter returns telemetry settings and a function that reads the send errors by
// their error_type.
func meter(t *testing.T) (embed.TelemetrySettings, func() map[string]int64) {
	t.Helper()
	tel, counter := counters(t)
	return tel, func() map[string]int64 { return counter("blitz.output.send_errors") }
}

// counters returns telemetry settings and a function that reads a counter by its
// error_type.
func counters(t *testing.T) (embed.TelemetrySettings, func(name string) map[string]int64) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	tel := embed.TelemetrySettings{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))}
	return tel, func(name string) map[string]int64 {
		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(context.Background(), &rm))
		got := map[string]int64{}
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				if m.Name != name {
					continue
				}
				for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
					kind, _ := dp.Attributes.Value("error_type")
					got[kind.AsString()] += dp.Value
				}
			}
		}
		return got
	}
}

// TestHEC_Gzip pins that a compressed request holds the bytes of the
// uncompressed one and says that it is gzip, with and without ACKs.
func TestHEC_Gzip(t *testing.T) {
	send := func(t *testing.T, ack bool, opts ...Option) hecRequest {
		s := newRecordingServer(t, http.StatusOK, `{"text":"Success","code":0,"ackId":1}`)
		h := newDeliveryHEC(t, s.URL, ack, append(opts, WithBatchSize(3))...)
		for i := range 3 {
			require.NoError(t, h.WriteLog(context.Background(), output.LogRecord{
				Message:  fmt.Sprintf("message %d", i),
				Metadata: output.LogRecordMetadata{Timestamp: time.Unix(1767225600, 0)},
			}))
		}
		require.NoError(t, h.Stop(context.Background()))
		require.Len(t, s.requests(), 1)
		return s.requests()[0]
	}
	for _, ack := range []bool{false, true} {
		t.Run(fmt.Sprintf("ack %t", ack), func(t *testing.T) {
			plain := send(t, ack)
			zipped := send(t, ack, WithCompression(config.HECCompressionGzip))
			require.Empty(t, plain.header.Get("Content-Encoding"))
			require.Equal(t, "gzip", zipped.header.Get("Content-Encoding"))
			require.Equal(t, "application/json", zipped.header.Get("Content-Type"))
			require.Equal(t, string(plain.body), string(gunzip(t, zipped.body)))
			require.Equal(t, ack, zipped.header.Get("X-Splunk-Request-Channel") != "")
		})
	}
}

// TestHEC_GzipResend pins that a batch sent again after its ACK timeout goes
// out as it did the first time.
func TestHEC_GzipResend(t *testing.T) {
	s := newRecordingServer(t, http.StatusOK, `{"text":"Success","code":0,"ackId":1}`)
	h := newDeliveryHEC(t, s.URL, true, WithCompression(config.HECCompressionGzip),
		WithACKPollInterval(10*time.Millisecond), WithACKTimeout(20*time.Millisecond), WithMaxRetries(1))
	defer func() { _ = h.Stop(context.Background()) }()
	require.False(t, writeHeld(t, h)())

	reqs := s.requests()
	require.Len(t, reqs, 2)
	require.Equal(t, reqs[0], reqs[1])
	require.Equal(t, []string{"x"}, messages(t, gunzip(t, reqs[1].body)))
}

// testMessages returns events that compress well, badly, and in turn.
func testMessages(n int) map[string][]string {
	rng := rand.New(rand.NewSource(1))
	noise := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(' ' + 1 + rng.Intn(94))
		}
		return string(b)
	}
	sets := map[string][]string{}
	for i := range n {
		sets["alike"] = append(sets["alike"], fmt.Sprintf("%06d GET /index.html 200", i))
		sets["noise"] = append(sets["noise"], noise(1+rng.Intn(400)))
		mixed := noise(100)
		if i%2 == 0 {
			mixed = strings.Repeat("a", 3000)
		}
		sets["mixed"] = append(sets["mixed"], fmt.Sprintf("%06d %s", i, mixed))
	}
	return sets
}

// TestHEC_MaxContentLength pins that no request is larger than the limit as it
// goes over the wire, and that a batch over the limit arrives whole and in
// order in several requests.
func TestHEC_MaxContentLength(t *testing.T) {
	for name, msgs := range testMessages(400) {
		for _, compression := range []string{config.HECCompressionNone, config.HECCompressionGzip} {
			for _, limit := range []int{4000, 5001, 20000} {
				t.Run(fmt.Sprintf("%s %s %d", name, compression, limit), func(t *testing.T) {
					s := newRecordingServer(t, http.StatusOK, `{"text":"Success","code":0}`)
					h := newDeliveryHEC(t, s.URL, false, WithBatchSize(len(msgs)),
						WithCompression(compression), WithMaxContentLength(limit))
					for _, m := range msgs {
						require.NoError(t, h.WriteLog(context.Background(), output.LogRecord{Message: m}))
					}
					require.NoError(t, h.Stop(context.Background()))

					var got []string
					sent := 0
					for _, r := range s.requests() {
						require.LessOrEqual(t, len(r.body), limit)
						sent += len(r.body)
						raw := r.body
						if compression == config.HECCompressionGzip {
							raw = gunzip(t, raw)
						}
						got = append(got, messages(t, raw)...)
					}
					require.Equal(t, msgs, got)
					// Every request but the last is full to within one event.
					require.LessOrEqual(t, len(s.requests()), sent/(limit-3500)+1)
				})
			}
		}
	}
}

// TestHEC_MaxContentLengthExact pins the edges of the limit for one event: it
// goes out at its exact size, and is dropped when the limit is a byte less.
func TestHEC_MaxContentLengthExact(t *testing.T) {
	for _, compression := range []string{config.HECCompressionNone, config.HECCompressionGzip} {
		t.Run(compression, func(t *testing.T) {
			for name, msgs := range testMessages(20) {
				for _, m := range msgs {
					raw, ends := []byte(m), []int{len(m)}
					unlimited, n, _ := newBodyBuilder(compression, 0).next(raw, 0, ends)
					require.Equal(t, 1, n)
					size := len(unlimited)

					body, n, _ := newBodyBuilder(compression, size).next(raw, 0, ends)
					require.Equal(t, 1, n, name)
					require.Equal(t, unlimited, body, name)

					body, n, need := newBodyBuilder(compression, size-1).next(raw, 0, ends)
					require.Zero(t, n, name)
					require.Empty(t, body, name)
					require.Equal(t, size, need, name)
				}
			}
		})
	}
}

// TestBodyBuilder_EveryLimit walks the limit over a batch, so that requests end
// at every point of the compressed stream.
func TestBodyBuilder_EveryLimit(t *testing.T) {
	for name, msgs := range testMessages(60) {
		t.Run(name, func(t *testing.T) {
			var raw []byte
			var ends []int
			for _, m := range msgs {
				raw = append(raw, m...)
				ends = append(ends, len(raw))
			}
			for limit := 500; limit < 6000; limit += 7 {
				b := newBodyBuilder(config.HECCompressionGzip, limit)
				var got []byte
				for start, rest := 0, ends; len(rest) > 0; {
					body, n, _ := b.next(raw, start, rest)
					require.NotZero(t, n)
					require.LessOrEqual(t, len(body), limit)
					got = append(got, gunzip(t, body)...)
					start, rest = rest[n-1], rest[n:]
				}
				require.Equal(t, raw, got)
			}
		})
	}
}

// TestHEC_EventTooLarge pins that an event that does not fit in a request by
// itself is dropped and counted as an error, and that the events around it
// still go out.
func TestHEC_EventTooLarge(t *testing.T) {
	noise := testMessages(200)["noise"]
	for _, compression := range []string{config.HECCompressionNone, config.HECCompressionGzip} {
		for name, large := range map[string]int{"first": 0, "middle": 1, "last": 2} {
			t.Run(compression+" "+name, func(t *testing.T) {
				s := newRecordingServer(t, http.StatusOK, `{"text":"Success","code":0}`)
				tel, sendErrors := meter(t)
				h := newDeliveryHEC(t, s.URL, false, WithBatchSize(3), WithTelemetry(tel),
					WithCompression(compression), WithMaxContentLength(1000))
				permits := make([]count.Permit, 3)
				var want []string
				for i := range permits {
					msg := fmt.Sprintf("small %d", i)
					if i == large {
						msg = strings.Join(noise, "")
					} else {
						want = append(want, msg)
					}
					ctx, p := counttest.Held(t)
					require.NoError(t, h.WriteLog(ctx, output.LogRecord{Message: msg}))
					p.Commit()
					permits[i] = p
				}
				require.NoError(t, h.Stop(context.Background()))

				var got []string
				for _, r := range s.requests() {
					require.LessOrEqual(t, len(r.body), 1000)
					raw := r.body
					if compression == config.HECCompressionGzip {
						raw = gunzip(t, raw)
					}
					got = append(got, messages(t, raw)...)
				}
				require.Equal(t, want, got)
				for i, p := range permits {
					require.True(t, counttest.Settled(p))
					require.Equal(t, i != large, p.Delivered())
				}
				require.Equal(t, map[string]int64{"event_too_large": 1}, sendErrors())
			})
		}
	}
}

// TestHEC_SplitSettlesPerRequest pins that each record settles with the request
// that held it, not with its batch.
func TestHEC_SplitSettlesPerRequest(t *testing.T) {
	var mu sync.Mutex
	n := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		n++
		if n == 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"text":"Server is busy","code":9}`)
			return
		}
		_, _ = io.WriteString(w, `{"text":"Success","code":0}`)
	}))
	defer server.Close()
	tel, sendErrors := meter(t)
	// Two of these events do not fit in one request.
	h := newDeliveryHEC(t, server.URL, false, WithBatchSize(3), WithMaxContentLength(1000), WithTelemetry(tel))
	permits := make([]count.Permit, 3)
	for i := range permits {
		ctx, p := counttest.Held(t)
		require.NoError(t, h.WriteLog(ctx, output.LogRecord{Message: strings.Repeat("a", 600)}))
		p.Commit()
		permits[i] = p
	}
	require.NoError(t, h.Stop(context.Background()))
	for i, p := range permits {
		require.True(t, counttest.Settled(p))
		require.Equal(t, i != 1, p.Delivered())
	}
	require.Equal(t, map[string]int64{"hec_9": 1}, sendErrors())
}

// TestHEC_SendErrorType pins the error_type of each way a request can fail,
// for a first send and for a resend.
func TestHEC_SendErrorType(t *testing.T) {
	hold := make(chan struct{})
	defer close(hold)
	respond := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		want    string
	}{
		"HEC code":                      {respond(http.StatusForbidden, `{"text":"Invalid token","code":4}`), "hec_4"},
		"HEC code in a 200":             {respond(http.StatusOK, `{"text":"No data","code":5}`), "hec_5"},
		"unknown HEC code":              {respond(http.StatusBadRequest, `{"text":"?","code":123456}`), "hec_other"},
		"negative HEC code":             {respond(http.StatusBadRequest, `{"text":"?","code":-1}`), "hec_other"},
		"near capacity code in a 503":   {respond(http.StatusServiceUnavailable, `{"text":"?","code":24}`), "hec_24"},
		"status without a code":         {respond(http.StatusBadGateway, `{"message":"bad gateway"}`), "http_502"},
		"status with HTML":              {respond(http.StatusRequestEntityTooLarge, `<html>proxy</html>`), "http_413"},
		"status out of the known range": {respond(799, ``), "http_other"},
		"200 with HTML":                 {respond(http.StatusOK, `<html>proxy</html>`), "invalid_response"},
		"no answer":                     {func(_ http.ResponseWriter, r *http.Request) { _, _ = io.ReadAll(r.Body); <-hold }, "timeout"},
		"answer that stops": {func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			_, _ = io.WriteString(w, `{"text":`)
			w.(http.Flusher).Flush()
			<-hold
		}, "timeout"},
		"connection dropped": {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, "transport"},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			t.Cleanup(server.CloseClientConnections)
			tel, sendErrors := meter(t)
			m, err := newHECMetrics(tel)
			require.NoError(t, err)
			timeout := 30 * time.Second // A busy computer has to get the answer in time.
			if tc.want == "timeout" {
				timeout = 300 * time.Millisecond
			}
			w := &worker{logger: zap.NewNop(), load: newLoad(1, 1), cfg: Config{token: "tok"}, bodies: newBodyBuilder("", 0), metrics: m, baseURL: server.URL, ctx: context.Background(),
				httpClient: &http.Client{Timeout: timeout}, resendCh: make(chan resendItem, 1), resendsDone: make(chan struct{})}

			ctx, p := counttest.Held(t)
			item := newHECItem(ctx, output.LogRecord{Message: "x"})
			p.Commit()
			w.sendBatch([]hecItem{item})
			require.True(t, counttest.Settled(p))
			require.False(t, p.Delivered())
			require.Equal(t, map[string]int64{tc.want: 1}, sendErrors())

			w.resendCh <- resendItem{payload: []byte(`{"event":"x"}`)}
			close(w.resendCh)
			w.processResends()
			require.Equal(t, map[string]int64{tc.want: 2}, sendErrors())
		})
	}
}

// TestHEC_InvalidURL pins that a host no request can be made for counts as a
// failed send.
func TestHEC_InvalidURL(t *testing.T) {
	tel, sendErrors := meter(t)
	h := newDeliveryHEC(t, "http://bad host:1", false, WithTelemetry(tel))
	defer func() { _ = h.Stop(context.Background()) }()
	require.False(t, writeHeld(t, h)())
	require.Equal(t, map[string]int64{"transport": 1}, sendErrors())
}

// TestHEC_NearCapacityIsAccepted pins that the codes with which Splunk accepts a
// request and warns about its queues do not count as a failure.
func TestHEC_NearCapacityIsAccepted(t *testing.T) {
	for _, code := range []int{24, 25} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			s := newRecordingServer(t, http.StatusOK, fmt.Sprintf(`{"text":"approaching capacity","code":%d}`, code))
			tel, sendErrors := meter(t)
			h := newDeliveryHEC(t, s.URL, false, WithTelemetry(tel))
			defer func() { _ = h.Stop(context.Background()) }()
			require.True(t, writeHeld(t, h)())
			require.Empty(t, sendErrors())
		})
	}
}

// TestHEC_RequestOptionValidation pins the bounds of the request options.
func TestHEC_RequestOptionValidation(t *testing.T) {
	base := []Option{WithHost("h"), WithPort("1"), WithToken("t")}
	_, err := New(zap.NewNop(), append(base, WithCompression("zstd"))...)
	require.ErrorContains(t, err, "compression")
	for _, size := range []int{-1, config.MaxHECMaxContentLength + 1} {
		_, err = New(zap.NewNop(), append(base, WithMaxContentLength(size))...)
		require.ErrorContains(t, err, "max content length")
	}
}

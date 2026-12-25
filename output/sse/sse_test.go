package sse

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/internal/push"
	"github.com/observiq/blitz/internal/push/pushtest"
	"github.com/observiq/blitz/output"
	"github.com/observiq/blitz/telemetry"
)

const (
	patience = 10 * time.Second
	tick     = 5 * time.Millisecond
)

func TestTheAdapterKeepsTheContract(t *testing.T) {
	pushtest.Contract(t, func(t *testing.T) pushtest.Subject {
		a, err := newAdapter(t.Context(), "127.0.0.1:0", "/events", embed.TelemetrySettings{})
		require.NoError(t, err)
		return pushtest.Subject{Adapter: a, Dial: func(context.Context) (pushtest.Client, error) {
			return dial(a.listener.Addr().String())
		}}
	})
}

// stream is an HTTP client that reads the event stream.
type stream struct {
	*http.Response
	leave context.CancelFunc
	r     *bufio.Reader
}

func dial(addr string) (*stream, error) {
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/events", nil)
	if err != nil {
		cancel()
		return nil, err
	}
	resp, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
	if err != nil {
		cancel()
		return nil, err
	}
	return &stream{Response: resp, leave: cancel, r: bufio.NewReader(resp.Body)}, nil
}

// Next returns the bytes of one event.
func (s *stream) Next() ([]byte, error) {
	var event []byte
	for {
		line, err := s.r.ReadBytes('\n')
		event = append(event, line...)
		if err != nil {
			return event, err
		}
		if len(line) == 1 {
			return event, nil
		}
	}
}

func (s *stream) Close() error {
	s.leave()
	return s.Body.Close()
}

func frame(t *testing.T, message string) string {
	t.Helper()
	f, err := (*adapter)(nil).Encode(t.Context(), &push.Message{Log: &embed.LogRecord{Message: message}})
	require.NoError(t, err)
	return string(f)
}

func TestFrames(t *testing.T) {
	for message, want := range map[string]string{
		"plain":            "data: plain\n\n",
		"":                 "data: \n\n",
		" leading":         "data:  leading\n\n",
		"a\nb":             "data: a\ndata: b\n\n",
		"a\r\nb\rc":        "data: a\ndata: b\ndata: c\n\n",
		"end\n":            "data: end\ndata: \n\n",
		"\n\n":             "data: \ndata: \ndata: \n\n",
		"\r\r\n":           "data: \ndata: \ndata: \n\n",
		"event: x\n: y":    "data: event: x\ndata: : y\n\n",
		"\ufeffmark":       "data: \ufeffmark\n\n",
		"bad \xff\xfe utf": "data: bad \ufffd utf\n\n",
	} {
		require.Equal(t, want, frame(t, message), "%q", message)
	}
	_, err := (*adapter)(nil).Encode(t.Context(), &push.Message{Metric: &embed.MetricPoint{}})
	require.ErrorIs(t, err, errLogsOnly)
}

// parse reads a stream as section 9.2.6 of the standard says, and returns the data of
// each event.
func parse(stream string) (events []string) {
	stream = strings.TrimPrefix(stream, "\ufeff")
	stream = strings.ReplaceAll(strings.ReplaceAll(stream, "\r\n", "\n"), "\r", "\n")
	var data strings.Builder
	for line := range strings.Lines(stream) {
		line = strings.TrimSuffix(line, "\n")
		if line == "" {
			if data.Len() > 0 {
				events = append(events, strings.TrimSuffix(data.String(), "\n"))
			}
			data.Reset()
			continue
		}
		name, value, _ := strings.Cut(line, ":")
		if name == "data" {
			data.WriteString(strings.TrimPrefix(value, " ") + "\n")
		}
	}
	return events
}

func FuzzAClientReadsTheMessage(f *testing.F) {
	for _, m := range []string{"plain", "", " a", "\n", "a\r\nb\r", "\r\r\n", "data: x\n\nid: 1", "\ufeff", "\x00", "\xff"} {
		f.Add(m)
	}
	f.Fuzz(func(t *testing.T, message string) {
		want := strings.ReplaceAll(strings.ReplaceAll(message, "\r\n", "\n"), "\r", "\n")
		want = strings.ToValidUTF8(want, "\ufffd")
		require.Equal(t, []string{want, "next"}, parse(frame(t, message)+frame(t, "next")))
	})
}

func start(t *testing.T, tel embed.TelemetrySettings) *Output {
	t.Helper()
	o, err := New(t.Context(), "127.0.0.1:0", "/events", tel)
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		defer cancel()
		require.NoError(t, o.Stop(ctx))
	})
	return o
}

// startJoined is start for a test that needs all of its clients to get a log. join returns
// a client that gets every log from now on, which is a moment after it has the response.
func startJoined(t *testing.T, tel embed.TelemetrySettings) (o *Output, join func() *stream) {
	t.Helper()
	a, err := newAdapter(t.Context(), "127.0.0.1:0", "/events", tel)
	require.NoError(t, err)
	joined := make(chan struct{}, 10)
	hub, err := push.Start(t.Context(), a, push.HubOptions{Telemetry: tel, Hooks: push.Hooks{OnTransition: func(_ *push.Conn, _, to push.State) {
		if to == push.StateActive {
			joined <- struct{}{}
		}
	}}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Stop(context.Background()) })
	return &Output{adapter: a, hub: hub}, func() *stream {
		t.Helper()
		c, err := dial(a.listener.Addr().String())
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })
		<-joined
		return c
	}
}

func TestTheResponseIsAnEventStream(t *testing.T) {
	o := start(t, embed.TelemetrySettings{})
	c, err := dial(o.Addr())
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	require.Equal(t, http.StatusOK, c.StatusCode)
	require.Equal(t, "text/event-stream", c.Header.Get("Content-Type"))
	require.Equal(t, "no-store", c.Header.Get("Cache-Control"))
	// Pages of other origins must not read the stream.
	require.Empty(t, c.Header.Values("Access-Control-Allow-Origin"))
}

func TestOnlyTheStreamIsServed(t *testing.T) {
	o := start(t, embed.TelemetrySettings{})
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodGet, "/", "", http.StatusNotFound},
		{http.MethodGet, "/events/", "", http.StatusNotFound},
		{http.MethodPost, "/events", "", http.StatusMethodNotAllowed},
		{http.MethodGet, "/events", "a body", http.StatusBadRequest},
	} {
		req, err := http.NewRequest(tc.method, "http://"+o.Addr()+tc.path, strings.NewReader(tc.body))
		require.NoError(t, err)
		resp, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, tc.status, resp.StatusCode, "%+v", tc)
		if tc.status == http.StatusMethodNotAllowed {
			require.Equal(t, http.MethodGet, resp.Header.Get("Allow"))
		}
	}
	require.Zero(t, o.adapter.clients.Load())
}

func TestTheServerHasLimits(t *testing.T) {
	o := start(t, embed.TelemetrySettings{})
	require.Equal(t, 5*time.Second, o.adapter.server.ReadHeaderTimeout)

	// The request line and the headers have 8 KiB together, and not one byte more.
	for size, status := range map[int]string{8 << 10: " 404 ", 8<<10 + 1: " 431 "} {
		conn, err := net.Dial("tcp", o.Addr())
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		begin, end := "GET / HTTP/1.1\r\nHost: x\r\nX: ", "\r\n\r\n"
		_, _ = io.WriteString(conn, begin+strings.Repeat("x", size-len(begin)-len(end))+end)
		answer, err := bufio.NewReader(conn).ReadString('\n')
		require.NoError(t, err)
		require.Contains(t, answer, status, "%d bytes", size)
	}

	// Each connection is for one request.
	other, err := net.Dial("tcp", o.Addr())
	require.NoError(t, err)
	defer func() { _ = other.Close() }()
	_, _ = io.WriteString(other, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(other), nil)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.True(t, resp.Close)
}

// A client that connects and asks for nothing cannot hold the stop for long.
func TestASilentClientDoesNotHoldTheStop(t *testing.T) {
	o, err := New(t.Context(), "127.0.0.1:0", "/events", embed.TelemetrySettings{})
	require.NoError(t, err)
	conn, err := net.Dial("tcp", o.Addr())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	begin := time.Now()
	require.NoError(t, o.Stop(ctx))
	require.Less(t, time.Since(begin), 4*time.Second, "the server waits five seconds by itself")
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(time.Second))) // The server has closed it already.
	_, err = conn.Read(make([]byte, 1))
	var timeout net.Error
	require.False(t, err == nil || errors.As(err, &timeout) && timeout.Timeout(), "the connection is still open")
}

func TestARequestDuringTheStopIsRefused(t *testing.T) {
	a, err := newAdapter(t.Context(), "127.0.0.1:0", "/events", embed.TelemetrySettings{})
	require.NoError(t, err)
	hub, err := push.Start(t.Context(), a, push.HubOptions{})
	require.NoError(t, err)
	require.NoError(t, hub.Stop(t.Context())) // The first part of the stop, with the server still there.
	c, err := dial(a.listener.Addr().String())
	require.NoError(t, err)
	require.Equal(t, http.StatusServiceUnavailable, c.StatusCode)
	require.NoError(t, c.Close())
	require.NoError(t, a.Stop(t.Context()))
}

// connected starts an adapter with one client, and returns the connection of the hub too.
func connected(t *testing.T, tel embed.TelemetrySettings) (*push.Hub, *push.Conn, *stream) {
	t.Helper()
	a, err := newAdapter(t.Context(), "127.0.0.1:0", "/events", tel)
	require.NoError(t, err)
	conns := make(chan *push.Conn, 1)
	hub, err := push.Start(t.Context(), a, push.HubOptions{Hooks: push.Hooks{OnTransition: func(c *push.Conn, _, to push.State) {
		if to == push.StateActive {
			conns <- c
		}
	}}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Stop(context.Background()) })
	client, err := dial(a.listener.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	select {
	case c := <-conns:
		return hub, c, client
	case <-time.After(patience):
		require.FailNow(t, "no connection")
		return nil, nil, nil
	}
}

func TestADrainedStreamEndsInOrder(t *testing.T) {
	hub, conn, client := connected(t, embed.TelemetrySettings{})
	require.NoError(t, hub.ConsumeLogs(t.Context(), []embed.LogRecord{{Message: "last"}}))
	require.True(t, conn.Drain())
	event, err := client.Next()
	require.NoError(t, err)
	require.Equal(t, "data: last\n\n", string(event))
	rest, err := io.ReadAll(client.r)
	require.NoError(t, err, "the response was cut off")
	require.Empty(t, rest)
}

func TestClosingAConnectionFreesItsWrite(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	hub, conn, _ := connected(t, embed.TelemetrySettings{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))})
	large := []embed.LogRecord{{Message: strings.Repeat("x", 1<<20)}}
	// On a busy computer a record can take too long although there is room for it.
	for i, stuck := 0, 0; stuck < 3; i++ {
		require.Less(t, i, 300, "the client does not read, and nobody waited for it")
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		err := hub.ConsumeLogs(ctx, large)
		cancel()
		stuck++
		if err == nil {
			stuck = 0
		}
	}
	require.Zero(t, sums(t, reader)["blitz.output.send_errors"])
	require.True(t, conn.Close())
	require.Eventually(t, func() bool { return sums(t, reader)["blitz.output.send_errors"] == 1 }, patience, tick, "the write is still stuck")
}

func TestAnAddressThatIsTaken(t *testing.T) {
	o := start(t, embed.TelemetrySettings{})
	_, err := New(t.Context(), o.Addr(), "/events", embed.TelemetrySettings{})
	require.ErrorContains(t, err, "sse output: listen tcp "+o.Addr())
}

func TestItIsALogOutput(t *testing.T) {
	o := start(t, embed.TelemetrySettings{})
	require.Equal(t, []telemetry.Type{telemetry.Logs}, o.SupportedTelemetry())
	c, err := dial(o.Addr())
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	ctx, permit := counttest.Held(t)
	require.NoError(t, o.WriteLog(ctx, output.LogRecord{Message: "hello"}))
	permit.Commit()
	event, err := c.Next()
	require.NoError(t, err)
	require.Equal(t, "data: hello\n\n", string(event))
	require.True(t, counttest.Settled(permit))
	require.True(t, permit.Delivered())
}

// sums returns the metrics of the sse output by name. Counters are sums, histograms are
// the number of their values.
func sums(t *testing.T, reader sdkmetric.Reader) map[string]float64 {
	t.Helper()
	var all metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &all))
	found := map[string]float64{}
	for _, scope := range all.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range data.DataPoints {
					found[m.Name] += float64(p.Value)
				}
			case metricdata.Sum[float64]:
				for _, p := range data.DataPoints {
					found[m.Name] += p.Value
				}
			case metricdata.Gauge[int64]:
				for _, p := range data.DataPoints {
					kind, _ := p.Attributes.Value("output_type")
					require.Equal(t, "sse", kind.AsString())
					found[m.Name] += float64(p.Value)
				}
			case metricdata.Histogram[int64]:
				for _, p := range data.DataPoints {
					found[m.Name] += float64(p.Sum)
				}
			case metricdata.Histogram[float64]:
				for _, p := range data.DataPoints {
					found[m.Name] += float64(p.Count)
				}
			}
		}
	}
	return found
}

func TestMetrics(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	o, join := startJoined(t, embed.TelemetrySettings{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))})
	require.NoError(t, o.WriteLog(t.Context(), output.LogRecord{Message: "for nobody"}))
	client, _ := join(), join()
	ctx, permit := counttest.Held(t)
	require.NoError(t, o.WriteLog(ctx, output.LogRecord{Message: "four"}))
	permit.Commit()
	require.True(t, counttest.Settled(permit))
	require.Eventually(t, func() bool { return sums(t, reader)["blitz.output.request_latency"] == 2 }, patience, tick)
	got := sums(t, reader)
	require.EqualValues(t, 2, got["blitz.output.entries_received"])
	require.EqualValues(t, 2, got["blitz.output.entry_rate"], "once for each client")
	require.EqualValues(t, 2*len("data: four\n\n"), got["blitz.output.request_size"])
	require.EqualValues(t, 2, got["blitz.push.connections"])
	require.Zero(t, got["blitz.output.send_errors"])
	require.NoError(t, client.Close())
	require.Eventually(t, func() bool { return sums(t, reader)["blitz.push.connections"] == 1 }, patience, tick)
}

// A client that does not read is disconnected after five seconds. The generator and the
// other clients go on.
func TestAStuckClientIsDisconnected(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	core, logged := observer.New(zap.WarnLevel)
	o, join := startJoined(t, embed.TelemetrySettings{Logger: zap.New(core), MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))})
	stuck, other := join(), join()
	var read atomic.Int64
	last := make(chan string, 1)
	go func() {
		for {
			event, err := other.Next()
			if err != nil {
				return
			}
			read.Add(1)
			if len(event) < 100 {
				last <- string(event)
			}
		}
	}()

	large := strings.Repeat("x", 1<<20)
	written := 0
	begin := time.Now()
	for sums(t, reader)["blitz.push.connections"] == 2 {
		require.Less(t, written, 300, "the client does not read, and nobody waited for it")
		begin = time.Now()
		require.NoError(t, o.WriteLog(context.Background(), output.LogRecord{Message: large}))
		written++
	}
	require.InDelta(t, 5, time.Since(begin).Seconds(), 1)
	// Both are counted once the connection is gone.
	require.Eventually(t, func() bool { return sums(t, reader)["blitz.push.entries_dropped"] == 1 }, patience, tick)
	require.Eventually(t, func() bool { return sums(t, reader)["blitz.output.send_errors"] == 1 }, patience, tick, "the one in its hands")
	require.Eventually(t, func() bool { return logged.FilterMessage("an sse client did not read, and is disconnected").Len() == 1 }, patience, tick)

	require.NoError(t, o.WriteLog(context.Background(), output.LogRecord{Message: "later"}))
	require.Equal(t, "data: later\n\n", <-last)
	require.EqualValues(t, written+1, read.Load(), "the other client has everything")

	// The client sees a break, and not the end of the stream.
	var err error
	for err == nil {
		_, err = stuck.Next()
	}
	require.NotErrorIs(t, err, io.EOF)

	again := join()
	require.Eventually(t, func() bool { return sums(t, reader)["blitz.push.connections"] == 2 }, patience, tick)
	require.NoError(t, o.WriteLog(context.Background(), output.LogRecord{Message: "again"}))
	event, err := again.Next()
	require.NoError(t, err)
	require.Equal(t, "data: again\n\n", string(event))
}

// A client that does not read misses the record on which a generator gives up earlier. If
// it reads again in time, it stays connected and gets the later ones.
func TestAClientThatIsSlowForTooLongMissesARecord(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	o := start(t, embed.TelemetrySettings{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))})
	c, err := dial(o.Addr())
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	large := strings.Repeat("x", 1<<20)
	written := 0
	var permit count.Permit
	for {
		require.Less(t, written, 300, "the client does not read, and nobody waited for it")
		var held context.Context
		held, permit = counttest.Held(t)
		ctx, cancel := context.WithTimeout(held, 200*time.Millisecond)
		err := o.WriteLog(ctx, output.LogRecord{Message: large})
		cancel()
		permit.Commit()
		if err != nil {
			require.ErrorIs(t, err, context.DeadlineExceeded)
			break
		}
		written++
	}
	require.True(t, counttest.Settled(permit))
	require.False(t, permit.Delivered())
	got := sums(t, reader)
	require.EqualValues(t, 1, got["blitz.push.entries_dropped"])
	require.EqualValues(t, 1, got["blitz.push.connections"])

	last := make(chan error, 1)
	go func() { last <- o.WriteLog(context.Background(), output.LogRecord{Message: "later"}) }()
	for range written {
		event, err := c.Next()
		require.NoError(t, err)
		require.True(t, bytes.Equal(event, []byte("data: "+large+"\n\n")))
	}
	event, err := c.Next()
	require.NoError(t, err)
	require.Equal(t, "data: later\n\n", string(event))
	require.NoError(t, <-last)
}

// noSocket is a response that cannot be written.
type noSocket struct{ http.ResponseWriter }

func (noSocket) Write([]byte) (int, error) { return 0, net.ErrClosed }

func TestAFailedWriteIsAnError(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	o := start(t, embed.TelemetrySettings{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))})
	require.ErrorIs(t, o.adapter.write(noSocket{}, nil, []byte("x")), net.ErrClosed)
	require.EqualValues(t, 1, sums(t, reader)["blitz.output.send_errors"])
}

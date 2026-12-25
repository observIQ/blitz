package sse

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/internal/push"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
)

// messages is the text of the events in a stream, without the frame around each.
type messages struct {
	body io.ReadCloser
	r    *bufio.Reader
	rest []byte
}

func (m *messages) Close() error { return m.body.Close() }

func (m *messages) Read(p []byte) (int, error) {
	for len(m.rest) == 0 {
		line, err := m.r.ReadString('\n')
		if err != nil {
			return 0, err
		}
		if text, ok := strings.CutPrefix(line, "data: "); ok {
			m.rest = []byte(text)
		}
	}
	n := copy(p, m.rest)
	m.rest = m.rest[n:]
	return n, nil
}

// inMemory returns an output that the clients of ln reach.
func inMemory(t *testing.T, ln net.Listener) *Output {
	t.Helper()
	a, err := newAdapter(t.Context(), "127.0.0.1:0", "/", embed.TelemetrySettings{})
	require.NoError(t, err)
	require.NoError(t, a.listener.Close())
	a.listener = ln
	hub, err := push.Start(t.Context(), a, push.HubOptions{})
	require.NoError(t, err)
	return &Output{adapter: a, hub: hub}
}

func TestCapacityLimit(t *testing.T) {
	const limit = 2000
	synctest.Test(t, func(t *testing.T) {
		ln := capacitytest.Listen()
		o := inMemory(t, ln)
		client := &http.Client{Transport: &http.Transport{DialContext: ln.DialContext}}
		resp, err := client.Get("http://memory/")
		require.NoError(t, err)
		l := &capacitytest.Reader{Schedule: capacitytest.Schedule{Limit: limit}}
		l.Start(t, &messages{body: resp.Body, r: bufio.NewReader(resp.Body)})
		// So long that a connection has only a small part of a step in its buffers. While
		// they fill, Blitz sends more than the client reads.
		const size = 15_000
		line := output.LogRecord{Message: strings.Repeat("x", size)}
		r := capacitytest.Run{Output: o, Write: func(ctx context.Context) error { return o.WriteLog(ctx, line) }}.Measure(t)
		capacitytest.RequireLimit(t, limit, capacity.ProofWritten, r)
		require.Equal(t, capacity.StopPlateau, r.StopReason)
		require.EqualValues(t, r.Sent.Events*size, r.Sent.Bytes)
		require.Eventually(t, func() bool { return l.Lines.Load() == r.Sent.Events }, 30*time.Second, 5*time.Millisecond)
	})
}

// TestTheEndTakesNoLogBack ends the measurement between the count of a log and the moment
// that the client gets it. The report counts the log as sent, so the client has to get it.
func TestTheEndTakesNoLogBack(t *testing.T) {
	o, err := New(t.Context(), "127.0.0.1:0", "/events", embed.TelemetrySettings{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = o.Stop(context.Background()) })
	m := capacity.NewMeter(1<<20, clockwork.NewRealClock())
	o.Measure(m)
	client, err := dial(o.Addr())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 20 {
		require.NoError(t, o.WriteLog(ctx, output.LogRecord{Message: "x"}))
		event, err := client.Next()
		require.NoError(t, err)
		require.Equal(t, "data: x\n\n", string(event))
	}
	require.Equal(t, m.Totals().Sent, m.Totals().Confirmed)

	// Without a client there is nobody to wait for.
	require.NoError(t, client.Close())
	require.Eventually(t, func() bool { return o.adapter.present.Load() == 0 }, patience, tick)
	start := time.Now()
	require.ErrorIs(t, o.WriteLog(ctx, output.LogRecord{Message: "x"}), errNoClient)
	require.Less(t, time.Since(start), headerTime)
}

// TestAStuckClientEndsAWrite pins that a write ends with its deadline, which is an overload,
// and after the end of the measurement once the client is disconnected.
func TestAStuckClientEndsAWrite(t *testing.T) {
	t.Parallel()
	o, err := New(t.Context(), "127.0.0.1:0", "/events", embed.TelemetrySettings{})
	require.NoError(t, err)
	m := capacity.NewMeter(1<<40, clockwork.NewRealClock())
	o.Measure(m)
	client, err := dial(o.Addr()) // It reads nothing.
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = client.Close()
		_ = o.Stop(context.Background())
	})
	large := output.LogRecord{Message: strings.Repeat("x", 100_000)}
	for err == nil {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		err = o.WriteLog(ctx, large)
		cancel()
	}
	require.ErrorIs(t, err, context.DeadlineExceeded)
	reason, _ := m.Stopped()
	require.Equal(t, capacity.StopOverload, reason)

	o.Measure(capacity.NewMeter(1<<40, clockwork.NewRealClock()))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	start := time.Now()
	err = o.WriteLog(ctx, large)
	require.ErrorIs(t, err, push.ErrStuck)
	require.InDelta(t, 5, time.Since(start).Seconds(), 1)
	reason, _ = m.Stopped()
	require.Equal(t, capacity.StopOverload, reason)
}

func TestRecordsAfterTheEnd(t *testing.T) {
	ended := capacitytest.NewEnded()
	o, err := New(t.Context(), "127.0.0.1:0", "/events", ended.Tel)
	require.NoError(t, err)
	t.Cleanup(func() { _ = o.Stop(context.Background()) })
	ended.Require(t, o, func(ctx context.Context) error { return o.WriteLog(ctx, output.LogRecord{Message: "x"}) }, func() {},
		"blitz.output.entries_received")
}

func TestCapacityErrors(t *testing.T) {
	t.Run("nobody connects", func(t *testing.T) {
		t.Parallel()
		o, err := New(t.Context(), "127.0.0.1:0", "/", embed.TelemetrySettings{})
		require.NoError(t, err)
		r := capacitytest.Run{Output: o, Write: func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			defer cancel()
			return o.WriteLog(ctx, output.LogRecord{Message: "x"})
		}}.Measure(t)
		require.Equal(t, capacity.StopError, r.StopReason)
		require.Contains(t, r.StopDetail, "no client is connected")
	})
	t.Run("the client leaves", func(t *testing.T) {
		t.Parallel()
		o, err := New(t.Context(), "127.0.0.1:0", "/", embed.TelemetrySettings{})
		require.NoError(t, err)
		resp, err := http.Get("http://" + o.Addr() + "/")
		require.NoError(t, err)
		go func() {
			_, _ = io.CopyN(io.Discard, resp.Body, 100_000)
			_ = resp.Body.Close()
		}()
		large := output.LogRecord{Message: strings.Repeat("x", 100_000)}
		r := capacitytest.Run{Output: o, Write: func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			return o.WriteLog(ctx, large)
		}}.Measure(t)
		require.Equal(t, capacity.StopError, r.StopReason, r.StopDetail)
	})
}

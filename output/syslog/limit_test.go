package syslog

import (
	"context"
	"crypto/tls"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/output"
	"github.com/observiq/blitz/output/tcp"
	"github.com/observiq/blitz/telemetry"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// slowTransport stands in for the tcp output, whose own test has a connection with a limit.
type slowTransport struct {
	capacity.Probe
	reader  *capacitytest.Reader
	lines   chan string
	workers int
	running sync.WaitGroup
}

func (*slowTransport) CapacityTraits() capacity.Traits      { return new(tcp.TCP).CapacityTraits() }
func (*slowTransport) SupportedTelemetry() []telemetry.Type { return nil }

func (s *slowTransport) RaiseLoad(workers int) error {
	for ; s.workers < workers; s.workers++ {
		s.running.Go(func() {
			for line := range s.lines {
				size := int64(len(line) + 1)
				_ = s.Write(capacity.Volume{Events: 1, Bytes: size, WireBytes: size}, func(error) {}, func() error {
					s.reader.Lines.Add(1)
					s.reader.Bytes.Add(size)
					<-time.After(s.reader.Take(1))
					return nil
				})
			}
		})
	}
	return nil
}

func (s *slowTransport) WriteLog(ctx context.Context, r output.LogRecord) error {
	select {
	case s.lines <- r.Message:
	case <-ctx.Done():
	}
	return nil
}

func (s *slowTransport) Stop(context.Context) error {
	close(s.lines)
	s.running.Wait()
	return nil
}

func TestCapacityLimit(t *testing.T) {
	const limit, speed = 2000, 2000
	// So long that a connection has only a small part of a second in its buffers.
	line := output.LogRecord{Message: strings.Repeat("x", 5000)}
	start := func(t *testing.T, cfg Config) *Syslog {
		cfg.Host, cfg.Workers, cfg.RFC = "127.0.0.1", 1, RFC5424Mode
		o, err := New(zap.NewNop(), cfg)
		require.NoError(t, err)
		return o
	}
	capacitytest.InBubble(t, "tcp", func(t *testing.T) {
		s := &slowTransport{lines: make(chan string), reader: &capacitytest.Reader{Schedule: capacitytest.Schedule{Limit: limit}}}
		o := newWithTransport(zap.NewNop(), Config{RFC: RFC5424Mode, Transport: TransportTCP}, s)
		r := capacitytest.Run{Output: o, Write: func(ctx context.Context) error { return o.WriteLog(ctx, line) }}.Measure(t)
		capacitytest.RequireLimit(t, limit, capacity.ProofWritten, r)
		require.Equal(t, r.LastWorkers, s.workers)
		s.reader.RequireAll(t, r)
	})
	for name, configs := range map[string][2]*tls.Config{
		"tcp": {}, "tls": {capacitytest.ServerTLS(t), {InsecureSkipVerify: true}}, // #nosec G402 -- a test server
	} {
		t.Run("data limit, "+name, func(t *testing.T) {
			t.Parallel()
			l := &capacitytest.Reader{}
			o := start(t, Config{Port: l.Listen(t, configs[0]), Transport: TransportTCP, TLSConfig: configs[1]})
			const data = 10_000_000
			r := capacitytest.Run{Output: o, MaxData: data, Write: func(ctx context.Context) error { return o.WriteLog(ctx, line) }}.Measure(t)
			require.Equal(t, capacity.StopData, r.StopReason)
			require.Greater(t, r.Sent.Bytes, int64(data*99/100))
			l.RequireAll(t, r)
		})
	}
	t.Run("udp", func(t *testing.T) {
		t.Parallel()
		port, received := capacitytest.Datagrams(t)
		synctest.Test(t, func(t *testing.T) {
			o, written := start(t, Config{Port: port, Transport: TransportUDP}), int64(0)
			r := capacitytest.Run{Output: o, Most: speed, Write: func(ctx context.Context) error {
				written++
				received.Follow(written)
				return o.WriteLog(ctx, line)
			}}.Measure(t)
			capacitytest.RequireSpeed(t, speed, capacity.ProofSent, r)
			received.Require(t, r)
		})
	})
}

package udp

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/internal/stoptest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func stopping(t *testing.T, address string) stoptest.Output {
	t.Helper()
	host, port, err := net.SplitHostPort(address)
	require.NoError(t, err)
	o, err := New(zap.NewNop(), host, port, 2, embed.TelemetrySettings{})
	require.NoError(t, err)
	return stoptest.Output{Stop: o.Stop, Write: func(ctx context.Context) error { return o.WriteLog(ctx, output.LogRecord{Message: "x"}) }}
}

func TestStopWhileOthersWrite(t *testing.T) {
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	defer c.Close()
	stoptest.Busy(t, stopping(t, c.LocalAddr().String()))
}

// There is no such port, so nothing leaves the queue.
func TestStopWithAFullQueue(t *testing.T) {
	stoptest.Full(t, stopping(t, "127.0.0.1:65536"), DefaultUDPChannelSize, nil)
}

// A worker can run for the first time once Stop has begun. There is no such port, but that
// is not a failure then.
func TestAWorkerThatRunsAfterStop(t *testing.T) {
	o, err := New(zap.NewNop(), "127.0.0.1", "65536", 1, embed.TelemetrySettings{})
	require.NoError(t, err)
	require.NoError(t, o.Stop(context.Background()))
	core, logs := observer.New(zapcore.WarnLevel)
	o.logger = zap.New(core)
	m := capacity.NewMeter(0, clockwork.NewRealClock())
	o.Measure(m)

	o.udpWorker(1)

	require.Zero(t, logs.Len())
	reason, _ := m.Stopped()
	require.Empty(t, reason)
}

// No name server answers here, so only Stop can end the search for the address.
func TestStopWhileTheNameIsLookedUp(t *testing.T) {
	core, logs := observer.New(zapcore.ErrorLevel)
	for name, queued := range map[string]bool{"nothing queued": false, "a record queued": true} {
		t.Run(name, func(t *testing.T) {
			asked, over := make(chan struct{}, 100), make(chan struct{})
			usual := net.DefaultResolver
			net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
				asked <- struct{}{}
				<-over
				return nil, net.ErrClosed
			}}
			t.Cleanup(func() {
				close(over)
				net.DefaultResolver = usual
			})
			o, err := New(zap.New(core), "silent.example.", "514", 1, embed.TelemetrySettings{})
			require.NoError(t, err)
			select {
			case <-asked:
			case <-time.After(30 * time.Second):
				require.FailNow(t, "nobody looks up the name")
			}
			stopCtx := context.Background()
			ctx, p := counttest.Held(t)
			if queued {
				require.NoError(t, o.WriteLog(ctx, output.LogRecord{Message: "x"}))
				p.Commit()
				short, cancel := context.WithTimeout(stopCtx, 200*time.Millisecond)
				defer cancel()
				stopCtx = short
			}
			stopped := make(chan error, 1)
			go func() { stopped <- o.Stop(stopCtx) }()
			select {
			case err := <-stopped:
				require.NoError(t, err)
			case <-time.After(30 * time.Second):
				require.FailNow(t, "Stop hangs")
			}
			if queued {
				require.True(t, counttest.Settled(p))
				require.False(t, p.Delivered())
			}
		})
	}
	require.Zero(t, logs.FilterMessageSnippet("initial").Len(), "a worker that Stop ends has not failed")
}

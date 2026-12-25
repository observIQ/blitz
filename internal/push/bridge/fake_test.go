package bridge

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/push"
	pushv1 "github.com/observiq/blitz/proto/blitz/push/v1"
)

type (
	listenStream  = grpc.BidiStreamingServer[pushv1.ListenRequest, pushv1.ListenResponse]
	deliverStream = grpc.BidiStreamingServer[pushv1.DeliverRequest, pushv1.DeliverResponse]
)

// fake is a plugin that does what no plugin should.
type fake struct {
	pushv1.UnimplementedPushAdapterServiceServer
	listen  func(listenStream) error
	deliver func(deliverStream) error
}

func (f *fake) Listen(s listenStream) error   { return f.listen(s) }
func (f *fake) Deliver(s deliverStream) error { return f.deliver(s) }
func (f *fake) Encode(context.Context, *pushv1.EncodeRequest) (*pushv1.EncodeResponse, error) {
	return &pushv1.EncodeResponse{Frame: []byte("frame")}, nil
}

func (f *fake) connect(t *testing.T) func() (grpc.ClientConnInterface, error) {
	t.Helper()
	l := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	pushv1.RegisterPushAdapterServiceServer(server, f)
	go func() { _ = server.Serve(l) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:fake", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return l.DialContext(ctx) }))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return func() (grpc.ClientConnInterface, error) { return conn, nil }
}

func listening() *pushv1.ListenResponse {
	return &pushv1.ListenResponse{Event: &pushv1.ListenResponse_Listening{Listening: &pushv1.Listening{}}}
}

func connected(id uint64, p *pushv1.Policy) *pushv1.ListenResponse {
	return &pushv1.ListenResponse{Event: &pushv1.ListenResponse_Connection{Connection: &pushv1.Connection{Id: id, Policy: p}}}
}

func untilEnd(s listenStream) error {
	for {
		if _, err := s.Recv(); err != nil {
			return nil
		}
	}
}

func TestAPluginThatDoesNotListen(t *testing.T) {
	t.Run("and says something else", func(t *testing.T) {
		f := &fake{listen: func(s listenStream) error { return s.Send(connected(1, nil)) }}
		_, err := push.Start(t.Context(), New(Options{Connect: f.connect(t)}), push.HubOptions{})
		require.ErrorContains(t, err, "did not say that it listens")
	})
	t.Run("and says nothing", func(t *testing.T) {
		f := &fake{listen: func(s listenStream) error { <-s.Context().Done(); return nil }}
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, err := push.Start(ctx, New(Options{Connect: f.connect(t)}), push.HubOptions{})
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

// TestPoliciesFromThePlugin converts each policy. A limit of 0 is refused, and only that
// client is not served.
func TestPoliciesFromThePlugin(t *testing.T) {
	require.Equal(t, push.Block(), policy(nil))
	require.Equal(t, push.Drop(1), policy(&pushv1.Policy{Queue: &pushv1.Policy_Drop{Drop: 1}}))
	require.Equal(t, push.Buffer(2), policy(&pushv1.Policy{Queue: &pushv1.Policy_Buffer{Buffer: 2}}))
	require.Equal(t, push.Retain(3), policy(&pushv1.Policy{Queue: &pushv1.Policy_Retain{Retain: 3}}))

	core, seen := observer.New(zapcore.WarnLevel)
	refused := make(chan struct{})
	f := &fake{
		listen: func(s listenStream) error {
			_ = s.Send(listening())
			_ = s.Send(connected(1, &pushv1.Policy{Queue: &pushv1.Policy_Drop{}}))
			_ = s.Send(connected(2, nil))
			return untilEnd(s)
		},
		deliver: func(s deliverStream) error {
			first, _ := s.Recv()
			_, err := s.Recv()
			if first.GetConnectionId() == 1 && err != nil {
				close(refused)
			}
			return nil
		},
	}
	_, conns := start(t, New(Options{Connect: f.connect(t), Logger: zap.New(core)}), embed.NopTelemetry())
	<-refused
	conns.await(t, push.StateActive)
	require.Equal(t, 1, seen.FilterMessage("a push client is not served").Len())
}

// TestAPluginThatAnswersNothing holds a counted record until the client is closed, and the
// stop only until its time is over.
func TestAPluginThatAnswersNothing(t *testing.T) {
	hang := make(chan struct{})
	defer close(hang)
	got := make(chan struct{})
	f := &fake{
		listen: func(s listenStream) error {
			_ = s.Send(listening())
			_ = s.Send(connected(1, nil))
			<-hang
			return nil
		},
		deliver: func(s deliverStream) error {
			_, _ = s.Recv()
			_, _ = s.Recv()
			close(got)
			<-hang
			return nil
		},
	}
	a := New(Options{Connect: f.connect(t)})
	hub, conns := start(t, a, embed.NopTelemetry())
	conns.await(t, push.StateActive)
	permit, _, ok := count.NewTracker(1).Acquire()
	require.True(t, ok)
	require.NoError(t, hub.ConsumeLogs(count.WithPermit(t.Context(), permit), logs("x")))
	permit.Commit()
	<-got
	require.False(t, permit.Delivered())
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	require.ErrorIs(t, a.Stop(ctx), context.DeadlineExceeded)
	<-permit.Settled()
	require.False(t, permit.Delivered(), "nobody has the record")
	conns.await(t, push.StateClosed)
	ended := make(chan struct{})
	go func() {
		a.running.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(patience):
		require.FailNow(t, "something still waits for the plugin")
	}
}

// TestTheStopWaitsForAGoodbye gives the plugin time to close a connection in order.
func TestTheStopWaitsForAGoodbye(t *testing.T) {
	closing, closed := make(chan struct{}), make(chan struct{})
	cut := make(chan error, 1)
	f := &fake{
		listen: func(s listenStream) error {
			_ = s.Send(listening())
			_ = s.Send(connected(1, nil))
			return untilEnd(s)
		},
		deliver: func(s deliverStream) error {
			for {
				if _, err := s.Recv(); err != nil {
					break
				}
			}
			close(closing)
			<-closed
			cut <- s.Context().Err()
			return nil
		},
	}
	a := New(Options{Connect: f.connect(t)})
	_, conns := start(t, a, embed.NopTelemetry())
	conns.await(t, push.StateActive)
	stopped := make(chan error, 1)
	go func() { stopped <- a.Stop(context.Background()) }()
	<-closing
	require.Never(t, func() bool { return len(stopped) > 0 }, 10*tick, tick)
	close(closed)
	require.NoError(t, <-cut)
	require.NoError(t, <-stopped)
}

// TestTheSearchForThePluginEndsWithTheStop also has a plugin that ends Listen by itself.
func TestTheSearchForThePluginEndsWithTheStop(t *testing.T) {
	f := &fake{listen: func(s listenStream) error { return s.Send(listening()) }}
	connect := f.connect(t)
	var calls atomic.Int32
	a := New(Options{RetryInterval: tick, Connect: func() (grpc.ClientConnInterface, error) {
		if calls.Add(1) > 1 {
			return nil, status.Error(codes.Unavailable, "restarting")
		}
		return connect()
	}})
	start(t, a, embed.NopTelemetry())
	require.Eventually(t, func() bool { return calls.Load() > 3 }, patience, tick)
	require.NoError(t, a.Stop(t.Context()))
	require.NoError(t, a.Stop(t.Context()), "stopped again")
	after := calls.Load()
	require.Never(t, func() bool { return calls.Load() != after }, 10*tick, tick)
}

package blitzplugin_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	pushv1 "github.com/observiq/blitz/proto/blitz/push/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
)

// pushing is a push adapter without a protocol. Its clients are those of the test.
type pushing struct {
	clients  *blitzplugin.PushClients
	startErr error
	stops    int
}

func (p *pushing) plugin() blitzplugin.Plugin {
	return blitzplugin.Plugin{Name: "pushing", PushAdapter: &blitzplugin.PushAdapter{
		Encode: func(_ context.Context, record *blitzplugin.Record) ([]byte, error) {
			if record.GetPayload() == nil {
				panic("nothing to encode")
			}
			return []byte(record.GetPayload().GetTypeUrl()), nil
		},
		Start: func(_ context.Context, clients *blitzplugin.PushClients) error {
			p.clients = clients
			return p.startErr
		},
		Stop: func(context.Context) error { p.stops++; return nil },
	}}
}

type listening = interface {
	Recv() (*pushv1.ListenResponse, error)
	CloseSend() error
}

// listen starts an adapter that has been initialized.
func (p *pushing) listen(t *testing.T) (*plugintest.Host, listening) {
	t.Helper()
	host := plugintest.New(t, p.plugin())
	require.NoError(t, host.Initialize(nil))
	stream, err := host.Push.Listen(t.Context())
	require.NoError(t, err)
	first, err := stream.Recv()
	require.NoError(t, err)
	require.NotNil(t, first.GetListening())
	return host, stream
}

type served struct {
	result chan error
	leave  context.CancelFunc
}

func (p *pushing) serve(policy blitzplugin.PushPolicy, write func(context.Context, []byte) error) *served {
	ctx, cancel := context.WithCancel(context.Background())
	s := &served{result: make(chan error, 1), leave: cancel}
	go func() { s.result <- p.clients.Serve(ctx, policy, write) }()
	return s
}

type delivering interface {
	Send(*pushv1.DeliverRequest) error
	Recv() (*pushv1.DeliverResponse, error)
	CloseSend() error
}

func deliver(t *testing.T, host *plugintest.Host, id uint64) delivering {
	t.Helper()
	stream, err := host.Push.Deliver(t.Context())
	require.NoError(t, err)
	require.NoError(t, stream.Send(&pushv1.DeliverRequest{Message: &pushv1.DeliverRequest_ConnectionId{ConnectionId: id}}))
	return stream
}

func frame(data string) *pushv1.DeliverRequest {
	return &pushv1.DeliverRequest{Message: &pushv1.DeliverRequest_Frame{Frame: []byte(data)}}
}

func announced(t *testing.T, stream listening) *pushv1.Connection {
	t.Helper()
	next, err := stream.Recv()
	require.NoError(t, err)
	require.NotNil(t, next.GetConnection())
	return next.GetConnection()
}

func TestAPushAdapterIsAnEffector(t *testing.T) {
	host := plugintest.New(t, new(pushing).plugin())
	description, err := host.Client.Describe(t.Context(), &pluginv1.DescribeRequest{})
	require.NoError(t, err)
	require.NotNil(t, description.GetEffector())
	require.NoError(t, host.Initialize(nil))
	require.NoError(t, host.Start())
	require.NoError(t, host.Stop())
}

func TestAPushAdapterHasToBeWhole(t *testing.T) {
	_, err := blitzplugin.NewService(blitzplugin.Plugin{Name: "x", PushAdapter: &blitzplugin.PushAdapter{}})
	for _, missing := range []string{"PushAdapter.Encode", "PushAdapter.Start", "PushAdapter.Stop"} {
		require.ErrorContains(t, err, missing+" is not set")
	}
}

func TestAPluginWithoutAPushAdapter(t *testing.T) {
	host := plugintest.New(t, blitzplugin.Plugin{Name: "x", Effector: &blitzplugin.Effector{
		Start: func(context.Context) error { return nil }, Stop: func(context.Context) error { return nil },
	}})
	_, err := host.Push.Encode(t.Context(), &pushv1.EncodeRequest{})
	assertStatus(t, err, codes.Unimplemented, "")
}

func TestPushPolicies(t *testing.T) {
	p := new(pushing)
	_, stream := p.listen(t)
	write := func(context.Context, []byte) error { return nil }
	for _, tc := range []struct {
		policy blitzplugin.PushPolicy
		want   *pushv1.Policy
	}{
		{blitzplugin.PushPolicy{}, &pushv1.Policy{}},
		{blitzplugin.PushBlock(), &pushv1.Policy{}},
		{blitzplugin.PushDrop(3), &pushv1.Policy{Queue: &pushv1.Policy_Drop{Drop: 3}}},
		{blitzplugin.PushBuffer(4), &pushv1.Policy{Queue: &pushv1.Policy_Buffer{Buffer: 4}}},
		{blitzplugin.PushRetain(5), &pushv1.Policy{Queue: &pushv1.Policy_Retain{Retain: 5}}},
	} {
		s := p.serve(tc.policy, write)
		require.True(t, proto.Equal(tc.want, announced(t, stream).GetPolicy()), tc.want)
		s.leave() // Before Blitz asks for it.
		require.ErrorIs(t, <-s.result, context.Canceled)
	}
	require.ErrorContains(t, p.clients.Serve(t.Context(), blitzplugin.PushDrop(0), write), "has to be 1 or more, got 0")
}

func TestAPushClientGetsItsFrames(t *testing.T) {
	p := new(pushing)
	host, stream := p.listen(t)
	got := make(chan string, 10)
	s := p.serve(blitzplugin.PushBlock(), func(_ context.Context, f []byte) error { got <- string(f); return nil })
	d := deliver(t, host, announced(t, stream).GetId())
	for _, f := range []string{"a", "", "b"} {
		require.NoError(t, d.Send(frame(f)))
		_, err := d.Recv()
		require.NoError(t, err)
		require.Equal(t, f, <-got)
	}
	// The end of the listener is not that of the client.
	require.NoError(t, stream.CloseSend())
	_, err := stream.Recv()
	require.ErrorIs(t, err, io.EOF)
	require.Equal(t, 1, p.stops)
	require.NoError(t, d.Send(frame("c")))
	_, err = d.Recv()
	require.NoError(t, err)
	require.NoError(t, d.CloseSend())
	_, err = d.Recv()
	require.ErrorIs(t, err, io.EOF)
	require.NoError(t, <-s.result, "Blitz ended the connection in order")
	require.Error(t, p.clients.Serve(t.Context(), blitzplugin.PushBlock(), nil), "Blitz takes no more clients")
}

func TestAPushClientThatLeaves(t *testing.T) {
	p := new(pushing)
	host, stream := p.listen(t)
	t.Run("while nothing is written", func(t *testing.T) {
		s := p.serve(blitzplugin.PushBlock(), func(context.Context, []byte) error { return nil })
		d := deliver(t, host, announced(t, stream).GetId())
		require.NoError(t, d.Send(frame("a")))
		_, err := d.Recv()
		require.NoError(t, err)
		s.leave()
		_, err = d.Recv()
		assertStatus(t, err, codes.Canceled, "")
		require.ErrorIs(t, <-s.result, context.Canceled)
	})
	t.Run("in a write", func(t *testing.T) {
		writing := make(chan struct{})
		s := p.serve(blitzplugin.PushBlock(), func(ctx context.Context, _ []byte) error {
			close(writing)
			<-ctx.Done()
			return ctx.Err()
		})
		d := deliver(t, host, announced(t, stream).GetId())
		require.NoError(t, d.Send(frame("a")))
		<-writing
		s.leave()
		_, err := d.Recv()
		require.Error(t, err)
		require.ErrorIs(t, <-s.result, context.Canceled)
	})
}

func TestAPushWriteThatFails(t *testing.T) {
	p := new(pushing)
	host, stream := p.listen(t)
	broken := errors.New("broken pipe")
	for want, write := range map[string]func(context.Context, []byte) error{
		"broken pipe": func(context.Context, []byte) error { return broken },
		"panic: oops": func(context.Context, []byte) error { panic("oops") },
	} {
		s := p.serve(blitzplugin.PushBlock(), write)
		d := deliver(t, host, announced(t, stream).GetId())
		require.NoError(t, d.Send(frame("a")))
		_, err := d.Recv()
		assertStatus(t, err, codes.Internal, want)
		require.ErrorContains(t, <-s.result, want)
	}
}

// TestPushCallsThatMakeNoSense has a host that does not keep to the contract.
func TestPushCallsThatMakeNoSense(t *testing.T) {
	p := new(pushing)
	host, stream := p.listen(t)
	second, err := host.Push.Listen(t.Context())
	require.NoError(t, err)
	_, err = second.Recv()
	assertStatus(t, err, codes.FailedPrecondition, "already")

	_, err = deliver(t, host, 99).Recv()
	assertStatus(t, err, codes.NotFound, "")
	s := p.serve(blitzplugin.PushBlock(), func(context.Context, []byte) error { return nil })
	id := announced(t, stream).GetId()
	first := deliver(t, host, id)
	require.NoError(t, first.Send(frame("a")))
	_, err = first.Recv()
	require.NoError(t, err)
	_, err = deliver(t, host, id).Recv()
	assertStatus(t, err, codes.NotFound, "")
	s.leave()
	<-s.result

	_, err = host.Push.Encode(t.Context(), &pushv1.EncodeRequest{Record: &blitzplugin.Record{}})
	assertStatus(t, err, codes.Internal, "nothing to encode")
}

func TestAPushAdapterThatCannotStart(t *testing.T) {
	p := &pushing{startErr: blitzplugin.ConfigErrorf("the port is taken")}
	host := plugintest.New(t, p.plugin())
	open := func() error {
		stream, err := host.Push.Listen(t.Context())
		require.NoError(t, err)
		_, err = stream.Recv()
		return err
	}
	assertStatus(t, open(), codes.FailedPrecondition, "not initialized")
	require.NoError(t, host.Initialize(nil))
	assertStatus(t, open(), codes.InvalidArgument, "the port is taken")
	require.Zero(t, p.stops)
	p.startErr = nil
	host, stream := p.listen(t)
	_ = host
	require.NoError(t, stream.CloseSend())
}

// TestAHostThatGoesAway ends everything.
func TestAHostThatGoesAway(t *testing.T) {
	p := new(pushing)
	host := plugintest.New(t, p.plugin())
	require.NoError(t, host.Initialize(nil))
	ctx, cancel := context.WithCancel(t.Context())
	stream, err := host.Push.Listen(ctx)
	require.NoError(t, err)
	_, err = stream.Recv()
	require.NoError(t, err)
	s := p.serve(blitzplugin.PushBlock(), func(context.Context, []byte) error { return nil })
	announced(t, stream) // and never taken
	cancel()
	require.Error(t, <-s.result)
	require.Eventually(t, func() bool {
		again, err := host.Push.Listen(t.Context())
		if err == nil {
			_, err = again.Recv()
		}
		return err == nil
	}, patience, tick, "the adapter was not stopped")
	require.Equal(t, 1, p.stops)
}

// registrar keeps the service of a push adapter, for a test that calls it without gRPC.
type registrar struct {
	push pushv1.PushAdapterServiceServer
}

func (r *registrar) RegisterService(_ *grpc.ServiceDesc, service any) {
	if push, ok := service.(pushv1.PushAdapterServiceServer); ok {
		r.push = push
	}
}

// heldStream is a stream that has ended, but whose handler learns of it only when the test
// says so. gRPC gives no order between that and the end of the server.
type heldStream[Req, Resp any] struct {
	grpc.BidiStreamingServer[Req, Resp]
	ctx      context.Context
	requests chan *Req
	sent     chan *Resp
}

func newHeldStream[Req, Resp any](ctx context.Context) *heldStream[Req, Resp] {
	return &heldStream[Req, Resp]{ctx: ctx, requests: make(chan *Req, 2), sent: make(chan *Resp, 2)}
}

func (h *heldStream[Req, Resp]) Context() context.Context { return h.ctx }

func (h *heldStream[Req, Resp]) Send(resp *Resp) error { h.sent <- resp; return nil }

func (h *heldStream[Req, Resp]) Recv() (*Req, error) {
	if req, ok := <-h.requests; ok {
		return req, nil
	}
	return nil, context.Canceled
}

// closing checks that Close waits until the test lets a call end, and returns what Close
// says then.
func closing(t *testing.T, service *blitzplugin.Service, letEnd func()) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, service.Close(ctx), context.DeadlineExceeded, "a call was still running")
	letEnd()
	return service.Close(t.Context())
}

// TestCloseWaitsForPushCalls has a Blitz that has gone, and handlers that have not got
// around to their end when the program wants to exit.
func TestCloseWaitsForPushCalls(t *testing.T) {
	held := func(t *testing.T, plugin blitzplugin.Plugin) (*blitzplugin.Service, pushv1.PushAdapterServiceServer) {
		service := started(t, plugin)
		r := new(registrar)
		service.Register(r)
		return service, r.push
	}
	for name, failure := range map[string]error{"Listen": nil, "Listen and a Stop that fails": errors.New("still busy")} {
		t.Run(name, func(t *testing.T) {
			p := new(pushing)
			plugin := p.plugin()
			plugin.PushAdapter.Stop = func(context.Context) error { p.stops++; return failure }
			service, push := held(t, plugin)
			ctx, gone := context.WithCancel(t.Context())
			stream := newHeldStream[pushv1.ListenRequest, pushv1.ListenResponse](ctx)
			go func() { _ = push.Listen(stream) }()
			require.NotNil(t, (<-stream.sent).GetListening())
			gone()
			err := closing(t, service, func() { close(stream.requests) })
			require.Equal(t, 1, p.stops)
			if failure == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "still busy", "nobody else hears of it")
			require.NoError(t, service.Close(t.Context()), "it was reported")
		})
	}
	t.Run("Deliver", func(t *testing.T) {
		p := new(pushing)
		service, push := held(t, p.plugin())
		listen := newHeldStream[pushv1.ListenRequest, pushv1.ListenResponse](t.Context())
		listened := make(chan error, 1)
		go func() { listened <- push.Listen(listen) }()
		<-listen.sent
		writing, release, wrote := make(chan struct{}), make(chan struct{}), false
		p.serve(blitzplugin.PushBlock(), func(context.Context, []byte) error {
			close(writing)
			<-release
			wrote = true
			return nil
		})
		ctx, gone := context.WithCancel(t.Context())
		stream := newHeldStream[pushv1.DeliverRequest, pushv1.DeliverResponse](ctx)
		stream.requests <- &pushv1.DeliverRequest{Message: &pushv1.DeliverRequest_ConnectionId{
			ConnectionId: (<-listen.sent).GetConnection().GetId(),
		}}
		stream.requests <- frame("a")
		go func() { _ = push.Deliver(stream) }()
		<-writing
		gone()
		close(listen.requests)
		require.Error(t, <-listened)
		require.NoError(t, closing(t, service, func() { close(release) }))
		require.True(t, wrote)
	})
	t.Run("Encode", func(t *testing.T) {
		plugin := new(pushing).plugin()
		encoding, release, encoded := make(chan struct{}), make(chan struct{}), false
		plugin.PushAdapter.Encode = func(context.Context, *blitzplugin.Record) ([]byte, error) {
			close(encoding)
			<-release
			encoded = true
			return nil, nil
		}
		service, push := held(t, plugin)
		go func() { _, _ = push.Encode(t.Context(), &pushv1.EncodeRequest{}) }()
		<-encoding
		require.NoError(t, closing(t, service, func() { close(release) }))
		require.True(t, encoded)
	})
}

// TestPushCallsThatBlitzHasGivenUpOn do not begin, because Close may have returned already.
func TestPushCallsThatBlitzHasGivenUpOn(t *testing.T) {
	p := new(pushing)
	r := new(registrar)
	started(t, p.plugin()).Register(r)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assertStatus(t, r.push.Listen(newHeldStream[pushv1.ListenRequest, pushv1.ListenResponse](ctx)), codes.Canceled, "")
	require.Nil(t, p.clients)
	stream := newHeldStream[pushv1.DeliverRequest, pushv1.DeliverResponse](ctx)
	close(stream.requests)
	assertStatus(t, r.push.Deliver(stream), codes.Canceled, "")
	_, err := r.push.Encode(ctx, &pushv1.EncodeRequest{Record: stringRecord("a")})
	assertStatus(t, err, codes.Canceled, "")
}

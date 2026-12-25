// Package bridge makes a plugin that serves blitz.push.v1 a push.Adapter. The plugin has
// the sockets and speaks the protocol. The hub and its connections are the same as for an
// adapter in this process, so queues, policies and counting are too.
package bridge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/observiq/blitz/internal/push"
	"github.com/observiq/blitz/internal/recordwire"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	pushv1 "github.com/observiq/blitz/proto/blitz/push/v1"
)

const (
	// retryInterval is the wait between two attempts to find a plugin again.
	retryInterval = time.Second
	// startTime is how long the plugin may take to listen again after a restart.
	startTime = 30 * time.Second
)

// ErrNotAdapter is returned by Start for a plugin that does not serve blitz.push.v1.
var ErrNotAdapter = errors.New("the plugin is not a push adapter")

var errClientLeft = errors.New("the client has left")

// Options says which plugin to use.
type Options struct {
	// Name is the output_type in the metrics, such as the name of the plugin.
	Name string
	// Connect returns a connection to the plugin, such as pluginhost.Plugin.Connection.
	// After a restart of the plugin it is called again until it works. An error without
	// the gRPC code UNAVAILABLE says that the plugin does not come back.
	Connect func() (grpc.ClientConnInterface, error)
	// Logger is optional.
	Logger *zap.Logger
	// RetryInterval is the wait between two attempts to connect again. Zero is a second.
	RetryInterval time.Duration
}

// Adapter is a push.Adapter whose protocol is spoken by a plugin.
type Adapter struct {
	opts Options
	hub  *push.Hub

	client atomic.Pointer[pushv1.PushAdapterServiceClient] // of the present process of the plugin

	accepting context.Context // ends when there should be no more clients
	refuse    context.CancelFunc
	life      context.Context // ends when nothing should run anymore
	end       context.CancelFunc
	running   sync.WaitGroup
	clients   atomic.Uint64 // so many have come, for their IDs
}

// New returns an adapter that has not been started.
func New(opts Options) *Adapter {
	if opts.Logger == nil {
		opts.Logger = zap.NewNop()
	}
	opts.Logger = opts.Logger.With(zap.String("plugin", opts.Name))
	opts.RetryInterval = cmp.Or(opts.RetryInterval, retryInterval)
	a := &Adapter{opts: opts}
	a.life, a.end = context.WithCancel(context.Background())
	a.accepting, a.refuse = context.WithCancel(a.life)
	return a
}

// Name implements push.Adapter.
func (a *Adapter) Name() string { return a.opts.Name }

// Encode implements push.Adapter. It is a call to the plugin.
func (a *Adapter) Encode(ctx context.Context, m *push.Message) ([]byte, error) {
	record, err := toRecord(m)
	if err != nil {
		return nil, err
	}
	resp, err := (*a.client.Load()).Encode(ctx, &pushv1.EncodeRequest{Record: record})
	return resp.GetFrame(), err
}

func toRecord(m *push.Message) (*pluginv1.Record, error) {
	switch {
	case m.Log != nil:
		return recordwire.EncodeLog(*m.Log)
	case m.Metric != nil:
		return recordwire.EncodeMetric(*m.Metric)
	case m.Span != nil:
		return recordwire.EncodeSpan(*m.Span)
	}
	return recordwire.EncodeFlow(*m.Flow)
}

// Start implements push.Adapter. The plugin has to run.
func (a *Adapter) Start(ctx context.Context, hub *push.Hub) error {
	a.hub = hub
	l, err := a.listen(ctx)
	if err != nil {
		a.end()
		return err
	}
	a.running.Go(func() { a.accept(l) })
	return nil
}

// listener is one call to Listen, which lives as long as a process of the plugin.
type listener struct {
	client pushv1.PushAdapterServiceClient
	stream grpc.BidiStreamingClient[pushv1.ListenRequest, pushv1.ListenResponse]
	cancel context.CancelFunc
}

// listen makes the plugin take clients.
func (a *Adapter) listen(ctx context.Context) (*listener, error) {
	conn, err := a.opts.Connect()
	if err != nil {
		return nil, &unreachableError{err}
	}
	l := &listener{client: pushv1.NewPushAdapterServiceClient(conn)}
	var life context.Context
	life, l.cancel = context.WithCancel(a.life)
	started := context.AfterFunc(ctx, l.cancel)
	var first *pushv1.ListenResponse
	if l.stream, err = l.client.Listen(life); err == nil {
		first, err = l.stream.Recv()
	}
	switch {
	case !started():
		err = ctx.Err()
	case status.Code(err) == codes.Unimplemented:
		err = fmt.Errorf("%w: %w", ErrNotAdapter, err)
	case err == nil && first.GetListening() == nil:
		err = errors.New("the plugin did not say that it listens")
	}
	if err != nil {
		l.cancel()
		return nil, err
	}
	a.client.Store(&l.client)
	return l, nil
}

// unreachableError is an error of Options.Connect.
type unreachableError struct{ error }

func (e *unreachableError) Unwrap() error { return e.error }

// accept takes the clients of the plugin until Stop, across its restarts.
func (a *Adapter) accept(l *listener) {
	for l != nil {
		err := a.take(l)
		l.cancel()
		if a.accepting.Err() != nil {
			return
		}
		a.opts.Logger.Warn("the push adapter is gone, and its clients with it", zap.Error(err))
		l = a.listenAgain()
	}
}

// take serves the clients of one process of the plugin. It returns why there are no more.
func (a *Adapter) take(l *listener) error {
	defer context.AfterFunc(a.accepting, func() { _ = l.stream.CloseSend() })()
	for {
		event, err := l.stream.Recv()
		if err != nil {
			return err
		}
		if c := event.GetConnection(); c != nil {
			a.running.Go(func() { a.serve(l.client, c) })
		}
	}
}

// listenAgain waits until the plugin is back. It returns nil if there is no use in that.
func (a *Adapter) listenAgain() *listener {
	for {
		select {
		case <-a.accepting.Done():
			return nil
		case <-time.After(a.opts.RetryInterval):
		}
		ctx, cancel := context.WithTimeout(a.accepting, startTime)
		l, err := a.listen(ctx)
		cancel()
		var unreachable *unreachableError
		switch {
		case err == nil:
			a.opts.Logger.Info("the push adapter takes clients again")
			return l
		case a.accepting.Err() != nil:
			return nil
		case errors.As(err, &unreachable) && status.Code(unreachable.error) != codes.Unavailable:
			a.opts.Logger.Error("the push adapter does not come back", zap.Error(err))
			return nil
		}
		a.opts.Logger.Debug("the push adapter does not take clients yet", zap.Error(err))
	}
}

// serve is the whole life of one client, whose handshake is over.
func (a *Adapter) serve(client pushv1.PushAdapterServiceClient, c *pushv1.Connection) {
	ctx, cancel := context.WithCancel(a.life)
	defer cancel()
	stream, err := client.Deliver(ctx)
	if err == nil {
		err = stream.Send(&pushv1.DeliverRequest{Message: &pushv1.DeliverRequest_ConnectionId{ConnectionId: c.GetId()}})
	}
	if err != nil {
		return // The plugin is gone, which accept notices too.
	}
	conn, err := a.hub.Connect(strconv.FormatUint(a.clients.Add(1), 10), push.WithPolicy(policy(c.GetPolicy())))
	if err != nil {
		// The hub was stopped, or the policy is wrong. The plugin closes the connection.
		if !errors.Is(err, push.ErrHubStopped) {
			a.opts.Logger.Warn("a push client is not served", zap.Error(err))
		}
		_ = stream.CloseSend()
		_, _ = stream.Recv()
		return
	}
	defer conn.Close()

	// The answers are read all the time, because the end of the call says that the client
	// has left. An answer that nobody takes yet holds back the news of the end.
	left, leave := context.WithCancelCause(ctx)
	answers := make(chan struct{})
	a.running.Go(func() {
		for {
			_, err := stream.Recv()
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = errClientLeft
				}
				leave(err)
				return
			}
			select {
			case answers <- struct{}{}:
			case <-ctx.Done():
			}
		}
	})

	err = conn.Serve(left, func(d *push.Delivery) error {
		// An error only says that the call is over. The cause has the reason.
		_ = stream.Send(&pushv1.DeliverRequest{Message: &pushv1.DeliverRequest_Frame{Frame: d.Message.Frame}})
		select {
		case <-answers:
			return nil
		case <-left.Done():
			return context.Cause(left)
		case <-conn.Done():
			return push.ErrConnClosed
		}
	})
	if err != nil {
		a.opts.Logger.Debug("a push client is gone", zap.String("connection", conn.ID()), zap.Error(cmp.Or(context.Cause(left), err)))
		cancel() // The plugin frees a write that is stuck.
	}
	// The plugin now closes the connection, and says so by the end of the call.
	_ = stream.CloseSend()
	<-left.Done()
}

func policy(p *pushv1.Policy) push.Policy {
	switch q := p.GetQueue().(type) {
	case *pushv1.Policy_Drop:
		return push.Drop(int(q.Drop))
	case *pushv1.Policy_Buffer:
		return push.Buffer(int(q.Buffer))
	case *pushv1.Policy_Retain:
		return push.Retain(int(q.Retain))
	}
	return push.Block()
}

// Stop implements push.Adapter. The plugin goes on running, and is stopped by its host
// afterwards.
func (a *Adapter) Stop(ctx context.Context) error {
	a.refuse()
	defer a.end()
	err := a.hub.Stop(ctx)
	done := make(chan struct{})
	go func() {
		a.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return err
	case <-ctx.Done():
		return errors.Join(err, fmt.Errorf("the push adapter did not stop in time: %w", ctx.Err()))
	}
}

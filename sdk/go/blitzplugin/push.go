package blitzplugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"

	pushv1 "github.com/observiq/blitz/proto/blitz/push/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// PushAdapter speaks a protocol in which clients connect and get telemetry pushed. The
// plugin has the sockets, and Blitz has the queues and decides who gets a record.
//
// Its functions can overlap with each other and with all others of the plugin, but for
// Initialize. A plugin that sets it also declares the capability Effector.
type PushAdapter struct {
	// Encode returns the frame of a record: the bytes that every client gets for it. An
	// error is that of the record, which then reaches nobody.
	Encode func(ctx context.Context, record *Record) ([]byte, error)
	// Start takes clients and returns once they can connect. After an error nothing
	// keeps running. The adapter calls clients.Serve for each client that has finished its
	// handshake, on a goroutine of that client.
	Start func(ctx context.Context, clients *PushClients) error
	// Stop takes no more clients and returns. Those that are there go on until their
	// Serve returns.
	Stop func(ctx context.Context) error
}

// PushPolicy is what happens to records when a client is slow. Use the one of the system
// that the plugin simulates. The zero value is PushBlock.
type PushPolicy struct {
	queue func(limit uint32) *pushv1.Policy // nil for no queue
	limit int
}

// PushBlock makes Blitz wait until the client has taken the record. There is no queue.
func PushBlock() PushPolicy { return PushPolicy{} }

// PushDrop queues up to limit records for the client, and drops new ones beyond that.
func PushDrop(limit int) PushPolicy {
	return PushPolicy{limit: limit, queue: func(n uint32) *pushv1.Policy {
		return &pushv1.Policy{Queue: &pushv1.Policy_Drop{Drop: n}}
	}}
}

// PushBuffer queues up to size records for the client, and makes Blitz wait beyond that.
func PushBuffer(size int) PushPolicy {
	return PushPolicy{limit: size, queue: func(n uint32) *pushv1.Policy {
		return &pushv1.Policy{Queue: &pushv1.Policy_Buffer{Buffer: n}}
	}}
}

// PushRetain queues the last limit records for the client, and drops the oldest for a new
// one.
func PushRetain(limit int) PushPolicy {
	return PushPolicy{limit: limit, queue: func(n uint32) *pushv1.Policy {
		return &pushv1.Policy{Queue: &pushv1.Policy_Retain{Retain: n}}
	}}
}

func (p PushPolicy) message() (*pushv1.Policy, error) {
	if p.queue == nil {
		return &pushv1.Policy{}, nil
	}
	if p.limit < 1 || int64(p.limit) > math.MaxUint32 {
		return nil, fmt.Errorf("the limit of a push policy has to be 1 or more, got %d", p.limit)
	}
	return p.queue(uint32(p.limit)), nil // #nosec G115 -- checked above
}

// errPushEnded is why a client is not served.
var errPushEnded = errors.New("blitz takes no more push clients")

// PushClients hands clients to Blitz.
type PushClients struct {
	ended    context.Context // ends with the call to Listen
	announce chan *pushClient

	mu      sync.Mutex
	last    uint64
	waiting map[uint64]*pushClient // those that Blitz has not taken yet
}

// pushClient is a client on its way to its Deliver call.
type pushClient struct {
	connection *pushv1.Connection
	ctx        context.Context // ends when the client leaves
	write      func(context.Context, []byte) error
	done       chan error // has room for the one result of the call
}

// Serve hands the frames for a client to write until the connection is over. Call it once
// the handshake is over, and close the connection when it returns.
//
// Its context ends when the client leaves, which the adapter has to notice also while there
// is nothing to write. The context of write ends when the connection is over, and has to
// free a write that is stuck:
//
//	func(ctx context.Context, frame []byte) error {
//		defer context.AfterFunc(ctx, func() { socket.Close() })()
//		_, err := socket.Write(frame)
//		return err
//	}
//
// write returns nil once the client counts as having the frame. In a protocol with
// acknowledgements that can be when one has come. It gets no other frame before.
//
// Serve returns nil when Blitz ends the connection in order. It returns an error when the
// client leaves, when write fails, or when Blitz has gone or takes no more clients.
func (c *PushClients) Serve(ctx context.Context, policy PushPolicy, write func(ctx context.Context, frame []byte) error) error {
	message, err := policy.message()
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.last++
	id := c.last
	client := &pushClient{
		connection: &pushv1.Connection{Id: id, Policy: message}, ctx: ctx, write: write, done: make(chan error, 1),
	}
	c.waiting[id] = client
	c.mu.Unlock()

	select {
	case c.announce <- client:
		select {
		case err := <-client.done:
			return err
		case <-ctx.Done():
			err = ctx.Err()
		case <-c.ended.Done():
			err = errPushEnded
		}
	case <-ctx.Done():
		err = ctx.Err()
	case <-c.ended.Done():
		err = errPushEnded
	}
	if c.take(id) == nil {
		return <-client.done // Blitz has the client, so a write may still be going on.
	}
	return err
}

// take returns the client that waits with an ID, or nil. Whoever gets it reports to done.
func (c *PushClients) take(id uint64) *pushClient {
	c.mu.Lock()
	defer c.mu.Unlock()
	client := c.waiting[id]
	delete(c.waiting, id)
	return client
}

// pushService serves blitz.push.v1 for a PushAdapter.
type pushService struct {
	pushv1.UnimplementedPushAdapterServiceServer
	service *Service
	adapter *PushAdapter

	mu      sync.Mutex
	clients *PushClients // of the call to Listen, or nil
}

// Listen runs the adapter for as long as Blitz takes clients. It stops an adapter that has
// started before it returns. Service.Close waits for that, and reports a failure that
// Blitz no longer hears of.
func (s *pushService) Listen(stream grpc.BidiStreamingServer[pushv1.ListenRequest, pushv1.ListenResponse]) error {
	leave, err := s.service.push(stream.Context())
	if err != nil {
		return err
	}
	defer leave()
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	clients := &PushClients{ended: ctx, announce: make(chan *pushClient), waiting: map[uint64]*pushClient{}}
	s.mu.Lock()
	if s.clients != nil {
		s.mu.Unlock()
		return status.Error(codes.FailedPrecondition, "the push adapter already takes clients")
	}
	s.clients = clients
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.clients = nil
	}()

	if err := s.service.callInitialized(ctx, effecting, func() error { return s.adapter.Start(ctx, clients) }); err != nil {
		return err
	}
	err = announce(stream, clients)
	// Also when Blitz has gone, which ends ctx.
	ctx, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
	defer cancelStop()
	stopErr := s.service.call(ctx, effecting, func() error { return s.adapter.Stop(ctx) })
	if stopErr != nil && stream.Context().Err() != nil {
		s.service.mu.Lock()
		s.service.unheard = errors.Join(s.service.unheard, stopErr)
		s.service.mu.Unlock()
	}
	return errors.Join(err, stopErr)
}

// announce names the clients to Blitz until it wants no more.
func announce(stream grpc.BidiStreamingServer[pushv1.ListenRequest, pushv1.ListenResponse], clients *PushClients) error {
	if err := stream.Send(&pushv1.ListenResponse{Event: &pushv1.ListenResponse_Listening{Listening: &pushv1.Listening{}}}); err != nil {
		return err // Safety net: Blitz went away in this moment.
	}
	enough := make(chan error, 1)
	go func() {
		for {
			if _, err := stream.Recv(); err != nil {
				enough <- err
				return
			}
		}
	}()
	for {
		select {
		case client := <-clients.announce:
			if err := stream.Send(&pushv1.ListenResponse{Event: &pushv1.ListenResponse_Connection{Connection: client.connection}}); err != nil {
				return err // Safety net, as above.
			}
		case err := <-enough:
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// Encode returns the frame of a record.
func (s *pushService) Encode(ctx context.Context, req *pushv1.EncodeRequest) (*pushv1.EncodeResponse, error) {
	leave, err := s.service.push(ctx)
	if err != nil {
		return nil, err
	}
	defer leave()
	resp := &pushv1.EncodeResponse{}
	err = guard(func() (err error) {
		resp.Frame, err = s.adapter.Encode(ctx, req.GetRecord())
		return err
	})
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return resp, nil
}

// Deliver writes the frames of one client.
func (s *pushService) Deliver(stream grpc.BidiStreamingServer[pushv1.DeliverRequest, pushv1.DeliverResponse]) error {
	leave, err := s.service.push(stream.Context())
	if err != nil {
		return err
	}
	defer leave()
	first, err := stream.Recv()
	if err != nil {
		return err // Safety net: Blitz went away in this moment.
	}
	s.mu.Lock()
	clients := s.clients
	s.mu.Unlock()
	var client *pushClient
	if clients != nil {
		client = clients.take(first.GetConnectionId())
	}
	if client == nil {
		return status.Errorf(codes.NotFound, "there is no client %d that waits", first.GetConnectionId())
	}
	err = client.run(stream)
	client.done <- err
	if client.ctx.Err() != nil {
		return status.Error(codes.Canceled, "the client has left")
	}
	return toStatus(stream.Context(), err)
}

// run writes frames until the connection is over. No write goes on when it returns.
func (c *pushClient) run(stream grpc.BidiStreamingServer[pushv1.DeliverRequest, pushv1.DeliverResponse]) error {
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	defer context.AfterFunc(c.ctx, cancel)()
	// The next request is awaited on the side, since the client can leave meanwhile.
	requests, ended := make(chan *pushv1.DeliverRequest), make(chan error, 1)
	go func() {
		for {
			req, err := stream.Recv()
			if err != nil {
				ended <- err
				return
			}
			select {
			case requests <- req:
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		select {
		case req := <-requests:
			if err := guard(func() error { return c.write(ctx, req.GetFrame()) }); err != nil {
				return cmp.Or(c.ctx.Err(), err)
			}
			if err := stream.Send(&pushv1.DeliverResponse{}); err != nil {
				return err // Safety net, as above.
			}
		case err := <-ended:
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		case <-ctx.Done():
			return cmp.Or(c.ctx.Err(), ctx.Err())
		}
	}
}

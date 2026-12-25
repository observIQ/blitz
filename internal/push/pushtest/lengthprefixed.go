package pushtest

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/observiq/blitz/internal/push"
)

const (
	// greeting is the whole handshake: the client says it, and the server says it back.
	greeting = "frames\n"
	// maxFrame is what a client takes for an error rather than a frame.
	maxFrame = 64 << 20
)

// LengthPrefixed is the smallest adapter that keeps the contract, to show how one is made
// and to try the contract itself. It speaks TCP. A frame is the message of a log behind
// its length, a big-endian number of four bytes.
type LengthPrefixed struct {
	// HandshakeTime is how long a client has to greet. Zero is five seconds.
	HandshakeTime time.Duration

	listener net.Listener
	hub      *push.Hub
	running  sync.WaitGroup
}

// Name implements push.Adapter.
func (*LengthPrefixed) Name() string { return "length-prefixed" }

// Encode implements push.Adapter.
func (*LengthPrefixed) Encode(_ context.Context, m *push.Message) ([]byte, error) {
	if m.Log == nil {
		return nil, fmt.Errorf("the adapter has no frame for %s", m.Signal())
	}
	return PrefixLength(m.Log.Message), nil
}

// PrefixLength returns the frame of a message.
func PrefixLength(message string) []byte {
	frame := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(message)), uint32(len(message))) // #nosec G115 -- far below the limit
	return append(frame, message...)
}

// Start implements push.Adapter. It listens on a free port of this machine.
func (a *LengthPrefixed) Start(ctx context.Context, hub *push.Hub) error {
	l, err := new(net.ListenConfig).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return err // Safety net: there is a free port.
	}
	a.listener, a.hub = l, hub
	a.running.Go(func() {
		for n := 1; ; n++ {
			socket, err := l.Accept()
			if err != nil {
				return // The listener is closed.
			}
			a.running.Go(func() { a.serve(socket, strconv.Itoa(n)) })
		}
	})
	return nil
}

// Addr returns the address to connect to.
func (a *LengthPrefixed) Addr() string { return a.listener.Addr().String() }

// serve is the whole life of one client.
func (a *LengthPrefixed) serve(socket net.Conn, id string) {
	defer func() { _ = socket.Close() }()
	conn, err := a.hub.Connect(id, push.WithPolicy(push.Block()))
	if err != nil {
		return // The hub was stopped.
	}
	defer conn.Close()
	// This frees a read and a write that are stuck.
	a.running.Go(func() {
		<-conn.Done()
		_ = socket.Close()
	})

	if err := socket.SetDeadline(time.Now().Add(cmp.Or(a.HandshakeTime, 5*time.Second))); err != nil {
		return // Safety net: the socket was closed in this moment.
	}
	if err := greet(socket, socket); err != nil {
		return
	}
	if _, err := io.WriteString(socket, greeting); err != nil {
		return // Safety net: the client left in this moment.
	}
	if err := socket.SetDeadline(time.Time{}); err != nil {
		return // Safety net, as above.
	}

	// The client says nothing more, so the read ends when it leaves.
	ctx, left := context.WithCancel(context.Background())
	defer left()
	a.running.Go(func() {
		defer left()
		_, _ = io.Copy(io.Discard, socket)
	})
	_ = conn.Serve(ctx, func(d *push.Delivery) error {
		_, err := socket.Write(d.Message.Frame)
		return err
	})
}

// greet reads the greeting of the other side.
func greet(r io.Reader, socket net.Conn) error {
	got := make([]byte, len(greeting))
	if _, err := io.ReadFull(r, got); err != nil {
		return err
	}
	if string(got) != greeting {
		return fmt.Errorf("%s greets with %q", socket.RemoteAddr(), got)
	}
	return nil
}

// Stop implements push.Adapter.
func (a *LengthPrefixed) Stop(ctx context.Context) error {
	_ = a.listener.Close()
	err := a.hub.Stop(ctx)
	// The hub has closed the connections, and with them the sockets.
	done := make(chan struct{})
	go func() {
		a.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return err
	case <-ctx.Done():
		return errors.Join(err, ctx.Err()) // Safety net: nothing here waits for long.
	}
}

// DialLengthPrefixed connects a client to a server that speaks as LengthPrefixed does.
func DialLengthPrefixed(ctx context.Context, addr string) (Client, error) {
	socket, err := new(net.Dialer).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	c := &lengthPrefixedClient{Conn: socket, r: bufio.NewReader(socket)}
	if deadline, ok := ctx.Deadline(); ok {
		_ = socket.SetDeadline(deadline)
	}
	if _, err = io.WriteString(socket, greeting); err == nil {
		err = greet(c.r, socket)
	}
	if err != nil {
		_ = socket.Close()
		return nil, err
	}
	return c, socket.SetDeadline(time.Time{})
}

type lengthPrefixedClient struct {
	net.Conn
	r *bufio.Reader
}

func (c *lengthPrefixedClient) Next() ([]byte, error) {
	head, err := c.r.Peek(4)
	if err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(head)
	if size > maxFrame {
		return nil, fmt.Errorf("a frame of %d bytes", size)
	}
	frame := make([]byte, 4+int(size))
	_, err = io.ReadFull(c.r, frame)
	return frame, err
}

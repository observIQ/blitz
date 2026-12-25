package capacitytest

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// InBubble runs f as a parallel subtest in a bubble.
func InBubble(t *testing.T, name string, f func(t *testing.T)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, f)
	})
}

// Memory is a listener whose connections are in memory. They behave like those of the
// system on one machine.
type Memory struct {
	conns  chan net.Conn
	done   chan struct{}
	closed sync.Once
}

// Listen returns a listener in memory.
func Listen() *Memory { return &Memory{conns: make(chan net.Conn), done: make(chan struct{})} }

// Accept implements net.Listener.
func (m *Memory) Accept() (net.Conn, error) {
	select {
	case conn := <-m.conns:
		return conn, nil
	case <-m.done:
		return nil, net.ErrClosed
	}
}

// Close implements net.Listener.
func (m *Memory) Close() error {
	m.closed.Do(func() { close(m.done) })
	return nil
}

// Addr implements net.Listener.
func (*Memory) Addr() net.Addr { return memoryAddr{} }

// DialContext connects to the listener, whatever the address is.
func (m *Memory) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := newPipe()
	select {
	case m.conns <- server:
		return client, nil
	case <-m.done:
		return nil, syscall.ECONNREFUSED
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ServeHTTP has h answer the requests of the clients of the listener that it returns.
func ServeHTTP(t *testing.T, h http.Handler) *Memory {
	t.Helper()
	m, server := Listen(), &http.Server{Handler: h, ReadHeaderTimeout: patience}
	go func() { _ = server.Serve(m) }()
	t.Cleanup(func() { _ = server.Close() })
	return m
}

type memoryAddr struct{}

func (memoryAddr) Network() string { return "memory" }
func (memoryAddr) String() string  { return "memory" }

// bufferSize is that of one direction of a connection, about as large as that of a system.
const bufferSize = 64 << 10

// direction is what one end of a connection has written and the other has not read yet.
type direction struct {
	mu      sync.Mutex
	changed *sync.Cond
	data    []byte
	ended   bool // the writer has closed its end
	left    bool // the reader has closed its end
	reset   bool // the writer has closed its end without reading all that it had
	// Deadlines of the reader and the writer.
	read, write deadline
}

// deadline is the zero time if there is none.
type deadline struct {
	at    time.Time
	timer *time.Timer
}

func (d *deadline) passed() bool { return !d.at.IsZero() && !time.Now().Before(d.at) }

func (d *direction) setDeadline(which *deadline, at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if which.timer != nil {
		which.timer.Stop()
	}
	which.at = at
	// The race detector fails now and then in timers that fire at once in a bubble. One
	// that has passed needs none, since those who wait look again.
	if wait := time.Until(at); !at.IsZero() && wait > 0 {
		which.timer = time.AfterFunc(wait, d.wake)
	}
	d.changed.Broadcast()
}

func (d *direction) wake() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.changed.Broadcast()
}

func (d *direction) take(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for {
		switch {
		case d.left:
			return 0, net.ErrClosed
		case d.read.passed():
			return 0, os.ErrDeadlineExceeded
		case d.reset:
			return 0, syscall.ECONNRESET
		case len(d.data) > 0:
			n := copy(p, d.data)
			d.data = d.data[n:]
			d.changed.Broadcast()
			return n, nil
		case d.ended:
			return 0, io.EOF
		case len(p) == 0:
			return 0, nil
		}
		d.changed.Wait()
	}
}

func (d *direction) put(p []byte) (n int, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for {
		switch {
		case d.ended:
			return n, net.ErrClosed
		case d.write.passed():
			return n, os.ErrDeadlineExceeded
		case d.left:
			return n, syscall.EPIPE
		}
		part := min(len(p)-n, bufferSize-len(d.data))
		d.data = append(d.data, p[n:n+part]...)
		if n += part; part > 0 {
			d.changed.Broadcast()
		}
		if n == len(p) {
			return n, nil
		}
		if part == 0 {
			d.changed.Wait()
		}
	}
}

// memoryConn is one end of a connection.
type memoryConn struct{ in, out *direction }

func newPipe() (client, server net.Conn) {
	a, b := &direction{}, &direction{}
	a.changed, b.changed = sync.NewCond(&a.mu), sync.NewCond(&b.mu)
	return memoryConn{a, b}, memoryConn{b, a}
}

func (c memoryConn) Read(p []byte) (int, error)  { return c.in.take(p) }
func (c memoryConn) Write(p []byte) (int, error) { return c.out.put(p) }

// Close resets the connection if there is something left to read, as TCP does.
func (c memoryConn) Close() error {
	c.in.mu.Lock()
	unread := len(c.in.data) > 0 && !c.in.left
	c.in.left = true
	c.in.changed.Broadcast()
	c.in.mu.Unlock()
	c.out.mu.Lock()
	defer c.out.mu.Unlock()
	c.out.ended, c.out.reset = true, c.out.reset || unread
	c.out.changed.Broadcast()
	return nil
}

func (memoryConn) LocalAddr() net.Addr  { return memoryAddr{} }
func (memoryConn) RemoteAddr() net.Addr { return memoryAddr{} }

func (c memoryConn) SetReadDeadline(t time.Time) error {
	c.in.setDeadline(&c.in.read, t)
	return nil
}

func (c memoryConn) SetWriteDeadline(t time.Time) error {
	c.out.setDeadline(&c.out.write, t)
	return nil
}

func (c memoryConn) SetDeadline(t time.Time) error {
	_ = c.SetReadDeadline(t)
	return c.SetWriteDeadline(t)
}

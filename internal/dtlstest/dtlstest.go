// Package dtlstest gives tests a DTLS 1.2 server and a relay that sees what crosses the
// network.
package dtlstest

import (
	"crypto/tls"
	"net"
	"sync"
	"testing"

	"github.com/pion/dtls/v3"
	"github.com/stretchr/testify/require"
)

// Server is a DTLS server that keeps what it receives.
type Server struct {
	listener net.Listener

	mu       sync.Mutex
	conns    []net.Conn
	messages []string
	closed   int
}

// NewServer starts a server on a free loopback port and stops it with the test.
func NewServer(t *testing.T, cert tls.Certificate, opts ...dtls.ServerOption) *Server {
	t.Helper()
	opts = append([]dtls.ServerOption{dtls.WithCertificates(cert)}, opts...)
	l, err := dtls.ListenWithOptions("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}, opts...)
	require.NoError(t, err)
	s := &Server{listener: l}
	t.Cleanup(func() {
		_ = l.Close()
		s.Disconnect()
	})
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go s.serve(conn.(*dtls.Conn))
		}
	}()
	return s
}

func (s *Server) serve(conn *dtls.Conn) {
	defer conn.Close()
	if err := conn.Handshake(); err != nil {
		return
	}
	s.mu.Lock()
	s.conns = append(s.conns, conn)
	s.mu.Unlock()

	buf := make([]byte, 1<<16)
	for {
		n, err := conn.Read(buf)
		s.mu.Lock()
		if err != nil {
			s.closed++
			s.mu.Unlock()
			return
		}
		s.messages = append(s.messages, string(buf[:n]))
		s.mu.Unlock()
	}
}

// Addr is the server's host:port.
func (s *Server) Addr() string { return s.listener.Addr().String() }

// Messages returns the content of each record received so far.
func (s *Server) Messages() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.messages...)
}

// Associations returns how many handshakes have succeeded, and how many of those
// associations have ended.
func (s *Server) Associations() (opened, closed int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns), s.closed
}

// Disconnect ends every association with a close_notify.
func (s *Server) Disconnect() {
	s.mu.Lock()
	conns := append([]net.Conn(nil), s.conns...)
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// Relay passes datagrams between clients and a server, and keeps those of the clients.
type Relay struct {
	conn *net.UDPConn

	mu     sync.Mutex
	server string
	peers  map[string]net.Conn
	sent   [][]byte
}

// NewRelay listens on addr, or on a free loopback port when it is empty, and passes
// datagrams on to server. An empty server makes a target that never answers.
func NewRelay(t *testing.T, addr, server string) *Relay {
	t.Helper()
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	local, err := net.ResolveUDPAddr("udp", addr)
	require.NoError(t, err)
	conn, err := net.ListenUDP("udp", local)
	require.NoError(t, err)
	r := &Relay{conn: conn, server: server, peers: map[string]net.Conn{}}
	t.Cleanup(r.Close)
	go r.run()
	return r
}

func (r *Relay) run() {
	buf := make([]byte, 1<<16)
	for {
		n, client, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		data := append([]byte(nil), buf[:n]...)
		if peer := r.record(client, data); peer != nil {
			_, _ = peer.Write(data)
		}
	}
}

// record keeps data and returns the connection to the server for client.
func (r *Relay) record(client *net.UDPAddr, data []byte) net.Conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, data)
	if r.server == "" {
		return nil
	}
	if peer := r.peers[client.String()]; peer != nil {
		return peer
	}
	peer, err := net.Dial("udp", r.server)
	if err != nil {
		return nil
	}
	r.peers[client.String()] = peer
	go func() {
		buf := make([]byte, 1<<16)
		for {
			n, err := peer.Read(buf)
			if err != nil {
				return
			}
			_, _ = r.conn.WriteToUDP(buf[:n], client)
		}
	}()
	return peer
}

// Addr is the relay's host:port.
func (r *Relay) Addr() string { return r.conn.LocalAddr().String() }

// Sent returns the datagrams that clients have sent so far.
func (r *Relay) Sent() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([][]byte(nil), r.sent...)
}

// Close closes the port at once, as a host does when the receiver's process dies.
func (r *Relay) Close() {
	_ = r.conn.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.peers {
		_ = p.Close()
	}
}

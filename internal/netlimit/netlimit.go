// Package netlimit bounds the connections of a server.
package netlimit

import (
	"net"
	"sync"
)

// Listener returns l, but it accepts no further connection while there are limit. Those
// that come then wait until one is closed.
func Listener(l net.Listener, limit int) net.Listener {
	return &listener{Listener: l, free: make(chan struct{}, limit)}
}

type listener struct {
	net.Listener
	free chan struct{}
}

func (l *listener) Accept() (net.Conn, error) {
	// A close does not end this wait. The end of a connection does, so a server has to end
	// them all when it stops, or give them timeouts.
	l.free <- struct{}{}
	conn, err := l.Listener.Accept()
	if err != nil {
		<-l.free
		return nil, err
	}
	return &limited{Conn: conn, release: sync.OnceFunc(func() { <-l.free })}, nil
}

type limited struct {
	net.Conn
	release func()
}

func (c *limited) Close() error {
	defer c.release()
	return c.Conn.Close()
}

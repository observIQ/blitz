package netlimit

import (
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTheListenerWaitsForAPlace(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	l := Listener(inner, 2)
	accepted := make(chan net.Conn)
	ended := make(chan error, 1)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				ended <- err
				return
			}
			accepted <- conn
		}
	}()
	next := func() net.Conn {
		select {
		case conn := <-accepted:
			return conn
		case <-time.After(10 * time.Second):
			require.FailNow(t, "nobody was accepted")
			return nil
		}
	}
	for range 3 {
		client, err := net.Dial("tcp", inner.Addr().String())
		require.NoError(t, err)
		defer func() { _ = client.Close() }()
	}
	first, second := next(), next()
	require.Never(t, func() bool { return len(l.(*listener).free) != 2 }, 50*time.Millisecond, 5*time.Millisecond)
	select {
	case <-accepted:
		require.FailNow(t, "one too many")
	default:
	}
	require.NoError(t, first.Close())
	require.Error(t, first.Close(), "closed again, which must not free a second place")
	third := next()

	// The end of the listener shows once there is a place.
	require.NoError(t, l.Close())
	require.NoError(t, second.Close())
	require.NoError(t, third.Close())
	select {
	case err := <-ended:
		require.ErrorIs(t, err, net.ErrClosed)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the listener still accepts")
	}
	require.Empty(t, l.(*listener).free)
}

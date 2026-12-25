package pushtest

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/push"
)

func TestLengthPrefixedKeepsTheContract(t *testing.T) {
	Contract(t, func(*testing.T) Subject {
		a := &LengthPrefixed{}
		return Subject{Adapter: a, Dial: func(ctx context.Context) (Client, error) { return DialLengthPrefixed(ctx, a.Addr()) }}
	})
}

func TestLengthPrefixedFrames(t *testing.T) {
	a := &LengthPrefixed{}
	frame, err := a.Encode(t.Context(), &push.Message{Log: &embed.LogRecord{Message: "abc"}})
	require.NoError(t, err)
	require.Equal(t, []byte("\x00\x00\x00\x03abc"), frame)
	_, err = a.Encode(t.Context(), &push.Message{Span: &embed.Span{}})
	require.EqualError(t, err, "the adapter has no frame for traces")
}

func TestAFailedHandshakeEndsTheConnection(t *testing.T) {
	a := &LengthPrefixed{}
	r := newRig(t, Subject{Adapter: a})
	for i, hello := range []string{"GET / HTTP/1.1\r\n", ""} {
		socket, err := net.Dial("tcp", a.Addr())
		require.NoError(t, err)
		if hello == "" {
			require.NoError(t, socket.Close())
		} else {
			_, err = io.WriteString(socket, hello)
			require.NoError(t, err)
			require.NoError(t, socket.SetReadDeadline(time.Now().Add(patience)))
			n, _ := io.Copy(io.Discard, socket)
			require.Zero(t, n, "an answer to a wrong greeting")
			require.NoError(t, socket.Close())
		}
		r.await(t, i+1, push.StateClosed)
	}
	r.await(t, 0, push.StateActive)
}

func TestAClientThatNeverGreetsDoesNotHoldTheStop(t *testing.T) {
	a := &LengthPrefixed{}
	r := newRig(t, Subject{Adapter: a})
	socket, err := net.Dial("tcp", a.Addr())
	require.NoError(t, err)
	defer func() { _ = socket.Close() }()
	r.await(t, 1, push.StateOpen)
	r.mustPublish(t, "it gets nothing")
	require.NoError(t, r.stop(patience))
	n, _ := io.Copy(io.Discard, socket)
	require.Zero(t, n)
}

func TestAClientThatNeverGreetsIsCutOff(t *testing.T) {
	a := &LengthPrefixed{HandshakeTime: 10 * time.Millisecond}
	r := newRig(t, Subject{Adapter: a})
	socket, err := net.Dial("tcp", a.Addr())
	require.NoError(t, err)
	defer func() { _ = socket.Close() }()
	r.await(t, 1, push.StateClosed)
}

func TestDialRefusesAnotherProtocol(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	go func() {
		for _, answer := range []string{"HTTP/1.1 400 Bad Request\r\n", greeting + "\xff\xff\xff\xff"} {
			socket, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(socket, answer)
			_, _ = io.Copy(io.Discard, socket)
			_ = socket.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	_, err = DialLengthPrefixed(ctx, l.Addr().String())
	require.ErrorContains(t, err, "greets with")
	c, err := DialLengthPrefixed(ctx, l.Addr().String())
	require.NoError(t, err)
	_, err = c.Next()
	require.EqualError(t, err, "a frame of 4294967295 bytes")
	require.NoError(t, c.Close())
}

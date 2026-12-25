// Package stoptest checks how an output stops while others still write to it.
package stoptest

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/observiq/blitz/generator/count"
	"github.com/stretchr/testify/require"
)

// Output is what the checks need of an output.
type Output struct {
	Write func(context.Context) error
	Stop  func(context.Context) error
}

const (
	writers = 16
	enough  = 500 // records before a busy output stops
	late    = 100 // writes after Stop
	// patience is far above what a check takes, also on a busy machine.
	patience = 30 * time.Second
	tick     = 5 * time.Millisecond
	// brief is how long a Stop has that cannot send its records.
	brief = 200 * time.Millisecond
)

// load writes to an output from several goroutines, each until a write fails.
type load struct {
	output  Output
	tracker *count.Tracker
	ended   chan struct{} // closes after the last write

	mu       sync.Mutex
	accepted []count.Permit
}

func start(o Output) *load {
	l := &load{output: o, tracker: count.NewTracker(1 << 40), ended: make(chan struct{})}
	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			for {
				if err := l.write(); err != nil {
					return
				}
			}
		})
	}
	go func() {
		wg.Wait()
		close(l.ended)
	}()
	return l
}

func (l *load) write() error {
	permit, _, _ := l.tracker.Acquire()
	if err := l.output.Write(count.WithPermit(context.Background(), permit)); err != nil {
		permit.Release()
		return err
	}
	permit.Commit()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.accepted = append(l.accepted, permit)
	return nil
}

func (l *load) taken() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.accepted)
}

func wait(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(patience):
		require.FailNow(t, what)
	}
}

// Busy stops an output while it is written to. Every write fails from then on, and
// what the output took before is sent.
func Busy(t *testing.T, o Output) {
	t.Helper()
	l := start(o)
	require.Eventually(t, func() bool { return l.taken() >= enough }, patience, tick)
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	require.NoError(t, o.Stop(ctx))
	l.finish(t)
	for _, p := range l.accepted {
		require.True(t, p.Delivered(), "a record that the output took was not sent")
	}
}

// Full stops an output that cannot send, once it has taken as many records as it can
// hold. The writes that wait for room end while it still cannot. Then release, if there
// is one, lets it send.
func Full(t *testing.T, o Output, holds int, release func()) {
	t.Helper()
	l := start(o)
	require.Eventually(t, func() bool { return l.taken() == holds }, patience, tick)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		defer cancel()
		_ = o.Stop(ctx) // Whether it can send the rest is not the question here.
	}()
	wait(t, l.ended, "a write still waits for room after Stop")
	if release != nil {
		release()
	}
	wait(t, stopped, "Stop hangs")
	require.Equal(t, holds, l.taken())
	l.finish(t)
}

// Silent starts a server that says nothing on the connections that it takes. Each of
// them comes out of accepted, and closes when the test is over.
func Silent(t *testing.T) (address string, accepted <-chan net.Conn) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	taken := make(chan net.Conn)
	over, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			select {
			case taken <- conn:
			case <-over:
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(over)
		_ = l.Close()
		<-ended
	})
	return l.Addr().String(), taken
}

// Accept waits for the next connection from Silent.
func Accept(t *testing.T, accepted <-chan net.Conn) net.Conn {
	t.Helper()
	select {
	case conn := <-accepted:
		return conn
	case <-time.After(patience):
		require.FailNow(t, "there is no connection")
		return nil
	}
}

// Silenced stops an output that waits for the answer of a silent server. With nothing in
// the queue, Stop ends that wait itself. Otherwise it tries to connect once more, until
// its context ends, and then the records are lost.
func Silenced(t *testing.T, start func(t *testing.T, address string) Output) {
	for name, records := range map[string]int{"nothing queued": 0, "records queued": 3} {
		t.Run(name, func(t *testing.T) {
			address, accepted := Silent(t)
			l := &load{output: start(t, address), tracker: count.NewTracker(1 << 40)}
			Accept(t, accepted)
			for range records {
				require.NoError(t, l.write())
			}
			ctx := context.Background()
			if records > 0 {
				short, cancel := context.WithTimeout(ctx, brief)
				defer cancel()
				ctx = short
			}
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				_ = l.output.Stop(ctx) // It may say that records are lost, or not.
			}()
			wait(t, stopped, "Stop hangs")
			for _, p := range l.accepted {
				wait(t, p.Settled(), "nobody settled a record that the output took")
				require.False(t, p.Delivered(), "a record counts that nobody got")
			}
		})
	}
}

// finish checks that nothing gets in after Stop, and that all that did is settled.
func (l *load) finish(t *testing.T) {
	t.Helper()
	wait(t, l.ended, "a write still waits after Stop")
	for range late {
		require.Error(t, l.write(), "a write after Stop")
	}
	for _, p := range l.accepted {
		wait(t, p.Settled(), "nobody sent or settled a record that the output took")
	}
}

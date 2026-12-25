// Package pushtest tests whether a wire adapter keeps the contract of push.Adapter.
package pushtest

import (
	"bytes"
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/push"
)

const (
	// patience is how long something may take that has to happen.
	patience = 20 * time.Second
	tick     = 5 * time.Millisecond
	// writeTime is how long a generator waits here for a client that does not read.
	writeTime = 300 * time.Millisecond
	// largeRecord fills the buffers of a socket soon, and no buffers hold enoughRecords.
	largeRecord   = 1 << 20
	enoughRecords = 300
)

// Subject is an adapter that has not been started, and the client side of its protocol.
type Subject struct {
	Adapter push.Adapter
	// Dial connects a client and returns once the client's part of the handshake is
	// over. It is called only after the adapter was started, possibly on several
	// goroutines, and also after it was stopped.
	Dial func(ctx context.Context) (Client, error)
}

// Client is one client. It reads only when Next is called, so one that is not asked is
// slow.
type Client interface {
	// Next waits for the next frame and returns it as Adapter.Encode made it. It returns
	// an error once the connection is over.
	Next() ([]byte, error)
	// Close leaves without a farewell, also while Next waits.
	Close() error
}

// Contract runs the tests that every adapter has to pass. fresh returns another subject
// each time, and can use t.Cleanup.
//
// It is for protocols whose connections have the policy push.Block or push.SSE. The
// records are logs.
func Contract(t *testing.T, fresh func(t *testing.T) Subject) {
	before := goroutines()
	for name, test := range map[string]func(*testing.T, *rig){
		"every client gets every record in order":   everyClient,
		"frames stay whole":                         wholeFrames,
		"a counted record waits for the client":     countedRecord,
		"a slow client blocks the publisher":        slowClient,
		"a client that leaves is noticed":           leavingClient,
		"a client that leaves frees the publisher":  leavingWhileBlocked,
		"stopping lets clients have their records":  stopInOrder,
		"stopping does not wait for a stuck client": stopWithStuckClient,
		"after the stop nobody is served":           afterStop,
	} {
		t.Run(name, func(t *testing.T) { test(t, newRig(t, fresh(t))) })
	}
	t.Run("no goroutine is left", func(t *testing.T) {
		var left []string
		if !assert.Eventually(t, func() bool {
			left = left[:0]
			for id, stack := range goroutines() {
				// The runtime of a test starts goroutines of its own.
				if _, old := before[id]; !old && !strings.Contains(stack, "pushtest.Contract") {
					left = append(left, stack)
				}
			}
			return len(left) == 0
		}, patience, tick) {
			t.Log(strings.Join(left, "\n\n"))
		}
	})
}

// goroutines returns the stacks of all goroutines but this one, by their number.
func goroutines() map[string]string {
	buf := make([]byte, 8<<20)
	all := strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n")
	stacks := map[string]string{}
	for _, stack := range all[1:] {
		id, _, _ := strings.Cut(strings.TrimPrefix(stack, "goroutine "), " ")
		stacks[id] = stack
	}
	return stacks
}

// rig is a started adapter.
type rig struct {
	Subject
	hub *push.Hub

	mu     sync.Mutex
	states map[*push.Conn]push.State
}

func newRig(t *testing.T, s Subject) *rig {
	t.Helper()
	r := &rig{Subject: s, states: map[*push.Conn]push.State{}}
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	var err error
	r.hub, err = push.Start(ctx, s.Adapter, push.HubOptions{Hooks: push.Hooks{OnTransition: func(c *push.Conn, _, to push.State) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.states[c] = to
	}}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.stop(time.Second) })
	return r
}

func (r *rig) stop(limit time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	return r.Adapter.Stop(ctx)
}

// await waits until n connections are in a state.
func (r *rig) await(t *testing.T, n int, state push.State) {
	t.Helper()
	require.Eventually(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		found := 0
		for _, s := range r.states {
			if s == state {
				found++
			}
		}
		return found == n
	}, patience, tick, "waiting for %d connections that are %s", n, state)
}

// connect returns n clients that get records, in the order in which they connected.
func (r *rig) connect(t *testing.T, n int) []*client {
	t.Helper()
	var all []*client
	for range n {
		all = append(all, r.dial(t))
		r.await(t, len(all), push.StateActive)
	}
	return all
}

func (r *rig) dial(t *testing.T) *client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	c, err := r.Dial(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return &client{Client: c}
}

// publish writes one log as a generator does, and reports whether it had time enough.
func (r *rig) publish(ctx context.Context, limit time.Duration, message string) (inTime bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	err = r.hub.ConsumeLogs(ctx, []embed.LogRecord{{Message: message}})
	return ctx.Err() == nil, err
}

func (r *rig) mustPublish(t *testing.T, messages ...string) {
	t.Helper()
	for _, m := range messages {
		_, err := r.publish(context.Background(), patience, m)
		require.NoError(t, err)
	}
}

// frame returns what a client has to get for a log.
func (r *rig) frame(t *testing.T, message string) []byte {
	t.Helper()
	frame, err := r.Adapter.Encode(context.Background(), &push.Message{Log: &embed.LogRecord{Message: message}})
	require.NoError(t, err)
	return frame
}

func (r *rig) requireFrames(t *testing.T, c *client, messages ...string) {
	t.Helper()
	for i, m := range messages {
		got, err := c.next(t)
		require.NoError(t, err, "record %d", i)
		if want := r.frame(t, m); !bytes.Equal(want, got) {
			require.Failf(t, "another frame", "record %d is %.200q and not %.200q", i, got, want)
		}
	}
}

// client does not wait forever.
type client struct{ Client }

func (c *client) next(t *testing.T) ([]byte, error) {
	t.Helper()
	var frame []byte
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		frame, err = c.Next()
	}()
	select {
	case <-done:
		return frame, err
	case <-time.After(patience):
		_ = c.Close()
		require.FailNow(t, "the client got nothing")
		return nil, nil
	}
}

// numbered returns a large message that starts with its number.
func numbered(i int) string { return fmt.Sprintf("%06d%s", i, strings.Repeat("x", largeRecord)) }

// block publishes large records until a client that does not read makes the generator
// give up. It returns the messages that were taken in time, and all of them.
func (r *rig) block(t *testing.T) (taken, all []string) {
	t.Helper()
	for i := range enoughRecords {
		m := numbered(i)
		all = append(all, m)
		if inTime, _ := r.publish(context.Background(), writeTime, m); !inTime {
			return taken, all
		}
		taken = append(taken, m)
	}
	require.FailNow(t, "the client does not read, and the publisher never waited for it")
	return nil, nil
}

func everyClient(t *testing.T, r *rig) {
	clients := r.connect(t, 3)
	var messages []string
	for i := range 20 {
		messages = append(messages, fmt.Sprintf("record %d", i))
	}
	r.mustPublish(t, messages...)
	for _, c := range clients {
		r.requireFrames(t, c, messages...)
	}
	late := r.dial(t)
	r.await(t, 4, push.StateActive)
	r.mustPublish(t, "for all")
	for _, c := range append(clients, late) {
		r.requireFrames(t, c, "for all") // The late one gets nothing from before.
	}
}

func wholeFrames(t *testing.T, r *rig) {
	c := r.connect(t, 1)[0]
	for _, m := range []string{"", "\n", "a\nb", "a\r\nb\rc\n\n\nd", " a", "data: a", ":", "\x00", "gr\u00fc\u00df", numbered(0), "after"} {
		r.mustPublish(t, m)
		r.requireFrames(t, c, m)
	}
}

func countedRecord(t *testing.T, r *rig) {
	permit, _, ok := count.NewTracker(1).Acquire()
	require.True(t, ok)
	result := make(chan error, 1)
	go func() {
		_, err := r.publish(count.WithPermit(context.Background(), permit), patience, "counted")
		permit.Commit()
		result <- err
	}()
	c := r.dial(t)
	r.requireFrames(t, c, "counted")
	require.NoError(t, <-result)
	select {
	case <-permit.Settled():
	case <-time.After(patience):
		require.FailNow(t, "nobody settled the record")
	}
	require.True(t, permit.Delivered())
}

func slowClient(t *testing.T, r *rig) {
	clients := r.connect(t, 2)
	slow, fast := clients[0], clients[1]
	frames := make(chan []byte, enoughRecords)
	go func() {
		defer close(frames)
		for {
			frame, err := fast.Next()
			if err != nil {
				return
			}
			frames <- frame
		}
	}()
	taken, all := r.block(t)
	all = append(all, "the last")

	// The slow one reads again, so the generator can go on.
	result := make(chan error, 1)
	go func() {
		_, err := r.publish(context.Background(), patience, "the last")
		result <- err
	}()
	var got []string
	last := r.frame(t, "the last")
	for {
		frame, err := slow.next(t)
		require.NoError(t, err)
		if bytes.Equal(frame, last) {
			break
		}
		at := slices.IndexFunc(all, func(m string) bool { return bytes.Equal(frame, r.frame(t, m)) })
		require.GreaterOrEqual(t, at, 0, "a frame that nobody published")
		got = append(got, all[at])
	}
	require.NoError(t, <-result)
	// The record on which the generator gave up may still have been taken in the end.
	require.GreaterOrEqual(t, len(got), len(taken), "a record is missing that the client had taken")
	for i, m := range got {
		require.True(t, m == all[i], "record %d is out of order", i)
	}
	// The other one missed nothing, but a busy computer can take so long that the generator
	// gives up on a record before any client has it.
	gaveUp := len(taken)
	for i, m := range all {
		select {
		case frame := <-frames:
			if i == gaveUp && bytes.Equal(frame, last) {
				return
			}
			require.True(t, bytes.Equal(frame, r.frame(t, m)), "record %d of the fast client", i)
		case <-time.After(patience):
			require.FailNow(t, "the slow client held the fast one up")
		}
	}
}

func leavingClient(t *testing.T, r *rig) {
	clients := r.connect(t, 2)
	require.NoError(t, clients[0].Close())
	r.await(t, 1, push.StateClosed) // Although nobody writes to it.
	r.mustPublish(t, "for the other")
	r.requireFrames(t, clients[1], "for the other")
}

func leavingWhileBlocked(t *testing.T, r *rig) {
	c := r.connect(t, 1)[0]
	r.block(t)
	freed := make(chan bool, 1)
	go func() {
		inTime, _ := r.publish(context.Background(), patience, "too much")
		freed <- inTime
	}()
	require.NoError(t, c.Close())
	require.True(t, <-freed, "the publisher still waits for a client that has left")
	r.await(t, 1, push.StateClosed)
}

func stopInOrder(t *testing.T, r *rig) {
	c := r.connect(t, 1)[0]
	var messages []string
	for i := range 20 {
		messages = append(messages, fmt.Sprintf("record %d", i))
	}
	r.mustPublish(t, messages...)
	require.NoError(t, r.stop(patience))
	r.await(t, 1, push.StateClosed)
	r.requireFrames(t, c, messages...)
	_, err := c.next(t)
	require.Error(t, err, "the connection goes on after the stop")
}

func stopWithStuckClient(t *testing.T, r *rig) {
	r.connect(t, 1)
	// On a busy computer a record can take too long although there is room for it.
	for stuck := 0; stuck < 3; stuck++ {
		if taken, _ := r.block(t); len(taken) > 0 {
			stuck = 0
		}
	}
	// The hub takes half of the time to let the client read, and then closes the
	// connection. That has to free the write.
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- r.Adapter.Stop(ctx) }()
	select {
	case err := <-stopped:
		require.Error(t, err, "the client did not get everything")
		require.NoError(t, ctx.Err(), "a write is still stuck after its connection was closed")
	case <-time.After(patience):
		require.FailNow(t, "the stop waits for a client that does not read")
	}
	r.await(t, 1, push.StateClosed)
}

func afterStop(t *testing.T, r *rig) {
	require.NoError(t, r.stop(patience))
	require.NoError(t, r.stop(patience), "stopped again")
	_, err := r.publish(context.Background(), patience, "too late")
	require.ErrorIs(t, err, push.ErrHubStopped)
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	c, err := r.Dial(ctx)
	if err != nil {
		return
	}
	defer func() { _ = c.Close() }()
	_, err = (&client{Client: c}).next(t)
	require.Error(t, err, "a client is served after the stop")
}

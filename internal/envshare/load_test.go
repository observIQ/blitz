package envshare

import (
	"context"
	"errors"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/jonboulle/clockwork"
	"github.com/nats-io/nats.go"
	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// running counts the goroutines that a function of this package has started.
func running(t *testing.T, function string) int {
	t.Helper()
	var all strings.Builder
	require.NoError(t, pprof.Lookup("goroutine").WriteTo(&all, 2))
	return strings.Count(all.String(), "envshare."+function+"(")
}

func TestALaterLoadTakesOver(t *testing.T) {
	n := startNode(t, startServer(t), "a")
	load := func() (l *Load, begun chan struct{}, ended chan struct{}) {
		l, begun, ended = NewLoad(n), make(chan struct{}), make(chan struct{})
		l.Go(func() {
			close(begun)
			<-l.Done()
			close(ended)
		})
		require.Same(t, n, l.Node())
		return l, begun, ended
	}
	open := func(ch chan struct{}) bool {
		select {
		case <-ch:
			return false
		default:
			return true
		}
	}

	first, begun, ended := load()
	require.True(t, open(begun), "not before it takes over")
	require.NoError(t, first.TakeOver())
	<-begun

	_, failedBegun, _ := load() // this one never takes over
	require.True(t, open(failedBegun))
	require.True(t, open(ended))

	second, secondBegun, secondEnded := load()
	require.NoError(t, second.TakeOver())
	<-ended
	<-secondBegun
	require.True(t, open(secondEnded))
	require.True(t, open(failedBegun))

	other := NewLoad(startNode(t, startServer(t), "a"))
	require.NoError(t, other.TakeOver())
	require.True(t, open(secondEnded), "loads of another node do not matter")
	require.NoError(t, NewLoad(n).TakeOver())
	<-secondEnded
}

func TestALoadThatCannotPrepareChangesNothing(t *testing.T) {
	n := startNode(t, startServer(t), "a")
	current := func(l *Load) bool {
		ran := false
		require.Equal(t, l.IfCurrent(func() { ran = true }), ran)
		return ran
	}
	first := NewLoad(n)
	require.False(t, current(first), "not before it takes over")
	prepared := 0
	first.Prepare(func() error { prepared++; return nil })
	require.Zero(t, prepared)
	require.NoError(t, first.TakeOver())
	require.Equal(t, 1, prepared)
	require.True(t, current(first))

	second, failed := NewLoad(n), errors.New("no luck")
	second.Prepare(func() error { return failed })
	second.Go(func() { t.Error("it has not taken over") })
	require.ErrorIs(t, second.TakeOver(), failed)
	require.False(t, current(second))
	require.True(t, current(first))
	select {
	case <-first.Done():
		t.Fatal("it is over")
	default:
	}

	require.NoError(t, NewLoad(n).TakeOver())
	require.False(t, current(first))
	<-first.Done()
}

func TestLoadsFollowEachOtherWithoutAGap(t *testing.T) {
	n := startNode(t, startServer(t), "a")
	clock := clockwork.NewFakeClock()
	load := func() *Load {
		l := NewLoad(n)
		l.Clock = clock
		return l
	}
	first, second := load(), load()
	began := make(chan time.Time, 1)
	first.Go(func() { began <- first.Began() })
	start := clock.Now()
	require.NoError(t, first.TakeOver())
	require.Equal(t, start, <-began)
	clock.Advance(time.Minute)
	require.NoError(t, second.TakeOver())
	<-first.Done()
	require.Equal(t, start.Add(time.Minute), first.Ended())
	require.Equal(t, first.Ended(), second.Began())
}

func TestWithoutANodeThereIsNoLoad(t *testing.T) {
	load := NewLoad(nil)
	require.Nil(t, load)
	require.NoError(t, load.TakeOver())
}

// Of loads of the provider at once, one builds the environment for all of them, and
// the work of one is left at the end.
func TestLoadsAtOnce(t *testing.T) {
	n := startNode(t, startServer(t), "a")
	var built atomic.Int32
	const loads = 8
	envs := make(chan *datagen.Environment, loads)
	for range loads {
		go func() {
			load := NewLoad(n)
			env, err := Share(context.Background(), load, Options{
				Instance: "a", Provider: "a", Timeout: waitFor,
				Build: func() (*datagen.Environment, error) {
					built.Add(1)
					return build(t, 2, 2)()
				},
			})
			assert.NoError(t, err)
			assert.NoError(t, load.TakeOver())
			envs <- env
		}()
	}
	first := <-envs
	for range loads - 1 {
		require.True(t, equal(t, first, <-envs))
	}
	require.EqualValues(t, 1, built.Load())
	require.Eventually(t, func() bool { return running(t, "reportOthers") == 1 }, waitFor, tick)
	stopNode(t, n)
	require.Eventually(t, func() bool { return running(t, "reportOthers") == 0 }, waitFor, tick)
}

// Go can keep a stopped timer until the time at which it was due. The ping timer of the
// closed NATS connection leads to the node, so the test waits that long if it has to.
func TestAStoppedNodeIsFreed(t *testing.T) {
	url := startServer(t)
	node := func() weak.Pointer[coordination.Node] {
		n, err := coordination.New(coordination.Config{
			Servers: []string{url}, Simulation: "sim", Instance: "a",
			HeartbeatInterval: waitFor, MemberTimeout: 2 * waitFor, StartTimeout: waitFor,
		}, coordination.Options{})
		require.NoError(t, err)
		require.NoError(t, n.Start(context.Background()))
		for range 2 {
			load := NewLoad(n)
			_, err := Share(context.Background(), load, Options{Instance: "a", Provider: "a", Timeout: waitFor, Build: build(t, 2, 2)})
			require.NoError(t, err)
			require.NoError(t, load.TakeOver())
		}
		stopNode(t, n)
		return weak.Make(n)
	}()
	require.Eventually(t, func() bool {
		runtime.GC()
		_, held := byNode.Load(node)
		return node.Value() == nil && !held
	}, nats.DefaultPingInterval+waitFor, tick)
}

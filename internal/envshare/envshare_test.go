package envshare

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envwire"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const (
	waitFor = 20 * time.Second
	tick    = 5 * time.Millisecond
)

// startServer runs a real NATS server with default limits.
func startServer(t *testing.T) string {
	t.Helper()
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true})
	require.NoError(t, err)
	srv.Start()
	require.True(t, srv.ReadyForConnections(waitFor))
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	return srv.ClientURL()
}

func startNode(t *testing.T, url, instance string) *coordination.Node {
	t.Helper()
	n, err := coordination.New(coordination.Config{
		Servers: []string{url}, Simulation: "sim", Instance: instance,
		HeartbeatInterval: time.Second, MemberTimeout: 5 * time.Second, StartTimeout: waitFor,
	}, coordination.Options{})
	require.NoError(t, err)
	require.NoError(t, n.Start(context.Background()))
	t.Cleanup(func() { stopNode(t, n) })
	return n
}

func stopNode(t *testing.T, n *coordination.Node) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	require.NoError(t, n.Stop(ctx))
}

// build generates an environment of the given size. It leaves Now unset, as
// Blitz does, so no two calls give the same result.
func build(_ *testing.T, systems, users int) func() (*datagen.Environment, error) {
	return func() (*datagen.Environment, error) {
		seeds := datagen.NewSeedConfig()
		seeds.Shared = 7
		seeds.Init(zap.NewNop())
		return datagen.GenerateEnvironment(seeds, &datagen.EnvironmentOpts{SystemCount: systems, UserCount: users})
	}
}

func mustNotBuild(t *testing.T) func() (*datagen.Environment, error) {
	return func() (*datagen.Environment, error) {
		t.Error("only the provider may build the environment, and only when nobody has one")
		return nil, errors.New("must not build")
	}
}

func share(t *testing.T, n *coordination.Node, instance string, build func() (*datagen.Environment, error)) *datagen.Environment {
	t.Helper()
	env, err := Share(context.Background(), NewLoad(n), Options{Instance: instance, Provider: "a", Timeout: waitFor, Build: build})
	require.NoError(t, err)
	return env
}

// TestInstancesShareOneSnapshot starts the others before the provider, with an
// environment well over the server's default message limit.
func TestInstancesShareOneSnapshot(t *testing.T) {
	url := startServer(t)
	names := []string{"d", "c", "b", "a"}
	nodes := map[string]*coordination.Node{}
	for _, name := range names {
		nodes[name] = startNode(t, url, name)
	}
	envs := map[string]*datagen.Environment{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, name := range names[:3] {
		wg.Go(func() {
			env, err := Share(context.Background(), NewLoad(nodes[name]), Options{Instance: name, Provider: "a", Timeout: waitFor, Build: mustNotBuild(t)})
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			mu.Lock()
			defer mu.Unlock()
			envs[name] = env
		})
	}
	provided := share(t, nodes["a"], "a", build(t, 1000, 5000))
	wg.Wait()

	doc, err := nodes["b"].Fetch(context.Background(), "environment")
	require.NoError(t, err)
	require.Greater(t, len(doc.Payload.Data), 3<<20, "over the 1 MB default of NATS")
	require.Len(t, provided.Systems, 1000)
	require.Len(t, provided.Users, 5000)
	for _, name := range names[:3] {
		require.True(t, equal(t, provided, envs[name]), "%s has the provider's environment, certificate dates included", name)
	}
}

func equal(t *testing.T, a, b *datagen.Environment) bool {
	t.Helper()
	encode := func(env *datagen.Environment) string {
		pb, err := envwire.ToProto(env)
		require.NoError(t, err)
		data, err := envwire.Marshal(pb)
		require.NoError(t, err)
		return string(data)
	}
	return encode(a) == encode(b)
}

func TestTheSnapshotOutlivesItsProvider(t *testing.T) {
	url := startServer(t)
	a, b := startNode(t, url, "a"), startNode(t, url, "b")
	want := share(t, a, "a", build(t, 5, 5))
	share(t, b, "b", mustNotBuild(t))
	stopNode(t, a)

	c := startNode(t, url, "c")
	require.True(t, equal(t, want, share(t, c, "c", mustNotBuild(t))), "b hands it on")
	a = startNode(t, url, "a")
	require.True(t, equal(t, want, share(t, a, "a", mustNotBuild(t))), "a restarted provider takes the running one")
}

// shareInVain has b wait for a provider that does not come, and returns the error. The
// clock moves only while b waits, so b asks four times on any computer.
func shareInVain(t *testing.T, n *coordination.Node, logger *zap.Logger) error {
	t.Helper()
	const waits = 3
	clock := clockwork.NewFakeClock()
	done := make(chan error, 1)
	go func() {
		_, err := Share(context.Background(), NewLoad(n), Options{
			Instance: "b", Provider: "a", Timeout: waits * retryWait, Build: mustNotBuild(t), Logger: logger, Clock: clock,
		})
		done <- err
	}()
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	for range waits {
		require.NoError(t, clock.BlockUntilContext(ctx, 1))
		clock.Advance(retryWait)
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		t.Fatal("it still waits")
		return nil
	}
}

func TestNoProvider(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	err := shareInVain(t, startNode(t, startServer(t), "b"), zap.New(core))
	require.ErrorIs(t, err, coordination.ErrNotOffered)
	require.ErrorContains(t, err, `"a"`, "names the instance to start")
	require.Equal(t, 1, logs.FilterMessageSnippet("waiting for the simulated environment").Len())
}

func TestShareStopsWithItsContextAndItsNode(t *testing.T) {
	n := startNode(t, startServer(t), "b")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Share(ctx, NewLoad(n), Options{Instance: "b", Provider: "a", Timeout: waitFor, Build: mustNotBuild(t)})
	require.ErrorIs(t, err, context.Canceled)
	stopNode(t, n)
	_, err = Share(context.Background(), NewLoad(n), Options{Instance: "b", Provider: "a", Timeout: waitFor, Build: mustNotBuild(t)})
	require.ErrorIs(t, err, coordination.ErrNotRunning)
}

// TestShareStopsWhileItWaits ends the wait for the provider. The clock stands still, so
// nothing else does.
func TestShareStopsWhileItWaits(t *testing.T) {
	for name, want := range map[string]error{"context": context.Canceled, "node": coordination.ErrNotRunning} {
		t.Run(name, func(t *testing.T) {
			n := startNode(t, startServer(t), "b")
			clock := clockwork.NewFakeClock()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := Share(ctx, NewLoad(n), Options{Instance: "b", Provider: "a", Timeout: waitFor, Build: mustNotBuild(t), Clock: clock})
				done <- err
			}()
			waitCtx, stopWaiting := context.WithTimeout(context.Background(), waitFor)
			defer stopWaiting()
			require.NoError(t, clock.BlockUntilContext(waitCtx, 1))
			if name == "node" {
				stopNode(t, n)
			} else {
				cancel()
			}
			select {
			case err := <-done:
				require.ErrorIs(t, err, want)
			case <-waitCtx.Done():
				t.Fatal("it still waits")
			}
		})
	}
}

// TestProviderDoesNotGuess pins that a provider that cannot tell whether an
// environment exists does not make a second one.
func TestProviderDoesNotGuess(t *testing.T) {
	url := startServer(t)
	nc, err := nats.Connect(url)
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	_, err = nc.Subscribe("blitz.sim.offer.environment", func(m *nats.Msg) { _ = m.Respond([]byte("\xff")) })
	require.NoError(t, err)
	require.NoError(t, nc.Flush())
	n := startNode(t, url, "a")
	_, err = Share(context.Background(), NewLoad(n), Options{Instance: "a", Provider: "a", Timeout: 400 * time.Millisecond, Build: mustNotBuild(t)})
	require.Error(t, err)
}

// unknownAdmin encodes an environment whose storage array names an admin that it has
// no user for.
func unknownAdmin(t *testing.T) []byte {
	b, err := envwire.Marshal(&environmentv1.Environment{
		SchemaVersion:  envwire.SchemaVersion,
		StorageSystems: []*environmentv1.StorageSystem{{AdminUsername: "nobody"}},
	})
	require.NoError(t, err)
	return b
}

func TestUnusableEnvironments(t *testing.T) {
	good := func(t *testing.T, version uint32) []byte {
		env, err := build(t, 2, 2)()
		require.NoError(t, err)
		pb, err := envwire.ToProto(env)
		require.NoError(t, err)
		b, err := envwire.Marshal(pb)
		require.NoError(t, err)
		// A later schema_version (field 1) overrides the first.
		return append(b, 0x08, byte(version))
	}
	for name, tc := range map[string]struct {
		payload coordination.Payload
		is      error
		text    string
	}{
		"newer schema": {coordination.Payload{Type: payloadType, Version: 2, Data: good(t, 2)}, envwire.ErrUnsupportedVersion, "got 2"},
		"other type":   {coordination.Payload{Type: "x.Y", Version: 1, Data: good(t, 1)}, nil, "x.Y"},
		"inconsistent": {coordination.Payload{Type: payloadType, Version: 1, Data: unknownAdmin(t)}, nil, "run the same Blitz version everywhere"},
	} {
		t.Run(name, func(t *testing.T) {
			url := startServer(t)
			require.NoError(t, startNode(t, url, "b").Offer(context.Background(), "environment", tc.payload))
			n := startNode(t, url, "a")
			start := time.Now()
			_, err := Share(context.Background(), NewLoad(n), Options{Instance: "a", Provider: "a", Timeout: waitFor, Build: mustNotBuild(t)})
			require.ErrorContains(t, err, tc.text)
			if tc.is != nil {
				require.ErrorIs(t, err, tc.is)
			}
			require.Less(t, time.Since(start), waitFor/2, "waiting would not help")
		})
	}
}

func TestBuildErrors(t *testing.T) {
	n := startNode(t, startServer(t), "a")
	failed := errors.New("no luck")
	opts := Options{Instance: "a", Provider: "a", Timeout: waitFor, Build: func() (*datagen.Environment, error) { return nil, failed }}
	_, err := Share(context.Background(), NewLoad(n), opts)
	require.ErrorIs(t, err, failed)
	opts.Build = func() (*datagen.Environment, error) {
		return &datagen.Environment{Users: []*datagen.UserIdentity{nil}}, nil
	}
	_, err = Share(context.Background(), NewLoad(n), opts)
	require.ErrorContains(t, err, "users[0]")
}

// TestTraceContextAgrees pins that the header on the messages and the
// trace_context field in the snapshot name the same span, also after a relay.
func TestTraceContextAgrees(t *testing.T) {
	url := startServer(t)
	a, b, c := startNode(t, url, "a"), startNode(t, url, "b"), startNode(t, url, "c")
	state, err := trace.ParseTraceState("vendor=value")
	require.NoError(t, err)
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: trace.FlagsSampled, TraceState: state,
	})
	_, err = Share(trace.ContextWithSpanContext(context.Background(), sc), NewLoad(a),
		Options{Instance: "a", Provider: "a", Timeout: waitFor, Build: build(t, 2, 2)})
	require.NoError(t, err)
	// The reader's own span must not replace the one in the snapshot.
	other := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{9}, SpanID: trace.SpanID{9}})
	_, err = Share(trace.ContextWithSpanContext(context.Background(), other), NewLoad(b),
		Options{Instance: "b", Provider: "a", Timeout: waitFor, Build: mustNotBuild(t)})
	require.NoError(t, err)
	stopNode(t, a)

	doc, err := c.Fetch(context.Background(), "environment")
	require.NoError(t, err)
	require.True(t, doc.SpanContext.Equal(sc.WithRemote(true)), "header")
	pb, err := envwire.Unmarshal(doc.Payload.Data)
	require.NoError(t, err)
	require.Equal(t, "00-01000000000000000000000000000000-0200000000000000-01", pb.GetTraceContext().GetTraceparent())
	require.Equal(t, "vendor=value", pb.GetTraceContext().GetTracestate())
}

func TestNoTraceContextWithoutASpan(t *testing.T) {
	n := startNode(t, startServer(t), "a")
	share(t, n, "a", build(t, 2, 2))
	doc, err := n.Fetch(context.Background(), "environment")
	require.NoError(t, err)
	pb, err := envwire.Unmarshal(doc.Payload.Data)
	require.NoError(t, err)
	require.Nil(t, pb.TraceContext)
}

// TestReportsAnotherEnvironment covers a provider that started while it could
// not reach the instances that already had one, such as a split NATS cluster.
func TestReportsAnotherEnvironment(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	url := startServer(t)
	a, b := startNode(t, url, "a"), startNode(t, url, "b")
	load := NewLoad(a)
	_, err := Share(context.Background(), load, Options{Instance: "a", Provider: "a", Timeout: waitFor, Build: build(t, 2, 2), Logger: zap.New(core)})
	require.NoError(t, err)
	require.NoError(t, load.TakeOver())
	share(t, b, "b", mustNotBuild(t))
	differs := func() int { return logs.FilterMessageSnippet("another simulated environment").Len() }

	c := startNode(t, url, "c")
	set := func(digest string) {
		require.NoError(t, c.SetState(context.Background(), "environment", coordination.Payload{Type: digestType, Version: 1, Data: []byte(digest)}))
	}
	set("different")
	require.Eventually(t, func() bool { return differs() == 1 }, waitFor, tick)
	require.Equal(t, "c", logs.FilterMessageSnippet("another simulated environment").All()[0].ContextMap()["instance"])
	set("still different")
	require.Never(t, func() bool { return differs() > 1 }, 200*time.Millisecond, tick, "reported once per instance")
}

func TestSharing(t *testing.T) {
	url := startServer(t)
	names := func(n *coordination.Node) []string {
		var got []string
		for _, m := range Sharing(n.Snapshot()) {
			got = append(got, m.Instance)
		}
		return got
	}
	a, b := startNode(t, url, "a"), startNode(t, url, "b")
	other, waiting := startNode(t, url, "other"), startNode(t, url, "waiting")
	require.Eventually(t, func() bool { return len(waiting.Snapshot()) == 4 }, waitFor, tick)
	require.Empty(t, names(waiting), "without an environment, nobody has the same one")
	for _, n := range []*coordination.Node{a, b} {
		_, err := Share(t.Context(), NewLoad(n), Options{Instance: "a", Provider: "a", Timeout: waitFor, Build: build(t, 5, 5)})
		require.NoError(t, err)
	}
	require.NoError(t, other.SetState(t.Context(), name, coordination.Payload{Type: digestType, Version: digestVersion, Data: []byte("x")}))
	require.Eventually(t, func() bool {
		members := a.Snapshot()
		return len(members) == 4 && len(members[2].States) == 1 && len(names(a)) == 1 && len(names(b)) == 1
	}, waitFor, tick)
	require.Equal(t, []string{"b"}, names(a))
	require.Equal(t, []string{"a"}, names(b))
	require.Empty(t, names(waiting))
	stopNode(t, b)
	require.Eventually(t, func() bool { return len(names(a)) == 0 }, waitFor, tick)
}

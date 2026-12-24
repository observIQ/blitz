package config_test

import (
	"context"
	"fmt"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/observiq/blitz/config"
	"github.com/observiq/blitz/coordination"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func natsURL(t *testing.T) string {
	t.Helper()
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true})
	require.NoError(t, err)
	srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	require.True(t, srv.ReadyForConnections(10*time.Second))
	return srv.ClientURL()
}

// An embedding host can load modules again with the node it has. The background work
// of the earlier load then ends, but not before a further load has succeeded.
func TestALaterLoadTakesOver(t *testing.T) {
	url := natsURL(t)
	core, logs := observer.New(zap.ErrorLevel)
	yaml := func(instance, generator string) []byte {
		return fmt.Appendf(nil, `
generator: {type: %s}
output: {type: nop}
environment:
  seed_config: {shared: 3}
  traffic: {enabled: true}
  change_events: {duration: 1h}
  failures: {enabled: true, count: 20}
coordination: {servers: [%q], instance: %s, environmentProvider: a, partitions: [a, b]}
`, generator, url, instance)
	}
	opts := config.EmbedOpts{LogConsumer: &mockConsumer{}, Logger: zap.New(core)}
	node, err := config.NewCoordination(yaml("a", "nginx"), opts)
	require.NoError(t, err)
	require.NoError(t, node.Start(context.Background()))
	opts.Coordination = node

	working := func(want int) {
		t.Helper()
		for _, function := range []string{"envshare.reportOthers", "dispatch.(*Conditions).ShareRates", "dispatch.traceTimeline"} {
			require.Eventually(t, func() bool { return goroutines(t, function) == want }, 10*time.Second, 5*time.Millisecond, function)
		}
	}
	for range 2 {
		_, err = config.LoadModules(yaml("a", "nginx"), opts)
		require.NoError(t, err)
		working(1)
	}
	_, err = config.LoadModules(yaml("a", "hostmetrics"), opts)
	require.ErrorContains(t, err, "MetricConsumer")
	working(1)

	// The one that is left still does its work, once.
	other, err := config.NewCoordination(yaml("b", "nginx"), config.EmbedOpts{})
	require.NoError(t, err)
	require.NoError(t, other.Start(context.Background()))
	require.NoError(t, other.SetState(context.Background(), "environment", coordination.Payload{Type: "x", Version: 1}))
	require.Eventually(t, func() bool { return logs.Len() > 0 }, 10*time.Second, 5*time.Millisecond)
	require.Never(t, func() bool { return logs.Len() > 1 }, 200*time.Millisecond, 5*time.Millisecond, "reported once")
	require.NoError(t, other.Stop(context.Background()))
	require.NoError(t, node.Stop(context.Background()))
	working(0)
}

// goroutines counts those with a function on their stack.
func goroutines(t *testing.T, function string) (n int) {
	t.Helper()
	var all strings.Builder
	require.NoError(t, pprof.Lookup("goroutine").WriteTo(&all, 2))
	for stack := range strings.SplitSeq(all.String(), "\n\n") {
		if strings.Contains(stack, function) {
			n++
		}
	}
	return n
}

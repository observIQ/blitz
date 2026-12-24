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
		environment := `environment:
  seed_config: {shared: 3}
  traffic: {enabled: true}
  change_events: {duration: 1h}
  failures: {enabled: true, count: 20}`
		if instance != "a" { // only the provider has one
			environment = ""
		}
		return fmt.Appendf(nil, `
generator: {type: %s}
output: {type: nop}
%s
coordination: {servers: [%q], instance: %s, environmentProvider: a, partitions: [a, b]}
`, generator, environment, url, instance)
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

// A host with several nodes can mix them up, and one that loads a changed config can
// overlook that the node keeps its settings.
func TestTheNodeHasToSuitTheConfig(t *testing.T) {
	const generators = "generator: {type: json}\noutput: {type: nop}\n"
	const own = "servers: ['nats://x'], simulation: s, instance: a, environmentProvider: a, token: secret"
	node, err := config.NewCoordination([]byte(generators+"coordination: {"+own+"}\n"), config.EmbedOpts{})
	require.NoError(t, err)
	load := func(from, to string) error {
		settings := strings.Replace(own, from, to, 1)
		_, err := config.LoadModules([]byte(generators+"coordination: {"+settings+"}\n"), config.EmbedOpts{LogConsumer: &mockConsumer{}, Coordination: node})
		return err
	}
	for setting, change := range map[string][2]string{
		"servers":           {"nats://x", "nats://y"},
		"simulation":        {"simulation: s", "simulation: t"},
		"instance":          {"instance: a", "instance: b"},
		"heartbeatInterval": {"token", "heartbeatInterval: 1s, token"},
		"memberTimeout":     {"token", "memberTimeout: 1m, token"},
		"token":             {"secret", "other"},
		"username":          {"token: secret", "username: secret, password: secret"},
		"enableTLS":         {"token", "enableTLS: true, token"},
	} {
		err := load(change[0], change[1])
		require.ErrorContains(t, err, "coordination."+setting+" ", setting)
		require.NotContains(t, err.Error(), "secret")
	}
	// Between two configs that both have TLS on.
	plain := node
	const secure = "coordination: {servers: ['nats://x'], instance: a, environmentProvider: a, enableTLS: true, tls: {"
	node, err = config.NewCoordination([]byte(generators+secure+"minVersion: '1.3'}}\n"), config.EmbedOpts{})
	require.NoError(t, err)
	for setting, settings := range map[string]string{
		"tls.minVersion": "minVersion: '1.2'",
		"tls.skipVerify": "minVersion: '1.3', skipVerify: true",
	} {
		_, err := config.LoadModules([]byte(generators+secure+settings+"}}\n"), config.EmbedOpts{LogConsumer: &mockConsumer{}, Coordination: node})
		require.ErrorContains(t, err, "coordination."+setting+" ")
	}
	node = plain
	// These two take effect with each load. The node is not running, which comes after.
	require.ErrorIs(t, load("environmentProvider: a", "environmentProvider: b"), coordination.ErrNotRunning)
	require.ErrorIs(t, load("token", "startTimeout: 1s, token"), coordination.ErrNotRunning)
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

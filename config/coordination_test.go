package config_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/observiq/blitz/config"
	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/embed"
	"github.com/stretchr/testify/require"
)

// embeddedHosts runs the same config on two embedded Blitz sessions, a and b,
// through the public API. It returns the host that each one's records describe.
func embeddedHosts(t *testing.T, coordinationYAML string) map[string]string {
	t.Helper()
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true})
	require.NoError(t, err)
	srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	require.True(t, srv.ReadyForConnections(10*time.Second))

	hosts := map[string]string{}
	for _, instance := range []string{"a", "b"} {
		yaml := fmt.Appendf(nil, `
generator:
  type: json
  json:
    rate: 1ms
output:
  type: nop
coordination:
  servers: [%q]
  instance: %s
  environmentProvider: a
%s`, srv.ClientURL(), instance, coordinationYAML)
		consumer := &hostConsumer{host: make(chan string, 1)}
		opts := config.EmbedOpts{LogConsumer: consumer}
		_, err := config.LoadModules(yaml, opts)
		require.ErrorContains(t, err, "EmbedOpts.Coordination", "never silently uncoordinated")

		opts.Coordination, err = config.NewCoordination(yaml, opts)
		require.NoError(t, err)
		_, err = config.LoadModules(yaml, opts)
		require.ErrorIs(t, err, coordination.ErrNotRunning)
		require.NoError(t, opts.Coordination.Start(context.Background()))
		t.Cleanup(func() { require.NoError(t, opts.Coordination.Stop(context.Background())) })
		modules, err := config.LoadModules(yaml, opts)
		require.NoError(t, err)

		runner, err := embed.New(embed.Config{Modules: modules})
		require.NoError(t, err)
		require.NoError(t, runner.Start(context.Background(), embed.Host{Logs: consumer}))
		hosts[instance] = <-consumer.host
		require.NoError(t, runner.Stop(context.Background()))
	}
	return hosts
}

func TestEmbeddedInstancesShareAnEnvironment(t *testing.T) {
	hosts := embeddedHosts(t, "")
	require.NotEmpty(t, hosts["a"])
	require.Equal(t, hosts["a"], hosts["b"], "the same generator in the same environment describes the same host")
}

func TestEmbeddedInstancesDivideAnEnvironment(t *testing.T) {
	hosts := embeddedHosts(t, "  partitions: [a, b]\n")
	require.NotEmpty(t, hosts["a"])
	require.NotEmpty(t, hosts["b"])
	require.NotEqual(t, hosts["a"], hosts["b"])
}

// The traffic between the machines depends on the generators of every instance, so
// each has to know those of the others, whether or not their modules run yet.
func TestEmbeddedInstancesShareTheirRates(t *testing.T) {
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true})
	require.NoError(t, err)
	srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	require.True(t, srv.ReadyForConnections(10*time.Second))

	var nodes []*coordination.Node
	for _, instance := range []string{"a", "b"} {
		yaml := fmt.Appendf(nil, `
generator:
  type: nginx
output:
  type: nop
coordination:
  servers: [%q]
  instance: %s
  environmentProvider: a
`, srv.ClientURL(), instance)
		if instance == "a" { // only the provider has one
			yaml = append(yaml, "environment: {traffic: {enabled: true}}\n"...)
		}
		opts := config.EmbedOpts{LogConsumer: &mockConsumer{}}
		opts.Coordination, err = config.NewCoordination(yaml, opts)
		require.NoError(t, err)
		require.NoError(t, opts.Coordination.Start(context.Background()))
		t.Cleanup(func() { require.NoError(t, opts.Coordination.Stop(context.Background())) })
		_, err = config.LoadModules(yaml, opts)
		require.NoError(t, err)
		nodes = append(nodes, opts.Coordination)
	}
	// What an instance passes on is all that it knows.
	require.Eventually(t, func() bool {
		complete := 0
		for _, m := range nodes[0].Snapshot() {
			for _, s := range m.States {
				var known map[string]any
				if s.Name == "traffic-rates" && json.Unmarshal(s.Payload.Data, &known) == nil && known["a"] != nil && known["b"] != nil {
					complete++
				}
			}
		}
		return complete == 2
	}, 10*time.Second, 5*time.Millisecond)
}

// bootConsumer keeps the time that the first counter of processor time counts from.
type bootConsumer struct{ booted chan time.Time }

func (c *bootConsumer) ConsumeMetrics(_ context.Context, points []embed.MetricPoint) error {
	for _, p := range points {
		if p.Name == "system.cpu.time" {
			select {
			case c.booted <- p.Metadata.StartTime.UTC():
			default:
			}
		}
	}
	return nil
}

// The machines booted when the instance that provides the environment loaded its
// modules, whichever instance describes them.
func TestEmbeddedInstancesAgreeOnTheUptime(t *testing.T) {
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true})
	require.NoError(t, err)
	srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	require.True(t, srv.ReadyForConnections(10*time.Second))

	booted := map[string]time.Time{}
	var loaded, ready time.Time // by the provider
	for _, instance := range []string{"a", "b"} {
		yaml := fmt.Appendf(nil, `
generator: {type: hostmetrics, hostmetrics: {rate: 10ms, os: linux, scrapers: [process, cpu]}}
output: {type: nop}
coordination:
  servers: [%q]
  instance: %s
  environmentProvider: a`, srv.ClientURL(), instance)
		consumer := &bootConsumer{booted: make(chan time.Time, 1)}
		opts := config.EmbedOpts{MetricConsumer: consumer}
		opts.Coordination, err = config.NewCoordination(yaml, opts)
		require.NoError(t, err)
		require.NoError(t, opts.Coordination.Start(context.Background()))
		t.Cleanup(func() { require.NoError(t, opts.Coordination.Stop(context.Background())) })
		at := time.Now()
		modules, err := config.LoadModules(yaml, opts)
		require.NoError(t, err)
		if instance == "a" {
			loaded, ready = at, time.Now()
		}
		runner, err := embed.New(embed.Config{Modules: modules})
		require.NoError(t, err)
		require.NoError(t, runner.Start(context.Background(), embed.Host{Metrics: consumer}))
		booted[instance] = <-consumer.booted
		require.NoError(t, runner.Stop(context.Background()))
	}
	require.WithinRange(t, booted["a"], loaded, ready)
	require.Equal(t, booted["a"], booted["b"])
}

// hostConsumer keeps the host of the first record.
type hostConsumer struct{ host chan string }

func (c *hostConsumer) ConsumeLogs(_ context.Context, records []embed.LogRecord) error {
	for _, r := range records {
		select {
		case c.host <- fmt.Sprint(r.Metadata.Resource["host.name"]):
		default:
		}
	}
	return nil
}

func TestNewCoordination(t *testing.T) {
	off := []byte("generator: {type: json}\noutput: {type: nop}\n")
	node, err := config.NewCoordination(off, config.EmbedOpts{})
	require.NoError(t, err)
	require.Nil(t, node, "coordination is off")

	_, err = config.NewCoordination([]byte("a: b: c"), config.EmbedOpts{})
	require.Error(t, err)

	on := []byte("generator: {type: json}\noutput: {type: nop}\ncoordination: {servers: ['nats://x'], instance: a, environmentProvider: a}\n")
	node, err = config.NewCoordination(on, config.EmbedOpts{EnvOverrides: map[string]string{"coordination.instance": "b c"}})
	require.ErrorContains(t, err, "instance", "overrides apply")
	require.Nil(t, node)

	node, err = config.NewCoordination(on, config.EmbedOpts{})
	require.NoError(t, err)
	_, err = config.LoadModules(off, config.EmbedOpts{LogConsumer: &mockConsumer{}, Coordination: node})
	require.ErrorContains(t, err, "EmbedOpts.Coordination")
}

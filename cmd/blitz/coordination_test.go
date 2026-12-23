package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/internal/envwire"
	coordinationv1 "github.com/observiq/blitz/proto/blitz/coordination/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// runMainEnv makes the test binary behave as blitz itself, so a test can start
// real instances: each needs a process of its own. Plugins do not inherit it.
const runMainEnv = "TEST_RUN_BLITZ_MAIN"

const (
	coordinationToken = "do-not-log-this-token"
	coordinationWait  = 30 * time.Second
)

func startNATS(t *testing.T) *server.Server {
	t.Helper()
	srv, err := server.NewServer(&server.Options{
		Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true, Authorization: coordinationToken,
	})
	require.NoError(t, err)
	srv.Start()
	require.True(t, srv.ReadyForConnections(coordinationWait))
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	return srv
}

// startObserver joins the simulation without running Blitz.
func startObserver(t *testing.T, srv *server.Server) *coordination.Node {
	t.Helper()
	n, err := coordination.New(coordination.Config{
		Servers: []string{srv.ClientURL()}, Simulation: "sim", Instance: "observer", Token: coordinationToken,
		HeartbeatInterval: time.Second, MemberTimeout: time.Minute, StartTimeout: coordinationWait,
	}, coordination.Options{})
	require.NoError(t, err)
	require.NoError(t, n.Start(context.Background()))
	t.Cleanup(func() { require.NoError(t, n.Stop(context.Background())) })
	return n
}

// claimName plays an earlier process with the name of a running instance, which then
// has to give way.
func claimName(t *testing.T, srv *server.Server, instance string) {
	t.Helper()
	nc, err := nats.Connect(srv.ClientURL(), nats.Token(coordinationToken))
	require.NoError(t, err)
	defer nc.Close()
	b, err := proto.Marshal(&coordinationv1.Envelope{
		ProtocolVersion: 1, Instance: instance, Incarnation: 1,
		Body: &coordinationv1.Envelope_Claimed{Claimed: &coordinationv1.Claimed{}},
	})
	require.NoError(t, err)
	require.NoError(t, nc.Publish("blitz.sim.direct."+instance, b))
	require.NoError(t, nc.Flush())
}

// coordinatedConfig writes the config file of one instance and returns its
// path. generator is a YAML block.
func coordinatedConfig(t *testing.T, url, instance, startTimeout, generator, output string) string {
	t.Helper()
	yaml := fmt.Sprintf(`%s
output:
  type: file
  file:
    path: %s
metrics:
  port: %d
coordination:
  servers: [%q]
  simulation: sim
  instance: %s
  environmentProvider: a
  startTimeout: %s
  memberTimeout: 1m
  token: %s
`, generator, output, freePort(t), url, instance, startTimeout, coordinationToken)
	path := filepath.Join(t.TempDir(), instance+".yaml")
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
	return path
}

func runWithConfig(t *testing.T, path string) error {
	t.Helper()
	orig := configFile
	t.Cleanup(func() { configFile = orig })
	configFile = path
	return run(nil, nil)
}

const fewJSONRecords = "generator:\n  type: json\n  count: 5\n  json:\n    rate: 1ms\n"

func TestRunJoinsAndLeavesTheSimulation(t *testing.T) {
	srv := startNATS(t)
	observer := startObserver(t, srv)
	changed, cancel := observer.Watch()
	defer cancel()
	joined := make(chan bool, 1)
	done := make(chan struct{})
	go func() {
		seen := false
		for {
			select {
			case <-changed:
				seen = seen || len(observer.Snapshot()) == 2
			case <-done:
				joined <- seen
				return
			}
		}
	}()
	require.NoError(t, runWithConfig(t, coordinatedConfig(t, srv.ClientURL(), "a", "10s", fewJSONRecords, filepath.Join(t.TempDir(), "out"))))
	require.Eventually(t, func() bool { return len(observer.Snapshot()) == 1 }, coordinationWait, 5*time.Millisecond, "a left")
	close(done)
	require.True(t, <-joined, "a had joined")
}

func TestRunFailsWithoutItsSimulation(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	err := runWithConfig(t, coordinatedConfig(t, fmt.Sprintf("nats://127.0.0.1:%d", silentPort(t, "tcp")), "a", "100ms", fewJSONRecords, out))
	require.ErrorContains(t, err, "connect to NATS")

	srv := startNATS(t)
	err = runWithConfig(t, coordinatedConfig(t, srv.ClientURL(), "b", "100ms", fewJSONRecords, out))
	require.ErrorIs(t, err, coordination.ErrNotOffered)
	require.Eventually(t, func() bool { return srv.NumClients() == 0 }, coordinationWait, 5*time.Millisecond, "a failed start leaves nothing connected")
	info, err := os.Stat(out)
	require.True(t, os.IsNotExist(err) || info.Size() == 0, "nothing was generated")
}

// silentPort returns a port on which nobody listens until the test ends. It belongs to a
// connection to somewhere else, so no other program can get it, unlike a free port.
func silentPort(t *testing.T, network string) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	c, err := net.Dial(network, l.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	_, port, err := net.SplitHostPort(c.LocalAddr().String())
	require.NoError(t, err)
	n, err := strconv.Atoi(port)
	require.NoError(t, err)
	return n
}

// freeAddrs returns n distinct loopback addresses with free ports.
func freeAddrs(t *testing.T, n int) []net.Addr {
	t.Helper()
	addrs := make([]net.Addr, 0, n)
	for range n {
		addrs = append(addrs, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: freePort(t)})
	}
	return addrs
}

// TestRunWithTraffic runs the CLI with traffic. An access log then names clients of
// the environment, and the simulation learns the rate of its generator.
func TestRunWithTraffic(t *testing.T) {
	srv := startNATS(t)
	observer := startObserver(t, srv)
	outPath := filepath.Join(t.TempDir(), "out.log")
	path := coordinatedConfig(t, srv.ClientURL(), "a", "30s", `environment:
  counts: {systems: 60}
  seed_config: {shared: 39}
  traffic: {enabled: true}
generator: {type: nginx, count: 300, nginx: {workers: 1, rate: 5ms}}`, outPath)
	orig := configFile
	t.Cleanup(func() { configFile = orig })
	configFile = path
	done := make(chan error, 1)
	go func() { done <- run(nil, nil) }()

	var rates string
	var env []byte
	require.Eventually(t, func() bool {
		for _, m := range observer.Snapshot() {
			for _, s := range m.States {
				if s.Name == "traffic-rates" {
					rates = string(s.Payload.Data)
				}
			}
		}
		if doc, err := observer.Fetch(context.Background(), "environment"); err == nil {
			env = doc.Payload.Data
		}
		return rates != "" && env != nil
	}, coordinationWait, 5*time.Millisecond)
	require.NoError(t, <-done)
	require.Contains(t, rates, `"software":"nginx","micros_per_second":200000000`)

	pb, err := envwire.Unmarshal(env)
	require.NoError(t, err)
	machines := map[string]bool{}
	for _, s := range pb.Systems {
		for _, i := range s.Interfaces {
			machines[i.Ipv4] = true
		}
	}
	for _, d := range pb.NetworkSystems {
		machines[d.ManagementInterface.GetIpv4()] = true // a load balancer is a client too
	}
	data, err := os.ReadFile(outPath) // #nosec G304 -- test temp file
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	require.Len(t, lines, 300, "traffic takes no permits of its own")
	inside := 0
	for _, l := range lines {
		client, _, _ := strings.Cut(l, " ")
		if machines[client] {
			inside++
		}
	}
	require.Greater(t, inside, 200)
}

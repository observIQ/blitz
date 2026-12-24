//go:build !windows

package main

// These tests stop real blitz processes with SIGTERM, which Windows does not
// have.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/internal/envwire"
	coordinationv1 "github.com/observiq/blitz/proto/blitz/coordination/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// process is one running blitz.
type process struct {
	cmd    *exec.Cmd
	log    string // path of its stdout and stderr
	exited chan error
}

func startBlitz(t *testing.T, config string, args ...string) *process {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "log")
	logFile, err := os.Create(logPath) // #nosec G304 -- test temp file
	require.NoError(t, err)
	t.Cleanup(func() { _ = logFile.Close() })
	cmd := exec.Command(os.Args[0], append([]string{"--config", config, "--logging-level", "debug"}, args...)...) // #nosec G204 -- the test binary
	cmd.Env = append(os.Environ(), runMainEnv+"=1")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	require.NoError(t, cmd.Start())
	p := &process{cmd: cmd, log: logPath, exited: make(chan error, 1)}
	go func() { p.exited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return p
}

func (p *process) output(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(p.log)
	require.NoError(t, err)
	return string(b)
}

// stop sends SIGTERM and requires a clean exit.
func (p *process) stop(t *testing.T) {
	t.Helper()
	require.NoError(t, p.cmd.Process.Signal(syscall.SIGTERM))
	select {
	case err := <-p.exited:
		require.NoError(t, err, p.output(t))
	case <-time.After(coordinationWait):
		t.Fatal("blitz did not stop on SIGTERM:\n" + p.output(t))
	}
	require.NotContains(t, p.output(t), coordinationToken)
}

// requireFailure waits for the process to exit by itself, with an error that
// says why.
func (p *process) requireFailure(t *testing.T, why string) {
	t.Helper()
	select {
	case err := <-p.exited:
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit, p.output(t))
		require.Contains(t, p.output(t), why)
	case <-time.After(coordinationWait):
		t.Fatal("blitz did not exit:\n" + p.output(t))
	}
}

// hostsIn returns the hosts named by the JSON records in a file.
func hostsIn(t *testing.T, path string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(path) // #nosec G304 -- test temp file
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	hosts := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		var rec struct {
			Host string `json:"host"`
		}
		// The last line may still be in progress.
		if json.Unmarshal(sc.Bytes(), &rec) == nil {
			hosts[rec.Host] = true
		}
	}
	return hosts
}

// TestTwoInstancesShareOneSimulation runs two blitz processes, with different
// generators, through the real entry point.
func TestTwoInstancesShareOneSimulation(t *testing.T) {
	srv := startNATS(t)
	observer := startObserver(t, srv)
	dir := t.TempDir()
	outA, outB := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	const oneJSON = "generators:\n  - type: json\n    json:\n      rate: 5ms\n"
	// The second entry of b describes another host than its first, and than a's.
	const twoJSON = oneJSON + "  - type: json\n    json:\n      rate: 5ms\n"

	// b first: it has to wait for the provider.
	b := startBlitz(t, coordinatedConfig(t, srv.ClientURL(), "b", "30s", twoJSON, outB))
	require.Eventually(t, func() bool {
		return strings.Contains(b.output(t), "waiting for the simulated environment")
	}, coordinationWait, 10*time.Millisecond)
	a := startBlitz(t, coordinatedConfig(t, srv.ClientURL(), "a", "30s", oneJSON, outA))

	require.Eventually(t, func() bool { return len(hostsIn(t, outA)) == 1 && len(hostsIn(t, outB)) == 2 },
		coordinationWait, 20*time.Millisecond, "both generate")
	require.Eventually(t, func() bool {
		members := observer.Snapshot()
		return len(members) == 3 && len(members[0].States) == 1 && len(members[1].States) == 1
	}, coordinationWait, 5*time.Millisecond)
	members := observer.Snapshot()
	require.Equal(t, "a", members[0].Instance)
	require.Equal(t, "b", members[1].Instance)
	require.Equal(t, members[0].States[0].Payload, members[1].States[0].Payload, "both report the same snapshot")

	doc, err := observer.Fetch(context.Background(), "environment")
	require.NoError(t, err)
	pb, err := envwire.Unmarshal(doc.Payload.Data)
	require.NoError(t, err)
	fleet := map[string]bool{}
	for _, s := range pb.Systems {
		fleet[s.Hostname] = true
	}
	for _, out := range []string{outA, outB} {
		for host := range hostsIn(t, out) {
			require.True(t, fleet[host], "%s is a host of the shared environment", host)
		}
	}

	a.stop(t)
	require.Eventually(t, func() bool { return len(observer.Snapshot()) == 2 }, coordinationWait, 5*time.Millisecond,
		"a announced that it left, well before its one minute timeout")
	_, err = observer.Fetch(context.Background(), "environment")
	require.NoError(t, err, "b keeps the environment available")
	b.stop(t)
}

// bootTimes returns the times at which the machine that a blitz process describes
// booted, as its metrics on stdout have them.
func (p *process) bootTimes(t *testing.T) map[time.Time]bool {
	t.Helper()
	out := map[time.Time]bool{}
	for line := range strings.Lines(p.output(t)) {
		var point struct {
			Name     string
			Metadata struct{ StartTime time.Time }
		}
		// The log is there as well, and the last line may still be in progress.
		if json.Unmarshal([]byte(line), &point) == nil && point.Name == "system.cpu.time" {
			out[point.Metadata.StartTime.UTC()] = true
		}
	}
	return out
}

// TestInstancesAgreeOnTheUptime runs two blitz processes that describe the same
// machine. It booted when the one that provides the environment was launched, also for
// the one that joins later, and for the provider when it comes back.
func TestInstancesAgreeOnTheUptime(t *testing.T) {
	for name, environment := range map[string]string{"without traffic": "", "with traffic": "environment: {traffic: {enabled: true}}\n"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := startNATS(t)
			start := func(instance string) (p *process, booted time.Time) {
				source := "generator: {type: hostmetrics, hostmetrics: {rate: 20ms, os: linux, scrapers: [process, cpu]}}"
				if instance == "a" {
					source = environment + source
				}
				path := coordinatedConfig(t, srv.ClientURL(), instance, "30s", source, "unused")
				b, err := os.ReadFile(path) // #nosec G304 -- test temp file
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(path, bytes.Replace(b, []byte("type: file"), []byte("type: stdout"), 1), 0o600)) // #nosec G703 -- as above
				p = startBlitz(t, path)
				if !assert.Eventually(t, func() bool { return len(p.bootTimes(t)) > 0 }, coordinationWait, 20*time.Millisecond) {
					t.Fatal(p.output(t))
				}
				all := p.bootTimes(t)
				require.Len(t, all, 1, "nothing reboots it")
				for at := range all {
					booted = at
				}
				return p, booted
			}

			before := time.Now()
			a, booted := start("a")
			require.WithinRange(t, booted, before, time.Now())
			b, later := start("b")
			require.Equal(t, booted, later, "b joined later")
			a.stop(t)
			a, later = start("a")
			require.Equal(t, booted, later, "the provider has restarted")
			a.stop(t)
			b.stop(t)

			// Nobody has the environment any more, so this is a new simulation.
			before = time.Now()
			a, booted = start("a")
			require.WithinRange(t, booted, before, time.Now())
			a.stop(t)
		})
	}
}

// reaching returns how many failures show in what the generators of p describe, or -1
// while it has not said so.
func (p *process) reaching(t *testing.T) int {
	t.Helper()
	for line := range strings.Lines(p.output(t)) {
		var planned struct {
			Message         string
			ReachGenerators int `json:"reach_generators"`
		}
		if json.Unmarshal([]byte(line), &planned) == nil && planned.Message == "failures planned" {
			return planned.ReachGenerators
		}
	}
	return -1
}

// TestEveryInstanceShowsAFailure runs blitz processes that have the same generators.
// Without partitions they describe the same machines.
func TestEveryInstanceShowsAFailure(t *testing.T) {
	const generators = "generators: [{type: postgres}, {type: json}, {type: nginx}]\n"
	for _, partitions := range []string{"a,b,c", ""} {
		for seed := range 2 {
			t.Run(fmt.Sprintf("partitions %q seed %d", partitions, seed), func(t *testing.T) {
				t.Parallel()
				srv := startNATS(t)
				var all []*process
				for _, instance := range []string{"a", "b", "c"} {
					source := generators
					if instance == "a" {
						source += fmt.Sprintf("environment: {seed_config: {shared: %d}, failures: {enabled: true}}", seed)
					}
					all = append(all, startBlitz(t, coordinatedConfig(t, srv.ClientURL(), instance, "30s", source, filepath.Join(t.TempDir(), "out")), "--coordination-partitions", partitions))
				}
				for _, p := range all {
					if !assert.Eventually(t, func() bool { return p.reaching(t) >= 0 }, coordinationWait, 20*time.Millisecond) {
						t.Fatal(p.output(t))
					}
					require.Positive(t, p.reaching(t))
				}
				for _, p := range all {
					p.stop(t)
				}
			})
		}
	}
}

func TestSignalWhileWaitingForTheProvider(t *testing.T) {
	srv := startNATS(t)
	b := startBlitz(t, coordinatedConfig(t, srv.ClientURL(), "b", "10m", fewJSONRecords, filepath.Join(t.TempDir(), "out")))
	require.Eventually(t, func() bool {
		return strings.Contains(b.output(t), "waiting for the simulated environment")
	}, coordinationWait, 10*time.Millisecond)
	b.stop(t)
}

const jsonTwice = "generators:\n  - type: json\n    json:\n      rate: 5ms\n  - type: json\n    json:\n      rate: 5ms\n"

// TestInstancesDivideTheMachines runs three blitz processes with the same
// generators. One of them crashes and comes back.
func TestInstancesDivideTheMachines(t *testing.T) {
	srv := startNATS(t)
	dir := t.TempDir()
	start := func(instance, out string) *process {
		return startBlitz(t, coordinatedConfig(t, srv.ClientURL(), instance, "30s", jsonTwice, filepath.Join(dir, out)), "--coordination-partitions", "a,b,c")
	}
	hosts := func(out string) map[string]bool { return hostsIn(t, filepath.Join(dir, out)) }
	running := map[string]*process{}
	for _, instance := range []string{"a", "b", "c"} {
		running[instance] = start(instance, instance)
	}
	describedBy := map[string]string{}
	for instance, p := range running {
		if !assert.Eventually(t, func() bool { return len(hosts(instance)) == 2 }, coordinationWait, 20*time.Millisecond) {
			t.Fatal(p.output(t))
		}
		for host := range hosts(instance) {
			require.Empty(t, describedBy[host], "%s describes %s too", instance, host)
			describedBy[host] = instance
		}
		require.Contains(t, p.output(t), "this instance describes only the machines of its partition")
	}

	before := hosts("c")
	require.NoError(t, running["c"].cmd.Process.Kill())
	<-running["c"].exited
	running["c"] = start("c", "c again")
	require.Eventually(t, func() bool { return len(hosts("c again")) == 2 }, coordinationWait, 20*time.Millisecond)
	require.Equal(t, before, hosts("c again"), "it describes the same hosts as before")
	require.Len(t, hosts("a"), 2, "nobody took them over")
	require.Len(t, hosts("b"), 2)

	stranger := startBlitz(t, coordinatedConfig(t, srv.ClientURL(), "d", "30s", jsonTwice, filepath.Join(dir, "d")), "--coordination-partitions", "a,b,c,d")
	stranger.requireFailure(t, "the running simulation was started with [a b c]")
	require.Empty(t, hosts("d"))
	for _, p := range running {
		p.stop(t)
	}
}

func TestSecondProcessOfOneNameDoesNotGenerate(t *testing.T) {
	srv := startNATS(t)
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	a := startBlitz(t, coordinatedConfig(t, srv.ClientURL(), "a", "30s", jsonTwice, first))
	require.Eventually(t, func() bool { return len(hostsIn(t, first)) == 2 }, coordinationWait, 20*time.Millisecond)

	startBlitz(t, coordinatedConfig(t, srv.ClientURL(), "a", "30s", jsonTwice, second)).
		requireFailure(t, `another instance is using the same instance name: "a"`)
	require.Empty(t, hostsIn(t, second))
	requireStillGenerating(t, first)
	a.stop(t)
}

func requireStillGenerating(t *testing.T, path string) {
	t.Helper()
	size := func() int64 {
		info, err := os.Stat(path)
		require.NoError(t, err)
		return info.Size()
	}
	before := size()
	require.Eventually(t, func() bool { return size() > before }, coordinationWait, 20*time.Millisecond)
}

// TestProcessThatLosesItsNameStops covers two processes of one name that meet
// after a network split. The older one is played by the test.
func TestProcessThatLosesItsNameStops(t *testing.T) {
	srv := startNATS(t)
	out := filepath.Join(t.TempDir(), "out")
	a := startBlitz(t, coordinatedConfig(t, srv.ClientURL(), "a", "30s", jsonTwice, out))
	require.Eventually(t, func() bool { return len(hostsIn(t, out)) == 2 }, coordinationWait, 20*time.Millisecond)

	takeName(t, srv, "a")
	a.requireFailure(t, `another instance is using the same instance name: "a"`)
}

// takeName tells an instance that an older process has its name.
func takeName(t *testing.T, srv *server.Server, instance string) {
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

// The error of a run has everything that went wrong, and why the node ended only once.
func TestTheReasonOfTheNodeIsNotLost(t *testing.T) {
	srv := startNATS(t)
	node := startObserver(t, srv)
	other := errors.New("stop output: it did not drain")
	require.NoError(t, withReason(node, nil))
	require.Equal(t, other, withReason(node, other), "the node still runs")

	takeName(t, srv, "observer")
	require.Eventually(t, func() bool { return node.Err() != nil }, coordinationWait, 5*time.Millisecond)
	require.ErrorIs(t, withReason(node, nil), coordination.ErrDuplicateInstance)
	both := withReason(node, other)
	require.ErrorIs(t, both, coordination.ErrDuplicateInstance)
	require.ErrorIs(t, both, other)
	known := fmt.Errorf("get the simulated environment: %w", coordination.ErrDuplicateInstance)
	require.Equal(t, known, withReason(node, known))
}

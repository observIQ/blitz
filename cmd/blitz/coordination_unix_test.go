//go:build !windows

package main

// These tests stop real blitz processes with SIGTERM, which Windows does not
// have.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/envwire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// process is one running blitz.
type process struct {
	cmd    *exec.Cmd
	log    string // path of its stdout and stderr
	exited chan error
}

func startBlitz(t *testing.T, config string) *process {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "log")
	logFile, err := os.Create(logPath) // #nosec G304 -- test temp file
	require.NoError(t, err)
	t.Cleanup(func() { _ = logFile.Close() })
	cmd := exec.Command(os.Args[0], "--config", config, "--logging-level", "debug") // #nosec G204 -- the test binary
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
	srv := startNATS(t)
	start := func(instance string) (p *process, booted time.Time) {
		path := coordinatedConfig(t, srv.ClientURL(), instance, "30s",
			"generator: {type: hostmetrics, hostmetrics: {rate: 20ms, os: linux, scrapers: [process, cpu]}}", "unused")
		b, err := os.ReadFile(path) // #nosec G304 -- test temp file
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, bytes.Replace(b, []byte("type: file"), []byte("type: stdout"), 1), 0o600)) // #nosec G703 -- as above
		p = startBlitz(t, path)
		if !assert.Eventually(t, func() bool { return len(p.bootTimes(t)) > 0 }, coordinationWait, 20*time.Millisecond) {
			t.Fatal(p.output(t))
		}
		all := p.bootTimes(t)
		require.Len(t, all, 1, "nothing reboots it")
		for booted = range all {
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
	b, booted = start("a")
	require.WithinRange(t, booted, before, time.Now())
	b.stop(t)
}

func TestSignalWhileWaitingForTheProvider(t *testing.T) {
	srv := startNATS(t)
	b := startBlitz(t, coordinatedConfig(t, srv.ClientURL(), "b", "10m", fewJSONRecords, filepath.Join(t.TempDir(), "out")))
	require.Eventually(t, func() bool {
		return strings.Contains(b.output(t), "waiting for the simulated environment")
	}, coordinationWait, 10*time.Millisecond)
	b.stop(t)
}

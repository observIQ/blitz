//go:build !windows

package main

// These tests change real blitz processes, by signal and with the blitz control command.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/control"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// controlled is a blitz process with a controller, and how to reach it.
type controlled struct {
	*process
	config string
	args   []string
	env    []string
}

// startControlled runs yaml with a controller at a socket of its own.
func startControlled(t *testing.T, yaml string, args ...string) *controlled {
	t.Helper()
	dir, err := os.MkdirTemp("", "blitz-test") // t.TempDir is too long for a socket.
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	config := writeConfig(t, fmt.Sprintf("%s\nmetrics: {port: %d}\n", yaml, freePort(t)))
	c := &controlled{config: config, args: append([]string{"--control-socket", filepath.Join(dir, "s", "c")}, args...)}
	c.start(t)
	return c
}

func (c *controlled) start(t *testing.T) {
	t.Helper()
	c.process = startBlitz(t, c.config, append([]string{"--control-enabled"}, c.args...)...)
	if !assert.Eventually(t, func() bool { return strings.Contains(c.output(t), "The controller takes requests") },
		coordinationWait, 5*time.Millisecond) {
		t.Fatal(c.output(t))
	}
}

// address waits until blitz logs a message with an address, and returns its host and port.
func (p *process) address(t *testing.T, message string) string {
	t.Helper()
	line := regexp.MustCompile(regexp.QuoteMeta(message) + `.*"address":"(?:http://)?([^"]+)"`)
	var found []string
	require.Eventually(t, func() bool { found = line.FindStringSubmatch(p.output(t)); return found != nil }, coordinationWait, 5*time.Millisecond, message)
	return found[1]
}

// control runs blitz control, and returns what it prints and its exit code.
func (c *controlled) control(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append(append([]string{"control", "--config", c.config}, c.args...), args...)...) // #nosec G204 -- the test binary
	cmd.Env = append(append(os.Environ(), runMainEnv+"=1"), c.env...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	_ = cmd.Run()
	return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
}

// must is control for a command that has to work.
func (c *controlled) must(t *testing.T, args ...string) control.Status {
	t.Helper()
	stdout, stderr, code := c.control(t, args...)
	require.Zero(t, code, "%s%s", stderr, c.output(t))
	require.Empty(t, stderr)
	var s control.Status
	require.NoError(t, json.Unmarshal([]byte(stdout), &s))
	return s
}

// splunk takes HEC requests and keeps the number of events in each, by worker.
type splunk struct {
	mu      sync.Mutex
	records map[string]int
	batches []int
}

func startSplunk(t *testing.T) (*splunk, string) {
	t.Helper()
	s := &splunk{records: map[string]int{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		n := 0
		for dec := json.NewDecoder(bytes.NewReader(body)); dec.More(); n++ {
			var e struct{ Event string }
			if dec.Decode(&e) != nil {
				break
			}
			addRecords(s.records, []byte(e.Event))
		}
		s.batches = append(s.batches, n)
		_, _ = w.Write([]byte(`{"text":"Success","code":0}`))
	}))
	t.Cleanup(server.Close)
	port := server.URL[strings.LastIndex(server.URL, ":")+1:]
	return s, "{type: hec, hec: {host: 127.0.0.1, port: " + port + ", token: secret-hec-token, enableTLS: false, enableAck: false, batchTimeout: 50ms}}"
}

func (s *splunk) total() (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.batches {
		n += b
	}
	return n
}

func (s *splunk) lastBatch() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.batches) == 0 {
		return 0
	}
	return s.batches[len(s.batches)-1]
}

// TestControlChangesARunWithAnExactCount changes everything that can change, over and
// over, while two generators deliver counts of their own.
func TestControlChangesARunWithAnExactCount(t *testing.T) {
	received, hec := startSplunk(t)
	c := startControlled(t, `generators:
  - {type: json, count: 4000, json: {workers: 1, rate: 1h}}
  - {type: nginx, count: 3000, nginx: {workers: 1, rate: 1h}}
outputs: [`+hec+`]`)

	s := c.must(t, "set", "generators[0].rate=20ms", "generators[1].rate=20ms", "outputs[0].batchSize=1")
	require.Equal(t, "20ms", s.Generators[0].Rate)
	require.Equal(t, "hec", s.Outputs[0].Type)
	require.Eventually(t, func() bool { return received.total() > 20 }, coordinationWait, time.Millisecond)
	for i := range 6 {
		s = c.must(t, "set", fmt.Sprintf("generators[0].workers=%d", 1+5*(i%2)), fmt.Sprintf("generators[1].workers=%d", 6-5*(i%2)),
			fmt.Sprintf("outputs[0].workers=%d", 1+i%3), fmt.Sprintf("outputs[0].batchSize=%d", 1+40*(i%2)))
		require.Equal(t, 1+5*(i%2), *s.Generators[0].Workers)
		require.Equal(t, 1+i%3, *s.Outputs[0].Workers)
	}
	require.Eventually(t, func() bool { return received.lastBatch() > 1 }, coordinationWait, time.Millisecond, "larger batches")
	require.Less(t, received.total(), 7000, "all of it was during the run")
	s = c.must(t, "status")
	require.Equal(t, "generators[1]", s.Counts[1].Entry)
	require.EqualValues(t, 3000, s.Counts[1].Count)
	c.must(t, "set", "generators[0].workers=40", "generators[1].workers=40", "generators[0].rate=1ms", "generators[1].rate=1ms", "outputs[0].batchSize=100")
	select {
	case err := <-c.exited:
		require.NoError(t, err, c.output(t))
	case <-time.After(coordinationWait):
		require.Fail(t, "the counts are never reached", c.output(t))
	}
	require.Equal(t, map[string]int{"json": 4000, "nginx": 3000}, received.records)
	require.NotContains(t, c.output(t), "secret-hec-token")
}

func TestSignalAndRequestDoTheSame(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out.log")
	yaml := func(rate string) string {
		return fmt.Sprintf("onFinish: idle\ngenerator: {type: json, count: 50, json: {rate: %s}}\noutput: {type: file, file: {path: '%s'}}", rate, out)
	}
	c := startControlled(t, yaml("1ms"))
	idle := func(round int) {
		t.Helper()
		require.Eventually(t, func() bool { return strings.Count(c.output(t), "Generation count reached, idling") == round },
			coordinationWait, 5*time.Millisecond)
		require.Equal(t, map[string]int{"json": 50 * round}, recordsIn(t, out))
	}
	idle(1)
	require.NoError(t, c.cmd.Process.Signal(syscall.SIGUSR1))
	idle(2)
	c.must(t, "restart")
	idle(3)
	require.EqualValues(t, 50, c.must(t, "status").Counts[0].Delivered)

	rewrite := func(rate string) {
		t.Helper()
		b, err := os.ReadFile(c.config)
		require.NoError(t, err)
		metrics := string(b[bytes.LastIndex(b, []byte("\nmetrics:")):])
		require.NoError(t, os.WriteFile(c.config, []byte(yaml(rate)+metrics), 0o600))
	}
	rate := func() string { return c.must(t, "status").Generators[0].Rate }
	rewrite("2ms")
	require.NoError(t, c.cmd.Process.Signal(syscall.SIGUSR2))
	require.Eventually(t, func() bool { return rate() == "2ms" }, coordinationWait, 5*time.Millisecond)
	c.must(t, "set", "generator.rate=7ms")
	rewrite("3ms")
	require.Equal(t, "3ms", c.must(t, "reload").Generators[0].Rate)

	refused := func(n int) func() bool {
		return func() bool { return strings.Count(c.output(t), "Refused to reload the configuration") == n }
	}
	rewrite("1h, type: pii") // Valid, but more than the load.
	_, stderr, code := c.control(t, "reload")
	require.Equal(t, exitRefused, code)
	require.Contains(t, stderr, "Error: blitz refused: the configuration changes more than the load, which needs a restart of Blitz: generator.json.type")
	require.True(t, refused(1)())
	rewrite("0s")
	require.NoError(t, c.cmd.Process.Signal(syscall.SIGUSR2))
	require.Eventually(t, refused(2), coordinationWait, 5*time.Millisecond)
	require.Contains(t, c.output(t), "failed to validate config")
	require.Equal(t, "3ms", rate())
	c.must(t, "restart")
	idle(4)
	c.stop(t)
}

// TestSignalsWithoutAnythingToDo pins that the signals do not end a run without a count
// or a configuration file, with the controller off.
func TestSignalsWithoutAnythingToDo(t *testing.T) {
	p := startBlitz(t, "", "--metrics-port", fmt.Sprint(freePort(t)))
	require.Eventually(t, func() bool { return strings.Contains(p.output(t), "blitz started") }, coordinationWait, 5*time.Millisecond)
	for signal, want := range map[syscall.Signal]string{
		syscall.SIGUSR1: "this run has no count that could start over", syscall.SIGUSR2: "blitz was started without a configuration file",
	} {
		require.NoError(t, p.cmd.Process.Signal(signal))
		require.Eventually(t, func() bool { return strings.Contains(p.output(t), want) }, coordinationWait, 5*time.Millisecond)
	}
	require.NotContains(t, p.output(t), "The controller takes requests")
	p.stop(t)
}

func TestRandomSeedsSurviveAReload(t *testing.T) {
	c := startControlled(t, "generators: [{type: hostmetrics, hostmetrics: {os: 'linux,windows', seed: -1}}]\noutput: {type: stdout}")
	require.Len(t, c.must(t, "reload").Generators, 2)
	_, stderr, code := c.control(t, "set", "generators[1].workers=2")
	require.Equal(t, exitRefused, code)
	require.Contains(t, stderr, "a simulated host has one")
	c.stop(t)
}

func TestLeftOverSocketDoesNotStopTheNextStart(t *testing.T) {
	c := startControlled(t, "generator: {type: json}")
	second := startBlitz(t, c.config, append([]string{"--control-enabled", "--metrics-port", fmt.Sprint(freePort(t))}, c.args...)...)
	second.requireFailure(t, "another process answers at")
	c.must(t, "status")
	require.NoError(t, c.cmd.Process.Kill())
	<-c.exited
	_, err := os.Lstat(c.args[1])
	require.NoError(t, err, "the crash has left it")
	_, stderr, code := c.control(t, "status")
	require.Equal(t, exitUnreachable, code)
	require.Contains(t, stderr, "cannot reach blitz at "+c.args[1])
	c.start(t)
	c.must(t, "status")
	c.stop(t)
	_, err = os.Lstat(c.args[1])
	require.ErrorIs(t, err, os.ErrNotExist)
}

// TestTheCommandChecksTheDirectory pins that the command sends nothing to a socket that
// another user could have put there.
func TestTheCommandChecksTheDirectory(t *testing.T) {
	c := startControlled(t, "generator: {type: json}")
	dir := filepath.Dir(c.args[1])
	require.NoError(t, os.Chmod(dir, 0o755)) // #nosec G302 -- the point of the test
	if os.Geteuid() != 0 {
		_, stderr, code := c.control(t, "status")
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "control.socket needs a directory that only the user of Blitz can open: "+dir)
	}
	require.NoError(t, os.RemoveAll(dir))
	_, stderr, code := c.control(t, "status")
	require.Equal(t, exitUnreachable, code)
	require.Contains(t, stderr, "cannot reach blitz at "+c.args[1])
	c.stop(t)
}

func TestWrongToken(t *testing.T) {
	const right, wrong = "the-right-token-1234", "the-wrong-token-1234"
	t.Setenv("BLITZ_CONTROL_TOKEN", right)
	c := startControlled(t, "generator: {type: json}", "--control-transport", "http", "--control-address", "127.0.0.1:0")
	c.args[len(c.args)-1] = c.address(t, "The controller takes requests")
	c.must(t, "set", "generator.workers=2")
	c.env = []string{"BLITZ_CONTROL_TOKEN=" + wrong}
	stdout, stderr, code := c.control(t, "set", "generator.workers=3")
	require.Equal(t, exitRefused, code)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "needs the token")
	c.env = nil
	require.Equal(t, 2, *c.must(t, "status").Generators[0].Workers)
	for _, secret := range []string{right, wrong} {
		require.NotContains(t, stderr+c.output(t)+strings.Join(c.cmd.Args, " "), secret)
	}
	c.stop(t)
}

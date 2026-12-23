package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/plugintest"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/require"
)

// anyPort has the plugin take a port that is free. address then tells which one.
const anyPort = "127.0.0.1:0"

// address returns where the server of a plugin listens, or did in its last process.
func address(t *testing.T, journal string) string {
	t.Helper()
	found := ""
	for _, line := range plugintest.Journal(t, journal) {
		if a, ok := strings.CutPrefix(line, "start "); ok {
			found = a
		}
	}
	require.NotEmpty(t, found, "the plugin has no server")
	return found
}

// freeAddress returns a TCP address that nothing listens on, for a test that has to know
// it before the plugin starts.
func freeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, l.Close())
	return l.Addr().String()
}

func requireNoServer(t *testing.T, address string) {
	t.Helper()
	require.False(t, serves(address), "the server of the plugin outlives Blitz")
}

// serves reports whether the server of a plugin still has an address. Another program
// that got the port in the meantime gives another answer. No answer at all counts as the
// plugin, which may hang.
func serves(address string) bool {
	conn, err := net.Dial("tcp", address)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = fmt.Fprintln(conn, plugintest.Hello)
	answer, err := bufio.NewReader(conn).ReadString('\n')
	return answer == plugintest.Hello+"\n" || errors.Is(err, os.ErrDeadlineExceeded)
}

// calls returns the names of the calls that a plugin got.
func calls(t *testing.T, journal string) []string {
	t.Helper()
	names := plugintest.Journal(t, journal)
	for i, line := range names {
		names[i], _, _ = strings.Cut(line, " ")
	}
	return names
}

func (r *pluginRun) eventuallyLogs(t *testing.T, message string) {
	t.Helper()
	require.Eventually(t, func() bool { return strings.Contains(r.logged(t), message) }, patience, tick, message)
}

// eventuallyMeasures waits until the metrics endpoint has a line that starts with
// name, contains all labels and ends with value.
func (r *pluginRun) eventuallyMeasures(t *testing.T, name, value string, labels ...string) {
	t.Helper()
	require.Eventually(t, func() bool {
		resp, err := http.Get(r.metrics) // #nosec G107 -- an address of the test
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		return err == nil && slices.ContainsFunc(strings.Split(string(body), "\n"), func(line string) bool {
			return strings.HasPrefix(line, name+"{") && strings.HasSuffix(line, "} "+value) &&
				!slices.ContainsFunc(labels, func(label string) bool { return !strings.Contains(line, label) })
		})
	}, patience, tick, "no %s %v with the value %s", name, labels, value)
}

// TestEffectorAlone pins that an Effector needs no generator and no output, and
// that such a run lasts until Blitz is asked to stop.
func TestEffectorAlone(t *testing.T) {
	const noCount = "nothing in this configuration counts towards generator.count"
	for _, tc := range []struct {
		name, telemetry string
		signal          os.Signal
		warns           bool
	}{
		{name: "nothing else", telemetry: "# nothing", signal: syscall.SIGINT},
		{name: "nop", telemetry: "generator: {type: nop}\noutput: {type: nop}", signal: syscall.SIGTERM},
		{name: "nop in lists", telemetry: "generators: [{type: nop}]\noutputs: [{type: nop}]", signal: syscall.SIGTERM},
		{name: "count", telemetry: "generator: {count: 5}", signal: syscall.SIGTERM, warns: true},
		{name: "count in a list", telemetry: "generators: [{type: nop, count: 5}]", signal: syscall.SIGTERM, warns: true},
		{name: "count and idle", telemetry: "generator: {count: 5}\nonFinish: idle", signal: syscall.SIGINT, warns: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := pluginRun{source: tc.telemetry, output: "none", plugin: plugintest.Plugin{Listen: anyPort}}
			finished := r.begin(t, "start")
			r.eventuallyLogs(t, "plugin is running")
			if tc.warns {
				r.eventuallyLogs(t, noCount)
			}
			conn, err := net.Dial("tcp", address(t, r.journal))
			require.NoError(t, err)
			require.NoError(t, conn.Close())
			require.Empty(t, finished, "the run ended by itself")

			interrupt(t, tc.signal)
			require.NoError(t, <-finished)
			require.Equal(t, []string{"describe", "initialize", "start", "stop"}, calls(t, r.journal))
			requireNoServer(t, address(t, r.journal))
			require.Equal(t, tc.warns, strings.Contains(r.logged(t), noCount))
		})
	}
}

// TestEffectorServesAnOutput pins that the server of an Effector is there for the
// first record and for the last one.
func TestEffectorServesAnOutput(t *testing.T) {
	listen := freeAddress(t)
	host, port, err := net.SplitHostPort(listen)
	require.NoError(t, err)
	r := pluginRun{
		plugin: plugintest.Plugin{Listen: listen},
		output: "{type: tcp, tcp: {workers: 1, host: " + host + ", port: " + port + "}}",
	}
	require.NoError(t, r.start(t))
	require.Equal(t, []string{
		"describe", "initialize", "start", "received", "received", "received", "received", "received", "stop",
	}, calls(t, r.journal))
	requireNoServer(t, listen)
	log := r.logged(t)
	require.NotContains(t, log, "counts towards")
	require.Contains(t, log, "plugin is running")
	require.Contains(t, log, "Starting JSON log generator")
	require.Less(t, strings.Index(log, "plugin is running"), strings.Index(log, "Starting JSON log generator"))
}

// TestEffectorStaysWhileARunIdles pins that a finished count does not stop an
// Effector as long as Blitz itself goes on.
func TestEffectorStaysWhileARunIdles(t *testing.T) {
	r := pluginRun{more: "onFinish: idle", plugin: plugintest.Plugin{Listen: anyPort}}
	finished := r.begin(t, "start")
	r.eventuallyLogs(t, "Generation count reached, idling")
	conn, err := net.Dial("tcp", address(t, r.journal))
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	require.NotContains(t, calls(t, r.journal), "stop")
	interrupt(t, syscall.SIGTERM)
	require.NoError(t, <-finished)
	require.Equal(t, []string{"describe", "initialize", "start", "stop"}, calls(t, r.journal))
}

// TestEffectorThatDoesNotStart pins that the error names the plugin, and that both
// it and the others get a chance to clean up.
func TestEffectorThatDoesNotStart(t *testing.T) {
	r := pluginRun{
		plugin: plugintest.Plugin{Refuse: map[string]string{"start": "the licence has expired"}},
		others: []*plugintest.Plugin{{Description: effector("other"), Listen: anyPort}},
	}
	err := r.start(t)
	require.ErrorContains(t, err, `plugins[0] "acme"`)
	require.ErrorContains(t, err, "start: ")
	require.ErrorContains(t, err, "the licence has expired")
	require.NotContains(t, err.Error(), "other")
	for _, journal := range []string{r.journal, r.others[0].Journal} {
		require.Equal(t, []string{"describe", "initialize", "start", "stop"}, calls(t, journal))
	}
	requireNoServer(t, address(t, r.others[0].Journal))
	require.NotContains(t, r.logged(t), "Starting JSON log generator")
}

// TestEffectorStopsWhenTheServiceDoesNotStart uses a generator that only finds out when
// it starts that its file has no lines.
func TestEffectorStopsWhenTheServiceDoesNotStart(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty.log")
	require.NoError(t, os.WriteFile(empty, nil, 0o600))
	r := pluginRun{
		source: fmt.Sprintf("generator: {type: filegen, filegen: {source: '%s'}}", empty), output: "{type: nop}",
		plugin: plugintest.Plugin{Listen: anyPort},
	}
	require.ErrorContains(t, r.start(t), "no non-empty lines")
	require.Equal(t, []string{"describe", "initialize", "start", "stop"}, calls(t, r.journal))
	requireNoServer(t, address(t, r.journal))
}

// startProcess runs the blitz command as a process of its own, until acme has started.
func (r *pluginRun) startProcess(t *testing.T) *exec.Cmd {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a Windows process cannot be sent the signal that ends the run")
	}
	r.prepare(t)
	// The directory for the sockets of the plugins, which a killed Blitz leaves behind.
	// The path of a socket has to be short, and that of t.TempDir is not.
	tmp, err := os.MkdirTemp("", "blitz")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	self, err := os.Executable()
	require.NoError(t, err)
	blitz := exec.Command(self, "--config", r.config) // #nosec G204 -- the test binary itself
	blitz.Env = append(os.Environ(), runMainEnv+"=1", "TMPDIR="+tmp)
	blitz.Stderr = os.Stderr
	require.NoError(t, blitz.Start())
	t.Cleanup(func() { _ = blitz.Process.Kill(); _ = blitz.Wait() })
	r.eventuallyGets(t, "start")
	return blitz
}

// TestEffectorRestarts crashes an Effector, which never gets Stop then, while
// another one runs on.
func TestEffectorRestarts(t *testing.T) {
	r := pluginRun{
		source: "# nothing", output: "none",
		plugin: plugintest.Plugin{Listen: anyPort},
		others: []*plugintest.Plugin{{Description: effector("other")}},
	}
	blitz := r.startProcess(t)
	const state, restarts = "blitz_blitz_plugin_state_ratio", "blitz_blitz_plugin_restarts_total"
	r.eventuallyMeasures(t, state, "1", `plugin_name="acme"`, `plugin_state="running"`)
	r.eventuallyMeasures(t, state, "1", `plugin_name="other"`, `plugin_state="running"`)
	conn, err := net.Dial("tcp", address(t, r.journal))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = conn.Write([]byte("crash\n"))
	require.NoError(t, err)
	r.eventuallyLogs(t, "plugin failed and will be started again")
	r.eventuallyLogs(t, "plugin is running again")
	r.eventuallyMeasures(t, restarts, "1", `plugin_name="acme"`)
	r.eventuallyMeasures(t, state, "1", `plugin_name="acme"`, `plugin_state="running"`)
	again, err := net.Dial("tcp", address(t, r.journal))
	require.NoError(t, err, "the server is back")
	require.NoError(t, again.Close())

	require.NoError(t, blitz.Process.Signal(os.Interrupt))
	require.NoError(t, blitz.Wait())
	require.Equal(t, []string{"describe", "initialize", "start", "describe", "initialize", "start", "stop"}, calls(t, r.journal))
	require.Equal(t, []string{"describe", "initialize", "start", "stop"}, calls(t, r.others[0].Journal))
	requireNoServer(t, address(t, r.journal))
}

// TestEffectorEndsWithAKilledBlitz pins that the process of a plugin, and with it a
// server that it runs, does not outlive a Blitz that had no chance to call Stop.
func TestEffectorEndsWithAKilledBlitz(t *testing.T) {
	r := pluginRun{source: "# nothing", output: "none", plugin: plugintest.Plugin{Listen: anyPort}}
	blitz := r.startProcess(t)
	server := address(t, r.journal)
	require.True(t, serves(server))
	require.NoError(t, blitz.Process.Kill())
	require.Error(t, blitz.Wait())
	require.Eventually(t, func() bool { return !serves(server) }, patience, tick, "the server of the plugin outlives Blitz")
	require.Equal(t, []string{"describe", "initialize", "start"}, calls(t, r.journal))
}

// TestEffectorThatIsGoneDoesNotEndARun pins that a plugin nobody counts on cannot put
// a count out of reach, unlike one that makes or takes records.
func TestEffectorThatIsGoneDoesNotEndARun(t *testing.T) {
	r := pluginRun{source: "generator: {count: 5}", output: "none", plugin: plugintest.Plugin{Listen: anyPort}}
	blitz := r.startProcess(t)
	// Before that, a crash is a start that fails, which ends the run.
	r.eventuallyLogs(t, "plugin is running")
	for _, message := range []string{"plugin is running again", "plugin failed for good"} {
		// Once each, since another crash could hit the new process before Blitz says
		// that it runs.
		conn, err := net.Dial("tcp", address(t, r.journal))
		require.NoError(t, err)
		_, err = conn.Write([]byte("crash\n"))
		require.NoError(t, err)
		require.NoError(t, conn.Close())
		r.eventuallyLogs(t, message)
	}
	require.NoError(t, blitz.Process.Signal(os.Interrupt), "it still runs")
	require.NoError(t, blitz.Wait())
	require.NotContains(t, r.logged(t), "can never be reached")
}

// TestEffectorWithAnOutputThatGetsNothing pins that the plugin still does its other
// work.
func TestEffectorWithAnOutputThatGetsNothing(t *testing.T) {
	both := effector("acme")
	both.Output = &pluginv1.OutputCapability{TypeUrls: []string{thingURL}}
	r := pluginRun{source: "# nothing", output: "none", plugin: plugintest.Plugin{Description: both, Listen: anyPort}}
	finished := r.begin(t, "start")
	r.eventuallyLogs(t, "its output does nothing")
	interrupt(t, syscall.SIGTERM)
	require.NoError(t, <-finished)
	require.Equal(t, []string{"describe", "initialize", "start", "stop"}, calls(t, r.journal))
}

// TestCountOfPluginRecordsAlone pins that the records of a plugin are something that
// counts, next to an Effector that has none.
func TestCountOfPluginRecordsAlone(t *testing.T) {
	r := pluginRun{
		plugin: producing(plugintest.Records{PerTick: 5}), entry: "    rate: 1ms", source: "generator: {count: 5}",
		others: []*plugintest.Plugin{{Description: effector("other")}},
	}
	require.NoError(t, r.start(t))
	require.NotContains(t, r.logged(t), "counts towards")
}

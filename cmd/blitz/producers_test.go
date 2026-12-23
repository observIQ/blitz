package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/pluginhost"
	"github.com/observiq/blitz/internal/plugintest"
	"github.com/observiq/blitz/internal/recordwire"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/require"
)

const thingURL = "type.googleapis.com/acme.v1.Thing"

// producing returns a plugin that makes records and declares only their type.
func producing(records plugintest.Records) plugintest.Plugin {
	url := records.TypeURL
	if url == "" {
		url = recordwire.LogsURL
	}
	return plugintest.Plugin{Records: records, Description: &pluginv1.DescribeResponse{
		Name: "acme", InterfaceVersions: []uint32{1}, Producer: &pluginv1.ProducerCapability{TypeUrls: []string{url}},
	}}
}

// command is the blitz command in a process of its own.
type command struct {
	*exec.Cmd
	stderr bytes.Buffer
	exited chan error
}

func (r *pluginRun) command(t *testing.T) *command {
	t.Helper()
	r.prepare(t)
	self, err := os.Executable()
	require.NoError(t, err)
	c := &command{Cmd: exec.Command(self, "--config", r.config), exited: make(chan error, 1)}
	c.Env = append(os.Environ(), runMainEnv+"=1")
	c.Stderr = &c.stderr
	require.NoError(t, c.Start())
	go func() { c.exited <- c.Wait() }()
	t.Cleanup(func() { _ = c.Process.Kill() })
	return c
}

func (c *command) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-c.exited:
		return err
	case <-time.After(time.Minute):
		require.Fail(t, "blitz does not end")
		return nil
	}
}

// lines returns what reached the output: the lines of the plugin and all lines.
func (r *pluginRun) lines(t *testing.T) (plugin, all []string) {
	t.Helper()
	data, err := os.ReadFile(r.out)
	if os.IsNotExist(err) {
		return nil, nil
	}
	require.NoError(t, err)
	all = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	for _, line := range all {
		if strings.HasPrefix(line, "tick ") {
			plugin = append(plugin, line)
		}
	}
	return plugin, all
}

func inOrder(t *testing.T, log string, parts ...string) {
	t.Helper()
	at := -1
	for _, part := range parts {
		i := strings.Index(log, part)
		require.Greater(t, i, at, "%q is missing or too early in\n%s", part, log)
		at = i
	}
}

// TestCommandCountsPluginRecords has the count end a run in the middle of a tick,
// with a plugin as the only source and next to a generator.
func TestCommandCountsPluginRecords(t *testing.T) {
	for name, source := range map[string]string{
		"plugin alone": "generator: {count: 25}",
		"generator":    "generator: {type: json, count: 25, json: {workers: 1, rate: 5ms}}",
		"list":         "generators: [{type: json, json: {workers: 1, rate: 5ms}}]",
	} {
		t.Run(name, func(t *testing.T) {
			r := pluginRun{source: source, entry: "    rate: 5ms", plugin: producing(plugintest.Records{PerTick: 10})}
			if name == "list" {
				t.Setenv("BLITZ_GENERATOR_COUNT", "25") // The way to count a whole list.
			}
			c := r.command(t)
			require.NoError(t, c.wait(t), c.stderr.String())
			plugin, all := r.lines(t)
			require.Len(t, all, 25)
			require.NotEmpty(t, plugin)
			require.Equal(t, "tick 0 line 0", plugin[0])
			log := r.logged(t)
			inOrder(t, log, "starting the producer of a plugin", "File output stopped successfully", "plugin stopped", "blitz shutdown complete")
			require.NotContains(t, log, "does nothing")
		})
	}
}

// TestCommandStopsOnCtrlC runs without a count and without a generator.
func TestCommandStopsOnCtrlC(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no way to send Ctrl-C to one process")
	}
	r := pluginRun{source: "generator: {}", entry: "    rate: 1ms", plugin: producing(plugintest.Records{PerTick: 1000})}
	c := r.command(t)
	require.Eventually(t, func() bool { plugin, _ := r.lines(t); return len(plugin) > 2500 }, 30*time.Second, 5*time.Millisecond)
	require.NoError(t, c.Process.Signal(os.Interrupt))
	require.NoError(t, c.wait(t), c.stderr.String())
	plugin, all := r.lines(t)
	require.Equal(t, len(all), len(plugin))
	for i, line := range plugin {
		require.Equal(t, fmt.Sprintf("tick %d line %d", i/1000, i%1000), line, "in order and without gaps")
	}
	log := r.logged(t)
	inOrder(t, log, "graceful shutdown", "File output stopped successfully", "plugin stopped", "blitz shutdown complete")
	require.NotContains(t, log, `"level":"error"`)
}

// TestCommandSurvivesACrash has a plugin die in the middle of a tick.
func TestCommandSurvivesACrash(t *testing.T) {
	r := pluginRun{source: "generator: {count: 100}", entry: "    rate: 5ms", plugin: producing(plugintest.Records{PerTick: 10, CrashAt: 3})}
	c := r.command(t)
	require.NoError(t, c.wait(t), c.stderr.String())
	plugin, all := r.lines(t)
	require.Len(t, all, 100)
	last, before := -1, 0
	for _, line := range plugin {
		var tick, n int
		_, err := fmt.Sscanf(line, "tick %d line %d", &tick, &n)
		require.NoError(t, err)
		if tick == 3 {
			before++
			continue // How many made it out of the dying process is open.
		}
		if n == 0 {
			// Those after the crash fail too until Blitz knows that the process is gone.
			require.True(t, tick == last+1 || tick >= 4 && last == 2, "tick %d after %d", tick, last)
			last = tick
		}
	}
	require.LessOrEqual(t, before, 5)
	require.Greater(t, last, 9)
	require.Equal(t, 2, strings.Count(strings.Join(plugintest.Journal(t, r.journal), "\n"), "describe"))
	require.Contains(t, r.logged(t), "a tick of the plugin failed")
}

// TestCommandEndsWhenThePluginIsGone has the only source of a counted run fail for
// good. Nothing would ever reach the count.
func TestCommandEndsWhenThePluginIsGone(t *testing.T) {
	dying := producing(plugintest.Records{PerTick: 10, CrashAt: 3, CrashAgain: true})
	run := func(t *testing.T, onFinish string) (*pluginRun, *command) {
		r := &pluginRun{source: "generator: {count: 100}", entry: "    rate: 5ms", plugin: dying, more: "onFinish: " + onFinish}
		return r, r.command(t)
	}
	t.Run("exit", func(t *testing.T) {
		r, c := run(t, "exit")
		require.Error(t, c.wait(t))
		_, all := r.lines(t)
		require.GreaterOrEqual(t, len(all), 30)
		require.Contains(t, c.stderr.String(), fmt.Sprintf("%d of 100 records delivered, plugin", len(all)), "what it says is what arrived")
		require.Contains(t, c.stderr.String(), `plugin "acme" failed for good: gave up after 1 restarts`)
		inOrder(t, r.logged(t), "plugin failed for good", "File output stopped successfully", "blitz shutdown complete")
	})
	t.Run("idle", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows has no way to send Ctrl-C to one process")
		}
		r, c := run(t, "idle")
		require.Eventually(t, func() bool {
			log, _ := os.ReadFile(r.log)
			return strings.Contains(string(log), "can never be reached, idling")
		}, time.Minute, 5*time.Millisecond)
		require.Never(t, func() bool { return len(c.exited) > 0 }, 100*time.Millisecond, 5*time.Millisecond, "idling is what the user asked for")
		_, all := r.lines(t)
		require.Contains(t, r.logged(t), fmt.Sprintf("%d of 100 records delivered, plugin", len(all)))
		require.NoError(t, c.Process.Signal(os.Interrupt))
		require.NoError(t, c.wait(t), c.stderr.String())
	})
	t.Run("generator", func(t *testing.T) {
		r := pluginRun{source: "generator: {type: json, count: 200, json: {workers: 1, rate: 20ms}}", entry: "    rate: 5ms", plugin: dying}
		c := r.command(t)
		require.NoError(t, c.wait(t), "the generator reaches the count alone")
		_, all := r.lines(t)
		require.Len(t, all, 200)
		require.Contains(t, r.logged(t), "plugin failed for good")
	})
}

// TestMachinesDownAndAPlugin has a count that a generator and a plugin share.
func TestMachinesDownAndAPlugin(t *testing.T) {
	t.Run("the plugin goes on", func(t *testing.T) {
		downForGood(t, time.Now().Add(-time.Hour))
		r := pluginRun{
			source: "generator: {type: json, count: 100, json: {workers: 1, rate: 1ms}}",
			entry:  "    rate: 200ms", // The end is looked for once a second, so the plugin has to be slow.
			plugin: producing(plugintest.Records{PerTick: 10}),
		}
		require.NoError(t, r.start(t))
		plugin, all := r.lines(t)
		require.Len(t, all, 100)
		require.Len(t, plugin, 100)
	})

	// This run only ends if the machines, the ticks, the restarts and the wait for
	// the end all go by the same clock.
	t.Run("neither goes on", func(t *testing.T) {
		clock := clockwork.NewFakeClock()
		oldClock, oldRestarts := runClock, pluginRestarts
		t.Cleanup(func() { runClock, pluginRestarts = oldClock, oldRestarts })
		runClock = clock
		pluginRestarts = pluginhost.RestartPolicy{MaxRestarts: 1, InitialDelay: time.Minute, MaxDelay: time.Minute}
		downForGood(t, clock.Now().Add(3*time.Minute))
		r := pluginRun{
			source: "generator: {type: json, count: 1000000, json: {workers: 1, rate: 1ms}}", entry: "    rate: 1m",
			plugin: producing(plugintest.Records{PerTick: 10, CrashAt: 2, CrashAgain: true}),
		}
		ended := make(chan error, 1)
		r.prepare(t)
		go func() { ended <- run(nil, nil) }()
		require.Eventually(t, func() bool { clock.Advance(time.Millisecond); _, all := r.lines(t); return len(all) > 10 }, time.Minute, time.Millisecond, "the machines are up at first")
		require.Eventually(t, func() bool { clock.Advance(time.Second); return len(ended) > 0 }, time.Minute, time.Millisecond)
		err := <-ended
		plugin, all := r.lines(t)
		require.GreaterOrEqual(t, len(plugin), 20)
		require.ErrorContains(t, err, fmt.Sprintf("%d of 1000000 records delivered, every machine is down for good and plugin \"acme\" failed for good: ", len(all)))
	})
}

// TestCommandRefusesACountNobodyCanReach pins that such a run says so instead of
// waiting for ever. The plugin has other work, or it would be refused without a count.
func TestCommandRefusesACountNobodyCanReach(t *testing.T) {
	thing := producing(plugintest.Records{PerTick: 1, TypeURL: thingURL})
	thing.Description.Effector = &pluginv1.EffectorCapability{}
	r := pluginRun{source: "generator: {count: 5}", plugin: thing}
	c := r.command(t)
	require.Error(t, c.wait(t))
	require.Contains(t, c.stderr.String(), "acme")
	require.Contains(t, c.stderr.String(), thingURL)
	require.Equal(t, []string{"describe"}, plugintest.Journal(t, r.journal), "the plugin does not get to work")

	r = pluginRun{plugin: thing, entry: "    rate: 1ms"}
	require.NoError(t, r.start(t), "a generator reaches the count")
	require.Contains(t, r.logged(t), "no output takes a type that a plugin makes")
	_, all := r.lines(t)
	require.Len(t, all, 5)
}

// TestRunWithTheCountOfAnEntry pins that such a count is for the generators alone,
// and that the plugin stops with them.
func TestRunWithTheCountOfAnEntry(t *testing.T) {
	r := pluginRun{
		plugin: producing(plugintest.Records{PerTick: 10}), entry: "    rate: 1ms",
		source: "generators: [{type: json, count: 5, json: {workers: 1, rate: 20ms}}]",
	}
	require.NoError(t, r.start(t))
	plugin, all := r.lines(t)
	require.Equal(t, 5, len(all)-len(plugin))
	require.NotEmpty(t, plugin)
}

// TestRunWithAnOutputForThePlugin has a generator and a plugin of different
// signals, each with an output that takes nothing from the other.
func TestRunWithAnOutputForThePlugin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plugin.log")
	r := pluginRun{
		plugin: producing(plugintest.Records{PerTick: 10}), entry: "    rate: 1ms",
		source: "generator: {type: hostmetrics, count: 40, hostmetrics: {rate: 1ms, os: linux, scrapers: [cpu]}}",
		output: fmt.Sprintf("outputs:\n  - {type: file, file: {path: '%s'}}\n"+
			"  - {type: prometheus-scrape, prometheus-scrape: {listenAddress: '127.0.0.1:0'}}", path),
	}
	require.NoError(t, r.start(t))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(data), "tick 0 line 0")
	require.NotContains(t, r.logged(t), "no output takes")
}

// TestRunAsksAFanOutWhatItTakes pins that a fan-out of outputs for logs is not
// taken for one that delivers metrics, although it has the method for them.
func TestRunAsksAFanOutWhatItTakes(t *testing.T) {
	dir := t.TempDir()
	metrics := producing(plugintest.Records{PerTick: 1, TypeURL: recordwire.MetricsURL})
	metrics.Description.Effector = &pluginv1.EffectorCapability{}
	r := pluginRun{
		plugin: metrics,
		output: fmt.Sprintf("outputs:\n  - {type: file, file: {path: '%s'}}\n  - {type: file, file: {path: '%s'}}",
			filepath.Join(dir, "a.log"), filepath.Join(dir, "b.log")),
	}
	require.NoError(t, r.start(t))
	require.Contains(t, r.logged(t), "no output takes a type that a plugin makes")
}

// TestRunWithoutAnOutputForAnything pins that a run in which no record has an
// output fails at the start, whether a generator or a plugin makes the records.
func TestRunWithoutAnOutputForAnything(t *testing.T) {
	r := pluginRun{
		plugin: producing(plugintest.Records{PerTick: 1}), source: "generator: {}",
		output: "{type: prometheus-scrape, prometheus-scrape: {listenAddress: '127.0.0.1:0'}}",
	}
	require.ErrorContains(t, r.start(t), `logs, made by plugin "acme": no output takes this type`)
}

// TestRunRefusesAReplayWithAPlugin pins that a plugin cannot use up the count that
// a replay gives its own lines.
func TestRunRefusesAReplayWithAPlugin(t *testing.T) {
	input := filepath.Join(t.TempDir(), "in.log")
	require.NoError(t, os.WriteFile(input, []byte("a\nb\n"), 0o600))
	source := fmt.Sprintf("generator: {type: filegen, filegen: {workers: 1, rate: 1ms, mode: replay, source: '%s'}}", input)
	r := pluginRun{plugin: producing(plugintest.Records{PerTick: 1}), source: source}
	require.ErrorContains(t, r.start(t), "filegen replay must be the only source of records")
	r = pluginRun{source: source}
	require.NoError(t, r.start(t), "other plugins do not matter")
	_, all := r.lines(t)
	require.Equal(t, []string{"a", "b"}, all)
}

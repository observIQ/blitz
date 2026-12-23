package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/pluginhost"
	"github.com/observiq/blitz/internal/plugintest"
	"github.com/observiq/blitz/internal/recordwire"
	"github.com/observiq/blitz/output"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// receiving returns a plugin that takes records of these types and nothing else.
func receiving(t *testing.T, name string, sink plugintest.Sink, types ...string) plugintest.Plugin {
	t.Helper()
	sink.File = filepath.Join(t.TempDir(), "sink")
	return plugintest.Plugin{Sink: sink, Description: &pluginv1.DescribeResponse{
		Name: name, InterfaceVersions: []uint32{1}, Output: &pluginv1.OutputCapability{TypeUrls: types},
	}}
}

func delivered(t *testing.T, p plugintest.Plugin) []string {
	t.Helper()
	return plugintest.Journal(t, p.Sink.File)
}

func unique(lines []string) []string { return slices.Compact(slices.Sorted(slices.Values(lines))) }

// TestCommandWithAnOutputPluginOnly has a generator deliver to a plugin that turns
// some records down, without a built-in output.
func TestCommandWithAnOutputPluginOnly(t *testing.T) {
	r := pluginRun{
		plugin: receiving(t, "acme", plugintest.Sink{RejectEvery: 10}, recordwire.LogsURL), output: "none",
		source: "generator: {type: json, count: 300, json: {workers: 3, rate: 1ms}}",
	}
	c := r.command(t)
	require.NoError(t, c.wait(t), c.stderr.String())
	lines := delivered(t, r.plugin)
	require.Len(t, lines, 300, "others take the place of rejected records")
	require.True(t, strings.HasPrefix(lines[0], "{"), lines[0])
	log := r.logged(t)
	inOrder(t, log, "Stopping JSON log generator", "plugin stopped", "blitz shutdown complete")
	require.NotContains(t, log, "does nothing")
	require.NotContains(t, log, "output-nop")
	require.Contains(t, log, "not wanted")
}

// TestCommandCarriesATypeBlitzDoesNotKnow goes from one plugin to another.
func TestCommandCarriesATypeBlitzDoesNotKnow(t *testing.T) {
	sink := receiving(t, "sink", plugintest.Sink{}, thingURL)
	r := pluginRun{
		plugin: producing(plugintest.Records{PerTick: 10, TypeURL: thingURL}), entry: "    rate: 1ms",
		others: []*plugintest.Plugin{&sink}, output: "none", source: "generator: {count: 55}",
	}
	c := r.command(t)
	require.NoError(t, c.wait(t), c.stderr.String())
	lines := delivered(t, sink)
	require.Len(t, lines, 55)
	require.Equal(t, "acme.v1.Thing tick 0 line 0", lines[0])
	require.Equal(t, "acme.v1.Thing tick 5 line 4", lines[54])
}

// TestCommandWithEveryKindOfOutput has a generator and a plugin deliver to a file and
// to another plugin. The queue of a plugin has room for 100 batches and drops what comes
// then, so there are fewer records than that.
func TestCommandWithEveryKindOfOutput(t *testing.T) {
	sink := receiving(t, "sink", plugintest.Sink{}, thingURL, recordwire.LogsURL)
	r := pluginRun{
		plugin: producing(plugintest.Records{PerTick: 1, TypeURL: thingURL}), entry: "    rate: 5ms",
		others: []*plugintest.Plugin{&sink}, source: "generator: {type: json, count: 90, json: {workers: 1, rate: 5ms}}",
	}
	c := r.command(t)
	require.NoError(t, c.wait(t), c.stderr.String())
	_, file := r.lines(t)
	var logs, things []string
	for _, line := range delivered(t, sink) {
		if strings.HasPrefix(line, "acme.v1.Thing ") {
			things = append(things, line)
		} else {
			logs = append(logs, line)
		}
	}
	require.Equal(t, file, logs, "both have every log, in order")
	require.NotEmpty(t, logs)
	require.NotEmpty(t, things)
	require.Equal(t, 90, len(logs)+len(things))
}

// TestCommandWhenAnOutputPluginCrashes has it die in the middle of a batch.
func TestCommandWhenAnOutputPluginCrashes(t *testing.T) {
	logs := producing(plugintest.Records{PerTick: 10})
	t.Run("once", func(t *testing.T) {
		sink := receiving(t, "sink", plugintest.Sink{CrashAfter: 33}, recordwire.LogsURL)
		r := pluginRun{plugin: logs, entry: "    rate: 5ms", others: []*plugintest.Plugin{&sink}, output: "none", source: "generator: {count: 100}"}
		c := r.command(t)
		require.NoError(t, c.wait(t), c.stderr.String())
		lines := delivered(t, sink)
		require.Len(t, unique(lines), 100, "a batch that was cut short comes again")
		require.Contains(t, r.logged(t), "gets the batch again")
	})
	for name, output := range map[string]string{"for good": "none", "for good, next to a file": ""} {
		t.Run(name, func(t *testing.T) {
			sink := receiving(t, "sink", plugintest.Sink{CrashAfter: 33, CrashAgain: true}, recordwire.LogsURL)
			r := pluginRun{plugin: logs, entry: "    rate: 5ms", others: []*plugintest.Plugin{&sink}, output: output, source: "generator: {count: 100}"}
			c := r.command(t)
			require.Error(t, c.wait(t))
			require.Contains(t, c.stderr.String(), `of 100 records delivered, plugin "sink" failed for good: gave up`)
			said := regexp.MustCompile(`(\d+) of 100 records`).FindStringSubmatch(c.stderr.String())
			n, err := strconv.Atoi(said[1])
			require.NoError(t, err)
			require.Positive(t, n)
			require.LessOrEqual(t, n, len(delivered(t, sink)), "nothing is counted that did not arrive")
		})
	}
}

// TestAGeneratorWhoseOutputPluginIsGone pins that the count is out of reach although the
// generator and its machine go on.
func TestAGeneratorWhoseOutputPluginIsGone(t *testing.T) {
	restarts := pluginRestarts
	t.Cleanup(func() { pluginRestarts = restarts })
	pluginRestarts = pluginhost.RestartPolicy{MaxRestarts: 1, InitialDelay: time.Millisecond, MaxDelay: time.Millisecond}
	r := pluginRun{
		plugin: receiving(t, "acme", plugintest.Sink{CrashAfter: 33, CrashAgain: true}, recordwire.LogsURL),
		source: "generator: {type: json, count: 100000, json: {workers: 1, rate: 1ms}}", output: "none",
	}
	require.ErrorContains(t, r.start(t), ` of 100000 records delivered, plugin "acme" failed for good: gave up`)
}

// TestCommandWithAStuckOutputPlugin pins that a file gets everything while a plugin
// takes nothing, far beyond what the queue of the plugin holds.
func TestCommandWithAStuckOutputPlugin(t *testing.T) {
	r := pluginRun{
		plugin: receiving(t, "acme", plugintest.Sink{Block: true}, recordwire.LogsURL),
		source: "generator: {type: json, json: {workers: 1, rate: 1ms}}",
	}
	r.command(t)
	require.Eventually(t, func() bool { _, all := r.lines(t); return len(all) > 500 }, 20*time.Second, 5*time.Millisecond)
	require.Contains(t, r.logged(t), "the queue of the output plugin is full, records dropped")
}

// TestCommandFlushesOutputPluginsOnCtrlC stops a run that makes records faster than
// the plugin takes them.
func TestCommandFlushesOutputPluginsOnCtrlC(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no way to send Ctrl-C to one process")
	}
	sink := receiving(t, "sink", plugintest.Sink{}, recordwire.LogsURL)
	r := pluginRun{plugin: producing(plugintest.Records{PerTick: 1000}), entry: "    rate: 1ms", others: []*plugintest.Plugin{&sink}, output: "none", source: "generator: {}"}
	c := r.command(t)
	require.Eventually(t, func() bool { return len(delivered(t, sink)) > 2500 }, 30*time.Second, 5*time.Millisecond)
	require.NoError(t, c.Process.Signal(os.Interrupt))
	require.NoError(t, c.wait(t), c.stderr.String())
	for i, line := range delivered(t, sink) {
		require.Equal(t, fmt.Sprintf("tick %d line %d", i/1000, i%1000), line, "in order and without gaps")
	}
	require.NotContains(t, r.logged(t), "abandoned")
	require.NotContains(t, r.logged(t), `"level":"error"`)
}

// TestRunMatchesOutputPluginsToSignals is about what stops a run at the start.
func TestRunMatchesOutputPluginsToSignals(t *testing.T) {
	const hostmetrics = "generator: {type: hostmetrics, count: 20, hostmetrics: {rate: 1ms, os: linux, scrapers: [cpu]}}"
	for name, tt := range map[string]struct {
		source, output, takes, err string
	}{
		"metrics":            {hostmetrics, "none", recordwire.MetricsURL, ""},
		"nop is no output":   {hostmetrics, "{type: nop}", recordwire.MetricsURL, ""},
		"nop in a list is":   {"", "outputs: [{type: nop}]", recordwire.LogsURL, ""},
		"no logs":            {"", "none", recordwire.MetricsURL, "no output accepts logs"},
		"nothing to take":    {"", "", thingURL, `output plugin "acme" takes: ` + thingURL},
		"an idle file":       {hostmetrics, "", recordwire.MetricsURL, `output "file" accepts no generated signal`},
		"no metrics for nop": {hostmetrics, "outputs: [{type: nop}]", recordwire.MetricsURL, `"nop" accepts no generated signal`},
	} {
		t.Run(name, func(t *testing.T) {
			r := pluginRun{plugin: receiving(t, "acme", plugintest.Sink{}, tt.takes), output: tt.output, source: tt.source}
			err := r.start(t)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				require.Equal(t, []string{"describe"}, plugintest.Journal(t, r.journal), "the plugin does not get to work")
				return
			}
			require.NoError(t, err)
			require.NotEmpty(t, delivered(t, r.plugin))
		})
	}
}

// TestRunWithABrokenOutput has the built-in output next to a plugin fail to start.
func TestRunWithABrokenOutput(t *testing.T) {
	broken := errors.New("broken")
	orig := buildOneOutput
	t.Cleanup(func() { buildOneOutput = orig })
	buildOneOutput = func(*zap.Logger, config.Output, embed.TelemetrySettings) (output.Output, error) { return nil, broken }
	r := pluginRun{plugin: receiving(t, "acme", plugintest.Sink{}, recordwire.LogsURL)}
	require.ErrorIs(t, r.start(t), broken)
}

// stuckOutput is a built-in output whose writes wait until free is closed.
type stuckOutput struct {
	benchOutput
	free chan struct{}
}

func (o stuckOutput) WriteLog(context.Context, output.LogRecord) error {
	<-o.free
	return nil
}

// TestRunWithAStuckBuiltInOutput pins that a plugin goes on while the only built-in
// output takes nothing.
func TestRunWithAStuckBuiltInOutput(t *testing.T) {
	stuck := stuckOutput{free: make(chan struct{})}
	orig := buildOneOutput
	t.Cleanup(func() { buildOneOutput = orig })
	buildOneOutput = func(*zap.Logger, config.Output, embed.TelemetrySettings) (output.Output, error) { return stuck, nil }
	r := pluginRun{
		plugin: receiving(t, "acme", plugintest.Sink{}, recordwire.LogsURL),
		source: "generator: {type: json, count: 90, json: {workers: 1, rate: 1ms}}",
	}
	r.prepare(t)
	ended := make(chan error, 1)
	go func() { ended <- run(nil, nil) }()
	assert.Eventually(t, func() bool { return len(delivered(t, r.plugin)) == 90 }, 20*time.Second, 5*time.Millisecond)
	close(stuck.free)
	require.NoError(t, <-ended)
}

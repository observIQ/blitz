package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/plugintest"
	"github.com/observiq/blitz/internal/recordwire"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/require"
)

const otherURL = "type.googleapis.com/acme.v1.Other"

// translating returns a plugin that turns the first type of each pair into the second.
func translating(name string, turn plugintest.Turn, pairs ...string) *plugintest.Plugin {
	declared := &pluginv1.TranslatorCapability{}
	for i := 0; i < len(pairs); i += 2 {
		declared.Translations = append(declared.Translations, &pluginv1.Translation{FromTypeUrl: pairs[i], ToTypeUrl: pairs[i+1]})
	}
	return &plugintest.Plugin{Turn: turn, Description: &pluginv1.DescribeResponse{
		Name: name, InterfaceVersions: []uint32{1}, Translator: declared,
	}}
}

// TestCommandTranslatesIntoLogs is the standard way for a new type: a file gets the
// records of a plugin as logs. Each one is turned into three and counts once.
func TestCommandTranslatesIntoLogs(t *testing.T) {
	r := pluginRun{
		plugin: producing(plugintest.Records{PerTick: 10, TypeURL: thingURL}), entry: "    rate: 1ms",
		others: []*plugintest.Plugin{translating("things", plugintest.Turn{Into: 3}, thingURL, recordwire.LogsURL)},
		source: "generator: {count: 25}",
	}
	c := r.command(t)
	require.NoError(t, c.wait(t), c.stderr.String())
	_, all := r.lines(t)
	require.Len(t, all, 75)
	require.Equal(t, "acme.v1.Thing tick 0 line 0 part 0", all[0])
	require.Equal(t, "acme.v1.Thing tick 2 line 4 part 2", all[74])
	log := r.logged(t)
	inOrder(t, log, `"message":"records are translated","plugin":"things","from":"`+thingURL+`","to":"logs","made_by":["plugin \"acme\""],"taken_by":["the built-in outputs"]`,
		"starting the producer of a plugin", "File output stopped successfully", "plugin stopped")
	require.NotContains(t, log, "does nothing")
	require.NotContains(t, log, "no output takes")
}

// TestCommandTranslatesAGenerator has logs reach a plugin that takes none.
func TestCommandTranslatesAGenerator(t *testing.T) {
	sink := receiving(t, "sink", plugintest.Sink{}, thingURL)
	r := pluginRun{
		plugin: *translating("acme", plugintest.Turn{Into: 1}, recordwire.LogsURL, thingURL), others: []*plugintest.Plugin{&sink}, output: "none",
		source: "generator: {type: json, count: 200, json: {workers: 2, rate: 1ms}}",
	}
	c := r.command(t)
	require.NoError(t, c.wait(t), c.stderr.String())
	lines := delivered(t, sink)
	require.Len(t, lines, 200)
	require.True(t, strings.HasPrefix(lines[0], "acme.v1.Thing {"), lines[0])
	require.Contains(t, r.logged(t), `"made_by":["generator \"json\""],"taken_by":["plugin \"sink\""]`)
}

// TestCommandWithOnePluginThatMakesAndTranslates has the same plugin do both, and die
// once while it translates.
func TestCommandWithOnePluginThatMakesAndTranslates(t *testing.T) {
	both := producing(plugintest.Records{PerTick: 100, TypeURL: thingURL})
	both.Description.Translator = translating("", plugintest.Turn{}, thingURL, recordwire.LogsURL).Description.Translator
	both.Turn = plugintest.Turn{Into: 1, CrashAfter: 150}
	r := pluginRun{plugin: both, entry: "    rate: 1ms", source: "generator: {count: 1000}"}
	c := r.command(t)
	require.NoError(t, c.wait(t), c.stderr.String())
	_, all := r.lines(t)
	require.GreaterOrEqual(t, len(all), 1000)
	require.Contains(t, r.logged(t), "plugin is running again")
}

// TestCommandWhenATranslatorIsGone ends a counted run.
func TestCommandWhenATranslatorIsGone(t *testing.T) {
	r := pluginRun{
		plugin: producing(plugintest.Records{PerTick: 10, TypeURL: thingURL}), entry: "    rate: 5ms", source: "generator: {count: 100}",
		others: []*plugintest.Plugin{translating("things", plugintest.Turn{Into: 1, CrashAfter: 33, CrashAgain: true}, thingURL, recordwire.LogsURL)},
	}
	c := r.command(t)
	require.Error(t, c.wait(t))
	require.Contains(t, c.stderr.String(), `of 100 records delivered, plugin "things" failed for good`)
}

// TestCommandFlushesTranslatorsOnCtrlC pins that the translator stops between the
// maker and the output, and that nothing is lost on the way.
func TestCommandFlushesTranslatorsOnCtrlC(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no way to send Ctrl-C to one process")
	}
	sink := receiving(t, "sink", plugintest.Sink{}, recordwire.LogsURL)
	r := pluginRun{
		plugin: producing(plugintest.Records{PerTick: 1000, TypeURL: thingURL}), entry: "    rate: 1ms", source: "generator: {}", output: "none",
		others: []*plugintest.Plugin{translating("things", plugintest.Turn{Into: 1}, thingURL, recordwire.LogsURL), &sink},
	}
	c := r.command(t)
	require.Eventually(t, func() bool { return len(delivered(t, sink)) > 2500 }, 30*time.Second, 5*time.Millisecond)
	require.NoError(t, c.Process.Signal(os.Interrupt))
	require.NoError(t, c.wait(t), c.stderr.String())
	for i, line := range delivered(t, sink) {
		require.Equal(t, fmt.Sprintf("acme.v1.Thing tick %d line %d", i/1000, i%1000), line, "in order and without gaps")
	}
	require.NotContains(t, r.logged(t), "abandoned")
	require.NotContains(t, r.logged(t), "did not take")
	require.NotContains(t, r.logged(t), `"level":"error"`)
}

// TestRunChoosesTranslators is about what stops a run at the start, and what does not.
func TestRunChoosesTranslators(t *testing.T) {
	things := producing(plugintest.Records{PerTick: 5, TypeURL: thingURL})
	logs := plugintest.Turn{Into: 1}
	for name, tt := range map[string]struct {
		others []*plugintest.Plugin
		entry  string // for the last one of others
		source string
		output string
		errs   []string
		warns  string
	}{
		"no translator": {errs: []string{thingURL + `, made by plugin "acme"`, "There are no translators"}},
		"a chain": {
			others: []*plugintest.Plugin{translating("a", logs, thingURL, otherURL), translating("b", logs, otherURL, recordwire.LogsURL)},
			errs:   []string{"one translation", `plugin "a": ` + thingURL + " to " + otherURL, `plugin "b": ` + otherURL + " to logs"},
		},
		"a tie": {
			others: []*plugintest.Plugin{translating("a", logs, thingURL, recordwire.LogsURL), translating("b", logs, thingURL, recordwire.LogsURL)},
			errs:   []string{`plugins "a" and "b" can both translate`},
		},
		"a tie that is settled": {
			others: []*plugintest.Plugin{translating("a", logs, thingURL, recordwire.LogsURL), translating("b", logs, thingURL, recordwire.LogsURL)},
			entry:  "\n    priority: 1", warns: `nothing needs the translations of the plugin","plugin":"a"`,
		},
		"a generator without an output": {
			others: []*plugintest.Plugin{translating("a", logs, thingURL, recordwire.MetricsURL)},
			source: "generator: {type: json, json: {rate: 1ms}}",
			output: "{type: prometheus-scrape, prometheus-scrape: {listenAddress: '127.0.0.1:0'}}",
			errs:   []string{`logs, made by generator "json"`, `plugin "a": ` + thingURL + " to metrics"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := pluginRun{plugin: things, others: tt.others, last: tt.entry, entry: "    rate: 1ms", source: tt.source, output: tt.output}
			if r.source == "" {
				r.source = "generator: {count: 5}"
			}
			err := r.start(t)
			for _, part := range tt.errs {
				require.ErrorContains(t, err, part)
			}
			if tt.errs == nil {
				require.NoError(t, err)
				require.Contains(t, r.logged(t), tt.warns)
			} else {
				require.Equal(t, []string{"describe"}, plugintest.Journal(t, r.journal), "the plugin does not get to work")
			}
		})
	}
}

// TestRunFeedsAnOutputWithTranslationsOnly has a file next to an output for the metrics
// of the generator, and only a translator makes logs for it.
func TestRunFeedsAnOutputWithTranslationsOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "things.log")
	r := pluginRun{
		plugin: producing(plugintest.Records{PerTick: 5, TypeURL: thingURL}), entry: "    rate: 1ms",
		others: []*plugintest.Plugin{translating("things", plugintest.Turn{Into: 1}, thingURL, recordwire.LogsURL)},
		source: "generator: {type: hostmetrics, count: 40, hostmetrics: {rate: 1ms, os: linux, scrapers: [cpu]}}",
		output: fmt.Sprintf("outputs:\n  - {type: file, file: {path: '%s'}}\n"+
			"  - {type: prometheus-scrape, prometheus-scrape: {listenAddress: '127.0.0.1:0'}}", path),
	}
	require.NoError(t, r.start(t))
	require.Contains(t, plugintest.Journal(t, path)[0], "acme.v1.Thing tick 0 line 0")
}

// TestRunDoesNotTranslateTwice has an output take the records themselves, and another
// one the logs that a translator could make of them.
func TestRunDoesNotTranslateTwice(t *testing.T) {
	sink := receiving(t, "sink", plugintest.Sink{}, thingURL, recordwire.LogsURL)
	r := pluginRun{
		plugin: producing(plugintest.Records{PerTick: 5, TypeURL: thingURL}), entry: "    rate: 1ms", source: "generator: {count: 20}", output: "none",
		others: []*plugintest.Plugin{translating("things", plugintest.Turn{Into: 1}, thingURL, recordwire.LogsURL), &sink},
	}
	require.NoError(t, r.start(t))
	require.Len(t, delivered(t, sink), 20)
	require.Contains(t, r.logged(t), "nothing needs the translations of the plugin")
}

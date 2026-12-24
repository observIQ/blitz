//go:build !windows

package main

// These tests stop real blitz processes with SIGTERM, which Windows does not have.

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/envwire"
	"github.com/observiq/blitz/internal/plugintest"
	"github.com/observiq/blitz/internal/recordwire"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// meshInstance is a blitz process with a plugin, in a simulation.
type meshInstance struct {
	pluginRun
	*command
	environment, seen string
}

func startMeshInstance(t *testing.T, name, more string) *meshInstance {
	t.Helper()
	return startMeshInstanceWith(t, name, more, plugintest.Plugin{})
}

func startMeshInstanceWith(t *testing.T, name, more string, plugin plugintest.Plugin, others ...*plugintest.Plugin) *meshInstance {
	t.Helper()
	m := newMeshInstance(t, name, more, plugin, others...)
	m.command = m.pluginRun.command(t)
	return m
}

func newMeshInstance(t *testing.T, name, more string, plugin plugintest.Plugin, others ...*plugintest.Plugin) *meshInstance {
	t.Helper()
	dir := t.TempDir()
	m := &meshInstance{environment: filepath.Join(dir, "environment"), seen: filepath.Join(dir, "seen")}
	plugin.Environment, plugin.Seen = m.environment, m.seen
	m.pluginRun = pluginRun{
		plugin: plugin, others: others,
		source: "generator: {type: json, json: {workers: 1, rate: 20ms}}",
		more: fmt.Sprintf(`coordination:
  simulation: sim
  instance: %s
  environmentProvider: a
  heartbeatInterval: 100ms
  memberTimeout: 2s
%s`, name, more),
	}
	return m
}

var peersPattern = regexp.MustCompile(`revision=(\d+) .*instance=(\S+) peers=(\S*)`)

// peers returns the other instances in each snapshot that the plugin got.
func (m *meshInstance) peers(t *testing.T, name string) []string {
	t.Helper()
	var got []string
	last := 0
	for _, line := range plugintest.Journal(t, m.journal) {
		parts := peersPattern.FindStringSubmatch(line)
		if parts == nil {
			continue
		}
		revision, err := strconv.Atoi(parts[1])
		require.NoError(t, err)
		require.Greater(t, revision, last, "revisions only go up")
		require.Equal(t, last == 0, revision == 1)
		require.Equal(t, last == 0, strings.HasPrefix(line, "initialize"), line)
		require.Equal(t, name, parts[2])
		last = revision
		got = append(got, parts[3])
	}
	return got
}

func (m *meshInstance) eventuallyHas(t *testing.T, name string, snapshots int, peers string) {
	t.Helper()
	require.Eventually(t, func() bool {
		got := m.peers(t, name)
		return len(got) >= snapshots && got[len(got)-1] == peers
	}, patience, tick, "%s does not learn of %q", name, peers)
}

func (m *meshInstance) end(t *testing.T) {
	t.Helper()
	// A plugin that has not started gets no Stop.
	require.Eventually(t, func() bool { return slices.Contains(plugintest.Journal(t, m.journal), "start") }, patience, tick)
	require.NoError(t, m.Process.Signal(syscall.SIGTERM))
	require.NoError(t, m.wait(t), m.stderr.String())
	require.Equal(t, "stop", plugintest.Journal(t, m.journal)[len(plugintest.Journal(t, m.journal))-1])
}

func (m *meshInstance) snapshot(t *testing.T) (*environmentv1.Environment, int) {
	t.Helper()
	data, err := os.ReadFile(m.environment)
	require.NoError(t, err)
	env, err := envwire.Unmarshal(data)
	require.NoError(t, err)
	return env, len(data)
}

// TestPluginsFollowTheSimulation runs blitz processes with a plugin each. One joins,
// crashes, comes back, and leaves.
func TestPluginsFollowTheSimulation(t *testing.T) {
	for name, tc := range map[string]struct {
		more       string
		partitions []string
		least      int // bytes
	}{
		"small":                  {more: "environment: {counts: {systems: 12}}"},
		"large, with partitions": {"  partitions: [a, b]\nenvironment: {domain_name: example.com, counts: {systems: 1000, users: 5000}}", []string{"a", "b"}, 4 << 20},
	} {
		t.Run(name, func(t *testing.T) {
			srv := startNATS(t)
			// Variables are the easiest way for them to reach a plugin by accident.
			t.Setenv("BLITZ_COORDINATION_SERVERS", srv.ClientURL())
			t.Setenv("BLITZ_COORDINATION_TOKEN", coordinationToken)
			a := startMeshInstance(t, "a", tc.more)
			a.eventuallyHas(t, "a", 1, "")
			initial, _ := a.snapshot(t)

			b := startMeshInstance(t, "b", tc.more)
			b.eventuallyHas(t, "b", 1, "a")
			a.eventuallyHas(t, "a", 2, "b")

			changed, size := a.snapshot(t)
			require.Greater(t, size, tc.least)
			require.True(t, proto.Equal(initial, changed), "a change of the instances has the whole environment as well")
			shared, _ := b.snapshot(t)
			require.True(t, proto.Equal(initial, shared), "all plugins have the same environment")
			var partitions []string
			for _, p := range shared.GetPartitions() {
				partitions = append(partitions, p.GetInstance())
			}
			require.Equal(t, tc.partitions, partitions)

			require.NoError(t, b.Process.Kill())
			require.Error(t, b.wait(t))
			a.eventuallyHas(t, "a", 3, "")
			again := startMeshInstance(t, "b", tc.more)
			a.eventuallyHas(t, "a", 4, "b")
			again.eventuallyHas(t, "b", 1, "a")
			again.end(t)
			a.eventuallyHas(t, "a", 5, "")
			a.end(t)

			address, err := url.Parse(srv.ClientURL())
			require.NoError(t, err)
			for _, m := range []*meshInstance{a, b, again} {
				seen, err := os.ReadFile(m.seen)
				require.NoError(t, err)
				require.Contains(t, string(seen), "PLUGIN_UNIX_SOCKET_DIR", "the plugin wrote its variables down")
				for _, secret := range []string{coordinationToken, address.Host, ":" + address.Port(), "nats://", "COORDINATION"} {
					require.NotContains(t, string(seen), secret)
				}
				require.NotContains(t, m.logged(t), coordinationToken)
				own := slices.DeleteFunc(strings.Split(m.logged(t), "\n"), func(l string) bool { return !strings.Contains(l, `"plugin":"acme"`) })
				require.NotEmpty(t, own)
				require.NotContains(t, strings.Join(own, "\n"), address.Port())
			}
		})
	}
}

// TestAPluginThatHangsKeepsItsInstanceInTheSimulation pins that heartbeats, records and
// the other plugins do not wait for a plugin.
func TestAPluginThatHangsKeepsItsInstanceInTheSimulation(t *testing.T) {
	srv := startNATS(t)
	t.Setenv("BLITZ_COORDINATION_SERVERS", srv.ClientURL())
	t.Setenv("BLITZ_COORDINATION_TOKEN", coordinationToken)
	healthy := &plugintest.Plugin{Description: effector("healthy")}
	a := startMeshInstanceWith(t, "a", "", plugintest.Plugin{Gate: "never"}, healthy)
	a.eventuallyHas(t, "a", 1, "")
	b := startMeshInstance(t, "b", "")
	a.eventuallyHas(t, "a", 2, "b") // and does not answer

	b.eventuallyHas(t, "b", 1, "a")
	require.Never(t, func() bool { return len(b.peers(t, "b")) != 1 }, 3*time.Second, tick,
		"b drops an instance that is silent for two seconds")
	requireStillGenerating(t, a.out)
	b.end(t)
	require.Eventually(t, func() bool {
		calls := plugintest.Journal(t, healthy.Journal)
		return strings.HasSuffix(calls[len(calls)-1], "instance=a peers=")
	}, patience, tick)
	require.Len(t, a.peers(t, "a"), 2, "the other one still has the first change")
	a.end(t)
}

// TestPluginsLearnOfAChangeWhileRecordsWait has ticks that are far larger than what can
// wait for a plugin, so that Generate always waits for a Consume, of the same plugin or of
// one that waits for this one in turn. Such a Generate must not keep the change out.
func TestPluginsLearnOfAChangeWhileRecordsWait(t *testing.T) {
	const many = 5000
	endless := func(p plugintest.Plugin, url string) plugintest.Plugin {
		p.Records = plugintest.Records{PerTick: many, TypeURL: url}
		p.Description.Producer = &pluginv1.ProducerCapability{TypeUrls: []string{url}}
		return p
	}
	for name, tc := range map[string]struct {
		plugin plugintest.Plugin
		other  *plugintest.Plugin
	}{
		"its own translator": {plugin: endless(*translating("acme", plugintest.Turn{Into: 1}, thingURL, recordwire.LogsURL), thingURL)},
		"its own output":     {plugin: endless(receiving(t, "acme", plugintest.Sink{}, thingURL), thingURL)},
		"an output of each other": {
			plugin: endless(receiving(t, "acme", plugintest.Sink{}, otherURL), thingURL),
			other: func() *plugintest.Plugin {
				p := endless(receiving(t, "other", plugintest.Sink{}, thingURL), otherURL)
				return &p
			}(),
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := startNATS(t)
			t.Setenv("BLITZ_COORDINATION_SERVERS", srv.ClientURL())
			t.Setenv("BLITZ_COORDINATION_TOKEN", coordinationToken)
			a := newMeshInstance(t, "a", "", tc.plugin)
			a.source, a.entry = "generator: {}", "    rate: 1ms"
			records := tc.plugin.Sink.File
			if records != "" {
				a.output = "none"
			}
			if tc.other != nil {
				a.others, a.last = []*plugintest.Plugin{tc.other}, "\n    rate: 1ms"
			}
			a.command = a.pluginRun.command(t)
			if records == "" {
				records = a.out
			}
			a.eventuallyHas(t, "a", 1, "")
			require.Eventually(t, func() bool {
				info, err := os.Stat(records)
				return err == nil && info.Size() > 0
			}, patience, tick)

			b := startMeshInstance(t, "b", "")
			a.eventuallyHas(t, "a", 2, "b")
			if tc.other != nil {
				require.Eventually(t, func() bool {
					calls := plugintest.Journal(t, tc.other.Journal)
					return strings.HasSuffix(calls[len(calls)-1], "instance=a peers=b")
				}, patience, tick)
			}
			requireStillGenerating(t, records)
			b.end(t)
			require.NoError(t, a.Process.Signal(syscall.SIGTERM))
			require.NoError(t, a.wait(t), a.stderr.String())
			require.NotContains(t, a.logged(t), "still has calls in flight")
		})
	}
}

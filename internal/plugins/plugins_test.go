package plugins

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/pluginhost"
	"github.com/observiq/blitz/internal/plugintest"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/protobuf/types/known/structpb"
)

func effector(name string, versions ...uint32) *pluginv1.DescribeResponse {
	if versions == nil {
		versions = []uint32{1}
	}
	return &pluginv1.DescribeResponse{Name: name, InterfaceVersions: versions, Effector: &pluginv1.EffectorCapability{}}
}

// entry installs a plugin that behaves like p and returns its configuration.
func entry(t *testing.T, name string, p plugintest.Plugin) config.Plugin {
	t.Helper()
	if p.Description == nil {
		p.Description = effector(name)
	}
	return config.Plugin{Name: name, Path: plugintest.Install(t, tempDir(t), name), Args: plugintest.Args(t, p)}
}

func environment() *pluginv1.EnvironmentContext {
	return &pluginv1.EnvironmentContext{Revision: 1, Environment: &environmentv1.Environment{
		SchemaVersion: 1, Systems: []*environmentv1.System{{}, {}},
	}}
}

func launch(t *testing.T, opts Options, entries ...config.Plugin) *Set {
	t.Helper()
	set, err := Launch(t.Context(), entries, opts)
	require.NoError(t, err)
	t.Cleanup(func() { _ = set.Stop(context.Background()) })
	require.Len(t, set.Plugins(), len(entries))
	return set
}

func TestLifecycle(t *testing.T) {
	journal := filepath.Join(t.TempDir(), "journal")
	settings, err := structpb.NewStruct(map[string]any{"SiteName": "North", "n": 2})
	require.NoError(t, err)
	acme := entry(t, "acme", plugintest.Plugin{Journal: journal})
	seed := int64(7)
	acme.Seed, acme.Settings = &seed, config.NewPluginSettings(settings)
	other := entry(t, "other", plugintest.Plugin{})

	set := launch(t, Options{}, acme, other)
	require.Equal(t, []string{"describe"}, plugintest.Journal(t, journal), "nothing runs before the environment exists")
	require.Equal(t, "acme", set.Plugins()[0].Name())
	require.Equal(t, "other", set.Plugins()[1].Name())
	require.Equal(t, uint32(1), set.Plugins()[0].InterfaceVersion)
	require.Equal(t, int64(7), set.Plugins()[0].Seed)
	require.Equal(t, acme.Name, set.Plugins()[0].Config.Name)

	require.NoError(t, set.Run(t.Context(), environment(), nil))
	for _, p := range set.Plugins() {
		require.Equal(t, pluginhost.StateRunning, p.Status().State)
	}
	require.NoError(t, set.Stop(t.Context()))
	require.Equal(t, []string{
		"describe",
		`initialize seed=7 revision=1 systems=2 config={"SiteName":"North","n":2}`,
		"start",
		"stop",
	}, plugintest.Journal(t, journal))
	for _, p := range set.Plugins() {
		require.Equal(t, pluginhost.StateStopped, p.Status().State)
	}
}

// TestLaunchFindsPluginsInEveryPlace goes through the working directory and the
// variable, as a user would. The third directory is covered in TestFind*, because
// a test cannot write to /usr/share.
func TestLaunchFindsPluginsInEveryPlace(t *testing.T) {
	configured, working := tempDir(t), tempDir(t)
	t.Setenv(DirVariable, configured)
	t.Chdir(working)
	entryIn := func(dir, name string) config.Plugin {
		plugintest.Install(t, dir, name)
		return config.Plugin{Name: name, Args: plugintest.Args(t, plugintest.Plugin{Description: effector(name)})}
	}
	launch(t, Options{},
		entryIn(configured, "in-variable"), entryIn(filepath.Join(working, "plugins"), "in-working-directory"),
		entry(t, "by-path", plugintest.Plugin{}))
}

// TestUnlistedPluginDoesNotRun installs a program that leaves a mark when it runs.
func TestUnlistedPluginDoesNotRun(t *testing.T) {
	dir := tempDir(t)
	t.Setenv(DirVariable, dir)
	stray := plugintest.Install(t, dir, "stray")
	plugintest.Install(t, dir, "acme")
	acme := config.Plugin{Name: "acme", Args: plugintest.Args(t, plugintest.Plugin{Description: effector("acme")})}

	set := launch(t, Options{}, acme)
	require.NoError(t, set.Run(t.Context(), environment(), nil))
	require.NoFileExists(t, stray+plugintest.StrayMark)

	// The mark works: listed without the arguments, the same program leaves it.
	_, err := Launch(t.Context(), []config.Plugin{{Name: "stray"}}, Options{})
	require.ErrorContains(t, err, `plugins[0] "stray"`)
	require.FileExists(t, stray+plugintest.StrayMark)
}

func TestLaunchWithoutPlugins(t *testing.T) {
	set, err := Launch(t.Context(), nil, Options{})
	require.NoError(t, err)
	require.Empty(t, set.Plugins())
	require.NoError(t, set.Run(t.Context(), environment(), nil))
	require.NoError(t, set.Stop(t.Context()))
}

// TestLaunchStartsNothingWhenAProgramIsMissing pins that all programs are looked
// up before the first one runs.
func TestLaunchStartsNothingWhenAProgramIsMissing(t *testing.T) {
	journal := filepath.Join(t.TempDir(), "journal")
	missing := filepath.Join(tempDir(t), "missing")
	_, err := Launch(t.Context(), []config.Plugin{
		{Name: "one", Path: missing}, entry(t, "acme", plugintest.Plugin{Journal: journal}), {Name: "two", Path: missing},
	}, Options{})
	require.ErrorContains(t, err, `plugins[0] "one": `)
	require.ErrorContains(t, err, `plugins[2] "two": `)
	require.Empty(t, plugintest.Journal(t, journal))
}

func TestLaunchReportsEveryFailureAndStopsTheRest(t *testing.T) {
	journal := filepath.Join(t.TempDir(), "journal")
	core, logs := observer.New(zap.InfoLevel)
	_, err := Launch(t.Context(), []config.Plugin{
		entry(t, "first", plugintest.Plugin{Refuse: map[string]string{"describe": "no licence"}}),
		entry(t, "acme", plugintest.Plugin{Journal: journal}),
		entry(t, "last", plugintest.Plugin{Description: effector("last", 7)}),
	}, Options{Logger: zap.New(core)})
	require.ErrorContains(t, err, `plugins[0] "first"`)
	require.ErrorContains(t, err, "no licence")
	require.ErrorContains(t, err, `plugins[2] "last"`)
	require.ErrorContains(t, err, "interface version 7")
	require.NotContains(t, err.Error(), "acme")
	require.Less(t, strings.Index(err.Error(), "first"), strings.Index(err.Error(), "last"))
	require.Equal(t, 1, logs.FilterMessage("plugin stopped").FilterField(zap.String("plugin", "acme")).Len())
}

// TestLaunchReportsAllConflictsTheSameWayEveryTime launches real plugins, which
// answer in any order.
func TestLaunchReportsAllConflictsTheSameWayEveryTime(t *testing.T) {
	const host = "naming.hostname"
	entries := []config.Plugin{
		entry(t, "tie-a", plugintest.Plugin{Description: provider("tie-a", claim(host, override, 4))}),
		entry(t, "old", plugintest.Plugin{Description: effector("old", 7, 8)}),
		entry(t, "tie-b", plugintest.Plugin{Description: provider("tie-b", claim(host, override, 4))}),
		entry(t, "copy", plugintest.Plugin{Description: provider("tie-a", claim("seed.dogs", override, 0))}),
		entry(t, "none", plugintest.Plugin{Description: effector("none")}),
	}
	four := int32(4)
	entries[0].Priority, entries[2].Priority = &four, &four
	entries[4].Datagen = []string{"seed.users"}
	want := strings.Join([]string{
		`plugins[1] "old": plugin "old" (` + entries[1].Path + `): the plugin supports interface versions 7, 8 and this Blitz supports interface version 1: use a newer Blitz`,
		`plugins[3] "copy": the program calls itself "tie-a". Use that as the name, and path if its file is called otherwise`,
		`plugins[3] "copy": Blitz has no surface "seed.dogs"`,
		`plugins[4] "none": datagen: lists "seed.users", but the plugin does not offer to override it. It offers none`,
		`surface "naming.hostname": plugins "tie-a" and "tie-b" both override it with priority 4. List the surface under datagen: of one of them, or give them different priorities`,
	}, "\n")
	for range 5 {
		core, logs := observer.New(zap.InfoLevel)
		set, err := Launch(t.Context(), entries, Options{Logger: zap.New(core)})
		require.EqualError(t, err, want)
		require.Nil(t, set)
		for _, name := range []string{"tie-a", "tie-b", "none"} {
			require.NotZero(t, logs.FilterMessage("plugin stopped").FilterField(zap.String("plugin", name)).Len(), name)
		}
		require.Zero(t, logs.FilterMessage("plugin loaded").Len())
	}
}

func TestLaunchResolvesSurfaces(t *testing.T) {
	a := entry(t, "a", plugintest.Plugin{Description: provider("a", claim("naming.hostname", override, 1), claim("value.department", add, 0))})
	b := entry(t, "b", plugintest.Plugin{Description: provider("b", claim("naming.hostname", override, 1))})
	b.Datagen = []string{"naming.hostname"}
	set := launch(t, Options{}, a, b)
	plugins := set.Plugins()
	require.Equal(t, []string{"naming.hostname override=b assigned not=a", "value.department add=a"}, summary(set.Surfaces()))
	require.Same(t, plugins[1], set.Surfaces()[0].Override)
	require.Same(t, plugins[0], set.Surfaces()[1].Add[0])

	_, err := Launch(t.Context(), []config.Plugin{b}, Options{Settled: map[string]string{"naming.hostname": "x.y"}})
	require.ErrorContains(t, err, `plugin "b" overrides it, but x.y is set as well`)
}

// TestSettingsStayOutOfTheLog runs a plugin through every step, a failing one
// included, at the most talkative level.
func TestSettingsStayOutOfTheLog(t *testing.T) {
	const secret = "hunter2"
	settings, err := structpb.NewStruct(map[string]any{"token": secret})
	require.NoError(t, err)
	core, logs := observer.New(zapcore.DebugLevel)
	for _, refuse := range []string{"", "initialize", "start", "stop"} {
		acme := entry(t, "acme", plugintest.Plugin{Refuse: map[string]string{refuse: "refused"}})
		acme.Settings = config.NewPluginSettings(settings)
		set := launch(t, Options{Logger: zap.New(core)}, acme)
		problems := errors.Join(set.Run(t.Context(), environment(), nil), set.Stop(t.Context()))
		require.Equal(t, refuse != "", problems != nil)
		if problems != nil {
			require.NotContains(t, problems.Error(), secret)
		}
	}
	require.NotEmpty(t, logs.All())
	encoder := zapcore.NewJSONEncoder(zap.NewDevelopmentEncoderConfig())
	for _, e := range logs.All() {
		line, err := encoder.EncodeEntry(e.Entry, e.Context)
		require.NoError(t, err)
		require.NotContains(t, line.String(), secret)
	}
}

func TestLaunchLogsWhatItRuns(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	acme := entry(t, "acme", plugintest.Plugin{})
	launch(t, Options{Logger: zap.New(core), SharedSeed: 42}, acme)
	started := logs.FilterMessage("plugin loaded").All()
	require.Len(t, started, 1)
	require.Equal(t, map[string]any{
		"plugin": "acme", "path": acme.Path, "version": "", "interface_version": uint32(1),
		"seed": pluginSeed(acme, 42),
	}, started[0].ContextMap())
	_, err := os.Stat(acme.Path)
	require.NoError(t, err)
}

package plugins

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

	require.NoError(t, set.Run(t.Context(), environment()))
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
	require.NoError(t, set.Run(t.Context(), environment()))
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
	require.NoError(t, set.Run(t.Context(), environment()))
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
	require.Equal(t, []Surface{
		{Name: "naming.hostname", Override: plugins[1], Assigned: true},
		{Name: "value.department", Add: []*Plugin{plugins[0]}},
	}, set.Surfaces())
}

func TestLaunchEndsWithItsContext(t *testing.T) {
	journal := filepath.Join(t.TempDir(), "journal")
	ctx, cancel := context.WithCancel(t.Context())
	failed := make(chan error, 1)
	acme := entry(t, "acme", plugintest.Plugin{Journal: journal, Hang: "describe"})
	go func() {
		_, err := Launch(ctx, []config.Plugin{acme}, Options{})
		failed <- err
	}()
	require.Eventually(t, func() bool { return len(plugintest.Journal(t, journal)) == 1 }, 30*time.Second, 5*time.Millisecond)
	cancel()
	require.ErrorIs(t, <-failed, context.Canceled)
}

func TestRunReportsEveryFailure(t *testing.T) {
	journal := filepath.Join(t.TempDir(), "journal")
	set := launch(t, Options{},
		entry(t, "first", plugintest.Plugin{Refuse: map[string]string{"initialize": "site is missing"}}),
		entry(t, "acme", plugintest.Plugin{Journal: journal}),
		entry(t, "last", plugintest.Plugin{Refuse: map[string]string{"start": "port is taken"}}))
	err := set.Run(t.Context(), environment())
	require.ErrorContains(t, err, `plugins[0] "first"`)
	require.ErrorContains(t, err, "site is missing")
	require.ErrorContains(t, err, `plugins[2] "last"`)
	require.ErrorContains(t, err, "port is taken")
	require.NoError(t, set.Stop(t.Context()))
	require.Contains(t, plugintest.Journal(t, journal), "stop")
}

func TestStopReportsWhatWentWrong(t *testing.T) {
	set := launch(t, Options{}, entry(t, "acme", plugintest.Plugin{Refuse: map[string]string{"stop": "still busy"}}))
	require.NoError(t, set.Run(t.Context(), environment()))
	require.ErrorContains(t, set.Stop(t.Context()), "still busy")
}

// TestVersionIsCheckedAfterARestart replaces the program by one for another
// version while it runs.
func TestVersionIsCheckedAfterARestart(t *testing.T) {
	set := launch(t, Options{}, entry(t, "acme", plugintest.Plugin{
		Journal: filepath.Join(t.TempDir(), "journal"), Restarted: effector("acme", 9),
	}))
	require.NoError(t, set.Run(t.Context(), environment()))
	acme := set.Plugins()[0]
	process, err := os.FindProcess(acme.Status().PID)
	require.NoError(t, err)
	require.NoError(t, process.Kill())
	require.Eventually(t, func() bool {
		err := acme.Status().Err
		return err != nil && strings.Contains(err.Error(), "the plugin supports interface version 9")
	}, 30*time.Second, 5*time.Millisecond)
}

func TestNegotiate(t *testing.T) {
	for _, tc := range []struct {
		ours, theirs []uint32
		want         uint32
	}{
		{[]uint32{1}, []uint32{1}, 1},
		{[]uint32{1}, []uint32{3, 1, 2}, 1},
		{[]uint32{1, 2, 3}, []uint32{1, 2}, 2},
		{[]uint32{1, 2, 3}, []uint32{4, 3, 3, 1}, 3},
		{[]uint32{3, 1, 2}, []uint32{1, 2, 9}, 2},
	} {
		got, err := negotiate(tc.ours, tc.theirs)
		require.NoError(t, err)
		require.Equal(t, tc.want, got, "%v and %v", tc.ours, tc.theirs)
	}
	for _, tc := range []struct {
		ours, theirs []uint32
		want         string
	}{
		{[]uint32{1}, nil, "the plugin does not say which interface versions it supports"},
		{[]uint32{1}, []uint32{3, 2, 3}, "the plugin supports interface versions 2, 3 and this Blitz supports interface version 1: use a newer Blitz"},
		{[]uint32{2, 3}, []uint32{1}, "the plugin supports interface version 1 and this Blitz supports interface versions 2, 3: use a newer plugin"},
		{[]uint32{1, 3}, []uint32{2}, "the plugin supports interface version 2 and this Blitz supports interface versions 1, 3: use a newer plugin"},
		{[]uint32{1}, []uint32{0}, "the plugin supports interface version 0 and this Blitz supports interface version 1: use a newer plugin"},
	} {
		_, err := negotiate(tc.ours, tc.theirs)
		require.EqualError(t, err, tc.want)
	}
}

func TestSeeds(t *testing.T) {
	require.Equal(t, int64(0), pluginSeed(config.Plugin{Name: "acme", Seed: new(int64)}, 42), "0 is a seed")
	negative := int64(-1)
	derived := pluginSeed(config.Plugin{Name: "acme"}, 42)
	require.Equal(t, derived, pluginSeed(config.Plugin{Name: "acme", Seed: &negative}, 42))
	require.Equal(t, derived, pluginSeed(config.Plugin{Name: "acme", Path: "/x", Args: []string{"y"}}, 42))

	seen := map[int64]string{}
	for _, name := range []string{"acme", "acme-2", "other"} {
		for _, shared := range []int64{0, 1, 42, 1 << 62} {
			seed := pluginSeed(config.Plugin{Name: name}, shared)
			require.GreaterOrEqual(t, seed, int64(0), "a logged seed can be configured again")
			require.Empty(t, seen[seed])
			require.NotEqual(t, shared, seed)
			seen[seed] = name
		}
	}
	// A new value here would change the output of existing configurations.
	require.Equal(t, int64(2640905412096415196), derived)
}

func TestCapabilitiesThatDoNothingYetAreReported(t *testing.T) {
	const url = "type.googleapis.com/acme.v1.Thing"
	description := effector("acme")
	description.Producer = &pluginv1.ProducerCapability{TypeUrls: []string{url}}
	description.Output = &pluginv1.OutputCapability{TypeUrls: []string{url}}
	description.Translator = &pluginv1.TranslatorCapability{Translations: []*pluginv1.Translation{{FromTypeUrl: url, ToTypeUrl: url + "2"}}}
	description.DatagenProvider = &pluginv1.DatagenProviderCapability{Claims: []*pluginv1.SurfaceClaim{
		{Surface: "seed.users", Mode: pluginv1.ContributionMode_CONTRIBUTION_MODE_OVERRIDE},
	}}
	core, logs := observer.New(zap.WarnLevel)
	launch(t, Options{Logger: zap.New(core)},
		entry(t, "acme", plugintest.Plugin{Description: description}), entry(t, "effector", plugintest.Plugin{}))
	var got []string
	for _, e := range logs.All() {
		require.Contains(t, e.Message, "does nothing")
		require.Equal(t, "acme", e.ContextMap()["plugin"])
		got = append(got, e.ContextMap()["capability"].(string))
	}
	require.Equal(t, []string{"Producer", "Output", "Translator", "DatagenProvider"}, got)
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
		problems := errors.Join(set.Run(t.Context(), environment()), set.Stop(t.Context()))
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

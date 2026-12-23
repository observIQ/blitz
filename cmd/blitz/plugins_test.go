package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/dispatch"
	"github.com/observiq/blitz/internal/envshare"
	"github.com/observiq/blitz/internal/envwire"
	"github.com/observiq/blitz/internal/pluginhost"
	"github.com/observiq/blitz/internal/plugins"
	"github.com/observiq/blitz/internal/plugintest"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/anypb"
)

const (
	patience = 30 * time.Second // how long a test waits for something that must happen
	tick     = 5 * time.Millisecond
)

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) != "" {
		pluginRestarts = pluginhost.RestartPolicy{MaxRestarts: 1, InitialDelay: time.Millisecond, MaxDelay: time.Millisecond}
		main()
		return
	}
	plugintest.Main(m)
}

func effector(name string) *pluginv1.DescribeResponse {
	return &pluginv1.DescribeResponse{Name: name, InterfaceVersions: []uint32{1}, Effector: &pluginv1.EffectorCapability{}}
}

// pluginRun is a run of the blitz command with the plugin "acme" and maybe others.
type pluginRun struct {
	plugin  plugintest.Plugin
	entry   string               // more lines for the plugin's entry
	more    string               // more YAML
	source  string               // the YAML of the generators, one with a count of 5 without it
	output  string               // the YAML of the output, a file without it, the outputs: list, or none
	others  []*plugintest.Plugin // each with the name in its Description
	last    string               // more lines for the entry of the last one
	journal string
	log     string
	out     string // the file of the default output
	config  string
	metrics string // the URL of Blitz's own metrics
}

// start runs the blitz command and returns its error.
func (r *pluginRun) start(t *testing.T) error {
	t.Helper()
	r.prepare(t)
	return run(nil, nil)
}

// prepare installs the plugin and writes the config file.
func (r *pluginRun) prepare(t *testing.T) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	r.journal, r.log = filepath.Join(dir, "journal"), filepath.Join(dir, "blitz.log")
	r.plugin.Journal = r.journal
	if r.plugin.Description == nil {
		r.plugin.Description = effector("acme")
	}
	t.Setenv(plugins.DirVariable, filepath.Join(dir, "plugins"))
	plugintest.Install(t, filepath.Join(dir, "plugins"), "acme")
	args := plugintest.Args(t, r.plugin)

	port := freePort(t)
	if r.output == "" {
		r.out = filepath.Join(dir, "out.log")
		r.output = fmt.Sprintf("{type: file, file: {path: '%s'}}", r.out)
	}
	if r.source == "" {
		r.source = "generator: {type: json, count: 5, json: {workers: 1, rate: 1ms}}"
	}
	output := r.output
	if output == "none" {
		output = ""
	} else if !strings.HasPrefix(output, "outputs:") {
		output = "output: " + output
	}
	for _, p := range r.others {
		name := p.Description.GetName()
		p.Journal = filepath.Join(dir, name+"-journal")
		plugintest.Install(t, filepath.Join(dir, "plugins"), name)
		a := plugintest.Args(t, *p)
		r.entry += fmt.Sprintf("\n  - name: %s\n    args: ['%s', '%s']", name, a[0], strings.ReplaceAll(a[1], "'", "''"))
	}
	r.entry += r.last
	r.metrics = fmt.Sprintf("http://127.0.0.1:%d/metrics", port)
	path := filepath.Join(dir, "blitz.yaml")
	require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, `
plugins:
  - name: acme
    args: ['%s', '%s']
%s
%s
%s
metrics: {port: %d}
logging: {type: file, level: debug, file: {path: '%s'}}
%s
`, args[0], strings.ReplaceAll(args[1], "'", "''"), r.entry, r.source, output, port, r.log, r.more), 0o600))
	origFile := configFile
	t.Cleanup(func() { configFile = origFile })
	configFile, r.config = path, path
}

// begin runs the blitz command in the background until acme has got the call.
func (r *pluginRun) begin(t *testing.T, call string) <-chan error {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a Windows process cannot send itself the signal that ends the run")
	}
	r.prepare(t)
	finished := make(chan error, 1)
	go func() { finished <- run(nil, nil) }()
	r.eventuallyGets(t, call)
	return finished
}

// eventuallyGets waits until the last call that acme got is the given one.
func (r *pluginRun) eventuallyGets(t *testing.T, call string) {
	t.Helper()
	require.Eventually(t, func() bool {
		calls := plugintest.Journal(t, r.journal)
		return len(calls) > 0 && strings.HasPrefix(calls[len(calls)-1], call)
	}, patience, tick)
}

// interrupt sends a signal to the blitz command, which runs in this process.
func interrupt(t *testing.T, signal os.Signal) {
	t.Helper()
	self, err := os.FindProcess(os.Getpid())
	require.NoError(t, err)
	require.NoError(t, self.Signal(signal))
}

func (r *pluginRun) logged(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(r.log)
	require.NoError(t, err)
	return string(data)
}

func TestRunLoadsPlugins(t *testing.T) {
	r := pluginRun{
		entry: "    config: {ApiKey: hunter2, Limits: {MaxItems: 3}}",
		more:  "environment: {seed_config: {shared: 42}, counts: {systems: 12}}",
	}
	require.NoError(t, r.start(t))
	require.Equal(t, []string{
		"describe",
		`initialize seed=2640905412096415196 revision=1 systems=12 config={"ApiKey":"hunter2","Limits":{"MaxItems":3}}`,
		"start",
		"stop",
	}, plugintest.Journal(t, r.journal))
	log := r.logged(t)
	require.Contains(t, log, "plugin loaded")
	require.NotContains(t, log, "hunter2")
	require.Contains(t, log, "File output stopped successfully")
	require.Less(t, strings.Index(log, "File output stopped successfully"), strings.Index(log, "plugin stopped"),
		"plugins outlive the generators and the outputs")
	require.Less(t, strings.Index(log, "plugin stopped"), strings.Index(log, "blitz shutdown complete"))
}

// TestRunGivesAPluginARandomSeed pins that a random seed reaches the plugin as an
// actual one, and is the same the environment is built with, so that the logged
// value repeats the run.
func TestRunGivesAPluginARandomSeed(t *testing.T) {
	seeds := map[string]bool{}
	for range 2 {
		r := pluginRun{}
		require.NoError(t, r.start(t))
		calls := plugintest.Journal(t, r.journal)
		require.Len(t, calls, 4)
		seed, _, _ := strings.Cut(strings.TrimPrefix(calls[1], "initialize seed="), " ")
		seeds[seed] = true
		require.Contains(t, r.logged(t), seed)
	}
	require.Len(t, seeds, 2)
}

// TestRunGivesAPluginTheWholeEnvironment has one that is over gRPC's own limit of
// 4 MiB, with everything that a configuration can add. The generators are bound to
// their machines by then.
func TestRunGivesAPluginTheWholeEnvironment(t *testing.T) {
	received := filepath.Join(t.TempDir(), "environment")
	r := pluginRun{
		plugin: plugintest.Plugin{Environment: received},
		more:   "environment: {domain_name: example.com, seed_config: {shared: 42}, counts: {systems: 1000, users: 5000}, change_events: {enabled: true}}",
	}
	require.NoError(t, r.start(t))
	data, err := os.ReadFile(received)
	require.NoError(t, err)
	require.Greater(t, len(data), 4<<20)
	env, err := envwire.Unmarshal(data)
	require.NoError(t, err)

	cfg, err := loadConfig(viper.New(), configFile)
	require.NoError(t, err)
	built, err := dispatch.BuildEnvironment(zap.NewNop(), cfg.Environment, cfg.EffectiveGenerators())
	require.NoError(t, err)
	want, err := envwire.ToProto(built)
	require.NoError(t, err)
	require.NotEmpty(t, want.GetChangeEvents())
	// The times differ, since each build has its own now.
	want.ProtoReflect().Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		require.True(t, env.ProtoReflect().Has(field), "%s is missing", field.Name())
		if field.IsList() {
			require.Equal(t, value.List().Len(), env.ProtoReflect().Get(field).List().Len(), "%s", field.Name())
		}
		return true
	})
	bound := built.SystemFor("json", 0, cfg.Generator.HostRequirement())
	for _, s := range env.GetSystems() {
		if s.GetHostname() == bound.Hostname {
			require.Equal(t, bound.BuiltForApps, s.GetBuiltForApps())
			return
		}
	}
	t.Fatalf("the host of the generator, %s, is missing", bound.Hostname)
}

func TestRunStopsWhenAPluginFails(t *testing.T) {
	t.Run("at describe", func(t *testing.T) {
		r := pluginRun{plugin: plugintest.Plugin{Refuse: map[string]string{"describe": "no licence"}}}
		require.ErrorContains(t, r.start(t), "no licence")
		require.Equal(t, []string{"describe"}, plugintest.Journal(t, r.journal))
	})
	t.Run("at initialize", func(t *testing.T) {
		r := pluginRun{plugin: plugintest.Plugin{Refuse: map[string]string{"initialize": "site is missing"}}}
		err := r.start(t)
		require.ErrorContains(t, err, "site is missing")
		require.ErrorContains(t, err, `plugins[0] "acme"`)
		require.Len(t, plugintest.Journal(t, r.journal), 2, "neither started nor stopped")
		require.Contains(t, r.logged(t), "plugin failed for good")
	})
	t.Run("version", func(t *testing.T) {
		d := effector("acme")
		d.InterfaceVersions = []uint32{9}
		r := pluginRun{plugin: plugintest.Plugin{Description: d}}
		require.ErrorContains(t, r.start(t), "the plugin supports interface version 9 and this Blitz supports interface version 1")
	})
}

// TestRunChecksAssignments covers the priority: and datagen: keys on their way from
// the file to the check.
func TestRunChecksAssignments(t *testing.T) {
	bad := namer("    datagen: [seed.users]")
	require.EqualError(t, bad.start(t), `start plugins: plugins[0] "acme": datagen: lists "seed.users", `+
		`but the plugin does not offer to override it. It offers "naming.hostname"
plugins[0] "acme": it replaces "naming.hostname", which its entry does not allow. This allows it:
  - name: acme
    datagen: [naming.hostname]`)
	require.Equal(t, []string{"describe"}, plugintest.Journal(t, bad.journal))

	silent := namer("")
	require.EqualError(t, silent.start(t), `start plugins: plugins[0] "acme": it replaces "naming.hostname", which its entry does not allow. This allows it:
  - name: acme
    datagen: [naming.hostname]`)
	require.Equal(t, []string{"describe"}, plugintest.Journal(t, silent.journal))

	assigned := namer("    datagen: [naming.hostname]")
	require.NoError(t, assigned.start(t))
	require.Contains(t, assigned.logged(t), `"because":"datagen lists the surface"`)
	preferred := namer("    priority: 3")
	require.NoError(t, preferred.start(t))
	require.Contains(t, preferred.logged(t), `"because":"priority is 3"`)

	twice := pluginRun{
		plugin: plugintest.Plugin{Description: datagenProvider("seed.users")}, entry: "    datagen: [seed.users]",
		more: "environment: {seed_config: {users: 7}}",
	}
	require.ErrorContains(t, twice.start(t), `surface "seed.users": plugin "acme" overrides it, but environment.seed_config.users is set as well`)
}

func datagenProvider(surfaces ...string) *pluginv1.DescribeResponse {
	d := &pluginv1.DescribeResponse{Name: "acme", InterfaceVersions: []uint32{1}, DatagenProvider: &pluginv1.DatagenProviderCapability{}}
	for _, s := range surfaces {
		d.DatagenProvider.Claims = append(d.DatagenProvider.Claims, &pluginv1.SurfaceClaim{Surface: s, Mode: pluginv1.ContributionMode_CONTRIBUTION_MODE_OVERRIDE})
	}
	return d
}

// namer is a run with a plugin that names every host.
func namer(entry string) *pluginRun {
	return &pluginRun{plugin: plugintest.Plugin{
		Description: datagenProvider("naming.hostname"), Contributions: plugintest.Contributions{NamePrefix: "ward"},
	}, entry: entry}
}

// TestRunUsesContributions follows contributed names and identities to the records of
// a generator and to every plugin.
func TestRunUsesContributions(t *testing.T) {
	const pump = "identity.acme.v1.Pump"
	received := filepath.Join(t.TempDir(), "environment")
	r := namer("    datagen: [naming.hostname]")
	r.plugin.Environment = received
	r.plugin.Description.DatagenProvider.Claims = append(r.plugin.Description.DatagenProvider.Claims,
		&pluginv1.SurfaceClaim{Surface: pump, Mode: pluginv1.ContributionMode_CONTRIBUTION_MODE_ADD})
	r.plugin.Contributions.Answers = map[string]*pluginv1.ContributeResponse{
		pump: {Identities: []*anypb.Any{{TypeUrl: "type.googleapis.com/acme.v1.Pump", Value: []byte{8, 1}}}},
	}
	r.others = []*plugintest.Plugin{{Description: effector("other")}}
	r.source = "generator: {type: hostmetrics, count: 5, hostmetrics: {workers: 1, rate: 1ms}}"
	r.output = "{type: stdout}"
	require.NoError(t, r.start(t))

	data, err := os.ReadFile(received)
	require.NoError(t, err)
	env, err := envwire.Unmarshal(data)
	require.NoError(t, err)
	require.NotEmpty(t, env.GetSystems())
	for _, s := range env.GetSystems() {
		require.Regexp(t, `^ward-\d\d-\d+$`, s.GetHostname())
	}
	for _, journal := range []string{r.journal, filepath.Join(filepath.Dir(r.journal), "other-journal")} {
		require.Contains(t, strings.Join(plugintest.Journal(t, journal), "\n"), " extra=1", journal)
	}
}

// TestRunNamesTheGeneratorThatLacksAHost has a plugin that takes away the only domain
// controllers.
func TestRunNamesTheGeneratorThatLacksAHost(t *testing.T) {
	const systems = "environment.systems"
	r := pluginRun{
		plugin: plugintest.Plugin{Description: datagenProvider(systems), Contributions: plugintest.Contributions{Answers: map[string]*pluginv1.ContributeResponse{
			systems: {Environment: &environmentv1.Environment{SchemaVersion: 1, Systems: []*environmentv1.System{{
				Hostname: "pump-gw", Role: "server", Tier: "production", Arch: "amd64", HostId: "1", OsInfo: &environmentv1.OsInfo{Type: "linux", Name: "Ubuntu", Version: "22.04"},
			}}}},
		}}},
		entry:  "    datagen: [environment.systems]",
		source: "generator: {type: wel, count: 5, wel: {role: dc}}",
	}
	require.ErrorContains(t, r.start(t), `surface "environment.systems": plugin "acme": the wel generator needs a windows dc`)
}

// TestRunGivesUpOnAPluginThatNoSeedSuits has one whose machine every environment refuses.
func TestRunGivesUpOnAPluginThatNoSeedSuits(t *testing.T) {
	const systems = "environment.systems"
	r := pluginRun{
		plugin: plugintest.Plugin{Description: datagenProvider(systems), Contributions: plugintest.Contributions{Answers: map[string]*pluginv1.ContributeResponse{
			systems: {Environment: &environmentv1.Environment{SchemaVersion: 1, Systems: []*environmentv1.System{{
				Hostname: "ntp-01", Role: "server", Tier: "production", Arch: "amd64", HostId: "1", OsInfo: &environmentv1.OsInfo{Type: "linux", Name: "Ubuntu", Version: "22.04"},
			}}}},
		}}},
		entry: "    datagen: [environment.systems]",
	}
	err := r.start(t)
	require.ErrorContains(t, err, `no valid environment with 25 random seeds, so the requested environment is likely impossible. The last reason: surface "environment.systems": plugin "acme": `)
	require.ErrorContains(t, err, "the name of a time server")

	r = pluginRun{plugin: r.plugin, entry: r.entry, more: "environment: {seed_config: {shared: 3}}"}
	require.ErrorContains(t, r.start(t), `impossible environment with this seed (3): surface "environment.systems": plugin "acme": `)
}

// TestSignalWhileAPluginContributes pins that a request to stop is no error there
// either.
func TestSignalWhileAPluginContributes(t *testing.T) {
	r := namer("    datagen: [naming.hostname]")
	r.plugin.Hang = "contribute"
	finished := r.begin(t, "contribute")
	interrupt(t, syscall.SIGTERM)
	require.NoError(t, <-finished)
	require.Contains(t, r.logged(t), "stopped before it had a simulated environment")
}

// TestContributionsNeedTheProvider pins that an instance that takes the environment of
// another one says that its plugins do not contribute.
func TestContributionsNeedTheProvider(t *testing.T) {
	srv := startNATS(t)
	provider := &config.Config{Coordination: config.Coordination{
		Servers: []string{srv.ClientURL()}, Simulation: "sim", Instance: "a", EnvironmentProvider: "a", Token: coordinationToken,
		HeartbeatInterval: time.Second, MemberTimeout: time.Minute, StartTimeout: coordinationWait,
	}}
	nodeConfig, err := provider.Coordination.NodeConfig()
	require.NoError(t, err)
	node, err := coordination.New(nodeConfig, coordination.Options{})
	require.NoError(t, err)
	require.NoError(t, node.Start(t.Context()))
	t.Cleanup(func() { require.NoError(t, node.Stop(context.Background())) })
	_, err = dispatch.SharedEnvironment(t.Context(), zap.NewNop(), envshare.NewLoad(node), provider, time.Now(), nil)
	require.NoError(t, err)

	r := namer("    priority: 1")
	r.plugin.Description = datagenProvider("naming.hostname", "seed.users")
	// What this instance sets is not used, so it is no contradiction to the plugin.
	r.more = fmt.Sprintf("environment: {seed_config: {users: 7}}\ncoordination: {servers: ['%s'], simulation: sim, instance: b, environmentProvider: a, startTimeout: 30s, memberTimeout: 1m, token: %s}",
		srv.ClientURL(), coordinationToken)
	require.NoError(t, r.start(t))
	require.Contains(t, r.logged(t), "does not have what this instance's plugins contribute to it")
	require.NotContains(t, r.logged(t), "a plugin has replaced")
	require.NotContains(t, strings.Join(plugintest.Journal(t, r.journal), "\n"), "contribute")

	// The provider's own plugins do, in a simulation that has no environment yet.
	own := namer("    datagen: [naming.hostname]")
	own.more = strings.NewReplacer("simulation: sim", "simulation: other", "instance: b", "instance: a", "environment: {seed_config: {users: 7}}", "").Replace(r.more)
	require.NoError(t, own.start(t))
	require.Contains(t, own.logged(t), "a plugin has replaced")
	require.NotContains(t, own.logged(t), "does not have what this instance's plugins contribute")
}

// TestRunStopsPluginsWhenAnotherStepFails pins that a plugin does not outlive a
// start that fails for another reason: here an output for another signal.
func TestRunStopsPluginsWhenAnotherStepFails(t *testing.T) {
	r := pluginRun{output: "{type: prometheus-scrape, prometheus-scrape: {listenAddress: '127.0.0.1:0'}}"}
	require.ErrorContains(t, r.start(t), "signal compatibility")
	require.Equal(t, []string{"describe"}, plugintest.Journal(t, r.journal), "a plugin starts last")
	require.Contains(t, r.logged(t), "plugin stopped")
}

// TestRunReportsAFailedPluginStop pins that such a failure is reported and does
// not turn a finished run into a failed one.
func TestRunReportsAFailedPluginStop(t *testing.T) {
	r := pluginRun{plugin: plugintest.Plugin{Refuse: map[string]string{"stop": "still busy"}}}
	require.NoError(t, r.start(t))
	require.Contains(t, r.logged(t), "still busy")
}

// TestSignalDuringPluginStart pins that a request to stop is not an error while a
// plugin starts, which can take long.
func TestSignalDuringPluginStart(t *testing.T) {
	for _, step := range []string{"describe", "initialize", "start"} {
		t.Run(step, func(t *testing.T) {
			r := pluginRun{plugin: plugintest.Plugin{Hang: step}}
			finished := r.begin(t, step)
			interrupt(t, syscall.SIGTERM)
			require.NoError(t, <-finished)
			require.Contains(t, r.logged(t), "stopped while plugins were starting")
			require.Equal(t, step == "start", slices.Contains(plugintest.Journal(t, r.journal), "stop"),
				"a start that has begun is undone, and nothing else is")
		})
	}
}

// TestLosingTheNameDuringPluginStart pins that this is an error, although it ends the
// run in the same way as a request to stop.
func TestLosingTheNameDuringPluginStart(t *testing.T) {
	for _, step := range []string{"initialize", "start"} {
		t.Run(step, func(t *testing.T) {
			srv := startNATS(t)
			r := pluginRun{
				plugin: plugintest.Plugin{Hang: step},
				more: fmt.Sprintf("coordination: {servers: ['%s'], simulation: sim, instance: a, environmentProvider: a, startTimeout: 30s, memberTimeout: 1m, token: %s}",
					srv.ClientURL(), coordinationToken),
			}
			r.prepare(t)
			finished := make(chan error, 1)
			go func() { finished <- run(nil, nil) }()
			r.eventuallyGets(t, step)
			claimName(t, srv, "a")
			require.ErrorIs(t, <-finished, coordination.ErrDuplicateInstance)
			require.NotContains(t, r.logged(t), "blitz was stopped")
		})
	}
}

// TestPluginSeedOfACoordinatedInstance pins that only the instance that builds the
// environment builds it with the seed of its plugins. For the others the settings of the
// environment are not used, and Blitz warns when there are any.
func TestPluginSeedOfACoordinatedInstance(t *testing.T) {
	builds := map[string]bool{"": true, "a": true, "b": false}
	for instance, build := range builds {
		cfg := &config.Config{}
		if instance != "" {
			cfg.Coordination = config.Coordination{Servers: []string{"nats://x"}, Instance: instance, EnvironmentProvider: "a"}
		}
		seed := pluginSeed(cfg)
		require.GreaterOrEqual(t, seed, int64(0))
		if build {
			require.Equal(t, seed, cfg.Environment.ResolveSharedSeed())
			require.Nil(t, cfg.Environment.SeedConfig.Shared, "Blitz may try another one")
		} else {
			require.Zero(t, cfg.Environment)
		}
	}
	fixed := int64(7)
	cfg := &config.Config{Coordination: config.Coordination{Servers: []string{"nats://x"}, Instance: "b", EnvironmentProvider: "a"}}
	cfg.Environment.SeedConfig.Shared = &fixed
	require.Equal(t, fixed, pluginSeed(cfg))
}

func TestLoadConfigReadsPlugins(t *testing.T) {
	cfg, err := loadConfig(viper.New(), writeConfig(t, "plugins:\n  - name: acme\n    config: {SiteName: North}\n"))
	require.NoError(t, err)
	require.Len(t, cfg.Plugins, 1)
	require.JSONEq(t, `{"SiteName":"North"}`, protojson.Format(cfg.Plugins[0].Settings.Struct()))

	_, err = loadConfig(viper.New(), writeConfig(t, "plugins: acme\n"))
	require.ErrorContains(t, err, "plugins must be a list")
	t.Setenv("BLITZ_PLUGINS", "acme")
	_, err = loadConfig(viper.New(), "")
	require.ErrorContains(t, err, "plugins must be a list")
}

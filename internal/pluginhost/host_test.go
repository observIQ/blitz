package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/pluginhost/handshake"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	patience = 30 * time.Second // how long a test waits for something that must happen
	tick     = 5 * time.Millisecond
)

// testHost is a host with everything a test looks at.
type testHost struct {
	*Host
	t    *testing.T
	dir  string // where the plugin keeps its records
	logs *observer.ObservedLogs

	stopFails bool // the test wants an error from Stop
}

func newTestHost(t *testing.T, change func(*Options)) *testHost {
	t.Helper()
	core, logs := observer.New(zapcore.DebugLevel)
	opts := Options{
		Logger:  zap.New(core),
		Restart: RestartPolicy{InitialDelay: time.Millisecond, MaxDelay: 2 * time.Millisecond},
	}
	if change != nil {
		change(&opts)
	}
	host, err := New(opts)
	require.NoError(t, err)
	h := &testHost{Host: host, t: t, dir: t.TempDir(), logs: logs}
	t.Cleanup(func() {
		err := host.Stop(context.Background())
		assert.Equal(t, h.stopFails, err != nil, "%v", err)
		requireNoProcesses(t, h.dir)
		requireNoGoroutines(t)
	})
	return h
}

func (h *testHost) spec(faults string) Spec {
	h.t.Helper()
	self, err := os.Executable()
	require.NoError(h.t, err)
	return Spec{Path: self, Env: []string{
		envPluginDir + "=" + h.dir, envFaults + "=" + faults,
		"GORACE=atexit_sleep_ms=0", // Under -race a process otherwise takes a second to exit.
	}}
}

func (h *testHost) launch(faults string) *Plugin {
	h.t.Helper()
	p, err := h.Launch(context.Background(), h.spec(faults))
	require.NoError(h.t, err)
	return p
}

func initRequest(revision uint64) *pluginv1.InitializeRequest {
	return &pluginv1.InitializeRequest{EnvironmentContext: environment(revision, 0), Seed: -7}
}

func environment(revision uint64, size int) *pluginv1.EnvironmentContext {
	return &pluginv1.EnvironmentContext{Environment: bigEnvironment(size), Revision: revision}
}

func (h *testHost) run(faults string) *Plugin {
	h.t.Helper()
	p := h.launch(faults)
	require.NoError(h.t, p.Run(context.Background(), initRequest(1)))
	require.Equal(h.t, StateRunning, p.Status().State)
	return p
}

// journal returns the calls the plugin saw, each with the number of the process.
func (h *testHost) journal() []string {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.dir, "journal"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(h.t, err)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func (h *testHost) release() {
	h.t.Helper()
	require.NoError(h.t, os.WriteFile(filepath.Join(h.dir, "release"), nil, 0o600))
}

func (h *testHost) eventuallyNoted(line string) {
	h.t.Helper()
	require.Eventually(h.t, func() bool { return slices.Contains(h.journal(), line) }, patience, tick, "journal has no %q", line)
}

func eventuallyIn(t *testing.T, p *Plugin, want State) Status {
	t.Helper()
	require.Eventually(t, func() bool { return p.Status().State == want }, patience, tick,
		"the plugin does not become %s", want)
	return p.Status()
}

// eventuallyRunsAgain waits until the plugin runs after that many restarts.
func eventuallyRunsAgain(t *testing.T, p *Plugin, restarts int) {
	t.Helper()
	require.Eventually(t, func() bool {
		s := p.Status()
		return s.State == StateRunning && s.Restarts == restarts
	}, patience, tick, "the plugin does not run after restart %d", restarts)
}

func pidsIn(dir string) []int {
	files, _ := filepath.Glob(filepath.Join(dir, "*pid-*"))
	var pids []int
	for _, file := range files {
		data, _ := os.ReadFile(file) // #nosec G304 -- test temp file
		if pid, err := strconv.Atoi(string(data)); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

func requireNoProcesses(t *testing.T, dir string) {
	t.Helper()
	for _, pid := range pidsIn(dir) {
		assert.Eventually(t, func() bool { return !alive(pid) }, patience, tick, "process %d is still there", pid)
	}
}

func requireNoGoroutines(t *testing.T) {
	t.Helper()
	var left []string
	if !assert.Eventually(t, func() bool {
		left = left[:0]
		buf := make([]byte, 4<<20)
		all := strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n")
		for _, stack := range all[1:] { // The first one is this one.
			if strings.Contains(stack, "testing.(*T).Run(") || strings.Contains(stack, "requireNoGoroutines") {
				continue
			}
			if strings.Contains(stack, "internal/pluginhost") || strings.Contains(stack, "hashicorp/go-plugin") ||
				strings.Contains(stack, "google.golang.org/grpc") {
				left = append(left, stack)
			}
		}
		return len(left) == 0
	}, patience, tick, "goroutines are left") {
		t.Log(strings.Join(left, "\n\n"))
	}
}

func tickRequest(index uint64) *pluginv1.GenerateRequest {
	return &pluginv1.GenerateRequest{Purpose: &pluginv1.GenerateRequest_Tick{Tick: &pluginv1.Tick{Index: index}}}
}

func batch(order string) *pluginv1.ConsumeRequest {
	return &pluginv1.ConsumeRequest{Records: []*pluginv1.Record{
		{Payload: &anypb.Any{TypeUrl: testOutputURL, Value: []byte(order)}},
	}}
}

// generate runs a tick and returns the number of the process that answered.
func generate(p *Plugin, index uint64) (string, error) {
	var from string
	err := p.Generate(context.Background(), tickRequest(index), func(records []*pluginv1.Record) error {
		from = string(records[0].GetPayload().GetValue())
		return nil
	})
	return from, err
}

func TestLifecycleInOrder(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.launch("")
	assert.Equal(t, "test-plugin", p.Name())
	assert.Equal(t, []string{testOutputURL}, p.Description().GetOutput().GetTypeUrls())
	assert.Equal(t, StateStarting, p.Status().State)
	assert.Equal(t, pidsIn(h.dir), []int{p.Status().PID})

	for range 2 {
		resp, err := p.Contribute(context.Background(), &pluginv1.ContributeRequest{Seed: 5})
		require.NoError(t, err)
		assert.Equal(t, int64(-5), resp.GetSeeds()[0].GetSeed())
	}
	require.NoError(t, p.Run(context.Background(), initRequest(1)))
	assert.Equal(t, StateRunning, p.Status().State)

	from, err := generate(p, 0)
	require.NoError(t, err)
	assert.Equal(t, "1", from)
	require.NoError(t, p.UpdateEnvironment(context.Background(), environment(2, 0)))
	_, err = p.Consume(context.Background(), batch(""))
	require.NoError(t, err)

	require.NoError(t, p.Stop(context.Background()))
	assert.Equal(t, Status{State: StateStopped}, p.Status())
	assert.False(t, alive(pidsIn(h.dir)[0]), "Stop returned before the process was gone")
	assert.Equal(t, []string{
		"1 describe", "1 contribute", "1 contribute", "1 initialize revision=1 seed=-7 size=0", "1 start",
		"1 generate tick=0", "1 environment revision=2 size=0", "1 environment done",
		"1 consume begins", "1 consume ends", "1 stop",
	}, h.journal())
}

// The host waits until the plugin is healthy, whatever Describe would say.
func TestPluginThatIsNotHealthyIsRefused(t *testing.T) {
	h := newTestHost(t, nil)
	_, err := h.Launch(context.Background(), h.spec("handshake=plain,health=never"))
	require.ErrorContains(t, err, "health")
	assert.NotContains(t, h.journal(), "1 describe")
}

func TestPluginWithoutGoPlugin(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.run("handshake=plain")
	from, err := generate(p, 0)
	require.NoError(t, err)
	assert.Equal(t, "1", from)
	require.NoError(t, p.Stop(context.Background()))
	assert.Contains(t, h.journal(), "1 stdin closed", "the plugin is not told to exit")
}

// Another go-plugin client passes its own standard input on. When that is empty,
// a plugin that follows the contract keeps running.
func TestPluginUnderAnotherHost(t *testing.T) {
	empty, err := os.Open(os.DevNull)
	require.NoError(t, err)
	stdin := os.Stdin
	os.Stdin = empty
	defer func() { os.Stdin = stdin; _ = empty.Close() }()

	self, err := os.Executable()
	require.NoError(t, err)
	dir := t.TempDir()
	cmd := exec.Command(self) // #nosec G204 -- the test binary itself
	cmd.Env = []string{
		envPluginDir + "=" + dir, envFaults + "=handshake=plain", goplugin.EnvUnixSocketDir + "=" + t.TempDir(),
		"GORACE=atexit_sleep_ms=0",
	}
	client := goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig: handshake.Config(), Plugins: goplugin.PluginSet{}, Cmd: cmd, SkipHostEnv: true,
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC}, Logger: hclog.NewNullLogger(),
	})
	defer client.Kill()
	protocol, err := client.Client()
	require.NoError(t, err)
	require.Never(t, client.Exited, 300*time.Millisecond, tick)
	require.NoError(t, protocol.Ping())
}

func TestStopAsksOnlyWhatRuns(t *testing.T) {
	t.Run("before Run", func(t *testing.T) {
		h := newTestHost(t, nil)
		require.NoError(t, h.launch("").Stop(context.Background()))
		assert.Equal(t, []string{"1 describe"}, h.journal())
	})
	t.Run("without the effector capability", func(t *testing.T) {
		h := newTestHost(t, nil)
		p := h.run("description=producer")
		assert.Equal(t, "producer-only", p.Name())
		require.NoError(t, p.Stop(context.Background()))
		assert.Equal(t, []string{"1 describe", "1 initialize revision=1 seed=-7 size=0"}, h.journal())
	})
	t.Run("twice", func(t *testing.T) {
		h := newTestHost(t, nil)
		p := h.run("")
		require.NoError(t, p.Stop(context.Background()))
		require.NoError(t, p.Stop(context.Background()))
		require.NoError(t, h.Stop(context.Background()))
		assert.Equal(t, 1, strings.Count(strings.Join(h.journal(), "\n"), " stop"))
	})
}

func TestNameWithoutADescribedName(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.launch("description=effector")
	assert.Contains(t, p.Name(), "pluginhost.test")
}

func TestHandshakeProblems(t *testing.T) {
	for fault, want := range map[string]string{
		"handshake=garbage":    "Hello, I am a plugin",
		"handshake=exit":       "libfoo.so not found",
		"handshake=cert":       "bad handshake",
		"handshake=netrpc":     "netrpc",
		"handshake=version2":   "version",
		"handshake=tcp-remote": "192.0.2.1",
		"spawn=crash":          "boom in spawn",
	} {
		t.Run(fault, func(t *testing.T) {
			h := newTestHost(t, nil)
			_, err := h.Launch(context.Background(), h.spec(fault))
			require.ErrorContains(t, err, want)
			assert.Empty(t, h.journal())
		})
	}
}

func TestOnlyAPrivateSocketIsAccepted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("plugins on Windows listen on the loopback interface")
	}
	for _, fault := range []string{"handshake=tcp", "handshake=elsewhere"} {
		t.Run(fault, func(t *testing.T) {
			h := newTestHost(t, nil)
			_, err := h.Launch(context.Background(), h.spec(fault))
			require.ErrorContains(t, err, goplugin.EnvUnixSocketDir)
		})
	}
}

func TestSpecIsChecked(t *testing.T) {
	h := newTestHost(t, nil)
	for _, path := range []string{"", "sh", "./plugin", filepath.Join("plugins", "x")} {
		_, err := h.Launch(context.Background(), Spec{Path: path})
		require.ErrorContains(t, err, "absolute", "path %q", path)
	}
	_, err := h.Launch(context.Background(), Spec{Path: filepath.Join(h.dir, "missing")})
	require.ErrorIs(t, err, os.ErrNotExist)
	self, err := os.Executable()
	require.NoError(t, err)
	_, err = h.Launch(context.Background(), Spec{Path: self, Env: []string{"novalue"}})
	require.ErrorContains(t, err, "novalue")
}

// A hang in any call that Blitz makes before it runs ends in an error that says
// where, and leaves nothing behind.
func TestHangBeforeRunning(t *testing.T) {
	short := func(o *Options) {
		o.Timeouts = Timeouts{Startup: time.Second, Lifecycle: time.Second, Stop: 100 * time.Millisecond}
	}
	for _, tc := range []struct{ faults, step string }{
		{"spawn=hang", "start"},
		{"handshake=deaf", "start"},
		{"describe=hang", "describe"},
		{"contribute=hang", "contribute"},
		{"initialize=hang", "initialize"},
		{"start=hang,stop=hang", "start"},
	} {
		t.Run(tc.faults, func(t *testing.T) {
			h := newTestHost(t, short)
			err := bringUp(h, tc.faults)
			require.ErrorContains(t, err, tc.step)
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		})
	}
}

func bringUp(h *testHost, faults string) error {
	p, err := h.Launch(context.Background(), h.spec(faults))
	if err != nil {
		return err
	}
	if _, err := p.Contribute(context.Background(), &pluginv1.ContributeRequest{}); err != nil {
		return err
	}
	return p.Run(context.Background(), initRequest(1))
}

// Before Blitz runs, a failure is an error for the user and never a restart.
func TestFailureBeforeRunning(t *testing.T) {
	for _, step := range []string{"describe", "contribute", "initialize", "start"} {
		t.Run(step+" crashes", func(t *testing.T) {
			h := newTestHost(t, nil)
			err := bringUp(h, step+"=crash")
			require.ErrorContains(t, err, step)
			assert.ErrorContains(t, err, "exit status 3, last output:\nboom in "+step, "the error lacks how the plugin ended")
			assert.Len(t, pidsIn(h.dir), 1)
		})
		t.Run(step+" refuses", func(t *testing.T) {
			h := newTestHost(t, nil)
			err := bringUp(h, step+"=refuse")
			require.ErrorContains(t, err, "site is missing")
			assert.Equal(t, codes.InvalidArgument, status.Code(err))
			assert.Len(t, pidsIn(h.dir), 1)
		})
	}
}

func TestFailedRunLeavesTheReason(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.launch("initialize=refuse")
	err := p.Run(context.Background(), initRequest(1))
	require.ErrorContains(t, err, "site is missing")
	s := p.Status()
	assert.Equal(t, StateFailed, s.State)
	assert.Equal(t, err, s.Err)
	assert.Empty(t, s.PID)
	assert.False(t, alive(pidsIn(h.dir)[0]))
	require.ErrorIs(t, p.Run(context.Background(), initRequest(1)), ErrNotRunning)
}

// A plugin that dies while Blitz builds its environment has failed, although
// nobody was calling it.
func TestCrashBetweenDescribeAndRun(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.launch("")
	process, err := os.FindProcess(p.Status().PID)
	require.NoError(t, err)
	require.NoError(t, process.Kill())
	s := eventuallyIn(t, p, StateFailed)
	require.Error(t, s.Err)
	require.ErrorIs(t, p.Run(context.Background(), initRequest(1)), ErrNotRunning)
	assert.Equal(t, []string{"1 describe"}, h.journal())
}

// afterStart lets a test act between the answer to Start and the end of Run.
type afterStart struct {
	pluginv1.PluginServiceClient
	act func()
}

func (a *afterStart) Start(ctx context.Context, req *pluginv1.StartRequest, opts ...grpc.CallOption) (*pluginv1.StartResponse, error) {
	resp, err := a.PluginServiceClient.Start(ctx, req, opts...)
	a.act()
	return resp, err
}

// The supervisor can be done with a plugin before Run has read the last answer. Nobody
// would watch the plugin if Run then called it running.
func TestEndRightAfterStart(t *testing.T) {
	t.Run("crash", func(t *testing.T) {
		h := newTestHost(t, nil)
		p := h.launch("")
		p.process.rpc = &afterStart{p.process.rpc, func() {
			process, err := os.FindProcess(p.Status().PID)
			assert.NoError(t, err)
			assert.NoError(t, process.Kill())
			<-p.done
		}}
		require.ErrorContains(t, p.Run(context.Background(), initRequest(1)), "the process ended")
		assert.Equal(t, StateFailed, p.Status().State)
		assert.Zero(t, p.Status().PID)
	})
	t.Run("stop", func(t *testing.T) {
		// Stop waits this long for Start, which is still in flight.
		h := newTestHost(t, func(o *Options) { o.Timeouts.Stop = time.Second })
		p := h.launch("")
		p.process.rpc = &afterStart{p.process.rpc, func() { assert.NoError(t, p.Stop(context.Background())) }}
		require.ErrorIs(t, p.Run(context.Background(), initRequest(1)), ErrNotRunning)
		assert.Equal(t, StateStopped, p.Status().State)
	})
}

func TestCallsInTheWrongState(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.launch("")
	_, err := generate(p, 0)
	require.ErrorIs(t, err, ErrNotRunning)
	_, err = p.Consume(context.Background(), batch(""))
	require.ErrorIs(t, err, ErrNotRunning)
	require.ErrorIs(t, p.UpdateEnvironment(context.Background(), environment(2, 0)), ErrNotRunning)

	require.NoError(t, p.Run(context.Background(), initRequest(1)))
	require.ErrorContains(t, p.Run(context.Background(), initRequest(1)), "already")
	_, err = p.Contribute(context.Background(), &pluginv1.ContributeRequest{})
	require.ErrorContains(t, err, "already")

	require.NoError(t, p.Stop(context.Background()))
	_, err = generate(p, 0)
	require.ErrorIs(t, err, ErrNotRunning)
	assert.NotEqual(t, codes.Unavailable, status.Code(err), "nobody should retry a stopped plugin")
	require.ErrorIs(t, p.UpdateEnvironment(context.Background(), environment(2, 0)), ErrNotRunning)
}

// The host calls no method of a capability the plugin does not have.
func TestUndeclaredCapabilities(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.launch("description=effector")
	_, err := p.Contribute(context.Background(), &pluginv1.ContributeRequest{})
	require.ErrorContains(t, err, "DatagenProvider")
	require.NoError(t, p.Run(context.Background(), initRequest(1)))
	_, err = generate(p, 0)
	require.ErrorContains(t, err, "Producer")
	_, err = p.Consume(context.Background(), batch(""))
	require.ErrorContains(t, err, "Output")
	translate := batch("")
	translate.Translation = &pluginv1.Translation{}
	_, err = p.Consume(context.Background(), translate)
	require.ErrorContains(t, err, "Translator")
	assert.Equal(t, []string{"1 describe", "1 initialize revision=1 seed=-7 size=0", "1 start"}, h.journal())
}

func TestCrashDuringACall(t *testing.T) {
	calls := map[string]func(*Plugin) error{
		"generate": func(p *Plugin) error { _, err := generate(p, 0); return err },
		"consume":  func(p *Plugin) error { _, err := p.Consume(context.Background(), batch("")); return err },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			h := newTestHost(t, nil)
			p := h.run(name + "=crash@1")
			err := call(p)
			require.Error(t, err)
			assert.Equal(t, codes.Unavailable, status.Code(err))
			eventuallyRunsAgain(t, p, 1)

			from, err := generate(p, 7)
			require.NoError(t, err)
			assert.Equal(t, "2", from)
			journal := h.journal()
			assert.Equal(t, []string{"2 describe", "2 initialize revision=1 seed=-7 size=0", "2 start", "2 generate tick=7"},
				journal[len(journal)-4:], "a restart makes other calls than the contract says")
			assert.Len(t, h.logs.FilterMessageSnippet("boom in "+name).All(), 1)
		})
	}
}

func TestRestartGetsTheCurrentEnvironment(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.run("")
	next := environment(2, 0)
	require.NoError(t, p.UpdateEnvironment(context.Background(), next))
	next.Revision = 99 // The host has to have its own copy.
	_, err := p.Consume(context.Background(), batch("die"))
	require.Error(t, err)
	eventuallyRunsAgain(t, p, 1)
	assert.Contains(t, h.journal(), "2 initialize revision=2 seed=-7 size=0")
}

// A plugin that dies of the new environment gets it from the restart, so the
// caller has nothing to do.
func TestCrashDuringEnvironmentChange(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.run("environment=crash@1")
	require.NoError(t, p.UpdateEnvironment(context.Background(), environment(2, 0)))
	eventuallyRunsAgain(t, p, 1)
	assert.Contains(t, h.journal(), "2 initialize revision=2 seed=-7 size=0")
}

// A caller that does not know whether a restart has delivered a snapshot can send it
// again.
func TestARevisionReachesAProcessOnce(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.run("")
	require.NoError(t, p.UpdateEnvironment(context.Background(), environment(1, 0)))
	require.NoError(t, p.UpdateEnvironment(context.Background(), environment(2, 0)))
	require.NoError(t, p.UpdateEnvironment(context.Background(), environment(2, 0)))
	_, err := p.Consume(context.Background(), batch("die"))
	require.Error(t, err)
	eventuallyRunsAgain(t, p, 1)
	require.NoError(t, p.UpdateEnvironment(context.Background(), environment(2, 0)))
	var got []string
	for _, line := range h.journal() {
		if strings.Contains(line, " initialize") || strings.Contains(line, " environment revision") {
			got = append(got, line)
		}
	}
	assert.Equal(t, []string{
		"1 initialize revision=1 seed=-7 size=0", "1 environment revision=2 size=0", "2 initialize revision=2 seed=-7 size=0",
	}, got)
}

func TestEnvironmentChangeDuringARestart(t *testing.T) {
	clock := clockwork.NewFakeClock()
	h := newTestHost(t, func(o *Options) { o.Clock = clock })
	p := h.run("")
	_, err := p.Consume(context.Background(), batch("die"))
	require.Error(t, err)
	eventuallyIn(t, p, StateRestarting)
	_, err = generate(p, 0)
	require.ErrorIs(t, err, ErrNotRunning)
	assert.Equal(t, codes.Unavailable, status.Code(err), "a caller may try again after a restart")

	require.NoError(t, p.UpdateEnvironment(context.Background(), environment(2, 0)))
	advanceWhenWaiting(t, clock, time.Millisecond)
	eventuallyRunsAgain(t, p, 1)
	assert.Contains(t, h.journal(), "2 initialize revision=2 seed=-7 size=0")
	assert.NotContains(t, h.journal(), "2 environment revision=2 size=0")
}

func TestRefusedOrHungEnvironmentChange(t *testing.T) {
	for faults, code := range map[string]codes.Code{
		"environment=refuse": codes.InvalidArgument,
		"environment=hang":   codes.DeadlineExceeded,
	} {
		t.Run(faults, func(t *testing.T) {
			h := newTestHost(t, func(o *Options) { o.Timeouts.Lifecycle = 2 * time.Second })
			p := h.run(faults)
			err := p.UpdateEnvironment(context.Background(), environment(2, 0))
			assert.Equal(t, code, status.Code(err))
			assert.ErrorContains(t, err, "environment")
			_, err = generate(p, 0)
			require.NoError(t, err)
			assert.Zero(t, p.Status().Restarts)
		})
	}
}

func advanceWhenWaiting(t *testing.T, clock *clockwork.FakeClock, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	require.NoError(t, clock.BlockUntilContext(ctx, 1), "nothing waits for the clock")
	clock.Advance(d)
}

// Restarts wait 1s, 2s, 3s (the cap), 3s, and then the host gives up.
func TestRepeatedCrash(t *testing.T) {
	for _, step := range []string{"spawn", "describe", "initialize", "start"} {
		t.Run(step, func(t *testing.T) {
			clock := clockwork.NewFakeClock()
			h := newTestHost(t, func(o *Options) {
				o.Clock = clock
				o.Restart = RestartPolicy{MaxRestarts: 4, InitialDelay: time.Second, MaxDelay: 3 * time.Second}
			})
			p := h.run(step + "=crash@2+")
			_, err := p.Consume(context.Background(), batch("die"))
			require.Error(t, err)
			eventuallyIn(t, p, StateRestarting) // Until then, the health check waits for the clock.

			for i, delay := range []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 3 * time.Second} {
				require.Eventually(t, func() bool { return p.Status().Restarts == i }, patience, tick)
				advanceWhenWaiting(t, clock, delay-1)
				assert.Len(t, pidsIn(h.dir), i+1, "restart %d came early", i+1)
				advanceWhenWaiting(t, clock, 1)
				require.Eventually(t, func() bool { return len(pidsIn(h.dir)) == i+2 }, patience, tick)
			}
			s := eventuallyIn(t, p, StateFailed)
			assert.Equal(t, 4, s.Restarts)
			assert.Empty(t, s.PID)
			require.ErrorContains(t, s.Err, "4 restarts")
			require.ErrorContains(t, s.Err, "boom in "+step)
			_, err = generate(p, 0)
			require.ErrorIs(t, err, ErrNotRunning)
			assert.NotEqual(t, codes.Unavailable, status.Code(err), "nobody should retry a plugin that is given up")
			require.NoError(t, p.Stop(context.Background()))
			assert.Equal(t, StateFailed, p.Status().State, "Stop hid the failure")
		})
	}
}

func TestNoRestarts(t *testing.T) {
	h := newTestHost(t, func(o *Options) { o.Restart.MaxRestarts = -1 })
	p := h.run("")
	_, err := p.Consume(context.Background(), batch("die"))
	require.Error(t, err)
	assert.Zero(t, eventuallyIn(t, p, StateFailed).Restarts)
	assert.Len(t, pidsIn(h.dir), 1)
}

func TestHangDuringARestart(t *testing.T) {
	for _, step := range []string{"spawn", "describe", "initialize", "start"} {
		t.Run(step, func(t *testing.T) {
			h := newTestHost(t, func(o *Options) {
				o.Timeouts = Timeouts{Startup: 2 * time.Second, Lifecycle: 2 * time.Second}
			})
			p := h.run(step + "=hang@2")
			_, err := p.Consume(context.Background(), batch("die"))
			require.Error(t, err)
			eventuallyRunsAgain(t, p, 2)
			from, err := generate(p, 0)
			require.NoError(t, err)
			assert.Equal(t, "3", from)
		})
	}
}

// Only a plugin that ran for a while starts over with the short delay.
func TestWhatResetsTheBackoff(t *testing.T) {
	clock := clockwork.NewFakeClock()
	h := newTestHost(t, func(o *Options) {
		o.Clock = clock
		o.HealthInterval = 24 * time.Hour
		o.Restart = RestartPolicy{MaxRestarts: 2, InitialDelay: time.Second, MaxDelay: time.Minute, ResetAfter: time.Minute}
	})
	p := h.run("")
	crash := func(ran, delay time.Duration, restarts int) {
		clock.Advance(ran)
		_, err := p.Consume(context.Background(), batch("die"))
		require.Error(t, err)
		eventuallyIn(t, p, StateRestarting)
		advanceWhenWaiting(t, clock, delay-1)
		assert.Equal(t, StateRestarting, p.Status().State)
		advanceWhenWaiting(t, clock, 1)
		eventuallyRunsAgain(t, p, restarts)
	}
	crash(0, time.Second, 1)
	crash(time.Minute-1, 2*time.Second, 2)
	crash(time.Minute, time.Second, 3)
	crash(0, 2*time.Second, 4)
	_, err := p.Consume(context.Background(), batch("die"))
	require.Error(t, err)
	eventuallyIn(t, p, StateFailed)
}

func TestDescriptionAfterARestart(t *testing.T) {
	t.Run("same in another order", func(t *testing.T) {
		h := newTestHost(t, nil)
		p := h.run("description=reordered@2")
		_, err := p.Consume(context.Background(), batch("die"))
		require.Error(t, err)
		eventuallyRunsAgain(t, p, 1)
	})
	// Blitz wired itself up for what the plugin said first.
	t.Run("different", func(t *testing.T) {
		h := newTestHost(t, nil)
		p := h.run("description=changed@2+")
		_, err := p.Consume(context.Background(), batch("die"))
		require.Error(t, err)
		s := eventuallyIn(t, p, StateFailed)
		require.ErrorContains(t, s.Err, "describes itself differently")
		assert.NotContains(t, strings.Join(h.journal(), "\n"), "2 initialize")
	})
}

func TestCheckDescription(t *testing.T) {
	refused := errors.New("no version in common")
	h := newTestHost(t, func(o *Options) {
		o.CheckDescription = func(ctx context.Context, conn grpc.ClientConnInterface, desc *pluginv1.DescribeResponse) error {
			again, err := pluginv1.NewPluginServiceClient(conn).Describe(ctx, &pluginv1.DescribeRequest{})
			if err != nil || again.GetVersion() != desc.GetVersion() {
				return fmt.Errorf("conn does not reach the plugin: %w", err)
			}
			if desc.GetVersion() == "2" {
				return refused
			}
			return nil
		}
	})
	p := h.run("")
	_, err := p.Consume(context.Background(), batch("die"))
	require.Error(t, err)
	eventuallyRunsAgain(t, p, 2) // The second process is refused, the third is not.
}

func TestCheckDescriptionRefusesALaunch(t *testing.T) {
	refused := errors.New("no version in common")
	h := newTestHost(t, func(o *Options) {
		o.CheckDescription = func(context.Context, grpc.ClientConnInterface, *pluginv1.DescribeResponse) error { return refused }
	})
	_, err := h.Launch(context.Background(), h.spec(""))
	require.ErrorIs(t, err, refused)
	require.ErrorContains(t, err, "test-plugin")
}

func TestHealthCheckRestartsASickPlugin(t *testing.T) {
	clock := clockwork.NewFakeClock()
	h := newTestHost(t, func(o *Options) { o.Clock = clock; o.HealthInterval = time.Second })
	p := h.run("handshake=plain,health=noted")
	checks := func() int { return h.logs.FilterMessage("plugin health check failed").Len() }
	advanceWhenWaiting(t, clock, time.Second)
	// This one has to be over, or it may see the sick plugin. The first is part of the launch.
	require.Eventually(t, func() bool {
		journal := strings.Join(h.journal(), "\n")
		return strings.Count(journal, "1 health check") == 2
	}, patience, tick)

	_, err := p.Consume(context.Background(), batch("sicken"))
	require.NoError(t, err)
	for i := range maxHealthFailures {
		assert.Zero(t, p.Status().Restarts, "restarted after %d failed checks", i)
		advanceWhenWaiting(t, clock, time.Second)
		require.Eventually(t, func() bool { return checks() == i+1 }, patience, tick)
	}
	eventuallyIn(t, p, StateRestarting)
	advanceWhenWaiting(t, clock, time.Millisecond)
	eventuallyRunsAgain(t, p, 1)
	assert.Contains(t, h.journal(), "1 stop", "a plugin that still answers is stopped in order")
	assert.Less(t, slices.Index(h.journal(), "1 stop"), slices.Index(h.journal(), "2 start"))
}

// TestConnection calls the plugin beside the host.
func TestConnection(t *testing.T) {
	t.Run("before Run", func(t *testing.T) {
		_, err := newTestHost(t, nil).launch("").Connection()
		require.ErrorIs(t, err, ErrNotRunning)
	})
	t.Run("until the end", func(t *testing.T) {
		p := newTestHost(t, nil).run("")
		conn, err := p.Connection()
		require.NoError(t, err)
		client := pluginv1.NewPluginServiceClient(conn)
		desc, err := client.Describe(t.Context(), &pluginv1.DescribeRequest{})
		require.NoError(t, err)
		assert.Equal(t, p.Name(), desc.GetName())
		require.NoError(t, p.Stop(t.Context()))
		_, err = client.Describe(t.Context(), &pluginv1.DescribeRequest{})
		require.Error(t, err)
		_, err = p.Connection()
		require.ErrorIs(t, err, ErrNotRunning)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), "it does not come back")
	})
}

func TestStopWhilePluginHangs(t *testing.T) {
	short := func(o *Options) { o.Timeouts.Stop = 200 * time.Millisecond }
	t.Run("in Stop", func(t *testing.T) {
		h := newTestHost(t, short)
		h.stopFails = true
		p := h.run("stop=hang")
		err := p.Stop(context.Background())
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, "stop")
		assert.Equal(t, StateStopped, p.Status().State)
		assert.False(t, alive(pidsIn(h.dir)[0]))
	})
	t.Run("in a call", func(t *testing.T) {
		h := newTestHost(t, short)
		p := h.run("consume=hang")
		done := make(chan error, 1)
		go func() { _, err := p.Consume(context.Background(), batch("")); done <- err }()
		h.eventuallyNoted("1 consume begins")
		require.NoError(t, p.Stop(context.Background()))
		err := <-done
		require.Error(t, err)
		assert.Contains(t, h.journal(), "1 stop")
	})
	t.Run("in exit", func(t *testing.T) {
		h := newTestHost(t, nil)
		require.NoError(t, h.run("exit=hang").Stop(context.Background()))
	})
	t.Run("in exit without go-plugin", func(t *testing.T) {
		h := newTestHost(t, nil)
		require.NoError(t, h.run("handshake=plain,exit=hang").Stop(context.Background()))
	})
	t.Run("and the caller is out of time", func(t *testing.T) {
		h := newTestHost(t, nil)
		h.stopFails = true
		p := h.run("stop=hang")
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		require.ErrorIs(t, p.Stop(ctx), context.DeadlineExceeded)
		assert.False(t, alive(pidsIn(h.dir)[0]))
	})
}

// Host.Stop stops the others while one plugin does not answer.
func TestSlowStopHoldsUpNobodyElse(t *testing.T) {
	h := newTestHost(t, func(o *Options) { o.Timeouts.Stop = patience })
	h.stopFails = true
	slow := h.run("stop=hang")
	other := &testHost{Host: h.Host, t: t, dir: t.TempDir(), logs: h.logs}
	quick := other.run("")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- h.Stop(ctx) }()
	h.eventuallyNoted("1 stop")
	eventuallyIn(t, quick, StateStopped)
	assert.Contains(t, other.journal(), "1 stop")
	requireNoProcesses(t, other.dir)
	assert.Equal(t, StateRunning, slow.Status().State, "the slow plugin was not waited for")
	assert.Empty(t, stopped)

	cancel()
	require.ErrorContains(t, <-stopped, "stop")
	assert.False(t, alive(pidsIn(h.dir)[0]))
}

func TestCrashWhileStopping(t *testing.T) {
	h := newTestHost(t, nil)
	h.stopFails = true
	p := h.run("stop=crash")
	require.ErrorContains(t, p.Stop(context.Background()), "stop")
	assert.Equal(t, StateStopped, p.Status().State)
	assert.Len(t, pidsIn(h.dir), 1, "a plugin that is stopping was started again")
}

// Stop lets a call in flight finish, and lets no new one in.
func TestStopWaitsForCalls(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.run("consume=wait")
	consumed, stopped := make(chan error, 1), make(chan error, 1)
	go func() { _, err := p.Consume(context.Background(), batch("")); consumed <- err }()
	h.eventuallyNoted("1 consume waits")
	go func() { stopped <- p.Stop(context.Background()) }()
	require.Eventually(t, func() bool { _, err := generate(p, 0); return errors.Is(err, ErrNotRunning) }, patience, tick)
	h.release()
	require.NoError(t, <-consumed)
	require.NoError(t, <-stopped)
	journal := h.journal()
	assert.Equal(t, []string{"1 consume ends", "1 stop"}, journal[len(journal)-2:])
}

func TestStopDuringARestart(t *testing.T) {
	t.Run("in the backoff", func(t *testing.T) {
		clock := clockwork.NewFakeClock()
		h := newTestHost(t, func(o *Options) { o.Clock = clock })
		p := h.run("")
		_, err := p.Consume(context.Background(), batch("die"))
		require.Error(t, err)
		eventuallyIn(t, p, StateRestarting)
		advanceWhenWaiting(t, clock, 0)
		require.NoError(t, p.Stop(context.Background()))
		assert.Equal(t, StateStopped, p.Status().State)
		assert.Len(t, pidsIn(h.dir), 1)
	})
	for _, step := range []string{"spawn", "describe", "initialize", "start"} {
		t.Run("in "+step, func(t *testing.T) {
			h := newTestHost(t, nil)
			p := h.run(step + "=hang@2")
			_, err := p.Consume(context.Background(), batch("die"))
			require.Error(t, err)
			require.Eventually(t, func() bool { return len(pidsIn(h.dir)) == 2 }, patience, tick)
			if step != "spawn" {
				h.eventuallyNoted(map[string]string{
					"describe": "2 describe", "initialize": "2 initialize revision=1 seed=-7 size=0", "start": "2 start",
				}[step])
			}
			require.NoError(t, h.Stop(context.Background()))
			assert.Equal(t, StateStopped, p.Status().State)
			assert.Len(t, pidsIn(h.dir), 2)
			// Start may have begun side effects, so Stop has to end them.
			assert.Equal(t, step == "start", slices.Contains(h.journal(), "2 stop"))
		})
	}
}

func TestStopDuringLaunchAndRun(t *testing.T) {
	t.Run("launch", func(t *testing.T) {
		h := newTestHost(t, nil)
		done := make(chan error, 1)
		go func() { _, err := h.Launch(context.Background(), h.spec("spawn=hang")); done <- err }()
		require.Eventually(t, func() bool { return len(pidsIn(h.dir)) == 1 }, patience, tick)
		require.NoError(t, h.Stop(context.Background()))
		require.ErrorIs(t, <-done, ErrHostStopped)
		_, err := h.Launch(context.Background(), h.spec(""))
		require.ErrorIs(t, err, ErrHostStopped)
		assert.Len(t, pidsIn(h.dir), 1)
	})
	t.Run("run", func(t *testing.T) {
		h := newTestHost(t, nil)
		p := h.launch("initialize=hang")
		done := make(chan error, 1)
		go func() { done <- p.Run(context.Background(), initRequest(1)) }()
		h.eventuallyNoted("1 initialize revision=1 seed=-7 size=0")
		require.NoError(t, p.Stop(context.Background()))
		require.ErrorIs(t, <-done, ErrNotRunning)
		assert.Equal(t, StateStopped, p.Status().State)
	})
}

func TestCallerCancels(t *testing.T) {
	t.Run("launch", func(t *testing.T) {
		h := newTestHost(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { _, err := h.Launch(ctx, h.spec("spawn=hang")); done <- err }()
		require.Eventually(t, func() bool { return len(pidsIn(h.dir)) == 1 }, patience, tick)
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	})
	// The contexts of Launch and Run are for those calls, not for the plugin.
	t.Run("afterwards", func(t *testing.T) {
		h := newTestHost(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		p, err := h.Launch(ctx, h.spec(""))
		require.NoError(t, err)
		require.NoError(t, p.Run(ctx, initRequest(1)))
		cancel()
		from, err := generate(p, 0)
		require.NoError(t, err)
		assert.Equal(t, "1", from)
	})
	t.Run("while waiting for another call", func(t *testing.T) {
		h := newTestHost(t, nil)
		p := h.run("consume=wait")
		consumed := make(chan error, 1)
		go func() { _, err := p.Consume(context.Background(), batch("")); consumed <- err }()
		h.eventuallyNoted("1 consume waits")
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		_, err := p.Consume(ctx, batch(""))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorIs(t, p.UpdateEnvironment(ctx, environment(2, 0)), context.DeadlineExceeded)
		h.release()
		require.NoError(t, <-consumed)
	})
}

// A call that waits for its turn must not wait for a process that is gone.
func TestWaitingCallsWhenThePluginDies(t *testing.T) {
	h := newTestHost(t, func(o *Options) { o.Clock = clockwork.NewFakeClock() })
	p := h.run("consume=wait")
	errs := make(chan error, 2)
	for range 2 {
		go func() { _, err := p.Consume(context.Background(), batch("")); errs <- err }()
	}
	h.eventuallyNoted("1 consume waits")
	changed := make(chan error, 1)
	go func() { changed <- p.UpdateEnvironment(context.Background(), environment(2, 0)) }()
	require.Eventually(t, func() bool { return len(p.lifecycle) == 1 }, patience, tick)
	process, err := os.FindProcess(p.Status().PID)
	require.NoError(t, err)
	require.NoError(t, process.Kill())
	for range 2 {
		assert.Equal(t, codes.Unavailable, status.Code(<-errs))
	}
	require.NoError(t, <-changed)
	eventuallyIn(t, p, StateRestarting) // The calls can notice the end before the supervisor does.
}

// TestCallsOnAClosingConnection covers a call that the plugin has begun when the host
// gives up on the process. gRPC reports the closing connection as CANCELED, which
// would look as if the caller had given up. ErrNotRunning would be as wrong, since it
// says that the plugin did not see the call.
func TestCallsOnAClosingConnection(t *testing.T) {
	for name, tc := range map[string]struct {
		call func(*Plugin) error
		want codes.Code
	}{
		"environment": {func(p *Plugin) error { return p.UpdateEnvironment(context.Background(), environment(2, 0)) }, codes.OK},
		"consume":     {func(p *Plugin) error { _, err := p.Consume(context.Background(), batch("")); return err }, codes.Unavailable},
		"generate":    {func(p *Plugin) error { _, err := generate(p, 0); return err }, codes.Unavailable},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTestHost(t, func(o *Options) { o.Clock = clockwork.NewFakeClock() })
			p := h.run(name + "=wait")
			result := make(chan error, 1)
			go func() { result <- tc.call(p) }()
			h.eventuallyNoted("1 " + name + " waits")
			process, err := p.running()
			require.NoError(t, err)
			p.withdraw(errors.New("it is sick"))
			process.retire()
			require.NoError(t, process.conn.Close())
			err = <-result
			assert.Equal(t, tc.want, status.Code(err))
			assert.NotErrorIs(t, err, ErrNotRunning)
			process.child.kill()
			<-p.done
		})
	}
}

// TestCallCutShortByStop pins that nobody is told to try again when the connection
// closes because the plugin was asked to stop.
func TestCallCutShortByStop(t *testing.T) {
	h := newTestHost(t, nil)
	h.stopFails = true // Its connection is gone.
	p := h.run("consume=wait")
	result := make(chan error, 1)
	go func() { _, err := p.Consume(context.Background(), batch("")); result <- err }()
	h.eventuallyNoted("1 consume waits")
	process, err := p.running()
	require.NoError(t, err)
	p.endLife()
	process.retire()
	require.NoError(t, process.conn.Close())
	err = <-result
	require.ErrorIs(t, err, ErrNotRunning)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	<-p.done
}

// TestContributeOnAClosingConnection pins that the user is told why the plugin died,
// also when the host noticed the end of the process before gRPC did.
func TestContributeOnAClosingConnection(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.launch("contribute=wait")
	result := make(chan error, 1)
	go func() {
		_, err := p.Contribute(context.Background(), &pluginv1.ContributeRequest{})
		result <- err
	}()
	h.eventuallyNoted("1 contribute waits")
	running := p.process
	running.retire()
	require.NoError(t, running.conn.Close())
	self, err := os.FindProcess(p.Status().PID)
	require.NoError(t, err)
	require.NoError(t, self.Kill())
	require.ErrorContains(t, <-result, "the plugin exited: ")
	<-p.done
}

func TestEnvironmentChangeWhileStopping(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.run("environment=hang")
	changed := make(chan error, 1)
	go func() { changed <- p.UpdateEnvironment(context.Background(), environment(2, 0)) }()
	h.eventuallyNoted("1 environment revision=2 size=0")
	require.NoError(t, p.Stop(context.Background()))
	require.ErrorIs(t, <-changed, ErrNotRunning)
}

func TestEnvironmentChangeHoldsBackCalls(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.run("environment=wait")
	changed := make(chan error, 1)
	go func() { changed <- p.UpdateEnvironment(context.Background(), environment(2, 0)) }()
	h.eventuallyNoted("1 environment waits")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := p.Consume(ctx, batch(""))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	h.release()
	require.NoError(t, <-changed)
	_, err = p.Consume(context.Background(), batch("")) // The first one gave its place back.
	require.NoError(t, err)
}

func TestTranslatorCalls(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.run("")
	pair := &pluginv1.Translation{FromTypeUrl: testRecordURL, ToTypeUrl: testOutputURL}
	in := batch("")
	in.Translation = pair
	_, err := p.Consume(context.Background(), in)
	require.NoError(t, err)
	results := 0
	require.NoError(t, p.Generate(context.Background(),
		&pluginv1.GenerateRequest{Purpose: &pluginv1.GenerateRequest_Translation{Translation: pair}},
		func(records []*pluginv1.Record) error { results += len(records); return nil }))
	assert.Equal(t, 1, results)
}

// An environment that fits by itself, but not together with the configuration,
// would only fail at the next restart.
func TestEnvironmentHasToFitWithTheConfiguration(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.launch("")
	config, err := structpb.NewStruct(map[string]any{"notes": strings.Repeat("x", 2<<20)})
	require.NoError(t, err)
	require.NoError(t, p.Run(context.Background(), &pluginv1.InitializeRequest{EnvironmentContext: environment(1, 0), Config: config}))
	err = p.UpdateEnvironment(context.Background(), environment(2, 63<<20))
	require.ErrorContains(t, err, "64 MiB")
	require.ErrorIs(t, err, ErrTooLarge)
	_, err = p.Consume(context.Background(), batch("die"))
	require.Error(t, err)
	eventuallyRunsAgain(t, p, 1)
	assert.Contains(t, h.journal(), "2 initialize revision=1 seed=0 size=2")
}

func TestDescriptionBelongsToTheCaller(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.launch("")
	p.Description().Producer = nil
	assert.NotNil(t, p.Description().GetProducer())
}

func TestCallsWithoutTimeOrRoom(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.launch("")
	_, err := p.Contribute(context.Background(), &pluginv1.ContributeRequest{Base: bigEnvironment(64 << 20)})
	require.ErrorContains(t, err, "64 MiB")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, p.lock(context.Background())) // As a call in progress does.
	_, err = p.Contribute(ctx, &pluginv1.ContributeRequest{})
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, p.Run(ctx, initRequest(1)), context.Canceled)
	require.ErrorIs(t, p.UpdateEnvironment(ctx, environment(1, 0)), context.Canceled)
	p.unlock()
	assert.Equal(t, []string{"1 describe"}, h.journal())
	assert.Equal(t, StateStarting, p.Status().State, "a Run that never began failed the plugin")
}

// One call per capability at a time, different capabilities side by side, and an
// environment change alone.
func TestCallsAreSerialized(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.run("consume=wait")
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, err := p.Consume(context.Background(), batch(""))
			assert.NoError(t, err)
		})
	}
	h.eventuallyNoted("1 consume waits")
	_, err := generate(p, 0)
	require.NoError(t, err, "a slow Output holds up the Producer")

	wg.Go(func() { assert.NoError(t, p.UpdateEnvironment(context.Background(), environment(2, 0))) })
	h.release()
	wg.Wait()

	busy := ""
	for _, line := range h.journal() {
		switch line {
		case "1 consume begins", "1 environment revision=2 size=0":
			require.Empty(t, busy, "two calls overlap: %v", h.journal())
			busy = line
		case "1 consume ends", "1 environment done":
			busy = ""
		}
	}
}

// passOn returns a receive function that hands records to a plugin, as the queue of an
// output does when it is full. The change of an environment is waiting by then.
func passOn(t *testing.T, waiting func() bool, deliver func(context.Context) error) func([]*pluginv1.Record) error {
	return func([]*pluginv1.Record) error {
		assert.Eventually(t, waiting, patience, tick)
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		defer cancel()
		for range 20 { // The first ones can still be ahead of the change.
			if err := deliver(ctx); err != nil {
				return err
			}
		}
		return nil
	}
}

func consumeWith(p *Plugin) func(context.Context) error {
	return func(ctx context.Context) error { _, err := p.Consume(ctx, batch("")); return err }
}

// requireChangeAlone fails if the plugin saw another call during the change.
func requireChangeAlone(t *testing.T, h *testHost) {
	t.Helper()
	journal := h.journal()
	i := slices.Index(journal, "1 environment revision=2 size=0")
	require.GreaterOrEqual(t, i, 0, "the environment did not arrive")
	require.Equal(t, "1 environment done", journal[i+1])
}

// Generate ends only when its records are taken, and the same plugin may have to take
// them. So a change that waits for Generate must let those calls pass.
func TestEnvironmentChangeLetsRecordsThrough(t *testing.T) {
	change := func(p *Plugin) <-chan error {
		changed := make(chan error, 1)
		go func() { changed <- p.UpdateEnvironment(context.Background(), environment(2, 0)) }()
		return changed
	}
	waiting := func(plugins ...*Plugin) func() bool {
		return func() bool {
			return !slices.ContainsFunc(plugins, func(p *Plugin) bool { return len(p.lifecycle) == 0 })
		}
	}
	// run starts the change once the tick has begun, and returns when both are over.
	run := func(t *testing.T, p *Plugin, others []*Plugin, deliver func(context.Context) error) {
		t.Helper()
		var changed []<-chan error
		all := append([]*Plugin{p}, others...)
		var once sync.Once
		pass := passOn(t, waiting(all...), deliver)
		require.NoError(t, p.Generate(context.Background(), tickRequest(0), func(records []*pluginv1.Record) error {
			once.Do(func() {
				for _, p := range all {
					changed = append(changed, change(p))
				}
			})
			return pass(records)
		}))
		for _, c := range changed {
			require.NoError(t, <-c)
		}
	}

	t.Run("to the output of the same plugin", func(t *testing.T) {
		h := newTestHost(t, nil)
		p := h.run("")
		run(t, p, nil, consumeWith(p))
		requireChangeAlone(t, h)
	})
	t.Run("through its translator to its output", func(t *testing.T) {
		h := newTestHost(t, nil)
		p := h.run("")
		pair := &pluginv1.Translation{FromTypeUrl: testRecordURL, ToTypeUrl: testOutputURL}
		run(t, p, nil, func(ctx context.Context) error {
			in := batch("")
			in.Translation = pair
			if _, err := p.Consume(ctx, in); err != nil {
				return err
			}
			return p.Generate(ctx, &pluginv1.GenerateRequest{Purpose: &pluginv1.GenerateRequest_Translation{Translation: pair}},
				func([]*pluginv1.Record) error { return consumeWith(p)(ctx) })
		})
		requireChangeAlone(t, h)
	})
	t.Run("between two plugins that deliver to each other", func(t *testing.T) {
		h1 := newTestHost(t, nil)
		h2 := &testHost{Host: h1.Host, t: t, dir: t.TempDir(), logs: h1.logs} // The same host stops both.
		p1, p2 := h1.run(""), h2.run("")
		// Neither delivers before both ticks are there and both changes wait.
		var begun sync.WaitGroup
		begun.Add(2)
		// Seen once for both, since the first one to finish lets its change go on.
		bothWait, seen := context.WithCancel(context.Background())
		defer seen()
		errs, changes := make(chan error, 2), make(chan error, 2)
		for _, pair := range [][2]*Plugin{{p1, p2}, {p2, p1}} {
			go func() {
				errs <- pair[0].Generate(context.Background(), tickRequest(0), func(records []*pluginv1.Record) error {
					begun.Done()
					return passOn(t, func() bool { return bothWait.Err() != nil }, consumeWith(pair[1]))(records)
				})
			}()
		}
		begun.Wait()
		for _, p := range []*Plugin{p1, p2} {
			go func() { changes <- p.UpdateEnvironment(context.Background(), environment(2, 0)) }()
		}
		require.Eventually(t, waiting(p1, p2), patience, tick)
		seen()
		for range 2 {
			require.NoError(t, <-errs)
			require.NoError(t, <-changes)
		}
		requireChangeAlone(t, h1)
		requireChangeAlone(t, h2)
	})
	// No tick may start behind the back of a change, or a busy plugin would never get it.
	t.Run("but no new tick", func(t *testing.T) {
		h := newTestHost(t, nil)
		p := h.run("")
		var changed <-chan error
		require.NoError(t, p.Generate(context.Background(), tickRequest(0), func([]*pluginv1.Record) error {
			changed = change(p)
			return passOn(t, waiting(p), consumeWith(p))(nil)
		}))
		_, err := generate(p, 1)
		require.NoError(t, err)
		require.NoError(t, <-changed)
		journal := h.journal()
		assert.Less(t, slices.Index(journal, "1 environment done"), slices.Index(journal, "1 generate tick=1"))
	})
}

func TestDataDeadlines(t *testing.T) {
	short := func(o *Options) { o.Timeouts.Data = 300 * time.Millisecond }
	t.Run("generate hangs", func(t *testing.T) {
		h := newTestHost(t, short)
		p := h.run("generate=hang")
		var got int
		err := p.Generate(context.Background(), tickRequest(0), func(r []*pluginv1.Record) error { got += len(r); return nil })
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, codes.DeadlineExceeded, status.Code(err))
		assert.Equal(t, 1, got, "records before the error count")
		assert.Equal(t, StateRunning, p.Status().State)
	})
	t.Run("generate never ends", func(t *testing.T) {
		h := newTestHost(t, short)
		p := h.run("generate=endless")
		_, err := generate(p, 0)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
	t.Run("consume hangs", func(t *testing.T) {
		h := newTestHost(t, short)
		p := h.run("consume=hang")
		_, err := p.Consume(context.Background(), batch(""))
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
	// A slow consumer of the records is not the plugin's fault.
	t.Run("the caller is slow", func(t *testing.T) {
		h := newTestHost(t, short)
		p := h.run("")
		err := p.Generate(context.Background(), tickRequest(0), func([]*pluginv1.Record) error {
			<-time.After(600 * time.Millisecond)
			return nil
		})
		require.NoError(t, err)
	})
	t.Run("the caller fails", func(t *testing.T) {
		h := newTestHost(t, short)
		p := h.run("generate=endless")
		full := errors.New("enough")
		err := p.Generate(context.Background(), tickRequest(0), func([]*pluginv1.Record) error { return full })
		assert.Equal(t, full, err)
	})
}

// Bigger than gRPC's own limit of 4 MiB, and up to 64 MiB, in both directions.
func TestLargeMessages(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.launch("contribute=big")
	resp, err := p.Contribute(context.Background(), &pluginv1.ContributeRequest{Base: bigEnvironment(6 << 20)})
	require.NoError(t, err)
	assert.Len(t, resp.GetEnvironment().GetUsers()[0].GetDisplayName(), 5<<20)
	require.NoError(t, p.Run(context.Background(), &pluginv1.InitializeRequest{EnvironmentContext: environment(1, 63<<20)}))
	require.NoError(t, p.UpdateEnvironment(context.Background(), environment(2, 6<<20)))
	assert.Contains(t, h.journal(), "1 initialize revision=1 seed=0 size=63")
	assert.Contains(t, h.journal(), "1 environment revision=2 size=6")

	err = p.UpdateEnvironment(context.Background(), environment(3, 64<<20))
	require.ErrorContains(t, err, "64 MiB")
	assert.NotContains(t, strings.Join(h.journal(), "\n"), "revision=3", "the environment was sent anyway")
	_, err = p.Consume(context.Background(), batch("die"))
	require.Error(t, err)
	eventuallyRunsAgain(t, p, 1)
	assert.Contains(t, h.journal(), "2 initialize revision=2 seed=0 size=6", "the restart uses an environment that was refused")
}

func TestRunRefusesAnEnvironmentOverTheLimit(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.launch("")
	err := p.Run(context.Background(), &pluginv1.InitializeRequest{EnvironmentContext: environment(1, 64<<20)})
	require.ErrorContains(t, err, "64 MiB")
	assert.Equal(t, StateFailed, p.Status().State)
	assert.Equal(t, []string{"1 describe"}, h.journal())
}

func TestConcurrentPlugins(t *testing.T) {
	const count = 4
	hosts := make([]*testHost, count) // One directory each. They share the first host.
	plugins := make([]*Plugin, count)
	hosts[0] = newTestHost(t, nil)
	for i := range hosts {
		if i > 0 {
			hosts[i] = &testHost{Host: hosts[0].Host, t: t, dir: t.TempDir(), logs: hosts[0].logs}
		}
	}
	var wg sync.WaitGroup
	for i, h := range hosts {
		wg.Go(func() {
			p, err := h.Launch(context.Background(), h.spec(""))
			if assert.NoError(t, err) && assert.NoError(t, p.Run(context.Background(), initRequest(1))) {
				plugins[i] = p
			}
		})
	}
	wg.Wait()
	require.NotContains(t, plugins, (*Plugin)(nil))
	_, err := plugins[0].Consume(context.Background(), batch("die"))
	require.Error(t, err)
	for i, p := range plugins[1:] {
		wg.Go(func() {
			for index := range uint64(20) {
				from, err := generate(p, index)
				assert.NoError(t, err)
				assert.Equal(t, "1", from, "plugin %d was restarted by the crash of another", i+1)
			}
		})
	}
	wg.Wait()
	eventuallyRunsAgain(t, plugins[0], 1)
	require.NoError(t, hosts[0].Stop(context.Background()))
	for i, h := range hosts {
		assert.Equal(t, StateStopped, plugins[i].Status().State)
		requireNoProcesses(t, h.dir)
	}
}

// Standard output is where Blitz writes telemetry, so nothing else may end up
// there, whichever way a plugin prints.
func TestPluginOutputGoesToTheLogger(t *testing.T) {
	outputs := map[string]**os.File{"stdout": &os.Stdout, "stderr": &os.Stderr}
	files := map[string]*os.File{}
	for name, output := range outputs {
		file, err := os.Create(filepath.Join(t.TempDir(), name))
		require.NoError(t, err)
		saved := *output
		*output, files[name] = file, file
		t.Cleanup(func() { *output = saved; _ = file.Close() })
	}

	h := newTestHost(t, nil)
	p := h.run("generate=crash@1")
	_, err := p.Consume(context.Background(), batch("print"))
	require.NoError(t, err)
	for _, line := range []string{
		"printed to stdout", "printed to stderr", "written to file descriptor 1", "written after the long line",
	} {
		require.Eventually(t, func() bool { return h.logs.FilterMessageSnippet(line).Len() == 1 }, patience, tick, line)
	}
	_, err = generate(p, 0)
	require.Error(t, err)
	eventuallyRunsAgain(t, p, 1)
	require.NoError(t, h.Host.Stop(context.Background()))
	for name, file := range files {
		data, err := os.ReadFile(file.Name())
		require.NoError(t, err)
		assert.Empty(t, string(data), "something was written to %s", name)
	}
	for _, entry := range h.logs.All() {
		assert.Contains(t, entry.ContextMap(), "plugin", "a message does not name the plugin: %v", entry)
	}
}

func TestPluginEnvironment(t *testing.T) {
	t.Setenv("BLITZ_OUTPUT_HEC_TOKEN", "secret")
	t.Setenv("PLUGIN_CLIENT_CERT", "from outside")
	t.Setenv("TZ", "UTC")
	h := newTestHost(t, nil)
	spec := h.spec("")
	spec.Env = append(spec.Env, "SITE=ward-3")
	_, err := h.Launch(context.Background(), spec)
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(h.dir, "env"))
	require.NoError(t, err)
	assert.NotContains(t, string(data), "BLITZ_OUTPUT_HEC_TOKEN")
	assert.NotContains(t, string(data), "PLUGIN_CLIENT_CERT")
	lines := strings.Split(string(data), "\n")
	assert.Contains(t, lines, "SITE=ward-3")
	assert.Contains(t, lines, "TZ=UTC")
	assert.Contains(t, lines, "PATH="+os.Getenv("PATH"))
	assert.Contains(t, lines, "BLITZ_PLUGIN_STDIN=held")
}

// newMeasuredHost returns a host and a function that reads the metrics of its plugin.
func newMeasuredHost(t *testing.T, change func(*Options)) (h *testHost, read func() (states map[string]int64, restarts int64)) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	h = newTestHost(t, func(o *Options) {
		o.MeterProvider = sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		if change != nil {
			change(o)
		}
	})
	return h, func() (states map[string]int64, restarts int64) {
		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(context.Background(), &rm))
		states = map[string]int64{}
		for _, m := range rm.ScopeMetrics[0].Metrics {
			switch data := m.Data.(type) {
			case metricdata.Gauge[int64]:
				require.Equal(t, "blitz.plugin.state", m.Name)
				for _, point := range data.DataPoints {
					name, _ := point.Attributes.Value(attrPluginName)
					assert.Equal(t, "test-plugin", name.AsString())
					state, _ := point.Attributes.Value(attrPluginState)
					states[state.AsString()] = point.Value
				}
			case metricdata.Sum[int64]:
				require.Equal(t, "blitz.plugin.restarts", m.Name)
				restarts = data.DataPoints[0].Value
			}
		}
		return states, restarts
	}
}

func TestMetrics(t *testing.T) {
	h, read := newMeasuredHost(t, nil)
	p := h.launch("")
	states, _ := read()
	assert.Equal(t, map[string]int64{"starting": 1}, states)
	require.NoError(t, p.Run(context.Background(), initRequest(1)))
	states, _ = read()
	assert.Equal(t, map[string]int64{"starting": 0, "running": 1}, states)
	_, err := p.Consume(context.Background(), batch("die"))
	require.Error(t, err)
	eventuallyRunsAgain(t, p, 1)
	states, restarts := read()
	assert.Equal(t, map[string]int64{"starting": 0, "running": 1, "restarting": 0}, states)
	assert.Equal(t, int64(1), restarts)
	require.NoError(t, p.Stop(context.Background()))
	states, _ = read()
	assert.Equal(t, map[string]int64{"starting": 0, "running": 0, "restarting": 0, "stopped": 1}, states)
}

// A plugin that was given up on shows in the metrics and in the log, and stays there.
func TestGivingUpIsVisible(t *testing.T) {
	h, read := newMeasuredHost(t, func(o *Options) { o.Restart.MaxRestarts = 1 })
	p := h.run("start=crash@2+")
	assert.Equal(t, 1, h.logs.FilterMessage("plugin is running").Len())
	_, err := p.Consume(context.Background(), batch("die"))
	require.Error(t, err)
	eventuallyIn(t, p, StateFailed)
	require.NoError(t, p.Stop(context.Background()))
	states, restarts := read()
	assert.Equal(t, map[string]int64{"starting": 0, "running": 0, "restarting": 0, "failed": 1}, states)
	assert.Equal(t, int64(1), restarts)
	assert.Equal(t, 1, h.logs.FilterMessage("plugin failed for good").Len())
	assert.Equal(t, 1, h.logs.FilterMessage("plugin is running").Len())
}

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/pluginhost"
	"github.com/observiq/blitz/internal/pluginhost/handshake"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	envRun  = "BLITZ_LUA_TEST_RUN" // makes the test binary run as the program itself
	example = "../../examples/door-badges.lua"

	patience = 30 * time.Second
	tick     = 5 * time.Millisecond
)

func TestMain(m *testing.M) {
	if cookie := handshake.Config(); os.Getenv(cookie.MagicCookieKey) == cookie.MagicCookieValue || os.Getenv(envRun) != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

func write(t *testing.T, source string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.lua")
	require.NoError(t, os.WriteFile(path, []byte(source), 0o600))
	return path
}

// run starts the program by hand and returns what it prints and its exit code.
func run(t *testing.T, args ...string) (string, int) {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.CommandContext(t.Context(), self, args...) // #nosec G204 -- the test itself
	cmd.Env = append(os.Environ(), envRun+"=1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		require.ErrorAs(t, err, new(*exec.ExitError))
	}
	return string(output), cmd.ProcessState.ExitCode()
}

func TestStartedByHand(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.lua")
	tooMuch := "blitz-lua: the memory has to be at most 17592186044415 MiB, not "
	if strconv.IntSize == 32 {
		tooMuch = "value out of range"
	}
	for _, test := range []struct {
		args []string
		want string
		code int
	}{
		{nil, "blitz-lua: it needs the path of one script as its argument\n", 1},
		{[]string{"a", "b"}, "blitz-lua: it needs the path of one script as its argument\n", 1},
		{[]string{"-timeout", "0s", "a"}, "blitz-lua: the timeout has to be positive, not 0s\n", 1},
		{[]string{"-memory", "17592186044416", example}, tooMuch, 1}, // 2^44 MiB are 2^64 bytes
		{[]string{"-memory", "18446744073709551615", example}, tooMuch, 1},
		{[]string{missing}, "missing.lua", 1},
		{[]string{write(t, "return 5")}, "blitz-lua: the script has to end with return", 1},
		{[]string{write(t, "x = = 5")}, "blitz-lua: the script cannot be read: test.lua line:1", 1},
		{[]string{"-timeout", "10ms", write(t, "while true do end")}, "blitz-lua: the script was stopped in loading because it ran for too long\n", 1},
		{[]string{write(t, `return {name = "X"}`)}, "lowercase", 1},
		{[]string{"-unknown"}, "flag provided but not defined", 1},
		{[]string{"-h"}, "Usage: blitz-lua [flags] script.lua", 0},
		{[]string{example}, "plugin", 1},
	} {
		output, code := run(t, test.args...)
		assert.Contains(t, output, test.want, test.args)
		assert.Equal(t, test.code, code, test.args)
	}
}

// host is a plugin in the host of Blitz itself.
type host struct {
	*pluginhost.Plugin
	*pluginhost.Host
	logs *observer.ObservedLogs
}

func launch(t *testing.T, spec pluginhost.Spec) host {
	t.Helper()
	core, logs := observer.New(zapcore.DebugLevel)
	h, err := pluginhost.New(pluginhost.Options{
		Logger:         zap.New(core),
		HealthInterval: 5 * time.Millisecond,
		Restart:        pluginhost.RestartPolicy{InitialDelay: time.Millisecond},
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, h.Stop(context.Background())) })
	plugin, err := h.Launch(t.Context(), spec)
	require.NoError(t, err)
	return host{Plugin: plugin, Host: h, logs: logs}
}

func script(t *testing.T, args ...string) pluginhost.Spec {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	return pluginhost.Spec{Path: self, Args: args}
}

func initialize(t *testing.T, config map[string]any) *pluginv1.InitializeRequest {
	t.Helper()
	settings, err := structpb.NewStruct(config)
	require.NoError(t, err)
	return &pluginv1.InitializeRequest{Config: settings, Seed: 1,
		EnvironmentContext: &pluginv1.EnvironmentContext{Environment: plugintest.Environment(), Revision: 1}}
}

func (h host) produce(t *testing.T, index uint64) ([]string, error) {
	t.Helper()
	var lines []string
	request := &pluginv1.GenerateRequest{Purpose: &pluginv1.GenerateRequest_Tick{
		Tick: &pluginv1.Tick{Index: index, Time: timestamppb.New(plugintest.Epoch)}}}
	err := h.Generate(t.Context(), request,
		func(records []*pluginv1.Record) error {
			for _, record := range records {
				logs, err := blitzplugin.Unpack[*logspb.ResourceLogs](record)
				require.NoError(t, err)
				lines = append(lines, logs.GetScopeLogs()[0].GetLogRecords()[0].GetBody().GetStringValue())
			}
			return nil
		})
	return lines, err
}

// restarted waits until the plugin runs again.
func (h host) restarted(t *testing.T, times int) {
	t.Helper()
	require.Eventually(t, func() bool {
		status := h.Status()
		return status.State == pluginhost.StateRunning && status.Restarts == times
	}, patience, tick)
}

func TestBlitzRunsTheExample(t *testing.T) {
	path, err := filepath.Abs(example)
	require.NoError(t, err)
	h := launch(t, script(t, path))
	assert.Equal(t, "door-badges", h.Plugin.Name())
	request := initialize(t, map[string]any{"doors": []any{"pharmacy"}})
	require.NoError(t, h.Run(t.Context(), request))
	want := func(index uint64) []string {
		user := blitzplugin.Choice(blitzplugin.DeriveRandom(1, index), request.GetEnvironmentContext().GetEnvironment().GetUsers())
		return []string{"2024-01-15T09:30:00Z badge accepted user=" + user.GetUsername() + " door=pharmacy"}
	}
	got, err := h.produce(t, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"2024-01-15T09:30:00Z badge accepted user=jsmith door=pharmacy"}, got)
	assert.Equal(t, want(0), got)

	first := h.Status().PID
	process, err := os.FindProcess(first)
	require.NoError(t, err)
	require.NoError(t, process.Kill())
	h.restarted(t, 1)
	assert.NotEqual(t, first, h.Status().PID)
	got, err = h.produce(t, 1)
	require.NoError(t, err)
	assert.Equal(t, want(1), got)

	environment := request.GetEnvironmentContext()
	environment.Environment.Users, environment.Revision = environment.Environment.Users[2:], 2
	require.NoError(t, h.UpdateEnvironment(t.Context(), environment))
	got, err = h.produce(t, 2)
	require.NoError(t, err)
	assert.Equal(t, want(2), got)
	assert.Contains(t, got[0], "user="+plugintest.Environment().GetUsers()[2].GetUsername())

	require.NoError(t, h.Plugin.Stop(t.Context()))
	assert.Equal(t, pluginhost.StateStopped, h.Status().State)
	assert.Equal(t, 1, h.Status().Restarts)
}

// broken fails in different ways, by the number of the tick.
const broken = `
local plugin = {name = "broken", produces = {blitz.LOGS}}
function plugin:produce(tick)
  print("tick", tick.index)
  blitz.log.warning("careful")
  if tick.index == 1 then while true do pcall(function() while true do end end) end end
  if tick.index == 2 then string.find(("a"):rep(5000), ("a*"):rep(10) .. "b") end
  if tick.index == 3 then
    local all = {}
    for i = 1, 1e9 do all[i] = {i} end
  end
  return blitz.log_record{body = "fine", time_unix_nano = tick.time_unix_nano,
    resource = {["host.name"] = "h", ["telemetry.source"] = "t"}}
end
return plugin`

func (h host) logged(message string, level zapcore.Level) bool {
	return slices.ContainsFunc(h.logs.All(), func(entry observer.LoggedEntry) bool {
		return entry.Level == level && strings.Contains(entry.Message, message)
	})
}

func TestBlitzSurvivesTheScript(t *testing.T) {
	h := launch(t, script(t, "-timeout", "1s", "-memory", "200", write(t, broken)))
	require.NoError(t, h.Run(t.Context(), initialize(t, nil)))
	works := func() {
		t.Helper()
		got, err := h.produce(t, 0)
		require.NoError(t, err)
		assert.Equal(t, []string{"fine"}, got)
	}
	works()
	assert.Eventually(t, func() bool {
		return h.logged("tick\t0", zapcore.DebugLevel) && h.logged("careful", zapcore.WarnLevel)
	}, patience, tick, "print and blitz.log write to the log")

	// The VM stops a loop, and the program goes on.
	_, err := h.produce(t, 1)
	assert.Equal(t, codes.Internal, status.Code(err))
	assert.ErrorContains(t, err, "the script was stopped in produce because it ran for too long")
	assert.Zero(t, h.Status().Restarts)
	works()

	// Nothing stops this call, so the program exits.
	_, err = h.produce(t, 2)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	h.restarted(t, 1)
	works()
	assert.True(t, h.logged("the script does not stop in produce", zapcore.ErrorLevel))
}

func TestMemory(t *testing.T) {
	h := launch(t, script(t, "-memory", "200", write(t, broken)))
	require.NoError(t, h.Run(t.Context(), initialize(t, nil)))
	_, err := h.produce(t, 3)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	h.restarted(t, 1)
	assert.True(t, h.logged("the script uses more than 200 MiB of memory", zapcore.ErrorLevel))
	got, err := h.produce(t, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"fine"}, got)
}

// A script can be a program, where the system knows the first line.
func TestScriptAsProgram(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not know the first line")
	}
	self, err := os.Executable()
	require.NoError(t, err)
	source, err := os.ReadFile(example)
	require.NoError(t, err)
	path := write(t, "#!"+self+"\n"+string(source))
	require.NoError(t, os.Chmod(path, 0o700)) // #nosec G302 -- it has to run
	h := launch(t, pluginhost.Spec{Path: path})
	require.NoError(t, h.Run(t.Context(), initialize(t, nil)))
	got, err := h.produce(t, 0)
	require.NoError(t, err)
	assert.Len(t, got, 1)
}

// The runner links the VM, but not Blitz. Blitz does not link the VM.
func TestDependencies(t *testing.T) {
	dependencies := func(name string) []string {
		out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", name).Output() // #nosec G204 -- constants
		require.NoError(t, err)
		return strings.Fields(string(out))
	}
	var blitz []string
	for _, name := range dependencies(".") {
		if own, ok := strings.CutPrefix(name, "github.com/observiq/blitz/"); ok {
			blitz = append(blitz, own)
		}
		for _, unwanted := range []string{"go.uber.org/zap", "github.com/spf13/", "go.opentelemetry.io/otel", "github.com/chzyer/"} {
			assert.False(t, strings.HasPrefix(name, unwanted), name)
		}
	}
	assert.ElementsMatch(t, []string{
		"internal/pluginhost/handshake", "proto/blitz/environment/v1", "proto/blitz/flow/v1", "proto/blitz/plugin/v1", "proto/blitz/push/v1",
		"sdk/go/blitzplugin", "sdk/lua/luaplugin", "sdk/lua/cmd/blitz-lua",
	}, blitz)
	for _, name := range dependencies("../../../../cmd/blitz") {
		assert.NotContains(t, name, "gopher-lua")
	}
}

func TestLoad(t *testing.T) {
	var output bytes.Buffer
	plugin, err := load([]string{"-memory", "0", "-timeout", "5s", example}, &output)
	require.NoError(t, err)
	assert.Equal(t, "door-badges", plugin.Name)
	assert.Empty(t, output.String())
}

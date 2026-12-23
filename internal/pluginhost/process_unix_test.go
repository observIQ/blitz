// These need syscall.WUNTRACED and syscall.Getpgid, which AIX and Solaris do not have.

//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package pluginhost

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// socketDir returns the directory the last process was told to put its socket in.
func (h *testHost) socketDir() string {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.dir, "env"))
	require.NoError(h.t, err)
	for _, line := range strings.Split(string(data), "\n") {
		if dir, ok := strings.CutPrefix(line, goplugin.EnvUnixSocketDir+"="); ok {
			return dir
		}
	}
	h.t.Fatal("the plugin was not told where to put its socket")
	return ""
}

func TestSocketDirectoryIsPrivate(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	h := newTestHost(t, nil)
	p := h.run("")
	first := h.socketDir()
	info, err := os.Stat(first)
	require.NoError(t, err)
	assert.Equal(t, os.ModeDir|0o700, info.Mode())
	sockets, err := os.ReadDir(first)
	require.NoError(t, err)
	assert.Len(t, sockets, 1)

	_, err = p.Consume(context.Background(), batch("die"))
	require.Error(t, err)
	eventuallyRunsAgain(t, p, 1)
	assert.NoDirExists(t, first)
	second := h.socketDir()
	assert.NotEqual(t, first, second)
	require.NoError(t, p.Stop(context.Background()))
	assert.NoDirExists(t, second)
}

// The path of a socket has a limit of about 100 bytes, and the error of the
// system does not say so.
func TestTemporaryDirectoryWithALongName(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("x", 100))
	require.NoError(t, os.Mkdir(long, 0o700))
	t.Setenv("TMPDIR", long)
	h := newTestHost(t, nil)
	_, err := h.Launch(context.Background(), h.spec(""))
	require.ErrorContains(t, err, "TMPDIR")
	assert.Empty(t, pidsIn(h.dir))
	left, err := os.ReadDir(long)
	require.NoError(t, err)
	assert.Empty(t, left)
}

// waitUntilStopped waits until the kernel has stopped every thread of a child.
// A signal is only sent when kill returns, and until it arrives the plugin can
// still answer a health check.
func waitUntilStopped(t *testing.T, pid int) {
	t.Helper()
	require.Eventually(t, func() bool {
		var status syscall.WaitStatus
		got, err := syscall.Wait4(pid, &status, syscall.WUNTRACED|syscall.WNOHANG, nil)
		return err == nil && got == pid && status.Stopped()
	}, patience, tick)
}

func TestFrozenPluginIsReplaced(t *testing.T) {
	clock := clockwork.NewFakeClock()
	h := newTestHost(t, func(o *Options) {
		o.Clock = clock
		o.HealthInterval = time.Second
		o.Timeouts.Health = 100 * time.Millisecond
		o.Timeouts.Stop = 100 * time.Millisecond
	})
	p := h.run("")
	require.NoError(t, syscall.Kill(p.Status().PID, syscall.SIGSTOP))
	waitUntilStopped(t, p.Status().PID)
	for i := range maxHealthFailures {
		advanceWhenWaiting(t, clock, time.Second)
		require.Eventually(t, func() bool { return h.logs.FilterMessage("plugin health check failed").Len() == i+1 }, patience, tick)
	}
	eventuallyIn(t, p, StateRestarting)
	advanceWhenWaiting(t, clock, time.Millisecond)
	eventuallyRunsAgain(t, p, 1)
}

// A plugin can be a script that starts the real program. That program holds the
// output pipes open, so forgetting it would also block the host.
func TestChildrenOfAPluginDieWithIt(t *testing.T) {
	h := newTestHost(t, nil)
	script := `sleep 1000 & printf %s $! > "$TEST_PLUGIN_DIR/child-pid-$$"; exec "$0" "$@"`
	spec := h.spec("")
	spec.Path, spec.Args = "/bin/sh", []string{"-c", script, spec.Path}
	p, err := h.Launch(context.Background(), spec)
	require.NoError(t, err)
	require.NoError(t, p.Run(context.Background(), initRequest(1)))
	require.Len(t, pidsIn(h.dir), 2)
	_, err = p.Consume(context.Background(), batch("die"))
	require.Error(t, err)
	eventuallyRunsAgain(t, p, 1)
	require.Len(t, pidsIn(h.dir), 4)
	require.NoError(t, p.Stop(context.Background()))
	requireNoProcesses(t, h.dir)
}

// A process that left the group keeps the pipes, and the host cannot reach it.
func TestDaemonThatKeepsThePipesOpen(t *testing.T) {
	setsid, err := exec.LookPath("setsid")
	if err != nil {
		t.Skip("setsid is not installed")
	}
	h := newTestHost(t, nil)
	script := setsid + ` sleep 1000 & printf %s $! > "$TEST_PLUGIN_DIR/child-pid-$$"; exec "$0" "$@"`
	spec := h.spec("")
	spec.Path, spec.Args = "/bin/sh", []string{"-c", script, spec.Path}
	p, err := h.Launch(context.Background(), spec)
	require.NoError(t, err)
	defer func() {
		for _, pid := range pidsIn(h.dir) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}()
	require.NoError(t, p.Stop(context.Background()))
}

func TestPluginDiesWithTheHost(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "freebsd" {
		t.Skip("this system cannot tie a process to its parent")
	}
	killHostOnce(t, "", "1 start")
}

// killHostOnce runs a host with one plugin in a process of its own, kills the
// host when the plugin has noted a line, and waits until the plugin is gone.
func killHostOnce(t *testing.T, faults, line string) *testHost {
	t.Helper()
	// A killed host cannot remove its socket directory. The name has to be short.
	tmp, err := os.MkdirTemp("", "host")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	self, err := os.Executable()
	require.NoError(t, err)
	h := &testHost{t: t, dir: t.TempDir()}
	host := exec.Command(self) // #nosec G204 -- the test binary itself
	host.Env = append(os.Environ(), envHostDir+"="+h.dir, envFaults+"="+faults, "TMPDIR="+tmp)
	host.Stderr = os.Stderr
	require.NoError(t, host.Start())
	h.eventuallyNoted(line)
	require.True(t, alive(pidsIn(h.dir)[0]))
	require.NoError(t, host.Process.Kill())
	require.Error(t, host.Wait())
	requireNoProcesses(t, h.dir)
	return h
}

// The system ties a plugin to the thread that started it, not to the process. A
// thread ends when a goroutine that is locked to it returns.
func TestPluginOutlivesTheThreadThatLaunchedIt(t *testing.T) {
	h := newTestHost(t, nil)
	launched := make(chan *Plugin)
	go func() {
		runtime.LockOSThread()
		p, err := h.Launch(context.Background(), h.spec(""))
		assert.NoError(t, err)
		launched <- p
	}()
	p := <-launched
	require.NotNil(t, p)
	require.Never(t, func() bool { return p.Status().State != StateStarting }, 300*time.Millisecond, tick)
}

// Ctrl-C in a terminal goes to the foreground process group. Blitz has to stop
// its plugins in order, so they must not get the signal as well.
func TestPluginHasItsOwnProcessGroup(t *testing.T) {
	h := newTestHost(t, nil)
	p := h.launch("")
	group, err := syscall.Getpgid(p.Status().PID)
	require.NoError(t, err)
	assert.Equal(t, p.Status().PID, group)
	assert.NotEqual(t, syscall.Getpgrp(), group)
}

// A process that the plugin leaves behind can hold on to its socket. go-plugin
// would then wait 20 seconds for the plugin that is gone, and Stop with it.
func TestLaunchWhenTheSocketOutlivesThePlugin(t *testing.T) {
	h := newTestHost(t, nil)
	launched := make(chan error, 1)
	go func() {
		_, err := h.Launch(context.Background(), h.spec("handshake=borrowed"))
		launched <- err
	}()
	var socket string
	require.Eventually(t, func() bool {
		journal := h.journal()
		if len(journal) == 1 {
			socket = strings.TrimPrefix(journal[0], "1 socket ")
		}
		return socket != ""
	}, patience, tick)
	listener, err := net.Listen("unix", socket)
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()
	conn, err := listener.Accept()
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	require.NoError(t, syscall.Kill(pidsIn(h.dir)[0], syscall.SIGKILL))
	require.ErrorContains(t, <-launched, "signal: killed")
	requireNoGoroutines(t) // Here, while the other end is still open.
}

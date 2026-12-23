package pluginhost

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/hashicorp/go-plugin/runner"
)

const (
	// maxSocketPath is what fits in the socket address of every Unix. Linux has
	// a few bytes more.
	maxSocketPath = 103
	// socketNameLength is the longest name go-plugin gives a socket.
	socketNameLength = len("plugin4294967295")

	// exitNotice is how long the host waits for the exit of a process that seems
	// to be dying. Its connections and pipes close a moment before it is gone.
	exitNotice = time.Second
)

// child is the process of a plugin, together with the processes it started. It
// takes the place of go-plugin's own runner, which gives a plugin the terminal
// as standard input, kills only the direct child, and waits without end for
// output pipes that a grandchild holds open.
type child struct {
	cmd       *exec.Cmd
	socketDir string
	stdin     io.Closer
	stdout    *os.File
	stderr    *os.File
	// handshakeLine is all that go-plugin sees of standard output.
	handshakeLine *io.PipeReader
	rest          *lineWriter
	restDone      chan struct{}

	exited  chan struct{} // closed once the process is gone
	exitErr error         // set before exited closes

	mu     sync.Mutex
	pid    int // 0 until the process has started
	tree   processTree
	killed bool
}

var _ runner.Runner = (*child)(nil)

// newChild prepares a process. What the plugin prints after the handshake goes
// to rest. The socket directory has to be set before Start.
func newChild(cmd *exec.Cmd, rest *lineWriter) *child {
	return &child{cmd: cmd, rest: rest, restDone: make(chan struct{}), exited: make(chan struct{})}
}

// Start implements runner.Runner.
func (c *child) Start(context.Context) error {
	if n := len(c.socketDir) + 1 + socketNameLength; runtime.GOOS != "windows" && n > maxSocketPath {
		return fmt.Errorf("the temporary directory %s has too long a name for a socket: set TMPDIR to a shorter one",
			filepath.Dir(c.socketDir))
	}
	prepare(c.cmd)
	stdin, err := c.cmd.StdinPipe()
	if err != nil {
		return err // Safety net: only a lack of file descriptors gets here.
	}
	outRead, outWrite, err := os.Pipe()
	if err != nil {
		return errors.Join(err, stdin.Close()) // Safety net, as above.
	}
	errRead, errWrite, err := os.Pipe()
	if err != nil {
		return errors.Join(err, stdin.Close(), outRead.Close(), outWrite.Close()) // Safety net, as above.
	}
	c.stdin, c.stdout, c.stderr = stdin, outRead, errRead
	c.cmd.Stdout, c.cmd.Stderr = outWrite, errWrite

	started := make(chan error)
	go c.live(started)
	err = <-started
	_ = outWrite.Close()
	_ = errWrite.Close()
	if err != nil {
		_ = outRead.Close()
		_ = errRead.Close()
		return err
	}
	line, lineWriter := io.Pipe()
	c.handshakeLine = line
	go c.readStdout(lineWriter)
	return nil
}

// live starts the process and stays until it is gone. The goroutine keeps its
// thread, because on Linux the plugin dies with the thread that started it.
func (c *child) live(started chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := c.launch(); err != nil {
		started <- err
		return
	}
	started <- nil

	err := c.cmd.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	// Processes the plugin leaves behind would hold the output pipes open.
	c.tree.kill()
	c.tree.release()
	// One that left the group still can, so stop reading soon. Windows has no
	// such deadline and does not need it: nothing leaves a job object.
	_ = c.stdout.SetReadDeadline(time.Now().Add(exitNotice))
	_ = c.stderr.SetReadDeadline(time.Now().Add(exitNotice))
	c.exitErr = err
	close(c.exited)
}

func (c *child) launch() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.killed {
		return errors.New("stopped before it was started")
	}
	if err := c.cmd.Start(); err != nil {
		return err
	}
	tree, err := adopt(c.cmd.Process)
	if err != nil { // Only on Windows.
		_ = c.cmd.Process.Kill()
		_ = c.cmd.Wait()
		return err
	}
	c.tree, c.pid = tree, c.cmd.Process.Pid
	return nil
}

// readStdout passes the first line on and logs the others. go-plugin would drop
// them, and it stops reading at a long line, which would block the plugin.
func (c *child) readStdout(line *io.PipeWriter) {
	defer close(c.restDone)
	out := bufio.NewReaderSize(c.stdout, maxLineLength)
	first, _ := out.ReadSlice('\n') // A line without an end is as wrong as any other.
	_, _ = line.Write(first)
	_ = line.Close()
	_, _ = io.Copy(c.rest, out)
	c.rest.flush()
}

// kill ends the process and those it started, and keeps one that has not started
// yet from starting.
func (c *child) kill() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hasExited() {
		return
	}
	c.killed = true
	if c.pid != 0 {
		c.tree.kill()
	}
}

// hasExited reports whether the process is gone.
func (c *child) hasExited() bool {
	select {
	case <-c.exited:
		return true
	default:
		return false
	}
}

// awaitExit gives a dying process a moment, and reports whether it is gone.
func (c *child) awaitExit() bool {
	timer := time.NewTimer(exitNotice)
	defer timer.Stop()
	select {
	case <-c.exited:
		return true
	case <-timer.C:
		return false
	}
}

// died reports whether the process ended by itself.
func (c *child) died() bool {
	if !c.hasExited() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.killed
}

// Kill implements runner.Runner. go-plugin calls it at the first sign of
// trouble, which may be that the process is just exiting.
func (c *child) Kill(context.Context) error {
	c.awaitExit()
	c.kill()
	return nil
}

// Wait implements runner.Runner.
func (c *child) Wait(context.Context) error {
	<-c.exited
	return c.exitErr
}

// Stdout implements runner.Runner.
func (c *child) Stdout() io.ReadCloser { return c.handshakeLine }

// Stderr implements runner.Runner.
func (c *child) Stderr() io.ReadCloser { return c.stderr }

// Name implements runner.Runner.
func (c *child) Name() string { return stderrName }

// ID implements runner.Runner. It is empty until the process has started.
func (c *child) ID() string {
	if pid := c.startedPID(); pid != 0 {
		return strconv.Itoa(pid)
	}
	return ""
}

func (c *child) startedPID() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pid
}

// Diagnose implements runner.Runner.
func (c *child) Diagnose(context.Context) string {
	return "The first line on standard output has to be the go-plugin handshake."
}

// PluginToHost implements runner.AddrTranslator. go-plugin asks before it
// connects, so this is where an address that others could reach is refused.
func (c *child) PluginToHost(network, address string) (string, string, error) {
	return network, address, checkAddress(network, address, c.socketDir, runtime.GOOS == "windows")
}

// HostToPlugin implements runner.AddrTranslator. Only go-plugin's broker needs
// it, which Blitz does not use.
func (c *child) HostToPlugin(network, address string) (string, string, error) {
	return network, address, nil
}

// checkAddress accepts a Unix socket in the directory the host made for it, which
// only this user can enter. go-plugin has no Unix sockets on Windows, so there a
// loopback address has to do.
func checkAddress(network, address, socketDir string, windows bool) error {
	switch {
	case network == "unix":
		want, err := os.Stat(socketDir)
		if err != nil {
			return err
		}
		if got, err := os.Stat(filepath.Dir(address)); err == nil && os.SameFile(want, got) {
			return nil
		}
	case windows:
		if host, _, err := net.SplitHostPort(address); err == nil && net.ParseIP(host).IsLoopback() {
			return nil
		}
		return fmt.Errorf("the plugin listens on %s %s, but it has to be a loopback address", network, address)
	}
	return fmt.Errorf("the plugin listens on %s %s, but it has to be a Unix socket in the directory that %s names",
		network, address, goplugin.EnvUnixSocketDir)
}

// closeStdin tells a plugin to exit. The end of standard input is also what a
// plugin sees when the host dies.
func (c *child) closeStdin() {
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
}

// finish waits until the process is gone and its output is read, and removes the
// socket directory. go-plugin forgets the directory of a process that did not
// start.
func (c *child) finish() {
	c.kill()
	if c.startedPID() != 0 {
		<-c.exited
		<-c.restDone
		_ = c.stdout.Close()
		_ = c.stderr.Close()
	}
	if c.socketDir != "" {
		_ = os.RemoveAll(c.socketDir)
	}
}

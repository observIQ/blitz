//go:build unix

package pluginhost

import (
	"os"
	"os/exec"
	"syscall"
)

// processTree is a plugin's process with everything it has started. On Unix that
// is a process group.
type processTree struct {
	pid int
}

// prepare puts the plugin in a process group of its own. So the host can kill
// all of it, and a Ctrl-C in the terminal reaches only Blitz, which then stops
// its plugins in order.
func prepare(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	dieWithParent(cmd.SysProcAttr)
}

func adopt(process *os.Process) (processTree, error) {
	return processTree{pid: process.Pid}, nil
}

func (t processTree) kill() {
	// It fails only when nothing is left to kill.
	_ = syscall.Kill(-t.pid, syscall.SIGKILL)
}

func (t processTree) release() {}

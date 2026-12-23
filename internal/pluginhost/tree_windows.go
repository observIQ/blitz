package pluginhost

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// processTree is a plugin's process with everything it has started. On Windows
// that is a job object. The system kills what is in the job when its last handle
// closes, which also happens when the host dies.
type processTree struct {
	job windows.Handle
}

// prepare puts the plugin in a process group of its own. So a Ctrl-C in the
// console reaches only Blitz, which then stops its plugins in order.
func prepare(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
}

func adopt(process *os.Process) (processTree, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return processTree{}, fmt.Errorf("create job object: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	// #nosec G103 -- the Windows API takes the structure by address
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err == nil {
		err = assign(job, process)
	}
	if err != nil {
		_ = windows.CloseHandle(job)
		return processTree{}, fmt.Errorf("put the plugin in a job object: %w", err)
	}
	return processTree{job: job}, nil
}

func assign(job windows.Handle, process *os.Process) error {
	// #nosec G115 -- a PID is 32 bits on Windows
	handle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(process.Pid))
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	return windows.AssignProcessToJobObject(job, handle)
}

func (t processTree) kill() {
	_ = windows.TerminateJobObject(t.job, 1)
}

func (t processTree) release() {
	_ = windows.CloseHandle(t.job)
}

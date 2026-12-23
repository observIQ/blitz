//go:build unix

package blitzplugin

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// divertStdout points the standard output at the standard error, and leaves the
// real one only in os.Stdout, for the line that go-plugin begins with. go-plugin
// then replaces os.Stdout, but a child process or a C library writes to the
// descriptor. go-plugin's client stops reading that at the first long line, and
// then the writer would block.
func divertStdout() error {
	// AIX has no F_DUPFD_CLOEXEC, so the lock keeps a child from starting in between.
	syscall.ForkLock.RLock()
	fd, err := unix.FcntlInt(uintptr(unix.Stdout), unix.F_DUPFD, 3)
	if err == nil {
		unix.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return err // Safety net: only a program without a standard output gets here.
	}
	if err := unix.Dup2(unix.Stderr, unix.Stdout); err != nil {
		return err // Safety net: both descriptors were open just now.
	}
	os.Stdout = os.NewFile(uintptr(fd), os.Stdout.Name()) // #nosec G115 -- a descriptor is not negative
	return nil
}

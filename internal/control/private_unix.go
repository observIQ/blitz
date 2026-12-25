//go:build !windows

package control

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	errRefusedConnection = syscall.ECONNREFUSED
	errLocked            = unix.EWOULDBLOCK
)

// tryLock locks file until it is closed. It returns errLocked if another open file has the lock.
func tryLock(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB) // #nosec G115 -- a file descriptor is small
}

// userDir returns the default directory of the socket.
func userDir() (string, error) {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(dir) {
		return filepath.Join(dir, "blitz"), nil
	}
	return filepath.Join(os.TempDir(), "blitz-"+strconv.Itoa(os.Geteuid())), nil
}

// makePrivate creates dir for this user alone, if it is not there.
func makePrivate(dir string) error { return os.MkdirAll(dir, 0o700) }

// checkPrivate returns an error if somebody else could open what is in dir.
func checkPrivate(dir string, info fs.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot tell whose %s is", dir) // Safety net: every Unix has it.
	}
	if int64(stat.Uid) != int64(os.Geteuid()) {
		return fmt.Errorf("%s belongs to another user", dir)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 {
		return fmt.Errorf("%s has the permissions %04o, not 0700", dir, mode)
	}
	return nil
}

// restrict leaves the socket to this user, in case its directory is opened up later.
func restrict(socket string) error { return os.Chmod(socket, 0o600) }

func readableByAll(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().Perm()&0o004 != 0
}

package control

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/netlimit"
)

// maxSocketPath is the longest path of a socket that every system takes. macOS has the
// shortest limit.
const maxSocketPath = 103

// SocketPath returns the path of the socket that cfg asks for.
func SocketPath(cfg config.Control) (string, error) {
	path := cfg.Socket
	if path == "" {
		dir, err := userDir()
		if err != nil { // Only on Windows, without %LocalAppData%.
			return "", fmt.Errorf("find a directory for the socket, set control.socket: %w", err)
		}
		path = filepath.Join(dir, "control.sock")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("control.socket: %w", err) // Safety net: the working directory is gone.
	}
	if len(path) > maxSocketPath {
		return "", fmt.Errorf("the path of a socket can have at most %d characters, set a shorter control.socket than %s", maxSocketPath, path)
	}
	return path, nil
}

// checkDirectory returns an error if anybody but this user could have put a socket at path.
func checkDirectory(path string) error {
	dir := filepath.Dir(path)
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("control.socket: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("control.socket: %s is not a directory", dir)
	}
	if err := checkPrivate(dir, info); err != nil {
		return fmt.Errorf("control.socket needs a directory that only the user of Blitz can open: %w", err)
	}
	return nil
}

// checkClient is checkDirectory for a client that runs as the user uid. The default path
// can be one that others can guess and take first. Root may control the Blitz of a
// service user, at a path that somebody has configured. No user of Windows is root.
func checkClient(cfg config.Control, path string, uid int) error {
	if uid == 0 && cfg.Socket != "" {
		return nil
	}
	err := checkDirectory(path)
	if missing := (*fs.PathError)(nil); errors.As(err, &missing) {
		return fmt.Errorf("%w at %s: %w", ErrUnreachable, path, missing)
	}
	return err
}

// listenSocket listens at path. A socket exists for a moment with the permissions that
// the umask leaves, before anybody could restrict it. It is therefore the directory that
// keeps other users out, from before the socket exists.
func listenSocket(ctx context.Context, path string) (net.Listener, error) {
	if err := makePrivate(filepath.Dir(path)); err != nil {
		return nil, fmt.Errorf("create the directory of control.socket: %w", err)
	}
	if err := checkDirectory(path); err != nil {
		return nil, err
	}
	unlock, err := lockSocket(path)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := removeStale(ctx, path); err != nil {
		return nil, err
	}
	l, err := new(net.ListenConfig).Listen(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if err := restrict(path); err != nil {
		_ = l.Close()
		return nil, fmt.Errorf("restrict the socket: %w", err) // Safety net: it is this user's.
	}
	return netlimit.Listener(l, maxConnections), nil
}

// lockSocket keeps other starts away from path until the returned function is called. A
// socket refuses connections until its owner listens, and after a crash. So two starts at
// once could each take the other's new socket for a stale one and remove it. The system
// releases the lock when a process ends. The file stays, since removing it would let two
// processes lock two files of one name.
func lockSocket(path string) (unlock func(), err error) {
	file, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- the user's own path
	if err != nil {
		return nil, fmt.Errorf("control.socket: %w", err)
	}
	if err := tryLock(file); err != nil {
		_ = file.Close()
		if errors.Is(err, errLocked) {
			return nil, fmt.Errorf("another process is starting at %s, probably another Blitz. Give this one its own control.socket", path)
		}
		return nil, fmt.Errorf("lock control.socket: %w", err) // Safety net: a file system without locks.
	}
	return func() { _ = file.Close() }, nil
}

// removeStale removes a socket that a crash has left behind. It leaves everything else
// alone, and also a socket that may still have somebody who answers.
func removeStale(ctx context.Context, path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("control.socket: %w", err) // Safety net: the directory is this user's.
	}
	if info.Mode()&fs.ModeSocket == 0 {
		return fmt.Errorf("control.socket: %s exists and is not a socket", path)
	}
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("another process answers at %s, probably another Blitz. Give this one its own control.socket", path)
	}
	if !errors.Is(err, errRefusedConnection) {
		return fmt.Errorf("find out whether somebody uses %s: %w", path, err)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove the socket that an earlier run left: %w", err) // Safety net, as above.
	}
	return nil
}

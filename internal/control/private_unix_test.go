//go:build !windows

package control

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/observiq/blitz/internal/config"
)

// TestSocketIsPrivate pins that nobody else can open the socket, whatever the umask is.
func TestSocketIsPrivate(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	cfg, _ := serve(t, newRun(), socketConfig(t))
	info, err := os.Lstat(cfg.Socket)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	info, err = os.Lstat(filepath.Dir(cfg.Socket))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

func TestSocketNeedsAPrivateDirectory(t *testing.T) {
	for _, mode := range []os.FileMode{0o755, 0o710, 0o701, 0o777} {
		cfg := socketConfig(t)
		dir := filepath.Dir(cfg.Socket)
		require.NoError(t, os.Mkdir(dir, 0o700))
		require.NoError(t, os.Chmod(dir, mode)) // #nosec G302 -- the point of the test
		_, err := Listen(context.Background(), cfg, zap.NewNop())
		require.ErrorContains(t, err, "not 0700")
		require.NoFileExists(t, cfg.Socket)
	}

	cfg := socketConfig(t)
	target := cfg.Socket + "-target"
	require.NoError(t, os.MkdirAll(target, 0o700))
	link := filepath.Join(filepath.Dir(cfg.Socket), "link")
	require.NoError(t, os.Symlink(target, link))
	cfg.Socket = filepath.Join(link, "c.sock")
	_, err := Listen(context.Background(), cfg, zap.NewNop())
	require.ErrorContains(t, err, "is not a directory")

	if os.Geteuid() != 0 {
		info, err := os.Lstat("/")
		require.NoError(t, err)
		require.EqualError(t, checkPrivate("/", info), "/ belongs to another user")
	}
}

// TestClientNeedsAPrivateDirectory pins that the client sends nothing to a socket that
// another user could have put there.
func TestClientNeedsAPrivateDirectory(t *testing.T) {
	cfg, _ := serve(t, newRun(), socketConfig(t))
	dir := filepath.Dir(cfg.Socket)
	require.NoError(t, os.Chmod(dir, 0o755)) // #nosec G302 -- the point of the test
	_, err := NewClient(context.Background(), cfg, zap.NewNop())
	if os.Geteuid() != 0 {
		require.ErrorContains(t, err, "control.socket needs a directory that only the user of Blitz can open: "+dir+" has the permissions 0755, not 0700")
		require.NotErrorIs(t, err, ErrUnreachable)
	}
	require.NoError(t, os.Chmod(dir, 0o700)) // #nosec G302 -- a directory
	_, err = client(t, cfg).Status(context.Background())
	require.NoError(t, err)

	link := dir + "-link"
	require.NoError(t, os.Symlink(dir, link))
	linked := cfg
	linked.Socket = filepath.Join(link, "c.sock")
	require.ErrorContains(t, checkClient(linked, linked.Socket, 1000), "is not a directory")

	// Without a directory, no Blitz is there. The error names the path.
	_, err = NewClient(context.Background(), socketConfig(t), zap.NewNop())
	require.ErrorIs(t, err, ErrUnreachable)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.ErrorContains(t, err, "c.sock")
}

// TestRootMayControlOthers pins that root reaches the Blitz of a service user, but only
// at a path that somebody has configured.
func TestRootMayControlOthers(t *testing.T) {
	cfg := socketConfig(t)
	dir := filepath.Dir(cfg.Socket)
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o755)) // #nosec G302 -- the point of the test
	require.NoError(t, checkClient(cfg, cfg.Socket, 0))
	require.ErrorContains(t, checkClient(cfg, cfg.Socket, 1000), "not 0700")
	require.ErrorContains(t, checkClient(config.Control{Transport: "socket"}, cfg.Socket, 0), "not 0700")
}

func TestDefaultDirectory(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/7")
	path, err := SocketPath(config.Control{})
	require.NoError(t, err)
	require.Equal(t, "/run/user/7/blitz/control.sock", path)
	for _, unusable := range []string{"", "relative"} {
		t.Setenv("XDG_RUNTIME_DIR", unusable)
		path, err = SocketPath(config.Control{})
		require.NoError(t, err)
		require.Equal(t, filepath.Join(os.TempDir(), "blitz-"+strconv.Itoa(os.Geteuid()), "control.sock"), path)
	}
}

func TestTokenThatEverybodyCanRead(t *testing.T) {
	for mode, warnings := range map[os.FileMode]int{0o600: 0, 0o640: 0, 0o644: 1} {
		file := writeFile(t, token)
		require.NoError(t, os.Chmod(file, mode)) // #nosec G302 -- the point of the test
		core, logs := observer.New(zap.WarnLevel)
		_, err := readToken(config.Control{TokenFile: file}, zap.New(core))
		require.NoError(t, err)
		require.Equal(t, warnings, logs.Len())
	}
}

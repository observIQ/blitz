//go:build !windows

package plugins

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	me       = 1000
	somebody = 1001
)

// ownedFinder is a finder run by the user me. Everything belongs to root, apart
// from the paths in owners.
func ownedFinder(t *testing.T, root string, owners map[string]int) finder {
	t.Helper()
	f := testFinder(t, root)
	f.user = me
	f.owner = func(path string, _ fs.FileInfo) int { return owners[path] }
	return f
}

func chmod(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	require.NoError(t, os.Chmod(path, mode))
}

func TestFindFollowsLinks(t *testing.T) {
	root := tempDir(t)
	f := testFinder(t, root)
	target := program(t, root, "store", "acme-1.4")
	require.NoError(t, os.Symlink("../store/./acme-1.4", filepath.Join(root, "c", "relative")))
	require.NoError(t, os.Symlink(target, filepath.Join(root, "c", "absolute")))
	require.NoError(t, os.Symlink("relative", filepath.Join(root, "c", "twice")))
	require.NoError(t, os.Symlink("c", filepath.Join(root, "dir")))
	for _, name := range []string{"relative", "absolute", "twice"} {
		got, err := f.find(name, "")
		require.NoError(t, err)
		require.Equal(t, target, got, "the file that was checked is the one that runs")
	}
	f.configured = filepath.Join(root, "dir")
	got, err := f.find("relative", "")
	require.NoError(t, err)
	require.Equal(t, target, got, "the plugin directory can be a link too")

	program(t, f.installed, "gone")
	program(t, f.installed, "loop")
	require.NoError(t, os.Symlink("nothing", filepath.Join(root, "c", "gone")))
	require.NoError(t, os.Symlink("loop", filepath.Join(root, "c", "loop")))
	_, err = f.find("gone", "")
	require.ErrorContains(t, err, "nothing: no such file", "a broken link is a match")
	_, err = f.find("loop", "")
	require.ErrorContains(t, err, "too many links")
}

func TestFindWantsAnExecutable(t *testing.T) {
	f := testFinder(t, tempDir(t))
	path := program(t, f.configured, "acme")
	program(t, f.installed, "acme")
	chmod(t, path, 0o600)
	_, err := f.find("acme", "")
	require.ErrorContains(t, err, path+" is not executable")
}

func TestFindReportsADirectoryItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read every directory")
	}
	f := testFinder(t, tempDir(t))
	program(t, f.working, "acme")
	program(t, f.installed, "acme")
	chmod(t, f.working, 0)
	defer chmod(t, f.working, 0o700)
	_, err := f.find("acme", "")
	require.ErrorIs(t, err, fs.ErrPermission)
}

func TestFindRefusesWhatEveryoneCanWriteTo(t *testing.T) {
	const everyone = "every user can write to "
	t.Run("the program", func(t *testing.T) {
		f := testFinder(t, tempDir(t))
		path := program(t, f.configured, "acme")
		chmod(t, path, 0o777)
		_, err := f.find("acme", "")
		require.ErrorContains(t, err, everyone+path)
		_, err = f.find("acme", path)
		require.ErrorContains(t, err, everyone+path)
	})
	for name, pick := range map[string]func(finder) string{
		"the configured directory": func(f finder) string { return f.configured },
		"the working directory":    func(f finder) string { return f.working },
		"the installed directory":  func(f finder) string { return f.installed },
		"a directory above":        func(f finder) string { return filepath.Dir(f.installed) },
	} {
		t.Run(name, func(t *testing.T) {
			f := testFinder(t, tempDir(t))
			dir := pick(f)
			program(t, dir, "acme")
			if name == "a directory above" {
				program(t, f.installed, "acme")
			}
			chmod(t, dir, 0o777)
			_, err := f.find("acme", "")
			require.ErrorContains(t, err, everyone+dir)
		})
	}
	t.Run("a directory on the way of a link", func(t *testing.T) {
		root := tempDir(t)
		f := testFinder(t, root)
		target := program(t, root, "safe", "acme")
		open := filepath.Join(root, "open")
		require.NoError(t, os.Mkdir(open, 0o700))
		require.NoError(t, os.Symlink(target, filepath.Join(open, "hop")))
		require.NoError(t, os.Symlink(filepath.Join(open, "hop"), filepath.Join(f.configured, "acme")))
		chmod(t, open, 0o777)
		_, err := f.find("acme", "")
		require.ErrorContains(t, err, everyone+open)
	})
	t.Run("a group is trusted", func(t *testing.T) {
		f := testFinder(t, tempDir(t))
		path := program(t, f.configured, "acme")
		chmod(t, path, 0o775)
		chmod(t, f.configured, 0o775)
		_, err := f.find("acme", "")
		require.NoError(t, err)
	})
}

// TestFindInAStickyDirectory covers /tmp and its like, where everyone can create
// files and only the owner can replace them.
func TestFindInAStickyDirectory(t *testing.T) {
	for owner, allowed := range map[int]bool{0: true, me: true, somebody: false} {
		root := tempDir(t)
		owners := map[string]int{}
		f := ownedFinder(t, root, owners)
		path := program(t, f.configured, "acme")
		chmod(t, f.configured, 0o777|fs.ModeSticky)
		owners[path] = owner
		_, err := f.find("acme", "")
		if allowed {
			require.NoError(t, err, "owner %d", owner)
			continue
		}
		require.ErrorContains(t, err, path+" belongs to another user (ID 1001) and lies in "+f.configured)
	}
}

// TestFindTrustsTheWorkingDirectoryLess pins that a plugin in ./plugins/ has to
// belong to the user or to root. Unlike the other places, nobody chose it: Blitz
// may just have been started in the directory of another user.
func TestFindTrustsTheWorkingDirectoryLess(t *testing.T) {
	root := tempDir(t)
	var chain []string
	for dir := filepath.Join(root, "w", "acme"); dir != filepath.Dir(root); dir = filepath.Dir(dir) {
		chain = append(chain, dir)
	}
	require.Len(t, chain, 3)
	owners := map[string]int{}
	f := ownedFinder(t, root, owners)
	program(t, f.working, "acme")
	for _, path := range chain {
		owners[path] = me
		_, err := f.find("acme", "")
		require.NoError(t, err)
		owners[path] = somebody
		_, err = f.find("acme", "")
		require.ErrorContains(t, err, path+" belongs to another user (ID 1001)")
		require.ErrorContains(t, err, DirVariable, "the error says what to do instead")
		owners[path] = 0
	}

	owners[f.working], owners[filepath.Join(f.working, "acme")] = somebody, somebody
	_, err := f.find("acme", filepath.Join(f.working, "acme"))
	require.NoError(t, err, "a path is a choice")
	f.configured = f.working
	_, err = f.find("acme", "")
	require.NoError(t, err, "and so is the variable")
}

func TestOwnerIsReadFromTheFile(t *testing.T) {
	f, err := newFinder()
	require.NoError(t, err)
	path := program(t, tempDir(t), "acme")
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.Geteuid(), f.user)
	require.Equal(t, os.Geteuid(), f.owner(path, info))
}

package plugins

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/observiq/blitz/internal/plugintest"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) { plugintest.Main(m) }

// tempDir returns a directory without links in its path, so that paths compare.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.Chmod(dir, 0o700)) // #nosec G302 -- a directory
	return dir
}

// program writes a file that can be found, and returns its path.
func program(t *testing.T, elem ...string) string {
	t.Helper()
	path := filepath.Join(elem...)
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, nil, 0o700)) // #nosec G306 -- a program
	return path
}

// testFinder returns a finder with three plugin directories below root.
func testFinder(t *testing.T, root string) finder {
	t.Helper()
	f, err := newFinder()
	require.NoError(t, err)
	f.configured, f.working, f.installed = filepath.Join(root, "c"), filepath.Join(root, "w"), filepath.Join(root, "i")
	require.NoError(t, os.Mkdir(f.configured, 0o700))
	return f
}

func TestFindProbesInOrder(t *testing.T) {
	root := tempDir(t)
	f := testFinder(t, root)
	installed := program(t, f.installed, "acme")
	require.NoDirExists(t, f.working)
	for _, step := range []struct{ name, want string }{
		{"installed", installed},
		{"working", filepath.Join(f.working, filepath.Base(installed))},
		{"configured", filepath.Join(f.configured, filepath.Base(installed))},
	} {
		if step.want != installed {
			program(t, filepath.Dir(step.want), "acme")
		}
		got, err := f.find("acme", "")
		require.NoError(t, err, step.name)
		require.Equal(t, step.want, got, step.name)
	}

	elsewhere := program(t, root, "elsewhere", "other")
	got, err := f.find("acme", elsewhere)
	require.NoError(t, err)
	require.Equal(t, elsewhere, got, "a path skips the directories")
	_, err = f.find("acme", filepath.Join(root, "missing"))
	require.ErrorContains(t, err, "missing", "and does not fall back on them")
}

func TestFindSaysWhereItLooked(t *testing.T) {
	f := testFinder(t, tempDir(t))
	_, err := f.find("acme", "")
	require.ErrorContains(t, err, f.configured)
	require.ErrorContains(t, err, f.working)
	require.ErrorContains(t, err, f.installed)
	require.ErrorContains(t, err, `"acme`)

	f.configured = ""
	_, err = f.find("acme", "")
	require.ErrorContains(t, err, f.working)
	require.ErrorContains(t, err, DirVariable, "it is worth a hint when it is not set")
}

func TestFindRefusesABadPluginDirectory(t *testing.T) {
	root := tempDir(t)
	f := testFinder(t, root)
	program(t, f.installed, "acme")
	file := program(t, root, "file")
	for dir, want := range map[string]string{
		"plugins":                   "has to be an absolute path",
		filepath.Join(root, "none"): "none",
		file:                        "not a directory",
	} {
		f.configured = dir
		_, err := f.find("acme", "")
		require.ErrorContains(t, err, DirVariable, dir)
		require.ErrorContains(t, err, want, dir)
	}
}

// TestFindDoesNotSkipABadMatch pins that the first file with the right name
// decides. Going on to the next directory would run another program than the one
// the user sees first.
func TestFindDoesNotSkipABadMatch(t *testing.T) {
	f := testFinder(t, tempDir(t))
	installed := program(t, f.installed, "acme")
	require.NoError(t, os.Mkdir(filepath.Join(f.configured, filepath.Base(installed)), 0o700))
	_, err := f.find("acme", "")
	require.ErrorContains(t, err, "not a regular file")
	_, err = f.find("acme", f.installed+"/")
	require.Error(t, err)
}

func TestNewFinder(t *testing.T) {
	dir := tempDir(t)
	t.Chdir(dir)
	t.Setenv(DirVariable, "/some/where")
	f, err := newFinder()
	require.NoError(t, err)
	require.Equal(t, "/some/where", f.configured)
	require.Equal(t, filepath.Join(dir, "plugins"), f.working)
	if runtime.GOOS == "windows" {
		self, err := os.Executable()
		require.NoError(t, err)
		require.Equal(t, filepath.Join(filepath.Dir(self), "plugins"), f.installed)
		return
	}
	require.Equal(t, "/usr/share/blitz/plugins", f.installed)
}

func TestFileName(t *testing.T) {
	require.Equal(t, "acme", withExtension("acme", false))
	require.Equal(t, "acme.exe", withExtension("acme", true))
	require.Equal(t, `C:\x\acme.EXE`, withExtension(`C:\x\acme.EXE`, true))
	require.Equal(t, `C:\x\acme.bat.exe`, withExtension(`C:\x\acme.bat`, true), "Windows would run a script through its shell")
}

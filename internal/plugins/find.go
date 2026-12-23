package plugins

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

const (
	// DirVariable names the directory that is searched first for plugins.
	DirVariable = "BLITZ_PLUGIN_DIR"

	// dirName is the plugin directory in the working directory, and on Windows next
	// to blitz.exe.
	dirName      = "plugins"
	installedDir = "/usr/share/blitz/plugins"
)

// finder finds the programs of plugins.
type finder struct {
	configured string // the value of DirVariable
	working    string // the plugin directory in the working directory
	installed  string // the plugin directory of an installed Blitz
	user       int    // the user Blitz runs as, or -1 on Windows
	windows    bool
	owner      func(path string, info fs.FileInfo) int
}

func newFinder() (finder, error) {
	f := finder{
		configured: os.Getenv(DirVariable), installed: installedDir,
		user: os.Geteuid(), windows: runtime.GOOS == "windows", owner: ownerOf,
	}
	var err error
	if f.working, err = filepath.Abs(dirName); err != nil {
		return f, fmt.Errorf("find the working directory: %w", err) // Safety net: it was deleted.
	}
	if f.windows {
		// /usr/share would be a directory on the current drive that any user can
		// create. Who can write next to blitz.exe can replace Blitz itself.
		self, err := os.Executable()
		if err != nil {
			return f, fmt.Errorf("find the directory of Blitz: %w", err) // Safety net: Windows always knows it.
		}
		f.installed = filepath.Join(filepath.Dir(self), dirName)
	}
	return f, nil
}

// find returns the file to run for the plugin called name: the one at path, or
// without a path the first one called name in the plugin directories. A file that
// has the right name and cannot be used is an error. Going on to the next
// directory would run another program than the one the user put first.
//
// The result has no links in it, so what was checked is what runs, also after a
// restart.
func (f finder) find(name, path string) (string, error) {
	if path != "" {
		return f.check(withExtension(filepath.Clean(path), f.windows), false)
	}
	var dirs []string
	if f.configured != "" {
		if !filepath.IsAbs(f.configured) {
			return "", fmt.Errorf("%s is %q, but it has to be an absolute path", DirVariable, f.configured)
		}
		// Without this, a typing error would let the next directory take over.
		if info, err := os.Stat(f.configured); err != nil {
			return "", fmt.Errorf("%s: %w", DirVariable, err)
		} else if !info.IsDir() {
			return "", fmt.Errorf("%s: %s is not a directory", DirVariable, f.configured)
		}
		dirs = append(dirs, f.configured)
	}
	dirs = append(dirs, f.working, f.installed)

	file := withExtension(name, f.windows)
	for i, dir := range dirs {
		candidate := filepath.Join(dir, file)
		_, err := os.Lstat(candidate)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			return "", err
		}
		return f.check(candidate, i == len(dirs)-2)
	}
	hint := ""
	if f.configured == "" {
		hint = ". Set " + DirVariable + " to search another directory, or give the plugin a path"
	}
	return "", fmt.Errorf("there is no file %q in %s%s", file, strings.Join(dirs, ", "), hint)
}

// check returns the file that path leads to, if it can be run safely. byChance
// says that the working directory led to it, rather than a choice of the user.
func (f finder) check(path string, byChance bool) (string, error) {
	target, err := f.follow(path, byChance)
	if err != nil {
		if byChance {
			err = fmt.Errorf("%w. Blitz found it through the working directory: set %s or give the plugin a path to choose it",
				err, DirVariable)
		}
		return "", err
	}
	info, err := os.Lstat(target)
	if err != nil {
		return "", err // Safety net: it was there a moment ago.
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", target)
	}
	if !f.windows && info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%s is not executable", target)
	}
	return target, nil
}

// withExtension adds the extension that a program has on Windows. Other files that
// Windows can run, such as scripts, go through its shell, which would interpret
// the arguments.
func withExtension(path string, windows bool) string {
	if windows && !strings.EqualFold(filepath.Ext(path), ".exe") {
		path += ".exe"
	}
	return path
}

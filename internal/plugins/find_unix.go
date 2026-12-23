//go:build !windows

package plugins

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxLinks is how many links a path may go through, as in the Linux kernel.
const maxLinks = 40

func ownerOf(_ string, info fs.FileInfo) int {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(stat.Uid)
	}
	return -1 // Safety net: package os always returns a Stat_t.
}

// follow returns path without links. It takes one step at a time, as the system
// does, and refuses a path on which every user could put a program in place of
// this one: through a file or directory that all can write to, or through a new
// file in a shared directory such as /tmp. With strict, everything on the way also
// has to belong to this user or to root.
//
// A group that can write is trusted, since umask 002 is common. Access control
// lists beyond the mode are not looked at.
func (f finder) follow(path string, strict bool) (string, error) {
	const root = "/"
	at := root
	dir, err := os.Lstat(root)
	if err != nil {
		return "", err // Safety net: there always is one.
	}
	rest := strings.Split(path, root)
	for links := 0; len(rest) > 0; {
		step := rest[0]
		rest = rest[1:]
		switch step {
		case "", ".":
			continue
		case "..": // Only in the target of a link.
			at = filepath.Dir(at)
			if dir, err = os.Lstat(at); err != nil {
				return "", err // Safety net: the way down led through it.
			}
			continue
		}
		next := filepath.Join(at, step)
		info, err := os.Lstat(next)
		if err != nil {
			return "", err
		}
		if err := f.trust(at, dir, next, info, strict); err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			at, dir = next, info
			continue
		}
		if links++; links > maxLinks {
			return "", fmt.Errorf("%s goes through too many links", path)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err // Safety net: it was a link a moment ago.
		}
		if filepath.IsAbs(target) {
			at = root
			if dir, err = os.Lstat(root); err != nil {
				return "", err // Safety net, as above.
			}
		}
		rest = append(strings.Split(target, root), rest...)
	}
	if writableByAll(dir) {
		return "", errEveryone(at)
	}
	return at, nil
}

// trust checks one step on a path, from a directory to an entry of it.
func (f finder) trust(at string, dir fs.FileInfo, next string, entry fs.FileInfo, strict bool) error {
	shared := writableByAll(dir)
	if shared && dir.Mode()&fs.ModeSticky == 0 {
		return errEveryone(at)
	}
	owner := f.owner(next, entry)
	if owner == 0 || owner == f.user {
		return nil
	}
	if shared {
		return fmt.Errorf("%s belongs to another user (ID %d) and lies in %s, where every user can put files", next, owner, at)
	}
	if strict {
		return fmt.Errorf("%s belongs to another user (ID %d)", next, owner)
	}
	return nil
}

func writableByAll(info fs.FileInfo) bool { return info.Mode().Perm()&0o002 != 0 }

func errEveryone(path string) error {
	return errors.New("every user can write to " + path + ", and so could replace the plugin")
}

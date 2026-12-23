package plugins

import (
	"io/fs"
	"path/filepath"
)

func ownerOf(string, fs.FileInfo) int { return -1 }

// follow returns path without links. On Windows, permissions are access control
// lists, which Blitz does not check. docs/plugins.md says so.
func (f finder) follow(path string, _ bool) (string, error) { return filepath.EvalSymlinks(path) }

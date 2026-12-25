//go:build linux || darwin

package main

import "golang.org/x/sys/unix"

// freeSpace returns the bytes that are free for this user on the disk of dir. It is not
// known on every system.
func freeSpace(dir string) (free uint64, known bool) {
	var s unix.Statfs_t
	if unix.Statfs(dir, &s) != nil {
		return 0, false
	}
	return s.Bavail * uint64(s.Bsize), true // #nosec G115 -- a block size is positive
}

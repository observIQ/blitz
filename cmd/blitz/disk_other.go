//go:build !linux && !darwin && !windows

package main

// freeSpace does not know this system.
func freeSpace(string) (free uint64, known bool) { return 0, false }

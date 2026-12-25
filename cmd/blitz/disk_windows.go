package main

import "golang.org/x/sys/windows"

// freeSpace returns the bytes that are free for this user on the disk of dir. It is not
// known on every system.
func freeSpace(dir string) (free uint64, known bool) {
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, false
	}
	// Not in the return: Go leaves open whether it reads free before or after the call.
	err = windows.GetDiskFreeSpaceEx(path, &free, nil, nil)
	return free, err == nil
}

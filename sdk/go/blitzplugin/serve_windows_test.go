package blitzplugin_test

import (
	"os"

	"golang.org/x/sys/windows"
)

// These are what a C library, a child process or the runtime would write to.
var rawStdout, rawStderr = standard(windows.STD_OUTPUT_HANDLE), standard(windows.STD_ERROR_HANDLE)

func standard(which uint32) *os.File {
	handle, err := windows.GetStdHandle(which)
	if err != nil {
		panic(err)
	}
	return os.NewFile(uintptr(handle), "standard handle")
}

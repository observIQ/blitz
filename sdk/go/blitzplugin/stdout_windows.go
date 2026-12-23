package blitzplugin

import "golang.org/x/sys/windows"

// divertStdout points the standard output at the standard error for what looks it
// up from now on. os.Stdout keeps the real one, for the line that go-plugin begins
// with.
func divertStdout() error {
	stderr, err := windows.GetStdHandle(windows.STD_ERROR_HANDLE)
	if err != nil {
		return err
	}
	return windows.SetStdHandle(windows.STD_OUTPUT_HANDLE, stderr)
}

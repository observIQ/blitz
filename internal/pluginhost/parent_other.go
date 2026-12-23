//go:build unix && !linux && !freebsd

package pluginhost

import "syscall"

// dieWithParent does nothing, since this system has nothing for it. A plugin
// notices the end of the host by its standard input closing.
func dieWithParent(*syscall.SysProcAttr) {}

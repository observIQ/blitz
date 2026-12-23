//go:build linux || freebsd

package pluginhost

import "syscall"

// dieWithParent has the system kill the plugin when the host dies without
// stopping it. On Linux "the host" means the thread that started the plugin, so
// that thread has to live as long as the plugin does.
func dieWithParent(attr *syscall.SysProcAttr) {
	attr.Pdeathsig = syscall.SIGKILL
}

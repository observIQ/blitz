package pluginhost

import (
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

func init() {
	// The system keeps the signal for each thread, and that for the death of the parent
	// belongs to the first one. So main has to stay on it.
	runtime.LockOSThread()
	ignoreParentDeath = func() { must(unix.Prctl(unix.PR_SET_PDEATHSIG, 0, 0, 0, 0)) }
}

// On macOS nothing but standard input tells a plugin that Blitz died before it
// connected. Here the plugin gives up the help it has on Linux.
func TestPluginNoticesTheDeathOfAHostThatNeverConnected(t *testing.T) {
	h := killHostOnce(t, "handshake=unfinished", "1 still loading")
	h.eventuallyNoted("1 stdin closed")
}

//go:build unix

package blitzplugin_test

import (
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These are what a C library, a child process or the runtime would write to.
var rawStdout, rawStderr = os.NewFile(1, "descriptor 1"), os.NewFile(2, "descriptor 2")

func TestSignals(t *testing.T) {
	p := spawn(t, "serve")
	p.initialize(t, "")
	require.NoError(t, p.Start())
	// A Ctrl-C in the terminal of Blitz is not for its plugins.
	require.NoError(t, p.cmd.Process.Signal(os.Interrupt))
	_, err := p.Produce(0)
	require.NoError(t, err)
	assert.Eventually(t, func() bool {
		return strings.Contains(p.stderr.String(), "plugin received interrupt signal, ignoring")
	}, patience, tick)
	require.NoError(t, p.cmd.Process.Signal(syscall.SIGTERM))
	p.assertExit(t)
	assert.False(t, p.has("running"))
}

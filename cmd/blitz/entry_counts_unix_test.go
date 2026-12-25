//go:build !windows

package main

// These tests restart the counts with SIGUSR1, which Windows does not have.

import (
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// startEntries starts blitz with a generators: list, and returns the path of its output.
func startEntries(t *testing.T, onFinish, entries string) (*process, string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out.log")
	return startBlitz(t, writeConfig(t, fmt.Sprintf(`onFinish: %s
generators:
%s
output: {type: file, file: {path: '%s'}}
metrics: {port: %d}
`, onFinish, entries, out, freePort(t)))), out
}

// TestSignalRestartsEveryEntry pins that an idle run delivers the count of every
// entry again.
func TestSignalRestartsEveryEntry(t *testing.T) {
	p, out := startEntries(t, "idle", threeEntries)
	for round := 1; round <= 3; round++ {
		require.Eventually(t, func() bool {
			return strings.Count(p.output(t), "Generation count reached, idling") == round
		}, coordinationWait, 10*time.Millisecond)
		require.Equal(t, map[string]int{"json": 60 * round, "nginx": 7 * round, "postgres": 150 * round}, recordsIn(t, out))
		if round < 3 {
			require.NoError(t, p.cmd.Process.Signal(syscall.SIGUSR1))
		}
	}
	p.stop(t)
}

// TestSignalRestartsAnEntryThatHasFinished pins that a restart in the middle of a run
// is one for all entries, those that already had their count too.
func TestSignalRestartsAnEntryThatHasFinished(t *testing.T) {
	p, out := startEntries(t, "exit", `  - {type: nginx, count: 7, nginx: {workers: 1, rate: 1ms}}
  - {type: postgres, count: 100, postgres: {workers: 1, rate: 20ms}}
  - {type: json, count: 3, json: {workers: 1, rate: 1ms}}
`)
	var before map[string]int
	require.Eventually(t, func() bool {
		before = recordsIn(t, out)
		return before["nginx"] == 7 && before["json"] == 3 && before["postgres"] > 5
	}, coordinationWait, 5*time.Millisecond)
	require.Less(t, before["postgres"], 100)
	require.NoError(t, p.cmd.Process.Signal(syscall.SIGUSR1))
	select {
	case err := <-p.exited:
		require.NoError(t, err, p.output(t))
	case <-time.After(coordinationWait):
		require.Fail(t, "blitz did not exit", p.output(t))
	}
	after := recordsIn(t, out)
	require.Equal(t, 14, after["nginx"])
	require.Equal(t, 6, after["json"])
	require.GreaterOrEqual(t, after["postgres"], 100+before["postgres"], "it starts over too")
}

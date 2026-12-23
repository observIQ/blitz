package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestSDKFollowers has a Go and a Lua plugin follow two instances of blitz. Each answers
// its first change with an error that it does not handle, and gets it again.
func TestSDKFollowers(t *testing.T) {
	t.Run("go", func(t *testing.T) {
		program := buildProgram(t, "../../sdk/go/blitzplugin/testdata/follower", filepath.Join(t.TempDir(), "follower"))
		runFollowers(t, fmt.Sprintf("    path: '%s'\n", program))
	})
	t.Run("lua", func(t *testing.T) {
		runner := buildProgram(t, "../../sdk/lua/cmd/blitz-lua", filepath.Join(t.TempDir(), "blitz-lua"))
		script, err := filepath.Abs("../../sdk/lua/luaplugin/testdata/follower.lua")
		require.NoError(t, err)
		runFollowers(t, fmt.Sprintf("    path: '%s'\n    args: ['%s']\n", runner, script))
	})
}

// runFollowers starts the plugin with more lines for its entry.
func runFollowers(t *testing.T, more string) {
	t.Helper()
	servers := startNATS(t).ClientURL()
	start := func(instance string) (stop func(), logged func(string)) {
		dir := t.TempDir()
		config := fmt.Sprintf(`output: {type: stdout}
coordination:
  simulation: sim
  instance: %s
  environmentProvider: a
  heartbeatInterval: 100ms
  memberTimeout: 2s
plugins:
  - name: follower
    rate: 10ms
%s`, instance, more)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(config), 0o600))
		self, err := os.Executable()
		require.NoError(t, err)
		output, err := os.Create(filepath.Join(dir, "output"))
		require.NoError(t, err)
		cmd := exec.Command(self, "--config", "config.yaml", "--metrics-port", strconv.Itoa(freePort(t))) // #nosec G204 -- the test itself
		cmd.Dir, cmd.Stdout, cmd.Stderr = dir, output, output
		cmd.Env = append(os.Environ(), runMainEnv+"=1", "BLITZ_COORDINATION_SERVERS="+servers, "BLITZ_COORDINATION_TOKEN="+coordinationToken)
		require.NoError(t, cmd.Start())
		stopped := false
		stop = func() {
			if !stopped {
				stopped = true
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				_ = output.Close()
			}
		}
		t.Cleanup(stop)
		return stop, func(line string) {
			t.Helper()
			require.Eventually(t, func() bool {
				data, err := os.ReadFile(output.Name())
				return err == nil && strings.Contains(string(data), line+"\n")
			}, patience, tick, "%s does not log %q", instance, line)
		}
	}

	_, logged := start("a")
	logged("instance=a peers= changes=")
	stop, loggedToo := start("b")
	loggedToo("instance=b peers=a changes=")
	logged("instance=a peers= changes=2")
	logged("instance=a peers=b changes=2,2")
	stop()
	logged("instance=a peers= changes=2,2,3")
}

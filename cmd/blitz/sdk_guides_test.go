package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/stretchr/testify/require"
)

// TestSDKGuides runs the examples of the Go and Lua SDKs as their guides say: the same
// place for the program, and the same configuration. Python has its test in sdk/python.
func TestSDKGuides(t *testing.T) {
	sdk, err := filepath.Abs("../../sdk")
	require.NoError(t, err)
	t.Run("go", func(t *testing.T) {
		dir := t.TempDir()
		buildProgram(t, "../../sdk/go/examples/doorbadges", filepath.Join(dir, "plugins", "door-badges"))
		runGuide(t, dir, filepath.Join(sdk, "go", "README.md"))
	})
	t.Run("lua", func(t *testing.T) {
		dir := t.TempDir()
		runner := buildProgram(t, "../../sdk/lua/cmd/blitz-lua", filepath.Join(dir, "blitz-lua"))
		runGuide(t, dir, filepath.Join(sdk, "lua", "README.md"),
			"/usr/bin/blitz-lua", runner,
			"/etc/blitz/plugins/door-badges.lua", filepath.Join(sdk, "lua", "examples", "door-badges.lua"))
	})
}

func buildProgram(t *testing.T, source, path string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	out, err := exec.CommandContext(t.Context(), "go", "build", "-o", path, source).CombinedOutput() // #nosec G204 -- constants
	require.NoError(t, err, string(out))
	return path
}

// runGuide starts the blitz command in dir with the configuration of the guide,
// and expects the lines of the example in its output. Each path that the guide has is
// replaced with the one after it.
func runGuide(t *testing.T, dir, guide string, paths ...string) {
	t.Helper()
	text, err := os.ReadFile(guide) // #nosec G304 -- constants
	require.NoError(t, err)
	config := regexp.MustCompile("(?s)```yaml\n(plugins:.*?)```").FindSubmatch(text)
	require.NotNil(t, config)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(strings.NewReplacer(paths...).Replace(string(config[1]))), 0o600))

	output, err := runCommand(t, dir)
	require.NoError(t, err, output)
	lines := regexp.MustCompile(`(?m)^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ badge accepted user=\S+ door=pharmacy$`).FindAllString(output, -1)
	require.Len(t, lines, 2, output)
}

// runCommand runs the blitz command with the config.yaml in dir, and returns what it
// prints. It ends after two records, unless args say something else.
func runCommand(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	if len(args) == 0 {
		args = []string{"--generator-count", "2"}
	}
	// The port for metrics in the configuration may be taken.
	args = append([]string{"--config", "config.yaml", "--metrics-port", strconv.Itoa(freePort(t))}, args...)
	cmd := exec.CommandContext(t.Context(), self, args...) // #nosec G204 -- the test itself
	cmd.Dir, cmd.Env = dir, append(os.Environ(), runMainEnv+"=1")
	output, err := cmd.CombinedOutput()
	return string(output), err
}

// TestSDKContributors has a Go and a Lua plugin add a user to the simulated environment
// and replace all hostnames. Each plugin logs both from the environment it gets back.
func TestSDKContributors(t *testing.T) {
	t.Run("go", func(t *testing.T) {
		dir := t.TempDir()
		buildProgram(t, "../../sdk/go/blitzplugin/testdata/contributor", filepath.Join(dir, "plugins", "contributor"))
		runContributor(t, dir, "")
	})
	t.Run("lua", func(t *testing.T) {
		dir := t.TempDir()
		runner := buildProgram(t, "../../sdk/lua/cmd/blitz-lua", filepath.Join(dir, "blitz-lua"))
		script, err := filepath.Abs("../../sdk/lua/luaplugin/testdata/contributor.lua")
		require.NoError(t, err)
		runContributor(t, dir, fmt.Sprintf("    path: '%s'\n    args: ['%s']\n", runner, script))
	})
}

// runContributor starts the plugin with more lines for its entry.
func runContributor(t *testing.T, dir, more string) {
	t.Helper()
	// The user has a UPN, which needs a domain.
	config := "output: {type: stdout}\nenvironment: {domain_name: example.com}\nplugins:\n  - name: contributor\n    seed: 7\n    rate: 10ms\n" + more
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(config), 0o600))
	output, err := runCommand(t, dir)
	require.Error(t, err, output)
	require.Contains(t, output, "    datagen: [naming.hostname]", "replacing needs the user")

	require.NoError(t, os.WriteFile(path, []byte(config+"    datagen: [naming.hostname]\n"), 0o600))
	output, err = runCommand(t, dir)
	require.NoError(t, err, output)
	lines := regexp.MustCompile("(?m)^contributed .*$").FindAllString(output, -1)
	require.Len(t, lines, 2, output)
	require.Contains(t, lines[0], " user=svc-pump")
	require.Greater(t, strings.Count(lines[0], " user="), 1, "the built-in users stay")
	hosts := regexp.MustCompile(` host=(\S+)`).FindAllStringSubmatch(lines[0], -1)
	require.NotEmpty(t, hosts)
	for i, host := range hosts {
		require.Equal(t, fmt.Sprintf("m%d-%d", i, blitzplugin.DeriveRandom(7, uint64(i)).Below(1000)), host[1]) // #nosec G115 -- not negative
	}
}

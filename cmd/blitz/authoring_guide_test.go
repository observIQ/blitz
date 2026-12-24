package main

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const authoringGuide = "../../docs/PLUGIN_AUTHORING.md"

// guideBlocks returns the code blocks of a language in the guide for authors.
func guideBlocks(t *testing.T, language string) []string {
	t.Helper()
	guide, err := os.ReadFile(authoringGuide)
	require.NoError(t, err)
	var blocks []string
	for _, block := range regexp.MustCompile("(?s)```"+language+"\n(.*?)```").FindAllStringSubmatch(string(guide), -1) {
		blocks = append(blocks, block[1])
	}
	return blocks
}

// buildFromGuide runs the go build commands of the guide for the given programs. They
// write to dir and not to the repository.
func buildFromGuide(t *testing.T, dir string, programs ...string) {
	t.Helper()
	commands := regexp.MustCompile(`(?m)^go build -o (\S+) (\S+)$`).FindAllStringSubmatch(strings.Join(guideBlocks(t, "sh"), ""), -1)
	for _, program := range programs {
		i := slices.IndexFunc(commands, func(c []string) bool { return c[1] == program })
		require.GreaterOrEqual(t, i, 0, "the guide does not build %s", program)
		buildProgram(t, filepath.Join("..", "..", commands[i][2]), filepath.Join(dir, filepath.FromSlash(program)))
	}
}

// TestAuthoringGuide follows docs/PLUGIN_AUTHORING.md. The Python part has its test in
// sdk/python/tests.
func TestAuthoringGuide(t *testing.T) {
	configs := guideBlocks(t, "yaml")
	require.Len(t, configs, 3)
	badge := regexp.MustCompile(`(?m)^\S+Z (badge accepted user=\S+ door=(\S+))$`)
	run := func(t *testing.T, dir, config string) [][]string {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(config), 0o600))
		output, err := runCommand(t, dir, "--generator-count", "5")
		require.NoError(t, err, output)
		lines := badge.FindAllStringSubmatch(output, -1)
		require.Len(t, lines, 5, output)
		return lines
	}

	t.Run("first plugin", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		buildFromGuide(t, dir, "plugins/door-badges")
		for _, line := range run(t, dir, configs[0]) {
			require.Contains(t, []string{"lobby", "pharmacy"}, line[2])
		}
		require.Regexp(t, badge, guideBlocks(t, "text")[0])
	})

	t.Run("the same run twice", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		buildFromGuide(t, dir, "plugins/door-badges")
		first, second := run(t, dir, configs[1]), run(t, dir, configs[1])
		for i := range first {
			require.Equal(t, first[i][1], second[i][1])
		}
	})

	t.Run("two instances", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		buildFromGuide(t, dir, "plugins/heartbeats", "plugins/site-names")
		config := strings.Replace(configs[2], "nats://localhost:4222", startNATS(t).ClientURL(), 1)
		require.NotEqual(t, configs[2], config)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "mesh.yaml"), []byte(config), 0o600))

		commands := regexp.MustCompile(`(?m)^\./blitz (--config mesh\.yaml.*)$`).FindAllStringSubmatch(strings.Join(guideBlocks(t, "sh"), ""), -1)
		require.Len(t, commands, 2)
		var outputs []string
		for i, command := range commands {
			outputs = append(outputs, filepath.Join(dir, fmt.Sprint("output-", i)))
			startInstance(t, dir, outputs[i], strings.Fields(command[1]))
		}
		heartbeat := regexp.MustCompile(`(?m)^heartbeat of (\S+)$`)
		for _, output := range outputs {
			require.Eventually(t, func() bool {
				data, err := os.ReadFile(output)
				return err == nil && strings.Count(string(data), "heartbeat of ") > 100
			}, patience, tick)
		}
		hosts := map[string]string{} // the output that a host is in
		for _, output := range outputs {
			data, err := os.ReadFile(output)
			require.NoError(t, err)
			for _, line := range heartbeat.FindAllStringSubmatch(string(data), -1) {
				require.Regexp(t, `^chi-[a-z]+-\d{4}$`, line[1], "both instances have the names of the plugin")
				if other, found := hosts[line[1]]; found {
					require.Equal(t, other, output, "both instances describe %s", line[1])
				}
				hosts[line[1]] = output
			}
		}
	})
}

// startInstance runs blitz in dir until the end of the test.
func startInstance(t *testing.T, dir, output string, args []string) {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	file, err := os.Create(output) // #nosec G304 -- in a temporary directory
	require.NoError(t, err)
	// The ports of the guide may be taken.
	cmd := exec.Command(self, append(args, "--metrics-port", fmt.Sprint(freePort(t)))...) // #nosec G204 -- the test itself
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, file, file
	cmd.Env = append(os.Environ(), runMainEnv+"=1", "BLITZ_COORDINATION_TOKEN="+coordinationToken)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = file.Close()
	})
}

// The Go code in the guide is part of an example that is built and tested.
func TestAuthoringGuideShowsRealCode(t *testing.T) {
	var sources strings.Builder
	require.NoError(t, filepath.WalkDir("../../sdk/go/examples", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".go" {
			return err
		}
		data, err := os.ReadFile(path) // #nosec G304 G122 -- the repository
		sources.Write(data)
		return err
	}))
	blocks := guideBlocks(t, "go")
	require.NotEmpty(t, blocks)
	for _, block := range blocks {
		require.Contains(t, sources.String(), block)
	}
}

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const sitePlugin = "../../sdk/go/examples/sitenames"

// TestSiteNames follows the guide of the plugin that replaces the hostnames: with the
// plugin, again, with the other way to allow it, and without it.
func TestSiteNames(t *testing.T) {
	dir := t.TempDir()
	buildProgram(t, sitePlugin, filepath.Join(dir, "plugins", "site-names"))
	guide, err := os.ReadFile(filepath.Join(sitePlugin, "README.md"))
	require.NoError(t, err)
	blocks := regexp.MustCompile("(?s)```yaml\n(plugins:.*?)```").FindAllStringSubmatch(string(guide), -1)
	require.Len(t, blocks, 2)
	config := blocks[0][1]
	plugins, rest, found := strings.Cut(config, "environment:\n")
	require.True(t, found)
	rest = "environment:\n  counts: {systems: 1500}\n" + rest

	_, output := hostsOf(t, dir, plugins+rest)
	require.Contains(t, output, `"because":"datagen lists the surface"`)
	named, _ := hostsOf(t, dir, config)
	require.Len(t, named, 2, "the guide has two generators")
	for _, host := range named {
		require.Regexp(t, `^chi-(fw|srv)-\d{4}$`, host)
		require.Contains(t, string(guide), "`"+host, "the guide says which names to expect")
	}
	again, _ := hostsOf(t, dir, config)
	require.Equal(t, named, again)

	preferred, output := hostsOf(t, dir, blocks[1][1]+"    config: {site: chi}\n"+strings.TrimPrefix(config, plugins))
	require.Contains(t, output, `"because":"priority is 10"`)
	require.Equal(t, named, preferred)

	builtIn, output := hostsOf(t, dir, strings.TrimPrefix(config, plugins))
	require.NotContains(t, output, "site-names")
	require.Len(t, builtIn, 2)
	for _, host := range builtIn {
		require.NotRegexp(t, `^[a-z0-9]{1,5}-[a-z]+-\d{4}$`, host)
	}
}

// hostsOf runs blitz and returns the machines that its log lines are about.
func hostsOf(t *testing.T, dir, config string) ([]string, string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(config), 0o600))
	output, err := runCommand(t, dir, "--generator-count", "6") // enough for both generators to have a turn
	require.NoError(t, err, output)
	var hosts []string
	for _, line := range regexp.MustCompile(`(?m)<Computer>([^.<]+)|^\w{3} [ \d]\d [\d:]{8} ([^. ]+)`).FindAllStringSubmatch(output, -1) {
		hosts = append(hosts, line[1]+line[2])
	}
	slices.Sort(hosts)
	return slices.Compact(hosts), output
}

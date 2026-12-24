package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReadmeListsEveryType pins that the README lists every generator and
// output type the CLI accepts, each linked to a doc page that exists.
func TestReadmeListsEveryType(t *testing.T) {
	root := filepath.Join("..", "..")
	readme, err := os.ReadFile(filepath.Join(root, "README.md"))
	require.NoError(t, err)

	for kind, field := range map[string]string{"generator": "generator.type", "output": "output.type"} {
		types := fieldChoices(t, field)
		require.NotEmpty(t, types, "%s usage lists its types", field)
		for _, typ := range types {
			page := "docs/" + kind + "/" + typ + ".md"
			entry := "**[" + typ + "](https://github.com/observiq/blitz/blob/main/" + page + ")**"
			assert.Contains(t, string(readme), entry, "README lists %s %q linked to %s", kind, typ, page)
			assert.FileExists(t, filepath.Join(root, page))
		}
	}
}

// TestDocsLinkTheGuideForPluginAuthors pins that whoever looks for a generator that
// Blitz does not have finds out how to write one, on every page about generators.
func TestDocsLinkTheGuideForPluginAuthors(t *testing.T) {
	root := filepath.Join("..", "..")
	require.FileExists(t, filepath.Join(root, "docs", "PLUGIN_AUTHORING.md"))
	links := map[string]string{
		filepath.Join(root, "README.md"):        "(/docs/PLUGIN_AUTHORING.md)",
		filepath.Join(root, "docs", "embed.md"): "(PLUGIN_AUTHORING.md)",
	}
	pages, err := filepath.Glob(filepath.Join(root, "docs", "generator", "*.md"))
	require.NoError(t, err)
	require.NotEmpty(t, pages)
	for _, page := range pages {
		links[page] = "(../PLUGIN_AUTHORING.md)"
	}
	for page, link := range links {
		text, err := os.ReadFile(page) // #nosec G304 -- the repository
		require.NoError(t, err)
		assert.Contains(t, string(text), link, page)
	}
}

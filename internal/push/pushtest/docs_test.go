package pushtest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestTheGuideShowsTheRealCode keeps the example in docs/push.md the same as the code that
// passes the contract.
func TestTheGuideShowsTheRealCode(t *testing.T) {
	guide, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "push.md"))
	require.NoError(t, err)
	code, err := os.ReadFile("lengthprefixed.go")
	require.NoError(t, err)
	blocks := regexp.MustCompile("(?s)```go\n(.*?)```").FindAllSubmatch(guide, -1)
	require.NotEmpty(t, blocks)
	for _, block := range blocks {
		require.True(t, strings.Contains(string(code), string(block[1])), "not in lengthprefixed.go:\n%s", block[1])
	}
}

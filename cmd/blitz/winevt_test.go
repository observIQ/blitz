package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRunStartsTheDeprecatedWinevt pins that the command still runs winevt, alone and
// in a list, and warns about it.
func TestRunStartsTheDeprecatedWinevt(t *testing.T) {
	for name, source := range map[string]string{
		"alone":  "generator: {type: winevt, count: 5, winevt: {workers: 2, rate: 1ms}}",
		"listed": "generators: [{type: winevt, count: 5, winevt: {workers: 1, rate: 1ms}}]",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			out, log := filepath.Join(dir, "out.log"), filepath.Join(dir, "blitz.log")
			port := freePort(t)
			path := filepath.Join(dir, "blitz.yaml")
			require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, `
%s
output: {type: file, file: {path: '%s'}}
metrics: {port: %d}
logging: {type: file, file: {path: '%s'}}
`, source, out, port, log), 0o600))
			origFile := configFile
			t.Cleanup(func() { configFile = origFile })
			configFile = path

			runEnds(t)
			got, err := os.ReadFile(out) // #nosec G304 -- test temp file
			require.NoError(t, err)
			require.Equal(t, 5, strings.Count(string(got), "<Event xmlns="))
			logged, err := os.ReadFile(log) // #nosec G304 -- test temp file
			require.NoError(t, err)
			require.Contains(t, string(logged), "DEPRECATED: the `winevt` generator")
		})
	}
}

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRunGivesSameTypeEntriesTheirOwnHosts pins the CLI's per-entry ordinals:
// two generators: entries of one type each describe their own host.
func TestRunGivesSameTypeEntriesTheirOwnHosts(t *testing.T) {
	require.Len(t, runTwoJSONEntries(t, ""), 2, "each json entry describes its own host")
}

// TestRunPlacesEntriesOnOneMachine pins that the CLI honors machine: two
// entries placed together describe one host.
func TestRunPlacesEntriesOnOneMachine(t *testing.T) {
	require.Len(t, runTwoJSONEntries(t, "app-1"), 1, "placed entries describe one host")
}

// TestRunRejectsAnImpossiblePlacement pins that the CLI refuses to start on a
// placement no machine can satisfy.
func TestRunRejectsAnImpossiblePlacement(t *testing.T) {
	origFile := configFile
	t.Cleanup(func() { configFile = origFile })
	configFile = writeConfig(t, "generators:\n  - {type: wel, machine: m, count: 1}\n  - {type: kubernetes, machine: m, count: 1}\n")
	require.ErrorContains(t, run(nil, nil), `machine "m" cannot run both generators[0] (wel) and generators[1] (kubernetes)`)
}

// runTwoJSONEntries runs the CLI with two json entries, both placed on machine
// when it is set, and returns the hosts their records name.
func runTwoJSONEntries(t *testing.T, machine string) map[string]bool {
	t.Helper()
	dir := t.TempDir()
	outPath := filepath.Join(dir, "out.log")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())
	yaml := fmt.Sprintf(`generators:
  - type: json
    machine: %q
    count: 400
    json:
      workers: 1
      rate: 1ms
  - type: json
    machine: %q
    count: 400
    json:
      workers: 1
      rate: 1ms
output:
  type: file
  file:
    path: %s
metrics:
  port: %d
`, machine, machine, outPath, port)
	path := filepath.Join(dir, "blitz.yaml")
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
	origFile := configFile
	t.Cleanup(func() { configFile = origFile })
	configFile = path

	require.NoError(t, run(nil, nil))

	f, err := os.Open(outPath) // #nosec G304 -- test temp file
	require.NoError(t, err)
	defer f.Close()
	hosts := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var rec struct {
			Host string `json:"host"`
		}
		require.NoError(t, json.Unmarshal(sc.Bytes(), &rec), "line %q", sc.Text())
		hosts[rec.Host] = true
	}
	require.NoError(t, sc.Err())
	return hosts
}

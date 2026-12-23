package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/dispatch"
	"github.com/observiq/blitz/telemetry"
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

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// runTwoJSONEntries runs the CLI with two json entries, both placed on machine
// when it is set, and returns the hosts their records name.
func runTwoJSONEntries(t *testing.T, machine string) map[string]bool {
	t.Helper()
	dir := t.TempDir()
	outPath := filepath.Join(dir, "out.log")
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
`, machine, machine, outPath, freePort(t))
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

// TestRunEndsWhenEveryMachineIsDownForGood runs the CLI with machines that go
// down and never come back: the run ends with an error, not in a hang, and what
// was sent before is delivered.
func TestRunEndsWhenEveryMachineIsDownForGood(t *testing.T) {
	before := dispatch.EffectsOf
	t.Cleanup(func() { dispatch.EffectsOf = before })
	origFile := configFile
	t.Cleanup(func() { configFile = origFile })
	// The machines need to send something first, and how long that takes depends on the
	// computer.
	for up := 300 * time.Millisecond; ; up *= 4 {
		dispatch.EffectsOf = func(env *datagen.Environment) []condition.Effect {
			var out []condition.Effect
			for _, m := range env.Machines() {
				out = append(out, condition.Effect{Target: datagen.Endpoint{MachineID: m.ID}, From: time.Now().Add(up), Absent: true})
			}
			return out
		}
		outPath := filepath.Join(t.TempDir(), "out.log")
		configFile = writeConfig(t, fmt.Sprintf(`generator: {type: json, count: 1000000, json: {workers: 1, rate: 1ms}}
output: {type: file, file: {path: %s}}
metrics: {port: %d}
`, outPath, freePort(t)))
		err := run(nil, nil)
		require.ErrorContains(t, err, " of 1000000 records delivered, every machine is down for good")
		data, readErr := os.ReadFile(outPath)    // #nosec G304 -- test temp file
		if !errors.Is(readErr, os.ErrNotExist) { // the first record makes the file
			require.NoError(t, readErr)
		}
		lines := bytes.Count(data, []byte("\n"))
		require.ErrorContains(t, err, fmt.Sprintf("%d of ", lines))
		if lines > 0 {
			return
		}
		require.Less(t, up, 10*time.Second, "nothing was sent")
	}
}

// TestTheExporterBootsWhenBlitzIsLaunched pins the way of the launch time from the
// CLI to the output and to the flow generator.
func TestTheExporterBootsWhenBlitzIsLaunched(t *testing.T) {
	for name, more := range map[string]string{"one output": "", "two outputs": "  - {type: flow, flow: {host: 127.0.0.1, port: %[1]d, protocol: netflow-v5}}"} {
		t.Run(name, func(t *testing.T) {
			srv, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			require.NoError(t, err)
			defer srv.Close()
			launched := time.Now()
			origFile := configFile
			t.Cleanup(func() { configFile = origFile })
			configFile = writeConfig(t, fmt.Sprintf(`generators:
  - {type: flow, count: 50, flow: {workers: 1, rate: 1ms, seed: 1}}
outputs:
  - {type: flow, flow: {host: 127.0.0.1, port: %[1]d, protocol: netflow-v5}}
`+more, srv.LocalAddr().(*net.UDPAddr).Port))
			require.NoError(t, run(nil, nil))
			most := uint32(time.Since(launched).Milliseconds())
			require.NoError(t, srv.SetReadDeadline(time.Now().Add(5*time.Second)))
			buf := make([]byte, 1500)
			for range 50 {
				n, _, err := srv.ReadFromUDP(buf)
				require.NoError(t, err)
				uptime := binary.BigEndian.Uint32(buf[4:8])
				require.LessOrEqual(t, uptime, most)
				for r := buf[24:n]; len(r) >= 48; r = r[48:] {
					first, last := binary.BigEndian.Uint32(r[24:]), binary.BigEndian.Uint32(r[28:])
					require.LessOrEqual(t, first, last)
					require.LessOrEqual(t, last, uptime)
				}
			}
		})
	}
}

// TestRunStartsEveryGeneratorType runs the CLI with each type that the configuration
// accepts, so that none is refused only once the run starts.
func TestRunStartsEveryGeneratorType(t *testing.T) {
	var types []string
	for _, o := range config.DefaultOverrides() {
		if o.Field == "generator.type" {
			types = o.Choices()
		}
	}
	require.Contains(t, types, string(config.GeneratorTypeWinevt))
	lines := filepath.Join(t.TempDir(), "lines.log")
	require.NoError(t, os.WriteFile(lines, []byte("a line\n"), 0o600))
	for _, typ := range types {
		t.Run(typ, func(t *testing.T) {
			yaml := fmt.Sprintf("metrics: {port: %d}\ngenerators:\n  - {type: %s, count: 3, %s: {rate: 1ms}}\n", freePort(t), typ, typ)
			switch config.GeneratorType(typ) {
			case config.GeneratorTypeNop: // it writes nothing, so another one has to end the run
				yaml = fmt.Sprintf("metrics: {port: %d}\ngenerators: [{type: nop}, {type: json, count: 3, json: {rate: 1ms}}]\n", freePort(t))
			case config.GeneratorTypeFile:
				yaml = strings.Replace(yaml, "rate: 1ms", "rate: 1ms, source: "+lines, 1)
			}
			if slices.Contains(dispatch.SignalsFor(config.GeneratorType(typ)), telemetry.Flows) {
				srv, err := net.ListenPacket("udp", "127.0.0.1:0")
				require.NoError(t, err)
				t.Cleanup(func() { _ = srv.Close() })
				yaml += fmt.Sprintf("output: {type: flow, flow: {host: 127.0.0.1, port: %d}}\n", srv.LocalAddr().(*net.UDPAddr).Port)
			} else {
				yaml += "output: {type: stdout}\n"
			}
			f, err := os.Create(filepath.Join(t.TempDir(), "stdout")) // #nosec G304 -- test temp file
			require.NoError(t, err)
			origFile, origOut := configFile, os.Stdout
			configFile, os.Stdout = writeConfig(t, yaml), f
			defer func() { configFile, os.Stdout = origFile, origOut; _ = f.Close() }()
			require.NoError(t, run(nil, nil))
		})
	}
}

// TestRunWithWinevt runs the CLI with the deprecated generator: it delivers its count.
func TestRunWithWinevt(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "out.log")
	origFile := configFile
	t.Cleanup(func() { configFile = origFile })
	configFile = writeConfig(t, fmt.Sprintf(`generator: {type: winevt, count: 20, winevt: {workers: 2, rate: 1ms}}
output: {type: file, file: {path: %s}}
metrics: {port: %d}
`, outPath, freePort(t)))
	require.NoError(t, run(nil, nil))
	data, err := os.ReadFile(outPath) // #nosec G304 -- test temp file
	require.NoError(t, err)
	require.Equal(t, 20, bytes.Count(data, []byte("<Event xmlns=")))
	require.Equal(t, 20, bytes.Count(data, []byte("</Event>")))
}

// TestRunWithChangeEvents runs the CLI with a timeline. The count is delivered in
// full, and the program has one name and version from the start.
func TestRunWithChangeEvents(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "out.log")
	origFile := configFile
	t.Cleanup(func() { configFile = origFile })
	configFile = writeConfig(t, fmt.Sprintf(`environment:
  counts: {systems: 6}
  seed_config: {shared: 130}
  change_events: {enabled: true, duration: 1h}
generator: {type: json, count: 200, json: {workers: 1, rate: 1ms}}
output: {type: file, file: {path: %s}}
metrics: {port: %d}
`, outPath, freePort(t)))
	require.NoError(t, run(nil, nil))
	data, err := os.ReadFile(outPath) // #nosec G304 -- test temp file
	require.NoError(t, err)
	seen := map[string]bool{}
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	for _, line := range lines {
		var rec struct{ Service, Version string }
		require.NoError(t, json.Unmarshal(line, &rec))
		seen[rec.Service+" "+rec.Version] = true
	}
	require.Len(t, lines, 200)
	require.Len(t, seen, 1)
}

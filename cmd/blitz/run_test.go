package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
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

// The ports of freePort are below those that the system itself gives to listeners and to
// connections, which begin at 32768 on Linux and at 49152 on macOS and Windows.
const (
	lowestPort = 10000
	ports      = 22000
)

var (
	firstPort = rand.IntN(ports) // #nosec G404 -- not a secret
	portsUsed atomic.Int64
)

// freePort returns a port on which nobody listens. A run of Blitz fails when its port for
// metrics is taken, so no port comes twice, and the system gives it to nobody else.
func freePort(t *testing.T) int {
	t.Helper()
	for range ports {
		port := lowestPort + (firstPort+int(portsUsed.Add(1)))%ports
		l, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", port)) // #nosec G102 -- as Blitz does
		if err != nil {
			continue
		}
		require.NoError(t, l.Close())
		return port
	}
	require.FailNow(t, "there is no free port")
	return 0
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

// downForGood takes every machine down at a time, and none comes back.
func downForGood(t *testing.T, from time.Time) {
	before := dispatch.EffectsOf
	t.Cleanup(func() { dispatch.EffectsOf = before })
	dispatch.EffectsOf = func(env *datagen.Environment) []condition.Effect {
		var out []condition.Effect
		for _, m := range env.Machines() {
			out = append(out, condition.Effect{Target: datagen.Endpoint{MachineID: m.ID}, From: from, Absent: true})
		}
		return out
	}
}

// TestRunEndsWhenEveryMachineIsDownForGood runs the CLI with machines that go
// down and never come back: the run ends with an error, not in a hang, and what
// was sent before is delivered.
func TestRunEndsWhenEveryMachineIsDownForGood(t *testing.T) {
	origFile := configFile
	t.Cleanup(func() { configFile = origFile })
	// The machines need to send something first, and how long that takes depends on the
	// computer.
	for up := 300 * time.Millisecond; ; up *= 4 {
		downForGood(t, time.Now().Add(up))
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

// TestRunWithFailures runs the CLI through a failure of the generator's machine.
// The count of json is delivered in full, since what the failure prevents comes later.
func TestRunWithFailures(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "out.log")
	origFile := configFile
	t.Cleanup(func() { configFile = origFile })
	configFile = writeConfig(t, fmt.Sprintf(`environment:
  counts: {systems: 6}
  domain_name: corp.example.com
  seed_config: {shared: 11} # its machine is down for two seconds
  change_events: {duration: 8s}
  failures: {enabled: true, count: 2}
generators:
  - {type: json, count: 500, json: {workers: 1, rate: 10ms}}
  - {type: nginx, nginx: {workers: 1, rate: 10ms}}
output: {type: file, file: {path: %s}}
metrics: {port: %d}
`, outPath, freePort(t)))
	start := time.Now()
	require.NoError(t, run(nil, nil))
	require.Greater(t, time.Since(start), 6500*time.Millisecond, "it takes 5s without the failure")
	data, err := os.ReadFile(outPath) // #nosec G304 -- test temp file
	require.NoError(t, err)
	records := 0
	for line := range bytes.Lines(data) {
		if line[0] == '{' { // those of nginx, which has no count, are text
			records++
		}
	}
	require.Equal(t, 500, records)
}

// TestRunWithFailingHardware runs the CLI with hostmetrics and hardware on one
// machine, and compares what both write with the failures in the log.
func TestRunWithFailingHardware(t *testing.T) {
	// Each seed has the failures of the machine within the first five seconds.
	cases := map[string]struct {
		seed int
		// status is the hw.status of a component between the times that the log
		// has for the failure of a kind. It is ok before and after.
		status map[string]string
		// offline and silent tell whether hostmetrics and hardware pause.
		offline, silent bool
	}{
		"a component":           {31, map[string]string{"power_supply": "failed"}, false, false},
		"a feed":                {55, map[string]string{"power_feed": "degraded"}, false, false},
		"a memory module":       {24, map[string]string{"memory": "failed"}, true, false},
		"a supply and the feed": {7812, map[string]string{"power_supply": "failed", "power_feed": "degraded"}, true, true},
	}
	// All run at the same time, since they mostly wait.
	outputs := map[string]func() [][]byte{}
	for name, tc := range cases {
		outputs[name] = startToStdout(t, fmt.Sprintf(`environment:
  counts: {systems: 6}
  domain_name: corp.example.com
  seed_config: {shared: %d}
  change_events: {duration: 8s}
  failures: {enabled: true, count: 2}
generators:
  - {type: hostmetrics, machine: m, count: 120, hostmetrics: {rate: 100ms, scrapers: [cpu]}}
  - {type: hardware, machine: m, count: 120, hardware: {rate: 100ms}}
output: {type: stdout}
metrics: {port: %d}
`, tc.seed, freePort(t)))
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			lines := outputs[name]()

			type entry struct {
				Message, ID, Kind, State, Component, Requirement, Machine, Software string
				Feeds, Parts, Causes                                                []string
				Combined                                                            bool
				PowerLost                                                           bool `json:"power_lost"`
				Start, End                                                          logTime
				Targets                                                             []struct{ Machine, Software string }
			}
			type point struct {
				Name        string
				IntValue    *int64
				DoubleValue *float64
				Metadata    struct {
					Timestamp            time.Time
					Attributes, Resource map[string]any
				}
			}
			var entries []entry
			var points []point
			for _, line := range lines {
				var e entry
				var p point
				if json.Unmarshal(line, &e) == nil && e.Message != "" {
					entries = append(entries, e)
				} else if json.Unmarshal(line, &p) == nil && p.Name != "" {
					points = append(points, p)
				}
			}
			require.NotEmpty(t, points)
			machine := "system/" + points[0].Metadata.Resource["host.name"].(string)

			// Down is when the machine is, by the log.
			const slack = 150 * time.Millisecond
			var downs, failures []entry
			for _, e := range entries {
				switch {
				case e.Message == "failure consequence" && e.Machine == machine && e.Software == "":
					downs = append(downs, e)
				case e.Message == "failure" && tc.status[e.Kind] != "":
					failures = append(failures, e)
					if e.State == "down" {
						downs = append(downs, e)
					}
				}
			}
			require.Len(t, failures, len(tc.status))
			if len(tc.status) > 1 {
				require.Len(t, downs, 1)
				require.True(t, downs[0].Combined && downs[0].PowerLost)
				require.Len(t, downs[0].Causes, 2)
				require.Len(t, downs[0].Parts, 2)
			}
			require.Equal(t, tc.offline, len(downs) > 0)
			in := func(at time.Time, e entry, margin time.Duration) bool {
				return at.After(e.Start.Add(margin)) && at.Before(e.End.Add(-margin))
			}

			hosts, hardware, whileDown := 0, 0, 0
			seen := map[string]int{}
			for _, p := range points {
				at := p.Metadata.Timestamp
				isHardware := p.Name[:3] == "hw."
				for _, d := range downs {
					if d.Kind != "" { // a failure that has a lead before the machine goes down
						d.Start.Time = d.End.Add(-2 * time.Second)
					}
					if in(at, d, slack) {
						require.True(t, isHardware && !tc.silent, "%s from a machine that is down", p.Name)
						whileDown++
					}
				}
				if !isHardware {
					hosts++
					continue
				}
				hardware++
				if p.Name != "hw.status" || *p.IntValue != 1 {
					continue
				}
				id, state := p.Metadata.Attributes["hw.id"].(string), p.Metadata.Attributes["hw.state"].(string)
				for _, f := range failures {
					if f.Component != id {
						continue
					}
					begin := f
					if f.Kind == "memory" {
						begin.Start.Time = f.End.Add(-2 * time.Second)
						if at.After(f.Start.Add(slack)) && at.Before(begin.Start.Add(-slack)) {
							require.Equal(t, "predicted_failure", state)
							seen["predicted"]++
						}
					}
					if in(at, begin, slack) {
						require.Equal(t, tc.status[f.Kind], state)
						seen[f.Kind]++
					} else if at.Before(f.Start.Add(-slack)) || at.After(f.End.Add(slack)) {
						require.Equal(t, "ok", state)
						seen["ok"]++
					}
				}
				if p.Metadata.Attributes["hw.type"] == "power_supply" && state == "degraded" {
					require.NotEmpty(t, tc.status["power_feed"])
					seen["power_feed"]++
				}
			}
			require.Positive(t, hosts)
			require.Positive(t, hardware)
			for kind := range tc.status {
				require.Positive(t, seen[kind], "%s does not show", kind)
			}
			if tc.status["power_feed"] == "" {
				require.Positive(t, seen["ok"])
			}
			require.Equal(t, tc.offline && !tc.silent, whileDown > 0, "the management controller goes on without the system")
			require.Equal(t, tc.status["memory"] != "", seen["predicted"] > 0)
		})
	}
}

// logTime is a time as the log writes it.
type logTime struct{ time.Time }

func (l *logTime) UnmarshalJSON(b []byte) error {
	at, err := time.Parse(`"2006-01-02T15:04:05.000Z0700"`, string(b))
	l.Time = at
	return err
}

// startToStdout starts the CLI as a process. The function that it returns waits for the
// end and returns the lines that the process wrote, records and log.
func startToStdout(t *testing.T, yaml string) func() [][]byte {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(t.Context(), os.Args[0], "--config", writeConfig(t, yaml)) // #nosec G204 -- the test binary
	cmd.Env = append(os.Environ(), runMainEnv+"=1")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	require.NoError(t, cmd.Start())
	return func() [][]byte {
		require.NoError(t, cmd.Wait(), "%s", &stderr)
		return bytes.Split(bytes.TrimSpace(stdout.Bytes()), []byte("\n"))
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
			// Blitz was launched ten seconds ago, and has been busy since then.
			now := time.Now()
			before := runClock
			t.Cleanup(func() { runClock = before })
			runClock = &lateClock{Clock: before, first: now.Add(-10 * time.Second)}
			origFile := configFile
			t.Cleanup(func() { configFile = origFile })
			configFile = writeConfig(t, fmt.Sprintf(`metrics: {port: %[2]d}
generators:
  - {type: flow, count: 50, flow: {workers: 1, rate: 1ms, seed: 1}}
outputs:
  - {type: flow, flow: {host: 127.0.0.1, port: %[1]d, protocol: netflow-v5}}
`+more, srv.LocalAddr().(*net.UDPAddr).Port, freePort(t)))
			require.NoError(t, run(nil, nil))
			require.NoError(t, srv.SetReadDeadline(time.Now().Add(5*time.Second)))
			buf := make([]byte, 1500)
			for range 50 {
				n, _, err := srv.ReadFromUDP(buf)
				require.NoError(t, err)
				uptime := binary.BigEndian.Uint32(buf[4:8])
				require.GreaterOrEqual(t, uptime, uint32(10_000))
				require.Less(t, uptime, uint32(70_000))
				for r := buf[24:n]; len(r) >= 48; r = r[48:] {
					first, last := binary.BigEndian.Uint32(r[24:]), binary.BigEndian.Uint32(r[28:])
					require.LessOrEqual(t, first, last)
					require.LessOrEqual(t, last, uptime)
				}
			}
		})
	}
}

// lateClock says at first that it is an earlier time.
type lateClock struct {
	clockwork.Clock
	once  sync.Once
	first time.Time
}

func (c *lateClock) Now() time.Time {
	now := c.Clock.Now()
	c.once.Do(func() { now = c.first })
	return now
}

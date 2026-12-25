package main

// These tests run blitz capacity as a real process against a HEC server with a known
// limit. The limit is a schedule: every event has its turn, so what the server takes in
// a second does not depend on how busy this machine is, as long as Blitz sends enough.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/internal/config"
	"github.com/stretchr/testify/require"
)

// capacityRun is one run of blitz capacity.
type capacityRun struct {
	hec       string // more settings of the output
	index     string // "main" without it
	generator string // a sample file without it
	tls       bool
	args      []string // besides the configuration
	env       []string
}

const noIndex = "-"

// command returns the process, not started, with its output.
func (r capacityRun) command(t *testing.T, s *capacitytest.HEC) (cmd *exec.Cmd, stdout, stderr *bytes.Buffer) {
	t.Helper()
	server := httptest.NewUnstartedServer(s)
	tls := "enableTLS: false"
	if r.tls {
		server.StartTLS()
		tls = "enableTLS: true, tls: {skipVerify: true}"
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	if r.index == "" {
		r.index = "main"
	}
	if r.index != noIndex {
		r.hec += ", index: " + r.index
	}
	if r.generator == "" {
		sample := filepath.Join(t.TempDir(), "sample.log")
		var lines strings.Builder
		for i := range 500 {
			fmt.Fprintf(&lines, "2026-12-24T10:00:00Z host-%d app[%d]: user %d signed in from 10.0.%d.%d\n", i%7, 1000+i, i*31, i%256, i%200)
		}
		require.NoError(t, os.WriteFile(sample, []byte(lines.String()), 0o600))
		r.generator = fmt.Sprintf("{type: filegen, filegen: {source: '%s'}}", sample)
	}
	config := writeConfig(t, fmt.Sprintf(`generator: %s
output: {type: hec, hec: {host: 127.0.0.1, port: %s, token: %s, %s, batchSize: 50%s}}
metrics: {port: %d}
`, r.generator, server.URL[strings.LastIndex(server.URL, ":")+1:], capacitytest.HECToken, tls, r.hec, freePort(t)))
	cmd = exec.Command(os.Args[0], append([]string{"capacity", "--config", config}, r.args...)...) // #nosec G204 -- the test binary
	cmd.Env = append(append(os.Environ(), runMainEnv+"=1"), r.env...)
	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd, stdout, stderr
}

// run waits for the process, and returns its output and exit code.
func (r capacityRun) run(t *testing.T, s *capacitytest.HEC) (stdout, stderr string, code int) {
	t.Helper()
	cmd, out, errOut := r.command(t, s)
	require.NoError(t, cmd.Start())
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	defer stop()
	_ = cmd.Wait()
	require.NoError(t, ctx.Err(), "blitz capacity did not end\n%s", errOut)
	require.NotContains(t, out.String()+errOut.String(), capacitytest.HECToken)
	return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
}

// measure is run for one that has to work, with the JSON report.
func (r capacityRun) measure(t *testing.T, s *capacitytest.HEC) capacity.Report {
	t.Helper()
	if len(r.args) == 0 {
		r.args = []string{"--max-data", "1GB", "--step", "1s"}
	}
	r.args = append(r.args, "--json")
	stdout, stderr, code := r.run(t, s)
	require.Zero(t, code, "%s%s", stdout, stderr)
	var report capacity.Report
	require.NoError(t, json.Unmarshal([]byte(stdout), &report), stdout)
	t.Logf("limit %.0f/s, measured %.0f/s with %d workers, %s", s.Limit, report.Capacity.EventsPerSecond, report.Capacity.Workers, report.StopReason)
	return report
}

func requireLimit(t *testing.T, s *capacitytest.HEC, r capacity.Report) {
	t.Helper()
	require.InEpsilon(t, s.Limit, r.Capacity.EventsPerSecond, 0.10, "%+v", r)
	require.False(t, r.LowerBound, "%+v", r)
	require.Positive(t, r.Recommendation.Workers)
	require.LessOrEqual(t, r.Recommendation.EventsPerSecond, 0.72*r.Capacity.EventsPerSecond)
}

// measureLimit measures until the result is that limit, with longer steps each time, since
// a busy computer can spoil it. It checks the last one.
func measureLimit(t *testing.T, run capacityRun, want capacity.StopReason, target func() *capacitytest.HEC) (s *capacitytest.HEC, r capacity.Report) {
	t.Helper()
	for _, step := range []string{"1s", "2s", "4s"} {
		run.args = []string{"--max-data", "1GB", "--step", step}
		s = target()
		r = run.measure(t, s)
		found := math.Abs(r.Capacity.EventsPerSecond/s.Limit-1) <= 0.10 && !r.LowerBound
		if found && r.StopReason == want {
			break
		}
	}
	requireLimit(t, s, r)
	return s, r
}

// TestCapacityFindsTheLimit has a real process. The other endpoints are in the tests of
// the hec output.
func TestCapacityFindsTheLimit(t *testing.T) {
	t.Parallel()
	// Far below what Blitz can send on a slow and busy machine. One worker sends 250 at most.
	const limit, base = 500, 200 * time.Millisecond
	t.Run("accepted", func(t *testing.T) {
		t.Parallel()
		s, r := measureLimit(t, capacityRun{}, capacity.StopPlateau, func() *capacitytest.HEC {
			return &capacitytest.HEC{Limit: limit, Base: base}
		})
		require.Equal(t, capacity.StopPlateau, r.StopReason)
		require.False(t, r.Acknowledged)
		require.EqualValues(t, s.Events, r.Sent.Events)
		require.EqualValues(t, s.Raw, r.Sent.Bytes)
	})
	t.Run("acknowledged", func(t *testing.T) {
		t.Parallel()
		s, r := measureLimit(t, capacityRun{}, capacity.StopPlateau, func() *capacitytest.HEC {
			return &capacitytest.HEC{Limit: limit, Base: base, ACK: true}
		})
		require.Equal(t, capacity.StopPlateau, r.StopReason)
		require.True(t, r.Acknowledged)
		require.EqualValues(t, s.Events, r.Confirmed.Events)
	})
	t.Run("nearly full", func(t *testing.T) {
		t.Parallel()
		s := &capacitytest.HEC{Limit: limit, Base: base, WarnAt: 1500}
		r := capacityRun{}.measure(t, s)
		require.Equal(t, capacity.StopOverload, r.StopReason)
		require.Contains(t, r.StopDetail, "nearing capacity")
	})
}

// TestCapacityWhenBlitzIsTheLimit gives Blitz one CPU and much to compress, and a server
// that answers at once.
func TestCapacityWhenBlitzIsTheLimit(t *testing.T) {
	t.Parallel()
	r := measureAgain(func(r capacity.Report) bool { return r.LowerBound && r.BlitzLimited }, func(step string) capacity.Report {
		return capacityRun{
			hec: ", compression: gzip", env: []string{"GOMAXPROCS=1"},
			args: []string{"--max-data", "100GB", "--step", step, "--max-time", "60s"},
		}.measure(t, &capacitytest.HEC{})
	})
	require.True(t, r.LowerBound, "%+v", r)
	require.True(t, r.BlitzLimited, "%+v", r)
}

func TestCapacityKeepsItsLimits(t *testing.T) {
	t.Parallel()
	t.Run("data", func(t *testing.T) {
		t.Parallel()
		// A step takes 160 kB or more, so this ends in the third, before there can be a
		// plateau.
		s := &capacitytest.HEC{Base: 100 * time.Millisecond}
		r := capacityRun{args: []string{"--max-data", "480KB", "--step", "1s"}}.measure(t, s)
		require.Equal(t, capacity.StopData, r.StopReason)
		require.True(t, r.LowerBound)
		require.LessOrEqual(t, s.Raw, 480_000)
		require.Greater(t, s.Raw, 456_000)
		require.EqualValues(t, s.Raw, r.Sent.Bytes)
	})
	t.Run("time", func(t *testing.T) {
		t.Parallel()
		s := &capacitytest.HEC{Limit: 10000, Base: 20 * time.Millisecond}
		r := capacityRun{args: []string{"--max-data", "1GB", "--step", "1s", "--max-time", "4s"}}.measure(t, s)
		require.Equal(t, capacity.StopTime, r.StopReason)
		require.True(t, r.LowerBound)
		require.GreaterOrEqual(t, r.Seconds, 4.0)
		require.Less(t, r.Seconds, 6.0)
	})
	t.Run("workers", func(t *testing.T) {
		t.Parallel()
		s := &capacitytest.HEC{Base: 20 * time.Millisecond}
		r := capacityRun{tls: true, args: []string{"--max-data", "1GB", "--step", "1s", "--max-workers", "2"}}.measure(t, s)
		require.Equal(t, capacity.StopWorkers, r.StopReason)
		require.True(t, r.LowerBound)
		require.Len(t, r.Steps, 2)
	})
}

func TestCapacityRefusesToStart(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		run  capacityRun
		want string
	}{
		"no index":        {capacityRun{index: noIndex, args: []string{"--max-data", "1MB"}}, "output.hec.index"},
		"no data limit":   {capacityRun{}, "--max-data"},
		"bad data limit":  {capacityRun{args: []string{"--max-data", "many"}}, `"many"`},
		"zero data":       {capacityRun{args: []string{"--max-data", "0"}}, "--max-data"},
		"short step":      {capacityRun{args: []string{"--max-data", "1MB", "--step", "1ms"}}, "--step"},
		"no time":         {capacityRun{args: []string{"--max-data", "1MB", "--max-time", "0s"}}, "--max-time"},
		"no workers":      {capacityRun{args: []string{"--max-data", "1MB", "--max-workers", "0"}}, "--max-workers"},
		"no logs":         {capacityRun{generator: "{type: nop}", args: []string{"--max-data", "1MB"}}, "generator.type"},
		"a count":         {capacityRun{generator: "{type: json, count: 5}", args: []string{"--max-data", "1MB"}}, "count"},
		"a replay":        {capacityRun{generator: "{type: filegen, filegen: {source: x, mode: replay}}", args: []string{"--max-data", "1MB"}}, "replay"},
		"stdout for both": {capacityRun{args: []string{"--max-data", "1MB", "--output-type", "stdout"}}, "--report"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := &capacitytest.HEC{}
			stdout, stderr, code := c.run.run(t, s)
			require.Equal(t, 1, code)
			require.Empty(t, stdout)
			require.Contains(t, stderr, c.want)
			require.Zero(t, s.Events)
		})
	}
	t.Run("wrong token", func(t *testing.T) {
		t.Parallel()
		s := &capacitytest.HEC{}
		_, stderr, code := capacityRun{args: []string{"--max-data", "1MB", "--output-hec-token", "another-secret"}}.run(t, s)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "Invalid token")
		require.NotContains(t, stderr, "another-secret")
	})
	t.Run("wrong index", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := capacityRun{args: []string{"--max-data", "1MB"}}.run(t, &capacitytest.HEC{NoIndex: true})
		require.Equal(t, 1, code)
		require.Contains(t, stdout, "Incorrect index")
		require.Contains(t, stderr, "no step")
	})
}

func TestCapacityChecksTheConfiguration(t *testing.T) {
	good := func() *config.Config {
		cfg := config.NewConfig()
		cfg.Generators = []config.Generator{{Type: config.GeneratorTypeJSON}}
		cfg.Outputs = []config.Output{{Type: config.OutputTypeHEC, HEC: config.HECOutputConfig{
			Index: "main", Workers: 9, MaxRetries: 3, ACKTimeout: time.Hour, Compression: config.HECCompressionGzip,
		}}}
		return cfg
	}
	mode, cfg := &capacityMode{step: 10 * time.Second}, good()
	require.NoError(t, mode.prepare(cfg))
	hec := cfg.Outputs[0].HEC
	require.Equal(t, 1, hec.Workers)
	require.Zero(t, hec.MaxRetries)
	require.Equal(t, time.Second, hec.ACKPollInterval)
	require.Equal(t, maxACKTimeout, hec.ACKTimeout)
	require.True(t, mode.gzip)

	for want, change := range map[string]func(*config.Config){
		"the only output":  func(c *config.Config) { c.Outputs = append(c.Outputs, c.Outputs[0]) },
		"one generator":    func(c *config.Config) { c.Generators = append(c.Generators, c.Generators[0]) },
		"count":            func(c *config.Config) { c.Generator.Count = 5 },
		"plugins":          func(c *config.Config) { c.Plugins = append(c.Plugins, config.Plugin{}) },
		"coordination":     func(c *config.Config) { c.Coordination.Servers = []string{"nats://x"} },
		"control.enabled":  func(c *config.Config) { c.Control.Enabled = true },
		"output.hec.index": func(c *config.Config) { c.Outputs[0].HEC.Index = "" },
	} {
		cfg := good()
		change(cfg)
		require.ErrorContains(t, mode.prepare(cfg), want)
	}
}

// TestCapacityStartsWithOneWorker pins the settings that a measurement needs, for the
// outputs that have them.
func TestCapacityStartsWithOneWorker(t *testing.T) {
	cfg := config.NewConfig()
	cfg.Generator.Type = config.GeneratorTypeJSON
	out := &cfg.Output
	out.TCP.Workers, out.UDP.Workers, out.Syslog.Workers, out.OTLPGrpc.Workers, out.File.Workers = 9, 9, 9, 9, 9
	out.File.Path = filepath.Join(t.TempDir(), "x")
	out.PrometheusRemoteWrite.BatchTimeout = time.Hour
	mode := &capacityMode{step: 2 * time.Second, maxData: 1000}
	for typ, workers := range map[config.OutputType]*int{
		config.OutputTypeTCP: &out.TCP.Workers, config.OutputTypeUDP: &out.UDP.Workers, config.OutputTypeSyslog: &out.Syslog.Workers,
		config.OutputTypeOTLPGrpc: &out.OTLPGrpc.Workers, config.OutputTypeFile: &out.File.Workers,
	} {
		out.Type = typ
		require.NoError(t, mode.prepare(cfg))
		require.Equal(t, 1, *workers, typ)
	}
	out.Type = config.OutputTypePrometheusRemoteWrite
	require.NoError(t, mode.prepare(cfg))
	require.Equal(t, 200*time.Millisecond, out.PrometheusRemoteWrite.BatchTimeout)

	out.Type = config.OutputTypeStdout
	require.ErrorContains(t, mode.prepare(cfg), "--report")

	// One plugin, and no other output.
	out.Type, cfg.Plugins = config.OutputTypeNop, []config.Plugin{{}}
	require.NoError(t, mode.prepare(cfg))
	out.Type = config.OutputTypeTCP
	require.ErrorContains(t, mode.prepare(cfg), "plugins")
	out.Type, cfg.Plugins = config.OutputTypeNop, []config.Plugin{{}, {}}
	require.ErrorContains(t, mode.prepare(cfg), "plugins")
}

// TestCapacityReportsAsText also takes the lines of a generator.
func TestCapacityReportsAsText(t *testing.T) {
	t.Parallel()
	s := &capacitytest.HEC{Limit: 5000, Base: 20 * time.Millisecond}
	stdout, stderr, code := capacityRun{generator: "{type: nginx}", args: []string{"--max-data", "1GB", "--step", "1s", "--max-workers", "2"}}.run(t, s)
	require.Zero(t, code, stderr)
	t.Log("\n" + stdout)
	for _, want := range []string{"events/s", "accepted, not indexed", "num_consumers", "max_content_length_logs", "Stopped because"} {
		require.Contains(t, stdout, want)
	}
	for sc := bufio.NewScanner(strings.NewReader(stdout)); sc.Scan(); {
		require.False(t, strings.HasPrefix(sc.Text(), "{"), "a log line in the report: %s", sc.Text())
	}
}

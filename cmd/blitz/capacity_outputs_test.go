package main

// These tests run blitz capacity as a real process with outputs other than hec. Whether it
// finds the limit of a target is the matter of TestCapacityLimit in the package of each
// output. Here it is one for each kind of proof, and what only a process shows.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/plugins"
	"github.com/observiq/blitz/internal/plugintest"
	"github.com/observiq/blitz/internal/recordwire"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// lockedBuffer can be read while a process writes to it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// sampleFile returns the YAML of a generator that repeats some lines.
func sampleFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sample.log")
	var lines strings.Builder
	for i := range 500 {
		_, _ = fmt.Fprintf(&lines, "2026-12-24T10:00:00Z host-%d app[%d]: user %d signed in from 10.0.%d.%d\n", i%7, 1000+i, i*31, i%256, i%200)
	}
	require.NoError(t, os.WriteFile(path, []byte(lines.String()), 0o600))
	return fmt.Sprintf("{type: filegen, filegen: {source: '%s'}}", path)
}

// outputRun is a run of blitz capacity with any output.
type outputRun struct {
	generator string // a sample file without it
	output    string
	more      string // more YAML
	args      []string
	env       []string
	stdout    io.Writer // for the data of the output stdout

	stderr bytes.Buffer
	report string // the file of the report
	code   int
}

func (r *outputRun) command(t *testing.T) *exec.Cmd {
	t.Helper()
	if r.generator == "" {
		r.generator = sampleFile(t)
	}
	if len(r.args) == 0 {
		r.args = []string{"--max-data", "2GB", "--step", "1s"}
	}
	path := writeConfig(t, fmt.Sprintf("generator: %s\noutput: %s\nmetrics: {port: %d}\n%s", r.generator, r.output, freePort(t), r.more))
	if r.report == "" {
		r.report = filepath.Join(t.TempDir(), "report")
	}
	cmd := exec.Command(os.Args[0], append([]string{"capacity", "--config", path, "--report", r.report}, r.args...)...) // #nosec G204 -- the test binary
	cmd.Env = append(append(os.Environ(), runMainEnv+"=1"), r.env...)
	cmd.Stdout, cmd.Stderr = r.stdout, &r.stderr
	return cmd
}

// run waits for the process and returns its report.
func (r *outputRun) run(t *testing.T) string {
	t.Helper()
	cmd := r.command(t)
	require.NoError(t, cmd.Start())
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	defer stop()
	_ = cmd.Wait()
	require.NoError(t, ctx.Err(), "blitz capacity did not end\n%s", &r.stderr)
	r.code = cmd.ProcessState.ExitCode()
	report, err := os.ReadFile(r.report)
	if err != nil {
		require.NotZero(t, r.code, "%s", &r.stderr)
	}
	return string(report)
}

// measure is run for one that has to work.
func (r *outputRun) measure(t *testing.T) capacity.Report {
	t.Helper()
	if len(r.args) == 0 {
		r.args = []string{"--max-data", "2GB", "--step", "1s"}
	}
	r.args = append(r.args, "--json")
	text := r.run(t)
	require.Zero(t, r.code, "%s\n%s", text, &r.stderr)
	var report capacity.Report
	require.NoError(t, json.Unmarshal([]byte(text), &report), text)
	c := report.Capacity
	t.Logf("%s, %s: %.0f %s/s, requests of %d, stopped by %s %s after %.0f s and %d steps", report.Output, report.Proof, c.EventsPerSecond,
		report.Records, c.Request.Events, report.StopReason, report.StopDetail, report.Seconds, len(report.Steps))
	return report
}

// measureAgain measures with longer steps until the result is good, since a busy computer
// can spoil it. It returns the last one.
func measureAgain(good func(capacity.Report) bool, measure func(step string) capacity.Report) (r capacity.Report) {
	for _, step := range []string{"1s", "2s", "4s"} {
		if r = measure(step); good(r) {
			break
		}
	}
	return r
}

// atLimit returns whether a result is that limit.
func atLimit(limit float64) func(capacity.Report) bool {
	return func(r capacity.Report) bool {
		return math.Abs(r.Capacity.EventsPerSecond/limit-1) <= 0.10 && !r.LowerBound && r.StopReason == capacity.StopPlateau
	}
}

// packageOf returns the directory of an output in output/, with "-" for "_".
func packageOf(typ config.OutputType) string {
	switch typ {
	case config.OutputTypePrometheusRemoteWrite:
		return "promrw"
	case config.OutputTypePrometheusScrape:
		return "promscrape"
	default:
		return string(typ)
	}
}

// TestEveryOutputCanBeMeasured fails when a new output has no support for blitz capacity,
// or no test of its result. TestCapacityLimit in the package of each output has that.
func TestEveryOutputCanBeMeasured(t *testing.T) {
	types := outputTypes(t)
	require.Contains(t, types, config.OutputTypeHEC)
	docs, err := os.ReadFile(filepath.Join("..", "..", "docs", "capacity.md"))
	require.NoError(t, err)
	for _, typ := range types {
		t.Run(string(typ), func(t *testing.T) {
			tests, err := filepath.Glob(filepath.Join("..", "..", "output", strings.ReplaceAll(packageOf(typ), "-", "_"), "limit_test.go"))
			require.NoError(t, err)
			require.NotEmpty(t, tests, "write a limit_test.go with a target that has a known limit")
			require.Contains(t, string(docs), "| `"+string(typ)+"`", "docs/capacity.md has to say what the result means")
			for _, transport := range []config.SyslogTransport{config.SyslogTransportTCP, config.SyslogTransportUDP} {
				path := writeConfig(t, fmt.Sprintf(`output: {type: %s, hec: {host: 127.0.0.1, port: 1, token: x, index: x, batchTimeout: 1s}, stdout: {flushInterval: 1s}, file: {path: '%s'}, syslog: {host: 127.0.0.1, port: 1, transport: %s},
  tcp: {host: 127.0.0.1, port: 1}, udp: {host: 127.0.0.1, port: 1}, otlp-grpc: {host: 127.0.0.1, port: 1}, flow: {host: 127.0.0.1, port: 1},
  prometheus-scrape: {listenAddress: '127.0.0.1:0'}, sse: {listenAddress: '127.0.0.1:0'}, prometheus-remote-write: {endpoint: 'http://127.0.0.1:1/'}}
generator: {type: json}`, typ, filepath.Join(t.TempDir(), "x"), transport))
				cfg, err := loadConfig(viper.New(), path)
				require.NoError(t, err)
				mode := &capacityMode{step: 10 * time.Second, maxData: 1000, reportPath: "x"}
				require.NoError(t, mode.prepare(cfg))
				outputs, err := newRunOutputs(zap.NewNop(), cfg, &plugins.Set{}, embed.NopTelemetry())
				require.NoError(t, err)
				defer func() { _ = outputs.Stop(t.Context()) }()
				require.NoError(t, mode.attach(outputs, false))
				require.NotEmpty(t, mode.traits.Title)
				require.NotEmpty(t, mode.traits.Meaning)
				require.NotEmpty(t, mode.traits.Proof)
				require.NotEmpty(t, mode.traits.Records)
				_, raises := outputs.builtIn.(capacity.Raiser)
				require.Equal(t, mode.traits.Load != capacity.ByRate, raises)
			}
		})
	}
}

// TestCapacityOfOTLP also has a generator of traces, which has to be fast enough. The limit
// is far below what Blitz can send on a slow and busy machine.
func TestCapacityOfOTLP(t *testing.T) {
	t.Parallel()
	const limit = 500 // One worker sends 100 at most.
	var s *capacitytest.OTLP
	r := measureAgain(atLimit(limit), func(step string) capacity.Report {
		s = &capacitytest.OTLP{Schedule: capacitytest.Schedule{Limit: limit}, Base: 250 * time.Millisecond}
		return (&outputRun{
			output:    fmt.Sprintf("{type: otlp-grpc, otlp-grpc: {host: 127.0.0.1, port: %d, maxExportBatchSize: 25}}", s.Serve(t)),
			generator: "{type: traces}", args: []string{"--max-data", "2GB", "--step", step},
		}).measure(t)
	})
	capacitytest.RequireLimit(t, limit, capacity.ProofConfirmed, r)
	require.Equal(t, capacity.StopPlateau, r.StopReason)
	require.Equal(t, s.Taken.Load(), r.Confirmed.Events)
}

func TestCapacityOfStdout(t *testing.T) {
	t.Parallel()
	t.Run("finds the limit", func(t *testing.T) {
		t.Parallel()
		const limit = 500 // Far below what Blitz can send on a slow and busy machine.
		var l *capacitytest.Reader
		report := measureAgain(atLimit(limit), func(step string) capacity.Report {
			r, w, err := os.Pipe()
			require.NoError(t, err)
			l = &capacitytest.Reader{Schedule: capacitytest.Schedule{Limit: limit}}
			go l.Read(r)
			defer func() { require.NoError(t, w.Close()) }()
			return (&outputRun{generator: "{type: nginx}", output: "{type: stdout}", stdout: w, args: []string{"--max-data", "2GB", "--step", step}}).measure(t)
		})
		capacitytest.RequireLimit(t, limit, capacity.ProofWritten, report)
		l.RequireAll(t, report)
	})
	t.Run("the reader goes away", func(t *testing.T) {
		t.Parallel()
		r, w, err := os.Pipe()
		require.NoError(t, err)
		go func() {
			_, _ = io.CopyN(io.Discard, r, 100)
			_ = r.Close()
		}()
		run := &outputRun{output: "{type: stdout}", stdout: w}
		require.Contains(t, run.run(t), "Stopped because: error: ")
		_ = w.Close()
	})
	t.Run("without a file for the report", func(t *testing.T) {
		t.Parallel()
		path := writeConfig(t, "generator: {type: json}\noutput: {type: stdout}")
		cmd := exec.Command(os.Args[0], "capacity", "--config", path, "--max-data", "1MB") // #nosec G204 -- the test binary
		cmd.Env = append(os.Environ(), runMainEnv+"=1")
		out, err := cmd.CombinedOutput()
		require.Error(t, err)
		require.Contains(t, string(out), "--report")
	})
}

// TestCapacityOfUDP compares each step with the packets that the socket of the target got
// or had to drop in the same time, which Blitz cannot know. So it does not matter how
// fast this machine is, or whether that changes. Only a pause between the two counts can
// spoil it.
func TestCapacityOfUDP(t *testing.T) {
	t.Parallel()
	var off float64
	for range 3 {
		if off = offFromUDP(t); off <= 0.10 {
			break
		}
	}
	require.LessOrEqual(t, off, 0.10)
}

// offFromUDP returns the largest relative difference between a step and its target.
func offFromUDP(t *testing.T) (off float64) {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	port := conn.LocalAddr().(*net.UDPAddr).Port
	var received atomic.Int64
	go func() {
		buf := make([]byte, 64<<10)
		for {
			if _, _, err := conn.ReadFromUDP(buf); err != nil {
				return
			}
			received.Add(1)
		}
	}()
	arrived := func() int64 { return received.Load() + droppedPackets(t, port) }
	var points []point
	done, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				points = append(points, point{time.Now(), arrived()})
			}
		}
	}()
	run := &outputRun{
		output: fmt.Sprintf("{type: udp, udp: {host: 127.0.0.1, port: %d}}", port), env: []string{"GOMAXPROCS=2"},
		args: []string{"--max-data", "20GB", "--step", "1s", "--max-workers", "3"},
	}
	r := run.measure(t)
	close(done)
	<-ended
	require.Equal(t, capacity.ProofSent, r.Proof)
	require.Equal(t, capacity.StopWorkers, r.StopReason)
	require.Nil(t, r.Recommendation)
	require.False(t, r.BlitzLimited)
	require.LessOrEqual(t, received.Load(), r.Sent.Events)
	if !canCountDrops {
		return 0
	}
	require.Eventually(t, func() bool { return arrived() == r.Sent.Events }, patience, tick, "sent %d, arrived %d", r.Sent.Events, arrived())
	steps := 0
	for line := range bytes.Lines(run.stderr.Bytes()) {
		var step struct {
			Message, Timestamp string
			EventsPerSecond    float64
			Stable             bool
		}
		if json.Unmarshal(line, &step) != nil || step.Message != "Measured a step" || !step.Stable {
			continue
		}
		steps++
		end, err := time.Parse("2006-01-02T15:04:05.000Z0700", step.Timestamp)
		require.NoError(t, err)
		off = max(off, math.Abs(step.EventsPerSecond/slopeOf(points, end.Add(-time.Second), end)-1))
	}
	require.Positive(t, steps)
	return off
}

// point is a count at a time.
type point struct {
	at time.Time
	n  int64
}

// slopeOf returns the rate between two times by least squares, as the measurement does.
func slopeOf(points []point, from, to time.Time) float64 {
	var n, meanT, meanC, both, square float64
	each := func(f func(t, c float64)) {
		for _, p := range points {
			if !p.at.Before(from) && !p.at.After(to) {
				f(p.at.Sub(from).Seconds(), float64(p.n))
			}
		}
	}
	each(func(t, c float64) { n++; meanT += t; meanC += c })
	meanT, meanC = meanT/n, meanC/n
	each(func(t, c float64) { both += (t - meanT) * (c - meanC); square += (t - meanT) * (t - meanT) })
	return both / square
}

// TestCapacityWithTheRest runs a process with some more outputs: tcp, udp, file and the
// two for Prometheus.
func TestCapacityWithTheRest(t *testing.T) {
	t.Parallel()
	t.Run("nobody listens", func(t *testing.T) {
		t.Parallel()
		for typ, want := range map[string]string{"tcp": "failed to connect", "udp": "failed to write"} {
			r := &outputRun{output: fmt.Sprintf("{type: %s, %[1]s: {host: 127.0.0.1, port: %d}}", typ, silentPort(t, typ))}
			require.Contains(t, r.run(t), "Stopped because: error: "+want)
			require.Equal(t, 1, r.code)
		}
	})
	t.Run("more than fits on the disk", func(t *testing.T) {
		t.Parallel()
		r := &outputRun{output: fmt.Sprintf("{type: file, file: {path: '%s'}}", filepath.Join(t.TempDir(), "a", "b", "x.log")),
			args: []string{"--max-data", "1000000GB"}}
		r.run(t)
		require.Equal(t, 1, r.code)
		require.Contains(t, r.stderr.String(), "the disk could fill up")
	})
	t.Run("prometheus remote write", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			requests.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()
		r := measureAgain(func(r capacity.Report) bool { return r.StopReason == capacity.StopData }, func(step string) capacity.Report {
			return (&outputRun{
				output:    fmt.Sprintf("{type: prometheus-remote-write, prometheus-remote-write: {endpoint: '%s'}}", server.URL),
				generator: "{type: hostmetrics}", args: []string{"--max-data", "2MB", "--step", step},
			}).measure(t)
		})
		require.Equal(t, capacity.StopData, r.StopReason)
		require.Equal(t, capacity.ProofConfirmed, r.Proof)
		require.Equal(t, r.Sent, r.Confirmed)
		require.Greater(t, requests.Load(), int64(20))
	})
	t.Run("prometheus scrape", func(t *testing.T) {
		t.Parallel()
		addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			for ctx.Err() == nil {
				if resp, err := http.Get("http://" + addr + "/metrics"); err == nil { // #nosec G107 -- the test's own process
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				<-time.After(50 * time.Millisecond)
			}
		}()
		text := (&outputRun{
			output:    fmt.Sprintf("{type: prometheus-scrape, prometheus-scrape: {listenAddress: '%s'}}", addr),
			generator: "{type: hostmetrics}", args: []string{"--max-data", "3MB", "--step", "1s"},
		}).run(t)
		require.Contains(t, text, "Stopped because: data limit")
		require.Contains(t, text, "scrape timeout of 10 s, which is assumed")
	})
}

// TestCapacityReportFile pins that a report never gets lost, and that an existing one stays
// until there is another.
func TestCapacityReportFile(t *testing.T) {
	t.Parallel()
	short := []string{"--max-data", "2MB", "--step", "1s"}
	t.Run("in a missing directory", func(t *testing.T) {
		t.Parallel()
		out := &lockedBuffer{}
		r := &outputRun{output: "{type: stdout}", stdout: out, args: short, report: filepath.Join(t.TempDir(), "missing", "report")}
		r.run(t)
		require.Equal(t, 1, r.code)
		require.Contains(t, r.stderr.String(), "--report: open ")
		require.Empty(t, out.String(), "nothing was sent")
		require.NotContains(t, r.stderr.String(), "The measurement has begun")
	})
	for typ, args := range map[string][]string{"file": append([]string{"--json"}, short...), "stdout": short} {
		t.Run("on a full disk, output "+typ, func(t *testing.T) {
			t.Parallel()
			const full = "/dev/full"
			if _, err := os.Stat(full); err != nil {
				t.Skip(err)
			}
			out := &lockedBuffer{}
			r := &outputRun{output: fmt.Sprintf("{type: %s, file: {path: '%s'}}", typ, filepath.Join(t.TempDir(), "x.log")), stdout: out, args: args, report: full}
			cmd := r.command(t)
			require.Error(t, cmd.Run())
			require.Equal(t, 1, cmd.ProcessState.ExitCode())
			require.Contains(t, r.stderr.String(), "write the report: write /dev/full: no space left on device")
			if typ == "stdout" { // which has the data
				require.Contains(t, r.stderr.String(), "\nStopped because: ")
				require.NotContains(t, out.String(), "Stopped because: ")
				return
			}
			var report capacity.Report
			require.NoError(t, json.Unmarshal([]byte(out.String()), &report), out)
			require.NotNil(t, report.Capacity)
		})
	}
	t.Run("without a measurement", func(t *testing.T) {
		t.Parallel()
		hec := fmt.Sprintf("{type: hec, hec: {host: 127.0.0.1, port: %d, token: x, index: x}}", silentPort(t, "tcp"))
		old := filepath.Join(t.TempDir(), "report")
		require.NoError(t, os.WriteFile(old, []byte("an earlier report"), 0o600))
		r := &outputRun{output: hec, args: short, report: old}
		require.Equal(t, "an earlier report", r.run(t))
		require.Equal(t, 1, r.code)

		r = &outputRun{output: hec, args: short}
		r.run(t)
		require.Equal(t, 1, r.code)
		require.NoFileExists(t, r.report, "an empty one says nothing")
	})
	t.Run("over a longer one", func(t *testing.T) {
		t.Parallel()
		old := filepath.Join(t.TempDir(), "report")
		require.NoError(t, os.WriteFile(old, bytes.Repeat([]byte("old"), 100_000), 0o600))
		r := &outputRun{output: "{type: nop}", args: short, report: old}
		text := r.run(t)
		require.Zero(t, r.code, &r.stderr)
		require.Contains(t, text, "Stopped because: ")
		require.NotContains(t, text, "oldold")
	})
}

// takesLogs is the description of a plugin that is an output for logs.
func takesLogs() *pluginv1.DescribeResponse {
	return &pluginv1.DescribeResponse{Name: "acme", InterfaceVersions: []uint32{1}, Output: &pluginv1.OutputCapability{TypeUrls: []string{recordwire.LogsURL}}}
}

// pluginToMeasure installs a plugin and returns a run with it, and its journal.
func pluginToMeasure(t *testing.T, p plugintest.Plugin) (r *outputRun, journal string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	p.Journal, p.Sink.File = filepath.Join(dir, "journal"), filepath.Join(dir, "taken")
	plugintest.Install(t, filepath.Join(dir, "plugins"), "acme")
	args := plugintest.Args(t, p)
	return &outputRun{
		output: "{type: nop}", env: []string{"BLITZ_PLUGIN_DIR=" + filepath.Join(dir, "plugins")},
		more: fmt.Sprintf("plugins:\n  - name: acme\n    args: ['%s', '%s']\n", args[0], strings.ReplaceAll(args[1], "'", "''")),
	}, p.Journal
}

func TestCapacityOfPlugins(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, sink plugintest.Sink) *outputRun {
		r, _ := pluginToMeasure(t, plugintest.Plugin{Description: takesLogs(), Sink: sink})
		return r
	}
	t.Run("rejects", func(t *testing.T) {
		t.Parallel()
		r := run(t, plugintest.Sink{RejectEvery: 100})
		report := r.measure(t)
		require.Equal(t, "plugin acme", report.Output)
		require.Equal(t, capacity.ProofConfirmed, report.Proof)
		require.Equal(t, capacity.StopOverload, report.StopReason)
		require.Contains(t, report.StopDetail, "not wanted")
	})
	t.Run("crashes", func(t *testing.T) {
		t.Parallel()
		r := run(t, plugintest.Sink{CrashAfter: 100})
		report := r.measure(t)
		require.Equal(t, capacity.StopError, report.StopReason, report.StopDetail)
		require.True(t, report.LowerBound)
	})
}

// TestCapacityRefusesOtherPlugins pins that nothing is measured, and that the plugin does
// not begin its work, unless it is an output and nothing else.
func TestCapacityRefusesOtherPlugins(t *testing.T) {
	t.Parallel()
	producer := &pluginv1.ProducerCapability{TypeUrls: []string{recordwire.LogsURL}}
	both := takesLogs()
	both.Producer = producer
	for name, description := range map[string]*pluginv1.DescribeResponse{
		"producer":            {Name: "acme", InterfaceVersions: []uint32{1}, Producer: producer},
		"effector":            effector("acme"),
		"producer and output": both,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, journal := pluginToMeasure(t, plugintest.Plugin{Description: description})
			require.Empty(t, r.run(t))
			require.Equal(t, 1, r.code)
			require.Contains(t, r.stderr.String(), "only if it is an output and nothing else")
			require.NotRegexp(t, "(?m)^(initialize|start|generate|consume)", strings.Join(plugintest.Journal(t, journal), "\n"))
		})
	}
}

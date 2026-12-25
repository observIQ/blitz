package main

// These tests run blitz capacity as a real process against a HEC server with a known
// limit. The limit is a schedule: every event has its turn, so what the server takes in
// a second does not depend on how busy this machine is, as long as Blitz sends enough.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/config"
	"github.com/stretchr/testify/require"
)

const capacityToken = "secret-capacity-token"

// limitedHEC is a HEC endpoint that takes only so many events in a second.
type limitedHEC struct {
	limit   float64       // events per second, 0 for no limit
	base    time.Duration // what every request takes at least
	ack     bool          // the token has indexer acknowledgment on
	queue   bool          // answer at once, and index at the limit
	refuse  bool          // answer 503 over the limit instead of waiting
	slowed  float64       // the limit is this share of itself with more than 4 requests at once
	warnAt  int           // answer code 24 after so many events
	noIndex bool          // refuse the index

	mu       sync.Mutex
	next     time.Time // when the next event has its turn
	active   int
	events   int
	raw      int // bytes of the requests without compression
	refused  int
	after    int // requests that came later than 1 second after the first refusal
	firstNo  time.Time
	gzipped  bool
	acks     map[string]map[string]time.Time // by channel and ID: when it is indexed
	badToken bool
}

func (s *limitedHEC) answer(w http.ResponseWriter, status, code int, text string) {
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"text":%q,"code":%d}`, text, code)
}

func (s *limitedHEC) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Splunk "+capacityToken {
		s.answer(w, http.StatusForbidden, 4, "Invalid token")
		return
	}
	if r.URL.Path == "/services/collector/ack" {
		s.serveACK(w, r)
		return
	}
	var body io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		z, err := gzip.NewReader(r.Body)
		if err != nil {
			s.answer(w, http.StatusBadRequest, 6, "Invalid data format")
			return
		}
		body = z
	}
	b, _ := io.ReadAll(body)
	if s.noIndex {
		s.answer(w, http.StatusBadRequest, 7, "Incorrect index")
		return
	}
	n := bytes.Count(b, []byte("\n"))
	turn, id, ok := s.take(r, n, len(b))
	if !ok {
		s.answer(w, http.StatusServiceUnavailable, 9, "Server is busy")
		return
	}
	if s.queue {
		turn = time.Time{}
	}
	timer := time.NewTimer(max(s.base, time.Until(turn)+s.base))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-r.Context().Done():
	}
	s.mu.Lock()
	s.active--
	warn := s.warnAt > 0 && s.events > s.warnAt
	s.mu.Unlock()
	switch {
	case warn:
		s.answer(w, http.StatusOK, 24, "Queue is nearing capacity")
	case s.ack:
		_, _ = fmt.Fprintf(w, `{"text":"Success","code":0,"ackId":%s}`, id)
	default:
		s.answer(w, http.StatusOK, 0, "Success")
	}
}

// take gives a request with n events its turn.
func (s *limitedHEC) take(r *http.Request, n, size int) (turn time.Time, id string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if !s.firstNo.IsZero() && now.Sub(s.firstNo) > time.Second {
		s.after++
	}
	s.gzipped = s.gzipped || r.Header.Get("Content-Encoding") == "gzip"
	// Unused turns are lost, apart from a few for the jitter of this machine. More would
	// let a step go over the limit for a while.
	const lag, queue = 20 * time.Millisecond, 100 * time.Millisecond
	if earliest := now.Add(-lag); s.next.Before(earliest) {
		s.next = earliest
	}
	limit := s.limit
	if s.slowed > 0 && s.active >= 4 {
		limit *= s.slowed
	}
	if s.refuse && s.next.After(now.Add(queue)) {
		s.refused++
		if s.firstNo.IsZero() {
			s.firstNo = now
		}
		return turn, "", false
	}
	if limit > 0 {
		s.next = s.next.Add(time.Duration(float64(n) / limit * float64(time.Second)))
		if !s.refuse {
			turn = s.next
		}
	}
	s.events += n
	s.raw += size
	s.active++
	if s.ack {
		channel := r.Header.Get("X-Splunk-Request-Channel")
		if s.acks == nil {
			s.acks = map[string]map[string]time.Time{}
		}
		if s.acks[channel] == nil {
			s.acks[channel] = map[string]time.Time{}
		}
		id = strconv.Itoa(len(s.acks[channel]))
		s.acks[channel][id] = s.next
	}
	return turn, id, true
}

func (s *limitedHEC) serveACK(w http.ResponseWriter, r *http.Request) {
	if !s.ack {
		s.answer(w, http.StatusBadRequest, 14, "ACK is disabled")
		return
	}
	var asked struct{ Acks []int }
	_ = json.NewDecoder(r.Body).Decode(&asked)
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := map[string]bool{}
	for _, n := range asked.Acks {
		id := strconv.Itoa(n)
		at, known := s.acks[r.Header.Get("X-Splunk-Request-Channel")][id]
		answer[id] = known && !at.After(time.Now())
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"acks": answer})
}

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
func (r capacityRun) command(t *testing.T, s *limitedHEC) (cmd *exec.Cmd, stdout, stderr *bytes.Buffer) {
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
`, r.generator, server.URL[strings.LastIndex(server.URL, ":")+1:], capacityToken, tls, r.hec, freePort(t)))
	cmd = exec.Command(os.Args[0], append([]string{"capacity", "--config", config}, r.args...)...) // #nosec G204 -- the test binary
	cmd.Env = append(append(os.Environ(), runMainEnv+"=1"), r.env...)
	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd, stdout, stderr
}

// run waits for the process, and returns its output and exit code.
func (r capacityRun) run(t *testing.T, s *limitedHEC) (stdout, stderr string, code int) {
	t.Helper()
	cmd, out, errOut := r.command(t, s)
	require.NoError(t, cmd.Start())
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	defer stop()
	_ = cmd.Wait()
	require.NoError(t, ctx.Err(), "blitz capacity did not end\n%s", errOut)
	require.NotContains(t, out.String()+errOut.String(), capacityToken)
	return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
}

// measure is run for one that has to work, with the JSON report.
func (r capacityRun) measure(t *testing.T, s *limitedHEC) capacity.Report {
	t.Helper()
	if len(r.args) == 0 {
		r.args = []string{"--max-data", "1GB", "--step", "1s"}
	}
	r.args = append(r.args, "--json")
	stdout, stderr, code := r.run(t, s)
	require.Zero(t, code, "%s%s", stdout, stderr)
	var report capacity.Report
	require.NoError(t, json.Unmarshal([]byte(stdout), &report), stdout)
	t.Logf("limit %.0f/s, measured %.0f/s with %d workers, %s", s.limit, report.Capacity.EventsPerSecond, report.Capacity.Workers, report.StopReason)
	return report
}

func requireLimit(t *testing.T, s *limitedHEC, r capacity.Report) {
	t.Helper()
	require.InEpsilon(t, s.limit, r.Capacity.EventsPerSecond, 0.10, "%+v", r)
	require.False(t, r.LowerBound, "%+v", r)
	require.Positive(t, r.Recommendation.Workers)
	require.LessOrEqual(t, r.Recommendation.EventsPerSecond, 0.72*r.Capacity.EventsPerSecond)
}

// measureLimit measures until the result is that limit, with longer steps each time, since
// a busy computer can spoil it. It checks the last one. want can be empty.
func measureLimit(t *testing.T, run capacityRun, want capacity.StopReason, target func() *limitedHEC) (s *limitedHEC, r capacity.Report) {
	t.Helper()
	for _, step := range []string{"1s", "2s", "4s"} {
		run.args = []string{"--max-data", "1GB", "--step", step}
		s = target()
		r = run.measure(t, s)
		found := math.Abs(r.Capacity.EventsPerSecond/s.limit-1) <= 0.10 && !r.LowerBound
		if found && (want == "" || r.StopReason == want) {
			break
		}
	}
	requireLimit(t, s, r)
	return s, r
}

func TestCapacityFindsTheLimit(t *testing.T) {
	// Far below what Blitz can send on a slow and busy machine. One worker sends 250 at most.
	const limit, base = 500, 200 * time.Millisecond
	t.Run("accepted", func(t *testing.T) {
		t.Parallel()
		s, r := measureLimit(t, capacityRun{}, capacity.StopPlateau, func() *limitedHEC {
			return &limitedHEC{limit: limit, base: base}
		})
		require.Equal(t, capacity.StopPlateau, r.StopReason)
		require.False(t, r.Acknowledged)
		require.EqualValues(t, s.events, r.Sent.Events)
		require.EqualValues(t, s.raw, r.Sent.Bytes)
	})
	t.Run("acknowledged", func(t *testing.T) {
		t.Parallel()
		s, r := measureLimit(t, capacityRun{}, capacity.StopPlateau, func() *limitedHEC {
			return &limitedHEC{limit: limit, base: base, ack: true}
		})
		require.Equal(t, capacity.StopPlateau, r.StopReason)
		require.True(t, r.Acknowledged)
		require.EqualValues(t, s.events, r.Confirmed.Events)
	})
	t.Run("acknowledged later than accepted", func(t *testing.T) {
		t.Parallel()
		_, r := measureLimit(t, capacityRun{}, capacity.StopBehind, func() *limitedHEC {
			return &limitedHEC{limit: 300, base: base, ack: true, queue: true}
		})
		require.Equal(t, capacity.StopBehind, r.StopReason)
	})
	t.Run("gzip", func(t *testing.T) {
		t.Parallel()
		s, r := measureLimit(t, capacityRun{hec: ", compression: gzip"}, "", func() *limitedHEC {
			return &limitedHEC{limit: limit, base: base}
		})
		require.True(t, s.gzipped)
		require.Less(t, r.Capacity.WireBytesPerSecond, r.Capacity.BytesPerSecond/2)
		require.Less(t, r.Recommendation.RequestWireBytes, r.Recommendation.RequestBytes/2)
	})
	t.Run("refuses", func(t *testing.T) {
		t.Parallel()
		// 12.5 workers of 312.5 a second each.
		s, r := measureLimit(t, capacityRun{}, capacity.StopOverload, func() *limitedHEC {
			return &limitedHEC{limit: 3906, base: 160 * time.Millisecond, refuse: true}
		})
		require.Equal(t, capacity.StopOverload, r.StopReason)
		require.Contains(t, r.StopDetail, "Server is busy")
		require.LessOrEqual(t, s.refused, 20, "at most what was on its way")
		require.Zero(t, s.after, "requests after the first refusal")
	})
	t.Run("slows down", func(t *testing.T) {
		t.Parallel()
		measureLimit(t, capacityRun{}, "", func() *limitedHEC {
			return &limitedHEC{limit: limit, base: 128 * time.Millisecond, slowed: 0.5}
		})
	})
	t.Run("nearly full", func(t *testing.T) {
		t.Parallel()
		s := &limitedHEC{limit: limit, base: base, warnAt: 1500}
		r := capacityRun{}.measure(t, s)
		require.Equal(t, capacity.StopOverload, r.StopReason)
		require.Contains(t, r.StopDetail, "nearing capacity")
	})
}

// TestCapacityWhenBlitzIsTheLimit gives Blitz one CPU and much to compress, and a server
// that answers at once.
func TestCapacityWhenBlitzIsTheLimit(t *testing.T) {
	s := &limitedHEC{}
	r := capacityRun{
		hec: ", compression: gzip", env: []string{"GOMAXPROCS=1"},
		args: []string{"--max-data", "100GB", "--step", "1s", "--max-time", "60s"},
	}.measure(t, s)
	require.True(t, r.LowerBound, "%+v", r)
	require.True(t, r.BlitzLimited, "%+v", r)
}

func TestCapacityKeepsItsLimits(t *testing.T) {
	t.Run("data", func(t *testing.T) {
		t.Parallel()
		// A step takes 160 kB or more, so this ends in the third, before there can be a
		// plateau.
		s := &limitedHEC{base: 100 * time.Millisecond}
		r := capacityRun{args: []string{"--max-data", "480KB", "--step", "1s"}}.measure(t, s)
		require.Equal(t, capacity.StopData, r.StopReason)
		require.True(t, r.LowerBound)
		require.LessOrEqual(t, s.raw, 480_000)
		require.Greater(t, s.raw, 456_000)
		require.EqualValues(t, s.raw, r.Sent.Bytes)
	})
	t.Run("time", func(t *testing.T) {
		t.Parallel()
		s := &limitedHEC{limit: 10000, base: 20 * time.Millisecond}
		r := capacityRun{args: []string{"--max-data", "1GB", "--step", "1s", "--max-time", "4s"}}.measure(t, s)
		require.Equal(t, capacity.StopTime, r.StopReason)
		require.True(t, r.LowerBound)
		require.GreaterOrEqual(t, r.Seconds, 4.0)
		require.Less(t, r.Seconds, 6.0)
	})
	t.Run("workers", func(t *testing.T) {
		t.Parallel()
		s := &limitedHEC{base: 20 * time.Millisecond}
		r := capacityRun{tls: true, args: []string{"--max-data", "1GB", "--step", "1s", "--max-workers", "2"}}.measure(t, s)
		require.Equal(t, capacity.StopWorkers, r.StopReason)
		require.True(t, r.LowerBound)
		require.Len(t, r.Steps, 2)
	})
}

func TestCapacityRefusesToStart(t *testing.T) {
	for name, c := range map[string]struct {
		run  capacityRun
		want string
	}{
		"no index":       {capacityRun{index: noIndex, args: []string{"--max-data", "1MB"}}, "output.hec.index"},
		"no data limit":  {capacityRun{}, "--max-data"},
		"bad data limit": {capacityRun{args: []string{"--max-data", "many"}}, `"many"`},
		"zero data":      {capacityRun{args: []string{"--max-data", "0"}}, "--max-data"},
		"short step":     {capacityRun{args: []string{"--max-data", "1MB", "--step", "1ms"}}, "--step"},
		"no time":        {capacityRun{args: []string{"--max-data", "1MB", "--max-time", "0s"}}, "--max-time"},
		"no workers":     {capacityRun{args: []string{"--max-data", "1MB", "--max-workers", "0"}}, "--max-workers"},
		"no logs":        {capacityRun{generator: "{type: nop}", args: []string{"--max-data", "1MB"}}, "generator.type"},
		"a count":        {capacityRun{generator: "{type: json, count: 5}", args: []string{"--max-data", "1MB"}}, "count"},
		"a replay":       {capacityRun{generator: "{type: filegen, filegen: {source: x, mode: replay}}", args: []string{"--max-data", "1MB"}}, "replay"},
		"another output": {capacityRun{args: []string{"--max-data", "1MB", "--output-type", "stdout"}}, "output.type"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := &limitedHEC{}
			stdout, stderr, code := c.run.run(t, s)
			require.Equal(t, 1, code)
			require.Empty(t, stdout)
			require.Contains(t, stderr, c.want)
			require.Zero(t, s.events)
		})
	}
	t.Run("wrong token", func(t *testing.T) {
		t.Parallel()
		s := &limitedHEC{}
		_, stderr, code := capacityRun{args: []string{"--max-data", "1MB", "--output-hec-token", "another-secret"}}.run(t, s)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "Invalid token")
		require.NotContains(t, stderr, "another-secret")
	})
	t.Run("wrong index", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := capacityRun{args: []string{"--max-data", "1MB"}}.run(t, &limitedHEC{noIndex: true})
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

// TestCapacityReportsAsText also takes the lines of a generator.
func TestCapacityReportsAsText(t *testing.T) {
	s := &limitedHEC{limit: 5000, base: 20 * time.Millisecond}
	stdout, stderr, code := capacityRun{generator: "{type: nginx}", args: []string{"--max-data", "1GB", "--step", "1s"}}.run(t, s)
	require.Zero(t, code, stderr)
	t.Log("\n" + stdout)
	for _, want := range []string{"events/s", "accepted, not indexed", "num_consumers", "max_content_length_logs", "Stopped because"} {
		require.Contains(t, stdout, want)
	}
	for sc := bufio.NewScanner(strings.NewReader(stdout)); sc.Scan(); {
		require.False(t, strings.HasPrefix(sc.Text(), "{"), "a log line in the report: %s", sc.Text())
	}
}

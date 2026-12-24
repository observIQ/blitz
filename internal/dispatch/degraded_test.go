package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
)

// degraded runs g until it has sent n records under e, which holds for its
// machine from the start.
func degraded(t *testing.T, g config.Generator, n int64, e condition.Effect) *sink {
	t.Helper()
	tracker := count.NewTracker(n)
	out := running(t, g, clockwork.NewRealClock(), tracker, func(on datagen.Endpoint) []condition.Effect {
		e.Target = on
		return []condition.Effect{e}
	})
	select {
	case <-tracker.Done():
	case <-time.After(20 * time.Second):
		t.Fatalf("only %d of %d records", tracker.Emitted(), n)
	}
	return out
}

// degradedInTime is degraded for a generator that needs more time than a test has.
func degradedInTime(t *testing.T, g config.Generator, n int64, e condition.Effect) *sink {
	t.Helper()
	clock, tracker := clockwork.NewFakeClock(), count.NewTracker(n)
	out := running(t, g, clock, tracker, func(on datagen.Endpoint) []condition.Effect {
		e.Target = on
		return []condition.Effect{e}
	})
	require.Eventually(t, advancing(clock, time.Minute, func() bool { return tracker.Emitted() == n }), 20*time.Second, time.Millisecond)
	return out
}

// durations finds how long something took in the text of a log: in a field or phrase that
// names it, or as the request time before the last field of an NGINX access log.
var durations = regexp.MustCompile(`(?i)(?:duration|elapsed|took|request_time|response_time)[a-z_]*\W{1,4}(\d+(?:\.\d+)?)|" ([\d.]+) "[^"]*"$`)

// stretched reports whether the durations in the text of the logs are 100 times as long.
// Only the first in each counts: the message of a JSON log can name another one.
func stretched(t *testing.T, out *sink) bool {
	found := 0
	for _, r := range out.logs {
		m := durations.FindStringSubmatch(r.Message)
		if m == nil {
			continue
		}
		digits := strings.ReplaceAll(m[1]+m[2], ".", "") // NGINX has thousandths of a second
		v, err := strconv.ParseInt(digits, 10, 64)
		require.NoError(t, err, r.Message)
		if v%100 != 0 {
			return false
		}
		found++
	}
	return found > len(out.logs)/2 // fewer are texts that name a round one now and then
}

// measures returns what spans and metrics tell about how long things take and how busy
// the machine is, on average. Each value is larger when that is more.
func measures(out *sink) map[string]float64 {
	sums, values := map[string]float64{}, map[string]float64{}
	add := func(name string, v float64) { sums[name] += v; values[name]++ }
	for _, s := range out.spans {
		add("duration", s.EndTime.Sub(s.StartTime).Seconds())
	}
	first := map[string]embed.MetricPoint{}
	for _, p := range out.points {
		if p.DoubleValue == nil {
			continue
		}
		if p.Name != "process.cpu.time" {
			add(p.Name, *p.DoubleValue)
			continue
		}
		// It counts since the process began, so what it adds in a second matters.
		key := fmt.Sprint(p.Metadata.Attributes, p.Metadata.Resource)
		if f, ok := first[key]; !ok {
			first[key] = p
		} else if s := p.Metadata.Timestamp.Sub(f.Metadata.Timestamp).Seconds(); s > 0 {
			add(p.Name, (*p.DoubleValue-*f.DoubleValue)/s)
		}
	}
	for name := range sums {
		sums[name] /= values[name]
	}
	return sums
}

// allFail reports whether every record that could report a failure does.
func allFail(out *sink) bool {
	failed, all := 0, 0
	for _, r := range out.logs {
		all++
		if slices.Contains([]string{"ERROR", "FATAL", "CRITICAL", "ALERT", "EMERGENCY"}, strings.ToUpper(r.Metadata.Severity)) {
			failed++
		}
	}
	for _, s := range out.spans {
		if s.ParentSpanID == "" {
			all++
			failed += min(s.StatusCode, 2) / 2
		}
	}
	return all > 0 && failed == all
}

// What a generator is said to show is what its records do, with each option that changes
// what is in them.
func TestGeneratorsShowWhatTheySay(t *testing.T) {
	gens := hookedGenerators(t)
	delete(gens, "hardware") // its records are about the components, not how the system works
	variant := func(of, name string, change func(*config.Generator)) {
		g := gens[of]
		change(&g)
		gens[name] = g
	}
	variant("json", "json default", func(g *config.Generator) { g.JSON.Type = "default" })
	variant("json", "json pii", func(g *config.Generator) { g.JSON.Type = "pii" })
	variant("kubernetes", "kubernetes cri-o", func(g *config.Generator) { g.Kubernetes.Format = config.KubernetesFormatCRIO })
	variant("f5 nginx", "f5", func(g *config.Generator) { g.F5.EnabledProducts = nil })
	variant("hostmetrics", "hostmetrics default", func(g *config.Generator) { g.HostMetrics.Scrapers = nil })
	variant("hostmetrics", "hostmetrics memory and cpu", func(g *config.Generator) { g.HostMetrics.Scrapers = []string{"memory", "cpu"} })
	variant("hostmetrics", "hostmetrics memory and disk", func(g *config.Generator) { g.HostMetrics.Scrapers = []string{"memory", "disk"} })
	for _, s := range config.ValidScrapers {
		variant("hostmetrics", "hostmetrics "+s, func(g *config.Generator) { g.HostMetrics.Scrapers = []string{s} })
	}
	for name, g := range gens {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			records, latency, run := int64(200), 100.0, degraded
			switch g.Type {
			case config.GeneratorTypeTraces:
				latency = 3 // a span is sent when it ends
			case config.GeneratorTypeHostMetrics:
				// The same values each time, and long enough for a process to use some time.
				g.HostMetrics.Seed = 1
				records, run = 20, degradedInTime
			case config.GeneratorTypeFile:
				records = 6 // all lines of the file
			}
			usual, slow := run(t, g, records, condition.Effect{}), run(t, g, records, condition.Effect{Latency: latency})
			var longer []string
			before := measures(usual)
			for name, v := range measures(slow) {
				if v > 1.5*before[name] {
					longer = append(longer, name)
				}
			}
			require.False(t, stretched(t, usual))
			require.Equal(t, g.ShowsLatency(), stretched(t, slow) || len(longer) > 0, "%v", longer)
			require.Equal(t, g.ShowsErrors(), allFail(run(t, g, records, condition.Effect{ErrorShare: 1})))
		})
	}
}

// Every record of a generator that has failures of its own is one when all fail.
func TestADegradedMachineLogsErrors(t *testing.T) {
	for _, name := range []string{"json", "nginx", "apache-common", "apache-combined", "apache-error", "postgres", "kubernetes"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := degraded(t, hookedGenerators(t)[name], 60, condition.Effect{ErrorShare: 1})
			for _, r := range out.logs {
				switch name {
				case "json":
					require.Contains(t, r.Message, `"level":"ERROR"`)
				case "nginx", "apache-common", "apache-combined":
					require.Regexp(t, `" 50[0234] `, r.Message)
					require.Equal(t, "ERROR", r.Metadata.Severity)
				case "apache-error":
					require.Contains(t, r.Message, "[error]")
				case "postgres":
					require.Regexp(t, `ERROR|FATAL`, r.Message)
				case "kubernetes":
					require.Regexp(t, `"level":"error"|\[error\]`, r.Message)
				}
			}
		})
	}
}

func TestADegradedMachineLogsErrorsInPIILogs(t *testing.T) {
	g := hookedGenerators(t)["json"]
	g.JSON.Type = "pii"
	for _, r := range degraded(t, g, 20, condition.Effect{ErrorShare: 1}).logs {
		require.Contains(t, r.Message, `"level":"ERROR"`)
	}
}

// A version that changes shows in the log text too, where it has a version.
func TestAnUpgradedProgramLogsItsVersion(t *testing.T) {
	out := degraded(t, hookedGenerators(t)["json"], 20, condition.Effect{Latency: 100, Attributes: map[string]string{"service.name": "order-service", "service.version": "9.9.9"}})
	slow := 0
	for _, r := range out.logs {
		var rec struct {
			Service  string `json:"service"`
			Version  string `json:"version"`
			Duration int    `json:"duration_ms"`
		}
		require.NoError(t, json.Unmarshal([]byte(r.Message), &rec))
		require.Equal(t, "9.9.9", rec.Version)
		require.Equal(t, "order-service", rec.Service)
		require.Zero(t, rec.Duration%100, "every duration is 100 times as long")
		if rec.Duration > 10000 {
			slow++
		}
	}
	require.Positive(t, slow)
}

func TestADegradedHostIsUnderLoad(t *testing.T) {
	g := hookedGenerators(t)["hostmetrics"]
	g.HostMetrics.Scrapers = []string{"load", "cpu"}
	out := degraded(t, g, 100, condition.Effect{Latency: 1000})
	seen := map[string]bool{}
	for _, p := range out.points {
		switch p.Name {
		case "system.cpu.load_average.1m":
			require.Greater(t, *p.DoubleValue, 8.0)
		case "system.cpu.utilization":
			require.LessOrEqual(t, *p.DoubleValue, 1.0)
		default:
			continue
		}
		seen[p.Name] = true
	}
	require.Len(t, seen, 2)
}

// A request goes on without the cache, only slower. So the graph has it, and so do
// the logs of the same program.
func TestATraceGoesOnWithoutItsCache(t *testing.T) {
	gens := []config.Generator{{Type: config.GeneratorTypeTraces, Traces: config.TracesGeneratorConfig{Workers: 1, Rate: fast}}}
	env := hookEnv(t, gens...)
	g, consumer := gens[0], &sink{}
	from := endpointOf(t, env, g)
	from.Software = hostIdentity(env, g, 0).Program()
	conds, err := NewConditions(zap.NewNop(), clockwork.NewRealClock(), env, []condition.Effect{{Target: condition.Link(from, datagen.RequirementCache), Absent: true, Isolated: true}})
	require.NoError(t, err)
	mod, err := ForEmbedAt(zap.NewNop(), g, 0, consumer.consumers(), nil, env, conds, embed.NopTelemetry())
	require.NoError(t, err)
	tracker := count.NewTracker(200)
	mod.(interface{ SetCountTracker(*count.Tracker) }).SetCountTracker(tracker)
	require.NoError(t, mod.Start(t.Context()))
	t.Cleanup(func() { _ = mod.Stop(t.Context()) })
	require.Eventually(t, func() bool { return tracker.Emitted() == 200 }, 20*time.Second, 10*time.Millisecond)
	_, roots := databaseCalls(consumer)
	failed, served := 0, 0
	for _, s := range consumer.spans {
		if s.Metadata.Attributes["db.system"] == "redis" {
			failed++
			require.Equal(t, "connection failed", s.StatusMessage)
			if roots[s.TraceID].StatusCode == 0 {
				served++
			}
		}
	}
	require.Positive(t, failed)
	require.Greater(t, 2*served, failed, "it has the failures that it always has, and no others")
}

// tracesWithDatabase runs a traces generator while e holds for every database that
// its program uses, until the returned function stops it. change puts another effect
// in the place of e.
func tracesWithDatabase(t *testing.T, e condition.Effect, tracker *count.Tracker) (out *sink, change func(condition.Effect), stop func()) {
	t.Helper()
	gens := []config.Generator{
		{Type: config.GeneratorTypeTraces, Traces: config.TracesGeneratorConfig{Workers: 1, Rate: 5 * fast}},
		{Type: config.GeneratorTypePostgres, Postgres: config.PostgresGeneratorConfig{Workers: 1, Rate: time.Hour}},
	}
	env := hookEnv(t, gens...)
	graph, err := datagen.NewRelationshipGraph(env)
	require.NoError(t, err)
	effects := func(e condition.Effect) (all []condition.Effect) {
		from := endpointOf(t, env, gens[0]).MachineID
		for r := range graph.From(from, datagen.DependsOn) {
			if r.Requirement == datagen.RequirementDatabase {
				e.Target = r.To
				all = append(all, e)
			}
		}
		return all
	}
	require.NotEmpty(t, effects(e), "the program has a database")
	conds, err := NewConditions(zap.NewNop(), clockwork.NewRealClock(), env, effects(e))
	require.NoError(t, err)
	out = &sink{}
	mod, err := ForEmbedAt(zap.NewNop(), gens[0], 0, out.consumers(), nil, env, conds, embed.NopTelemetry())
	require.NoError(t, err)
	if tracker != nil {
		mod.(interface{ SetCountTracker(*count.Tracker) }).SetCountTracker(tracker)
	}
	require.NoError(t, mod.Start(t.Context()))
	stop = sync.OnceFunc(func() { assert.NoError(t, mod.Stop(context.Background())) })
	t.Cleanup(stop)
	return out, func(e condition.Effect) { conds.set.Replace(effects(e)) }, stop
}

func databaseCalls(out *sink) (calls []embed.Span, roots map[string]embed.Span) {
	out.mu.Lock()
	defer out.mu.Unlock()
	roots = map[string]embed.Span{}
	for _, s := range out.spans {
		if s.ParentSpanID == "" {
			roots[s.TraceID] = s
		} else if s.Metadata.Attributes["db.system"] == "postgresql" {
			calls = append(calls, s)
		}
	}
	return calls, roots
}

// notYet is when something begins that is not to happen during a test.
const notYet = 24 * time.Hour

// eventually waits as long as a slow machine may need.
func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	require.Eventually(t, cond, time.Minute, 5*time.Millisecond)
}

// A trace never shows a healthy call to a database that is down.
func TestATraceFailsWithItsDatabase(t *testing.T) {
	out, change, stop := tracesWithDatabase(t, condition.Effect{From: time.Now().Add(notYet), Absent: true}, nil)
	failing := func() (n int) {
		calls, _ := databaseCalls(out)
		for _, c := range calls {
			n += c.StatusCode / 2
		}
		return n
	}
	eventually(t, func() bool { calls, _ := databaseCalls(out); return len(calls) > 5 })
	require.Zero(t, failing())
	down := time.Now().Add(100 * time.Millisecond)
	change(condition.Effect{From: down, Absent: true})
	changed := time.Now()
	eventually(t, func() bool { return failing() > 20 })
	stop()

	calls, roots := databaseCalls(out)
	for _, c := range calls {
		switch request := roots[c.TraceID]; {
		case c.EndTime.Before(down):
			require.Zero(t, c.StatusCode)
		case request.StartTime.After(changed): // the failure was not there for the ones before
			require.Equal(t, 2, c.StatusCode)
			require.Equal(t, "connection failed", c.StatusMessage)
			require.Equal(t, 2, request.StatusCode)
			require.Equal(t, "500", fmt.Sprint(request.Metadata.Attributes["http.status_code"]))
		}
	}
}

func TestATraceIsSlowWithItsDatabase(t *testing.T) {
	tracker := count.NewTracker(40)
	out, _, _ := tracesWithDatabase(t, condition.Effect{Latency: 10, ErrorShare: 1}, tracker)
	eventually(t, func() bool { return tracker.Emitted() == 40 })
	calls, roots := databaseCalls(out)
	require.NotEmpty(t, calls)
	for _, c := range calls {
		require.Zero(t, c.EndTime.Sub(c.StartTime)%(10*time.Millisecond))
		require.Equal(t, "server error", c.StatusMessage)
		require.False(t, c.EndTime.After(roots[c.TraceID].EndTime), "the request waits for its call")
	}
}

func TestADegradedProgramFailsAndSlowsItsRequests(t *testing.T) {
	out := degraded(t, hookedGenerators(t)["traces"], 40, condition.Effect{ErrorShare: 1, Latency: 3})
	ends := map[time.Time]bool{} // of the calls, for which a request may wait
	for _, s := range out.spans {
		if s.ParentSpanID != "" {
			ends[s.EndTime] = true
		}
	}
	_, roots := databaseCalls(out)
	for _, r := range roots {
		require.Equal(t, 2, r.StatusCode)
		require.True(t, ends[r.EndTime] || r.EndTime.Sub(r.StartTime)%(3*time.Millisecond) == 0, "every duration is 3 times as long")
	}
}

// Spans that would have ended while their own program was down are lost.
func TestSpansAreLostWithTheirProgram(t *testing.T) {
	g := hookedGenerators(t)["traces"]
	env := hookEnv(t, g)
	outage := condition.Effect{Target: endpointOf(t, env, g), From: time.Now().Add(notYet), Absent: true}
	conds, err := NewConditions(zap.NewNop(), clockwork.NewRealClock(), env, []condition.Effect{outage})
	require.NoError(t, err)
	out := &sink{}
	mod, err := ForEmbedAt(zap.NewNop(), g, 0, out.consumers(), nil, env, conds, embed.NopTelemetry())
	require.NoError(t, err)
	require.NoError(t, mod.Start(t.Context()))
	stop := sync.OnceFunc(func() { assert.NoError(t, mod.Stop(context.Background())) })
	t.Cleanup(stop)
	// Many spans are under way by then.
	eventually(t, func() bool { return out.len() > 50 })
	from := time.Now().Add(100 * time.Millisecond)
	until := from.Add(600 * time.Millisecond)
	outage.From, outage.Until = from, until
	conds.set.Replace([]condition.Effect{outage})
	changed := time.Now()
	eventually(t, func() bool {
		out.mu.Lock()
		defer out.mu.Unlock()
		return slices.ContainsFunc(out.spans, func(s embed.Span) bool { return s.StartTime.After(until) })
	})
	stop()
	for _, s := range out.spans {
		if s.EndTime.Before(changed) {
			continue // the outage was not there yet
		}
		require.False(t, s.StartTime.Before(until) && !s.EndTime.Before(from), "%s to %s", s.StartTime.Sub(from), s.EndTime.Sub(from))
	}
}

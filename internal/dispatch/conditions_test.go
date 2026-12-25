package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
)

// sink takes records of every signal.
type sink struct {
	mu        sync.Mutex
	resources []map[string]any
	logs      []embed.LogRecord
	spans     []embed.Span
	points    []embed.MetricPoint
}

func (s *sink) add(res map[string]any) { s.resources = append(s.resources, res) }

func (s *sink) ConsumeLogs(_ context.Context, rs []embed.LogRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range rs {
		s.logs = append(s.logs, r)
		s.add(r.Metadata.Resource)
	}
	return nil
}

func (s *sink) ConsumeMetrics(_ context.Context, ps []embed.MetricPoint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range ps {
		s.points = append(s.points, p)
		s.add(p.Metadata.Resource)
	}
	return nil
}

func (s *sink) ConsumeTraces(_ context.Context, sps []embed.Span) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sp := range sps {
		s.spans = append(s.spans, sp)
		s.add(sp.Metadata.Resource)
	}
	return nil
}

func (s *sink) ConsumeFlows(_ context.Context, fs []embed.FlowRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range fs {
		s.add(f.Metadata.Resource)
	}
	return nil
}

func (s *sink) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.resources)
}

func (s *sink) all() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.resources...)
}

func (s *sink) consumers() EmbedConsumers {
	return EmbedConsumers{LogConsumer: s, MetricConsumer: s, TraceConsumer: s, FlowConsumer: s}
}

const fast = time.Millisecond

// hookedGenerators is one of each generator that describes a machine.
func hookedGenerators(t *testing.T) map[string]config.Generator {
	lines := filepath.Join(t.TempDir(), "lines.log")
	require.NoError(t, os.WriteFile(lines, []byte("one\ntwo\nthree\nfour\nfive\nsix\n"), 0o600))
	file := func(mode string) config.Generator {
		return config.Generator{Type: config.GeneratorTypeFile, Filegen: config.FileGeneratorConfig{Workers: 1, Rate: fast, Source: lines, Mode: mode}}
	}
	return map[string]config.Generator{
		"json":                {Type: config.GeneratorTypeJSON, JSON: config.JSONGeneratorConfig{Workers: 1, Rate: fast}},
		"nginx":               {Type: config.GeneratorTypeNginx, Nginx: config.NginxGeneratorConfig{Workers: 1, Rate: fast}},
		"apache-common":       {Type: config.GeneratorTypeApache, Apache: config.ApacheGeneratorConfig{Workers: 1, Rate: fast}},
		"apache-combined":     {Type: config.GeneratorTypeApacheCombined, ApacheCombined: config.ApacheCombinedGeneratorConfig{Workers: 1, Rate: fast}},
		"apache-error":        {Type: config.GeneratorTypeApacheError, ApacheError: config.ApacheErrorGeneratorConfig{Workers: 1, Rate: fast}},
		"postgres":            {Type: config.GeneratorTypePostgres, Postgres: config.PostgresGeneratorConfig{Workers: 1, Rate: fast}},
		"kubernetes":          {Type: config.GeneratorTypeKubernetes, Kubernetes: config.KubernetesGeneratorConfig{Workers: 1, Rate: fast}},
		"okta":                {Type: config.GeneratorTypeOkta, Okta: config.OktaGeneratorConfig{Workers: 1, Rate: fast}},
		"wel":                 {Type: config.GeneratorTypeWel, Wel: config.WelGeneratorConfig{Workers: 1, Rate: fast}},
		"fix":                 {Type: config.GeneratorTypeFIX, FIX: config.FIXGeneratorConfig{Workers: 1, Rate: fast, SenderCompID: "A", TargetCompID: "B"}},
		"palo-alto":           {Type: config.GeneratorTypePaloAlto, PaloAlto: config.PaloAltoGeneratorConfig{Workers: 1, Rate: fast}},
		"flow":                {Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{Workers: 1, Rate: fast}},
		"f5 device":           {Type: config.GeneratorTypeF5, F5: config.F5GeneratorConfig{Workers: 1, Rate: fast, EnabledProducts: []string{"asm"}}},
		"f5 nginx":            {Type: config.GeneratorTypeF5, F5: config.F5GeneratorConfig{Workers: 1, Rate: fast, EnabledProducts: []string{"nginx-plus"}}},
		"filegen":             file(""),
		"filegen replay":      file(config.FileModeReplay),
		"hostmetrics":         {Type: config.GeneratorTypeHostMetrics, HostMetrics: config.HostMetricsGeneratorConfig{Rate: fast, Scrapers: []string{"load"}}},
		"hostmetrics process": {Type: config.GeneratorTypeHostMetrics, HostMetrics: config.HostMetricsGeneratorConfig{Rate: fast, Scrapers: []string{"process"}}},
		// A gateway has no management controller that would go on without it.
		"hardware": hardwareOn(datagen.KindEdgeGateway),
		"traces":   {Type: config.GeneratorTypeTraces, Traces: config.TracesGeneratorConfig{Workers: 1, Rate: fast}},
	}
}

// endpointOf is the machine that g describes.
func endpointOf(t *testing.T, env *datagen.Environment, g config.Generator) datagen.Endpoint {
	t.Helper()
	var identity any
	if m, ok := hardwareMachine(env, g, 0); ok && g.Type == config.GeneratorTypeHardware {
		identity = m.Identity
	} else if describesDevice(g) {
		identity = deviceFor(env, g, 0)
	} else {
		identity = hostIdentity(env, g, 0)
	}
	for _, m := range env.Machines() {
		if m.Identity == identity {
			return datagen.Endpoint{MachineID: m.ID}
		}
	}
	t.Fatal("the generator describes no machine")
	return datagen.Endpoint{}
}

func hookEnv(t *testing.T, gens ...config.Generator) *datagen.Environment {
	t.Helper()
	seed := int64(7)
	env, err := BuildEnvironment(zap.NewNop(), config.EnvironmentConfig{SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}}, gens)
	require.NoError(t, err)
	return env
}

// running starts g under the effects that make returns for its machine.
func running(t *testing.T, g config.Generator, clock clockwork.Clock, tracker *count.Tracker, effects func(datagen.Endpoint) []condition.Effect) *sink {
	t.Helper()
	env := hookEnv(t, g)
	conds, err := NewConditions(zap.NewNop(), clock, env, effects(endpointOf(t, env, g)))
	require.NoError(t, err)
	out := &sink{}
	mod, err := ForEmbedAt(zap.NewNop(), g, 0, out.consumers(), nil, env, conds, embed.NopTelemetry())
	require.NoError(t, err)
	if tracker != nil {
		mod.(interface{ SetCountTracker(*count.Tracker) }).SetCountTracker(tracker)
	}
	require.NoError(t, mod.Start(context.Background()))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		assert.NoError(t, mod.Stop(ctx))
	})
	return out
}

// advancing moves the clock with each look at cond, so the simulated time passes
// while the test waits.
func advancing(clock *clockwork.FakeClock, step time.Duration, cond func() bool) func() bool {
	return func() bool { clock.Advance(step); return cond() }
}

// During an outage a generator sends nothing and takes no permit. After it, the
// whole count arrives, with what is new about the machine.
func TestGeneratorsFollowAnOutage(t *testing.T) {
	const total = 4
	for name, g := range hookedGenerators(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := clockwork.NewFakeClock()
			back := clock.Now().Add(time.Hour)
			tracker := count.NewTracker(total)
			out := running(t, g, clock, tracker, func(on datagen.Endpoint) []condition.Effect {
				return []condition.Effect{
					{Target: on, From: clock.Now(), Until: back, Absent: true},
					{Target: on, From: back, Attributes: map[string]string{"os.version": "patched"}},
				}
			})
			require.Never(t, advancing(clock, 10*fast, func() bool { return out.len() > 0 }), 60*time.Millisecond, 5*time.Millisecond)
			var held []count.Permit
			for range total {
				p, _, ok := tracker.Acquire()
				require.True(t, ok, "the generator holds a permit while its machine is down")
				held = append(held, p)
			}
			for _, p := range held {
				p.Release()
			}

			clock.Advance(time.Hour)
			require.Eventually(t, advancing(clock, 10*fast, func() bool {
				select {
				case <-tracker.Done():
					return true
				default:
					return false
				}
			}), 10*time.Second, 5*time.Millisecond)
			require.EqualValues(t, total, tracker.Emitted())
			for _, res := range out.all() {
				require.Equal(t, "patched", res["os.version"])
			}
		})
	}
}

// The process scraper learns whether its machine has booted again, or was only cut
// off from the network.
func TestAMachineRebootsOrDoesNot(t *testing.T) {
	for name, isolated := range map[string]bool{"reboot": false, "isolation": true} {
		t.Run(name, func(t *testing.T) {
			clock := clockwork.NewFakeClock()
			back := clock.Now().Add(time.Hour)
			out := running(t, hookedGenerators(t)["hostmetrics process"], clock, nil, func(on datagen.Endpoint) []condition.Effect {
				return []condition.Effect{{Target: on, From: clock.Now(), Until: back, Absent: true, Isolated: isolated}}
			})
			clock.Advance(time.Hour)
			require.Eventually(t, advancing(clock, 10*fast, func() bool { return out.len() > 0 }), 10*time.Second, 5*time.Millisecond)
			out.mu.Lock()
			defer out.mu.Unlock()
			for _, p := range out.points {
				require.Equal(t, isolated, p.Metadata.StartTime.Before(back), "%v started at %s", p.Metadata.Resource["process.command_line"], p.Metadata.StartTime)
			}
		})
	}
}

// With no effects there are no conditions, and with effects on another machine a
// generator is as it was.
func TestGeneratorsIgnoreOtherMachines(t *testing.T) {
	for name, g := range hookedGenerators(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := clockwork.NewRealClock()
			tracker := count.NewTracker(4)
			out := running(t, g, clock, tracker, func(datagen.Endpoint) []condition.Effect {
				return []condition.Effect{{Target: datagen.Endpoint{MachineID: "system/none"}, Absent: true, Attributes: map[string]string{"os.version": "patched"}}}
			})
			require.Eventually(t, func() bool { return tracker.Emitted() == 4 }, 10*time.Second, 5*time.Millisecond)
			for _, res := range out.all() {
				require.NotEqual(t, "patched", res["os.version"])
			}
		})
	}
}

// A replay stops in the middle, and goes on with the line it had not sent.
func TestReplayPausesDuringAnOutage(t *testing.T) {
	g := hookedGenerators(t)["filegen replay"]
	clock := clockwork.NewFakeClock()
	core, logged := observer.New(zap.InfoLevel)
	env := hookEnv(t, g)
	on := endpointOf(t, env, g)
	failing := condition.Effect{Target: on, ErrorShare: 1, Latency: 9} // which changes no line
	conds, err := NewConditions(zap.New(core), clock, env, []condition.Effect{failing})
	require.NoError(t, err)
	out := &sink{}
	mod, err := ForEmbedAt(zap.NewNop(), g, 0, out.consumers(), nil, env, conds, embed.NopTelemetry())
	require.NoError(t, err)
	mod.(interface{ SetCountTracker(*count.Tracker) }).SetCountTracker(count.NewTracker(6))
	require.NoError(t, mod.Start(context.Background()))
	t.Cleanup(func() { assert.NoError(t, mod.Stop(context.Background())) })

	// Two lines are at least half of the rate apart, so a step brings one at most
	// and none comes while the clock stands still.
	const step = fast / 4
	require.Eventually(t, func() bool {
		if out.len() == 3 {
			return true
		}
		clock.Advance(step)
		return false
	}, 10*time.Second, fast)
	back := clock.Now().Add(time.Hour)
	conds.set.Replace([]condition.Effect{failing, {Target: on, From: clock.Now(), Until: back, Absent: true}})
	clock.Advance(30 * fast)
	require.Eventually(t, func() bool { return logged.FilterMessage("simulated outage began").Len() == 1 }, 10*time.Second, fast,
		"the replay asks whether it can go on, long after the next line was due")
	require.Equal(t, 3, out.len())

	clock.Advance(back.Sub(clock.Now()))
	require.Eventually(t, advancing(clock, step, func() bool { return out.len() == 6 }), 10*time.Second, fast)
	var got []string
	for _, r := range out.logs {
		got = append(got, r.Message)
	}
	require.Equal(t, "one two three four five six", strings.Join(got, " "))
}

// An application's outage stops the generators that speak for it, not the rest
// of its machine.
func TestAnApplicationOutageLeavesTheMachineUp(t *testing.T) {
	gens := []config.Generator{
		{Type: config.GeneratorTypePostgres, Machine: "db", Postgres: config.PostgresGeneratorConfig{Workers: 1, Rate: fast}},
		{Type: config.GeneratorTypeHostMetrics, Machine: "db", HostMetrics: config.HostMetricsGeneratorConfig{Rate: fast, Scrapers: []string{"load"}}},
	}
	env := hookEnv(t, gens...)
	on := endpointOf(t, env, gens[0])
	on.Software = datagen.AppPostgreSQL
	conds, err := NewConditions(zap.NewNop(), clockwork.NewRealClock(), env, []condition.Effect{{Target: on, Absent: true}})
	require.NoError(t, err)
	assert.True(t, conds.host(gens[0], 0).Now().Absent)
	assert.False(t, conds.host(gens[1], 0).Now().Absent)
	assert.True(t, conds.host(gens[1], 0).Program(datagen.AppPostgreSQL).Now().Absent, "but it can ask about the program")
	assert.False(t, conds.CanGoOn(gens[0], 0)())
	assert.True(t, conds.CanGoOn(gens[1], 0)())
}

func TestConditionsOfADeviceAndAHost(t *testing.T) {
	f5 := config.Generator{Type: config.GeneratorTypeF5}
	env := hookEnv(t, f5)
	device := endpointOf(t, env, f5)
	var host datagen.Endpoint
	for _, m := range env.Machines() {
		if m.Identity == hostIdentity(env, f5, 0) {
			host.MachineID = m.ID
		}
	}
	for name, tc := range map[string]struct {
		products []string
		down     []datagen.Endpoint
		goesOn   bool
	}{
		"device down":             {nil, []datagen.Endpoint{device}, true},
		"both down, platform up":  {nil, []datagen.Endpoint{device, host}, true},
		"both down":               {[]string{"asm", "nginx-plus"}, []datagen.Endpoint{device, host}, false},
		"only the device, down":   {[]string{"asm"}, []datagen.Endpoint{device}, false},
		"only the platform is on": {[]string{"f5os"}, []datagen.Endpoint{device, host}, true},
	} {
		t.Run(name, func(t *testing.T) {
			g := f5
			g.F5.EnabledProducts = tc.products
			var effects []condition.Effect
			for _, e := range tc.down {
				effects = append(effects, condition.Effect{Target: e, Absent: true})
			}
			conds, err := NewConditions(zap.NewNop(), clockwork.NewRealClock(), env, effects)
			require.NoError(t, err)
			require.Equal(t, tc.goesOn, conds.CanGoOn(g, 0)())
		})
	}
	var none *Conditions
	require.True(t, none.CanGoOn(f5, 0)())
}

// The graph of an environment is built once, for the generators and the conditions alike.
func TestConditionsUseTheGraphOfTheEnvironment(t *testing.T) {
	env := hookEnv(t, config.Generator{Type: config.GeneratorTypeJSON})
	conds, err := NewConditions(zap.NewNop(), clockwork.NewRealClock(), env, []condition.Effect{{Absent: true}})
	require.NoError(t, err)
	graph, err := env.RelationshipGraph()
	require.NoError(t, err)
	require.True(t, graph == conds.graph, "not one of its own")
}

func TestConditionsNeedASoundEnvironment(t *testing.T) {
	env := hookEnv(t, config.Generator{Type: config.GeneratorTypeJSON})
	env.Relationships = append(env.Relationships, &datagen.Relationship{Type: datagen.DependsOn})
	_, err := NewConditions(zap.NewNop(), clockwork.NewRealClock(), env, []condition.Effect{{Absent: true}})
	require.Error(t, err)
}

// TestProgramOfAHost pins which software the user's own program follows. It is the one
// that deploys replace, so never a product.
func TestProgramOfAHost(t *testing.T) {
	const iis, dotNET, sharePoint = "Internet Information Services", ".NET Runtime 8.0", "Microsoft SharePoint Server Subscription Edition"
	for want, tc := range map[string][][]string{
		"":        {nil, {"nginx", "PostgreSQL"}, {sharePoint}},
		"Node.js": {{"nginx", "Node.js"}, {"Node.js", "OpenJDK Runtime Environment"}},
		dotNET:    {{dotNET}, {iis, sharePoint, dotNET}, {sharePoint, dotNET}, {dotNET, iis}},
		iis:       {{iis}, {sharePoint, iis}},
	} {
		for _, installed := range tc {
			s := &datagen.SystemIdentity{}
			for _, name := range installed {
				s.Applications = append(s.Applications, &datagen.ApplicationIdentity{Name: name})
			}
			require.Equal(t, want, s.Program(), "%q", installed)
		}
	}
}

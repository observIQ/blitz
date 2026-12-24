package dispatch

import (
	"context"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envshare"
)

// longEnough is how long something has to last to show in many records.
const longEnough = 2400 * time.Millisecond

var (
	threeInstances = []string{"a", "b", "c"}
	failedLine     = regexp.MustCompile(`"level":"ERROR"|" 50[0234] |ERROR|FATAL`)
)

// cascadeGenerators are those of every instance here. Each speaks for a program
// that needs others, or that others need.
func cascadeGenerators() []config.Generator {
	const rate = 20 * time.Millisecond
	return []config.Generator{
		{Type: config.GeneratorTypePostgres, Postgres: config.PostgresGeneratorConfig{Workers: 1, Rate: rate}},
		{Type: config.GeneratorTypeTraces, Traces: config.TracesGeneratorConfig{Workers: 1, Rate: rate}},
		{Type: config.GeneratorTypeJSON, JSON: config.JSONGeneratorConfig{Workers: 1, Rate: rate}},
		{Type: config.GeneratorTypeNginx, Nginx: config.NginxGeneratorConfig{Workers: 1, Rate: rate}},
	}
}

// timedSink keeps the time on the test's clock at which each log record arrived.
type timedSink struct {
	*sink
	clock   clockwork.Clock
	started time.Time
	seen    []time.Time
}

func (s *timedSink) ConsumeLogs(ctx context.Context, rs []embed.LogRecord) error {
	err := s.sink.ConsumeLogs(ctx, rs)
	s.mu.Lock()
	defer s.mu.Unlock()
	for range rs {
		s.seen = append(s.seen, s.clock.Now())
	}
	return err
}

// instance is a Blitz instance that takes part in a simulation over NATS, with the
// generators from cascadeGenerators.
type instance struct {
	name    string
	env     *datagen.Environment
	logs    *observer.ObservedLogs
	spans   *tracetest.InMemoryExporter
	sinks   []*timedSink // of each generator
	stopped time.Time
	leave   func()
}

// joins starts an instance the way that the CLI does. The first partition is the
// provider's. The clock is that of the simulation, and stands still while instances
// come and go, however long that takes.
func joins(t *testing.T, clock clockwork.Clock, url, name string, envCfg config.EnvironmentConfig) *instance {
	t.Helper()
	gens := cascadeGenerators()
	cfg := &config.Config{Generators: gens, Coordination: config.Coordination{
		Servers: []string{url}, Simulation: "cascade", Instance: name, EnvironmentProvider: threeInstances[0], Partitions: threeInstances,
		HeartbeatInterval: time.Second, MemberTimeout: 5 * time.Second, StartTimeout: 20 * time.Second,
	}}
	if name == threeInstances[0] {
		cfg.Environment = envCfg
	}
	i := &instance{name: name, spans: tracetest.NewInMemoryExporter()}
	node, err := NewCoordination(zap.NewNop(), cfg.Coordination, embed.TelemetrySettings{TracerProvider: sdktrace.NewTracerProvider(sdktrace.WithSyncer(i.spans))})
	require.NoError(t, err)
	require.NoError(t, node.Start(context.Background()))
	core, logs := observer.New(zap.InfoLevel)
	i.logs = logs
	load := envshare.NewLoad(node)
	load.Clock = clock
	i.env, err = SharedEnvironment(context.Background(), zap.New(core), load, cfg, clock.Now())
	require.NoError(t, err)
	require.NoError(t, load.TakeOver())
	conds, err := ConditionsOf(zap.New(core), clock, i.env)
	require.NoError(t, err)
	var mods []embed.ProducerModule
	for _, g := range gens {
		out := &timedSink{sink: &sink{}, clock: clock, started: clock.Now()}
		consumers := out.consumers()
		consumers.LogConsumer = out
		mod, err := ForEmbedAt(zap.NewNop(), g, 0, consumers, nil, i.env, conds, embed.NopTelemetry())
		require.NoError(t, err)
		require.NoError(t, mod.Start(context.Background()))
		i.sinks, mods = append(i.sinks, out), append(mods, mod)
	}
	i.leave = sync.OnceFunc(func() {
		for _, mod := range mods {
			require.NoError(t, mod.Stop(context.Background()))
		}
		i.stopped = clock.Now()
		require.NoError(t, node.Stop(context.Background()))
	})
	t.Cleanup(i.leave)
	return i
}

// bindings returns the environment as each instance sees it.
func bindings(t *testing.T, sent *datagen.Environment) map[string]*datagen.Environment {
	t.Helper()
	envs := map[string]*datagen.Environment{}
	for _, name := range threeInstances {
		envs[name] = overTheWire(t, sent)
		require.NoError(t, envs[name].SpeakFor(name))
		require.NoError(t, BindGenerators(envs[name], cascadeGenerators()))
	}
	return envs
}

// withSeed sets the first seed in cfg, from from on, whose environment suits the test.
func withSeed(t *testing.T, cfg *config.EnvironmentConfig, from int64, suits func(map[string]*datagen.Environment) bool) {
	t.Helper()
	for seed := from; seed < from+3000; seed++ {
		cfg.SeedConfig.Shared = &seed
		sent, err := buildSharedEnvironment(zap.NewNop(), *cfg, cascadeGenerators(), threeInstances...)
		require.NoError(t, err)
		if suits(bindings(t, sent)) {
			t.Logf("seed %d", seed)
			return
		}
	}
	t.Fatal("no seed suits the test")
}

func programFor(t *testing.T, env *datagen.Environment, g config.Generator) datagen.Endpoint {
	t.Helper()
	e := endpointOf(t, env, g)
	e.Software = programOf(g, hostIdentity(env, g, 0))
	return e
}

// spell is a time in which a program is silent, or all of its requests fail.
type spell struct {
	from, until time.Time
	silent      bool
}

// spells returns what the plan says about a program.
func spells(t *testing.T, env *datagen.Environment, e datagen.Endpoint) (out []spell) {
	t.Helper()
	is := func(on datagen.Endpoint) bool { return on == e || on == datagen.Endpoint{MachineID: e.MachineID} }
	for _, f := range env.Failures {
		if f.State != datagen.FailureDegraded && slices.ContainsFunc(f.Targets, is) {
			out = append(out, spell{f.Begin(), f.End(), f.State.Silent()})
		}
	}
	consequences, err := datagen.Consequences(env)
	require.NoError(t, err)
	for _, c := range consequences {
		if is(c.On) && (c.State.Silent() || c.ErrorShare == 1) {
			out = append(out, spell{c.From, c.Until, c.State.Silent()})
		}
	}
	return out
}

// crossing is a failure of a program that one instance describes, which makes all
// requests of a program that another one describes fail. Nothing else in the plan does
// that before it, or right after. Both are positions in cascadeGenerators.
type crossing struct {
	id, from, to   string
	cause, effect  int
	begins, starts time.Time // of the failure, and of what follows from it
	ends           time.Time
}

func crossingOf(t *testing.T, envs map[string]*datagen.Environment) *crossing {
	t.Helper()
	gens := cascadeGenerators()
	consequences, err := datagen.Consequences(envs["a"])
	require.NoError(t, err)
	partitions, err := datagen.NewPartitionMap(envs["a"])
	require.NoError(t, err)
	for _, f := range envs["a"].Failures {
		if !f.State.Silent() {
			continue
		}
		for _, c := range consequences {
			if c.Failover || c.Combined || c.ErrorShare != 1 || !slices.Contains(c.Causes, f.ID) || c.Until.Sub(c.From) < longEnough {
				continue
			}
			for _, from := range threeInstances {
				for cause, g := range gens {
					at := programFor(t, envs[from], g)
					if !slices.Contains(f.Targets, at) && !slices.Contains(f.Targets, datagen.Endpoint{MachineID: at.MachineID}) {
						continue
					}
					for _, to := range threeInstances {
						for effect, g := range gens {
							other := func(s spell) bool {
								same := !s.silent && s.from.Equal(c.From) && s.until.Equal(c.Until)
								return !same && s.from.Before(c.Until.Add(2*time.Second))
							}
							if !slices.Contains(partitions.Owners(f.Targets), to) && g.Type != config.GeneratorTypeTraces && c.On == programFor(t, envs[to], g) && !slices.ContainsFunc(spells(t, envs[to], c.On), other) {
								return &crossing{f.ID, from, to, cause, effect, f.Begin(), c.From, c.Until}
							}
						}
					}
				}
			}
		}
	}
	return nil
}

// failedIn counts the log records of a time, and those that report a failure. The one
// worker makes a record after the one before it arrived. So a record belongs to the
// time when both arrived in it, however long the worker had to wait in between.
func failedIn(s *timedSink, from, until time.Time) (failed, all int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	last := s.started
	for i, at := range s.seen {
		if !last.Before(from) && at.Before(until) {
			all++
			if failedLine.MatchString(s.logs[i].Message) {
				failed++
			}
		}
		last = at
	}
	return failed, all
}

// requirePlan checks all log records of an instance that has left against the plan.
func (i *instance) requirePlan(t *testing.T) {
	t.Helper()
	for n, g := range cascadeGenerators() {
		if g.Type == config.GeneratorTypeTraces {
			continue
		}
		for _, s := range spells(t, i.env, programFor(t, i.env, g)) {
			failed, all := failedIn(i.sinks[n], s.from, s.until)
			if s.silent {
				require.Zero(t, all, "%s of %s is silent from %v to %v", g.Type, i.name, s.from, s.until)
			}
			require.Equal(t, all, failed, "%s of %s fails from %v to %v", g.Type, i.name, s.from, s.until)
		}
	}
}

// waitUntil lets the simulation go on until at. It gives the generators real time for each
// step. That adds up to more on a slow computer, so there is no limit: every step helps.
func waitUntil(clock *clockwork.FakeClock, at time.Time) {
	const step = 5 * time.Millisecond
	pause := time.NewTicker(step)
	defer pause.Stop()
	for !clock.Now().After(at) {
		<-pause.C
		clock.Advance(step)
	}
}

// recorded reports whether i has recorded a span about the failure.
func (i *instance) recorded(span, id string) bool {
	return slices.ContainsFunc(i.spans.GetSpans(), func(s tracetest.SpanStub) bool {
		return s.Name == span && slices.Contains(s.Attributes, attrFailureID.String(id))
	})
}

// planOf returns the lines of the log that tell the plan, which are the same on
// every instance.
func planOf(i *instance) (out []map[string]any) {
	for _, message := range []string{"change event", "failure", "failure consequence"} {
		for _, l := range i.logs.FilterMessage(message).All() {
			out = append(out, l.ContextMap())
		}
	}
	return out
}

func failuresOnly() config.EnvironmentConfig {
	return config.EnvironmentConfig{Failures: config.EnvironmentFailures{Enabled: true}, ChangeEvents: config.EnvironmentChangeEvents{Duration: 14 * time.Second}}
}

// A program fails on one instance, and one that needs it fails on another at the
// same time, as the logged plan of all three says.
func TestAFailureCrossesInstances(t *testing.T) {
	t.Parallel()
	cfg := failuresOnly()
	withSeed(t, &cfg, 501, func(envs map[string]*datagen.Environment) bool { return crossingOf(t, envs) != nil })
	url := natsURL(t)
	clock := clockwork.NewFakeClockAt(time.Now())
	instances, envs := map[string]*instance{}, map[string]*datagen.Environment{}
	for _, name := range threeInstances {
		instances[name] = joins(t, clock, url, name, cfg)
		envs[name] = instances[name].env
	}
	x := crossingOf(t, envs)
	require.NotNil(t, x)
	// The spans tell the time that it happens.
	inject := func() bool { return instances[x.from].recorded("blitz.failure.inject", x.id) }
	reach := func() bool { return instances[x.to].recorded("blitz.failure.reach", x.id) }
	require.True(t, clock.Now().Before(x.begins))
	require.False(t, inject() || reach())
	waitUntil(clock, x.starts)
	eventually(t, func() bool { return inject() && reach() })
	waitUntil(clock, x.ends.Add(time.Second))
	for _, i := range instances {
		i.leave()
		i.requirePlan(t)
		require.Equal(t, planOf(instances["a"]), planOf(i))
		planned := i.logs.FilterMessage("failures planned").All()
		require.Len(t, planned, 1)
		require.NotZero(t, planned[0].ContextMap()["reach_generators"], "%s shows one of its own or of another", i.name)
	}

	cause, effect := instances[x.from].sinks[x.cause], instances[x.to].sinks[x.effect]
	require.Positive(t, cause.len())
	if cascadeGenerators()[x.cause].Type != config.GeneratorTypeTraces {
		_, all := failedIn(cause, x.starts, x.ends)
		require.Zero(t, all, "the cause is silent")
	}
	failed, all := failedIn(effect, x.starts, x.ends)
	require.Greater(t, all, 20)
	require.Equal(t, all, failed)
	failed, all = failedIn(effect, time.Time{}, x.begins)
	require.Less(t, failed, max(all*3/4, 1), "before, only the usual records report a failure")

	// The log of the one says that it is the other's failure.
	lines := instances[x.to].logs.FilterMessage("failure from another instance").FilterField(zap.String("id", x.id)).All()
	require.Len(t, lines, 1)
	require.Contains(t, lines[0].ContextMap()["from"], x.from)
	on := programFor(t, envs[x.to], cascadeGenerators()[x.effect])
	require.Contains(t, lines[0].ContextMap()["described"], map[string]any{"machine": on.MachineID, "software": on.Software})
	require.Empty(t, instances[x.from].logs.FilterMessage("failure from another instance").FilterField(zap.String("id", x.id)).All())

	// So do the spans.
	for name, span := range map[string]string{x.from: "blitz.failure.inject", x.to: "blitz.failure.reach"} {
		at := slices.IndexFunc(instances[name].spans.GetSpans(), func(s tracetest.SpanStub) bool {
			return s.Name == span && slices.Contains(s.Attributes, attrFailureID.String(x.id))
		})
		require.GreaterOrEqual(t, at, 0, "%s on %s", span, name)
		s := instances[name].spans.GetSpans()[at]
		require.False(t, s.Parent.IsValid())
		require.Len(t, s.Links, 1, "to how this instance got the environment")
	}
}

// While a failure lasts, the instance that has it leaves, the one that it reaches
// restarts, and the third joins. All of them show what the plan says for that time.
func TestInstancesComeAndGoDuringAFailure(t *testing.T) {
	t.Parallel()
	cfg := failuresOnly()
	const third = "c"
	suits := func(envs map[string]*datagen.Environment) bool {
		x := crossingOf(t, envs)
		return x != nil && x.from != third && x.to != third
	}
	withSeed(t, &cfg, 1218, suits)
	url := natsURL(t)
	clock := clockwork.NewFakeClockAt(time.Now())
	a, b := joins(t, clock, url, "a", cfg), joins(t, clock, url, "b", cfg)
	x := crossingOf(t, bindings(t, a.env))
	require.NotNil(t, x)
	origin, reached := a, b
	if x.from == "b" {
		origin, reached = b, a
	}
	waitUntil(clock, x.starts.Add(500*time.Millisecond))
	origin.leave()
	late := joins(t, clock, url, third, cfg)
	reached.leave()
	again := joins(t, clock, url, x.to, cfg)
	eventually(t, func() bool { return again.recorded("blitz.failure.reach", x.id) }) // which joined in the middle
	waitUntil(clock, x.ends.Add(time.Second))

	for _, i := range []*instance{late, again} {
		i.leave()
		i.requirePlan(t)
		require.Equal(t, planOf(reached), planOf(i))
	}
	failed, all := failedIn(again.sinks[x.effect], time.Time{}, x.ends)
	require.Greater(t, all, 5)
	require.Equal(t, all, failed, "it goes on failing after the restart")
	failed, all = failedIn(again.sinks[x.effect], x.ends, again.stopped)
	require.Greater(t, all, 5)
	require.Less(t, failed, all, "and recovers on time, without the instance that had the failure")
}

// changeCrossing is a change that takes away the database of the program that the
// traces of another instance are about.
func changeCrossing(t *testing.T, envs map[string]*datagen.Environment) (to string, x *datagen.ChangeReach) {
	t.Helper()
	traces := cascadeGenerators()[1]
	for _, to := range threeInstances {
		program := programFor(t, envs[to], traces)
		graph, err := envs[to].RelationshipGraph()
		require.NoError(t, err)
		servers := 0
		var database datagen.Endpoint
		for r := range graph.From(program.MachineID, datagen.DependsOn) {
			if r.From == program && r.Requirement == datagen.RequirementDatabase {
				servers++
				database = r.To
			}
		}
		if servers != 1 {
			continue // another one takes over
		}
		changes, err := datagen.ChangesReaching(envs[to], to)
		require.NoError(t, err)
		for _, c := range changes {
			earlier := func(o datagen.ChangeReach) bool {
				return slices.Contains(o.Described, program) && o.Time.Before(c.Time)
			}
			if c.Target.MachineID == database.MachineID && c.Outage >= longEnough && slices.Contains(c.Described, program) && !slices.ContainsFunc(changes, earlier) {
				return to, &c
			}
		}
	}
	return "", nil
}

// A database restarts on one instance, and the requests of the program that uses it
// fail on another, for as long.
func TestAChangeCrossesInstances(t *testing.T) {
	t.Parallel()
	cfg := config.EnvironmentConfig{ChangeEvents: config.EnvironmentChangeEvents{Enabled: true, Duration: 14 * time.Second}}
	withSeed(t, &cfg, 0, func(envs map[string]*datagen.Environment) bool {
		_, x := changeCrossing(t, envs)
		return x != nil
	})
	url := natsURL(t)
	clock := clockwork.NewFakeClockAt(time.Now())
	instances, envs := map[string]*instance{}, map[string]*datagen.Environment{}
	for _, name := range threeInstances {
		instances[name] = joins(t, clock, url, name, cfg)
		envs[name] = instances[name].env
	}
	to, x := changeCrossing(t, envs)
	require.NotNil(t, x)
	t.Logf("%s of %s on %s reaches %s", x.Kind, x.Target, x.Instance, to)
	end := x.Time.Add(x.Outage)
	waitUntil(clock, end.Add(time.Second))
	for _, i := range instances {
		i.leave()
		require.Equal(t, planOf(instances["a"]), planOf(i))
	}
	during, before := 0, 0
	calls, _ := databaseCalls(instances[to].sinks[1].sink)
	for _, c := range calls {
		switch {
		case !c.EndTime.Before(x.Time) && c.EndTime.Before(end):
			during++
			require.Equal(t, "connection failed", c.StatusMessage)
		case c.EndTime.Before(x.Time):
			before++
			require.Empty(t, c.StatusMessage, "it was well before")
		}
	}
	require.Greater(t, during, 5)
	require.Positive(t, before)

	lines := instances[to].logs.FilterMessage("change from another instance").FilterField(zap.Time("time", x.Time)).All()
	require.NotEmpty(t, lines)
	require.Equal(t, x.Instance, lines[0].ContextMap()["from"])
	for name, span := range map[string]string{x.Instance: "blitz.change.inject", to: "blitz.change.reach"} {
		require.True(t, slices.ContainsFunc(instances[name].spans.GetSpans(), func(s tracetest.SpanStub) bool {
			return s.Name == span && slices.Contains(s.Attributes, attrChangeMachine.String(x.Target.MachineID))
		}), "%s on %s", span, name)
	}
}

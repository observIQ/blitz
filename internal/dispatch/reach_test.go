package dispatch

import (
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envshare"
)

// The scenario that docs/coordination.md tells people to copy. When this fails, the
// seed gives another plan than it did: find one that shows as much, and change the
// document.
func TestTheDocumentedScenario(t *testing.T) {
	seed := int64(1122475)
	cfg := config.EnvironmentConfig{
		DomainName: "corp.example.com",
		SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}, Failures: config.EnvironmentFailures{Enabled: true, Count: 8},
		ChangeEvents: config.EnvironmentChangeEvents{Duration: 5 * time.Minute},
	}
	gens := []config.Generator{{Type: config.GeneratorTypePostgres}, {Type: config.GeneratorTypeJSON}, {Type: config.GeneratorTypeNginx}}
	began := time.Now()
	sent, err := buildSharedEnvironment(zap.NewNop(), cfg, gens, nil, "a", "b", "c")
	require.NoError(t, err)
	envs := map[string]*datagen.Environment{}
	for _, name := range []string{"a", "b", "c"} {
		envs[name] = overTheWire(t, sent)
		require.NoError(t, envs[name].SpeakFor(name))
		require.NoError(t, BindGenerators(envs[name], gens))
	}
	database := datagen.Endpoint{MachineID: "system/minerva-api-06", Software: datagen.AppPostgreSQL}
	web := datagen.Endpoint{MachineID: "system/fenrir-api-06", Software: datagen.AppNginx}
	require.Equal(t, database, programFor(t, envs["a"], gens[0]))
	require.Equal(t, web, programFor(t, envs["c"], gens[2]))
	first := sent.Failures[0]
	require.Equal(t, datagen.FailureCrash, first.Kind)
	require.Equal(t, []datagen.Endpoint{database}, first.Targets)
	require.WithinDuration(t, began.Add(16*time.Second), first.Time, 5*time.Second)
	require.Equal(t, 30*time.Second, first.End().Sub(first.Time))
	for name, want := range map[string]int{"a": 1, "b": 1, "c": 1} {
		failures, _, err := reaching(envs[name])
		require.NoError(t, err)
		require.Len(t, failures, want, name)
	}
	rack := sent.Failures[4]
	require.Equal(t, datagen.FailureRackPower, rack.Kind)
	require.WithinDuration(t, began.Add(142*time.Second), rack.Time, 5*time.Second)
	require.Equal(t, 30*time.Second, rack.End().Sub(rack.Time))
	for name, env := range envs {
		require.True(t, slices.ContainsFunc(gens, func(g config.Generator) bool {
			return slices.ContainsFunc(spells(t, env, programFor(t, env, g)), func(s spell) bool { return s.silent && s.from.Equal(rack.Time) })
		}), name)
	}
	for _, g := range gens {
		for _, s := range spells(t, envs["b"], programFor(t, envs["b"], g)) {
			require.True(t, s.from.After(first.End()), "nothing changes there yet")
		}
	}
	failures, _, err := reaching(envs["c"])
	require.NoError(t, err)
	require.Equal(t, first.ID, failures[0].ID)
	require.Equal(t, []datagen.Endpoint{web}, failures[0].Described)
	require.True(t, slices.ContainsFunc(spells(t, envs["c"], web), func(s spell) bool { return !s.silent && s.from.Equal(first.Time) }))
}

// tracedNode is a node that runs, and the spans that it records.
func tracedNode(t *testing.T) (*coordination.Node, *tracetest.InMemoryExporter) {
	t.Helper()
	spans := tracetest.NewInMemoryExporter()
	node, err := coordination.New(coordination.Config{Servers: []string{natsURL(t)}, Simulation: "s", Instance: "a", HeartbeatInterval: time.Second, MemberTimeout: 5 * time.Second, StartTimeout: 10 * time.Second},
		coordination.Options{TracerProvider: sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans))})
	require.NoError(t, err)
	require.NoError(t, node.Start(context.Background()))
	return node, spans
}

func timelineSpans(spans *tracetest.InMemoryExporter) (names []string) {
	for _, s := range spans.GetSpans() {
		for _, a := range s.Attributes {
			if a.Key == attrFailureID || a.Key == attrChangeKind {
				names = append(names, s.Name)
			}
		}
	}
	return names
}

// Each span is recorded when its failure or change begins, and none for what is
// over. Nothing more follows once the node has stopped.
func TestTheTimelineIsTraced(t *testing.T) {
	seed := int64(3)
	sent, err := buildSharedEnvironment(zap.NewNop(), config.EnvironmentConfig{
		SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}, Failures: config.EnvironmentFailures{Enabled: true}, ChangeEvents: config.EnvironmentChangeEvents{Enabled: true},
	}, cascadeGenerators(), nil, "a", "b")
	require.NoError(t, err)
	env := overTheWire(t, sent)
	require.NoError(t, env.SpeakFor("a"))
	timeline, err := timelineOf(env)
	require.NoError(t, err)
	require.Greater(t, len(timeline), 4)
	require.True(t, slices.IsSortedFunc(timeline, func(a, b moment) int { return a.from.Compare(b.from) }))
	kinds := map[string]bool{}
	for _, m := range timeline {
		kinds[m.span] = true
	}
	require.Len(t, kinds, 4, "failures and changes, its own and those of the other")

	node, spans := tracedNode(t)
	lasting := slices.IndexFunc(timeline, func(m moment) bool { return m.until.After(m.from.Add(time.Second)) })
	clock := clockwork.NewFakeClockAt(timeline[lasting].from.Add(time.Millisecond))
	left := slices.DeleteFunc(slices.Clone(timeline), func(m moment) bool { return !m.goesOn(clock.Now()) })
	record := func() {
		load := envshare.NewLoad(node)
		load.Clock = clock
		require.NoError(t, traceTimeline(t.Context(), load, env))
		require.NoError(t, load.TakeOver())
	}
	record()
	begun := func() (n int) {
		for _, m := range left {
			if !m.from.After(clock.Now()) {
				n++
			}
		}
		return n
	}
	require.Positive(t, begun(), "one that has begun already")
	// Several can begin at the same time, also at the end.
	last := left[len(left)-1].from
	require.True(t, last.After(clock.Now()), "one is still to come")
	before := slices.IndexFunc(left, func(m moment) bool { return m.from.Equal(last) })
	for {
		require.NoError(t, clock.BlockUntilContext(t.Context(), 1))
		require.Len(t, timelineSpans(spans), begun())
		if begun() == before {
			break
		}
		clock.Advance(left[begun()].from.Sub(clock.Now()))
		require.Eventually(t, func() bool { return len(timelineSpans(spans)) == begun() }, 10*time.Second, time.Millisecond)
	}
	require.NoError(t, node.Stop(context.Background()))
	clock.Advance(time.Hour)
	require.Len(t, timelineSpans(spans), before)

	record() // all of it is over
	require.Len(t, timelineSpans(spans), before)
}

// When modules are loaded again, each moment of the timeline is still recorded, and at
// most once for each load.
func TestALaterLoadTakesOverTheTimeline(t *testing.T) {
	env := hookEnv(t, cascadeGenerators()...)
	env.Partitions = []*datagen.Partition{{Instance: "a"}}
	for _, m := range env.Machines() {
		env.Partitions[0].MachineIDs = append(env.Partitions[0].MachineIDs, m.ID)
	}
	require.NoError(t, env.SpeakFor("a"))
	start := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	const failures = 60
	for i := range failures {
		// Some last until the next one begins, some longer, and some are over at once.
		lasts := []time.Duration{time.Nanosecond, time.Second, 1500 * time.Millisecond}[i%3]
		env.Failures = append(env.Failures, &datagen.Failure{
			ID: fmt.Sprint(i), Kind: datagen.FailureCrash, State: datagen.FailureDegraded, Time: start.Add(time.Duration(i+1) * time.Second),
			Targets: []datagen.Endpoint{{MachineID: env.Machines()[0].ID}}, Lasts: lasts,
		})
	}
	timeline, err := timelineOf(env)
	require.NoError(t, err)
	require.Len(t, timeline, failures)

	node, spans := tracedNode(t)
	clock := clockwork.NewFakeClockAt(start)
	loads := uint32(0)
	load := func() *envshare.Load {
		loads++ // the spans of each link another one
		id := trace.TraceID{}
		binary.BigEndian.PutUint32(id[:], loads)
		ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: id, SpanID: trace.SpanID{1}}))
		l := envshare.NewLoad(node)
		l.Clock = clock
		require.NoError(t, traceTimeline(ctx, l, env))
		return l
	}
	require.NoError(t, load().TakeOver())
	recorded := func() map[string][]int { // the loads, by failure
		out := map[string][]int{}
		for _, s := range spans.GetSpans() {
			for _, a := range s.Attributes {
				if a.Key == attrFailureID {
					id := s.Links[0].SpanContext.TraceID()
					out[a.Value.AsString()] = append(out[a.Value.AsString()], int(binary.BigEndian.Uint32(id[:])))
				}
			}
		}
		return out
	}
	for range failures {
		load() // one that fails
		next := load()
		// The moment and the change at once: whoever is the latest, one of them has it.
		var both sync.WaitGroup
		both.Go(func() { clock.Advance(time.Second) })
		both.Go(func() { assert.NoError(t, next.TakeOver()) })
		both.Wait()
		clock.Advance(time.Millisecond) // the short ones are over before the next load
	}
	// The clock can go on between when a load reads it and when it sets its timer, so
	// that one is late here.
	clock.Advance(time.Second)
	require.Eventually(t, func() bool { return len(recorded()) == failures }, 10*time.Second, time.Millisecond, "each is recorded")
	require.NoError(t, node.Stop(context.Background()))
	for i := range failures {
		by := recorded()[fmt.Sprint(i)]
		slices.Sort(by)
		require.Len(t, slices.Compact(slices.Clone(by)), len(by), "failure %d, at most once for each load", i)
		for _, l := range by {
			require.Equal(t, 1, l%2, "failure %d, not by a load that failed", i)
			if i%3 == 0 {
				require.Contains(t, []int{2*i + 1, 2*i + 3}, l, "failure %d was over before the next load", i)
			}
		}
	}
}

// The effects of a change last from the end of its outage on.
func TestWhenAChangeIsOver(t *testing.T) {
	seed := int64(3)
	env, err := buildSharedEnvironment(zap.NewNop(), config.EnvironmentConfig{SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}}, cascadeGenerators(), nil, "a", "b")
	require.NoError(t, err)
	require.NoError(t, env.SpeakFor("a"))
	target := datagen.Endpoint{MachineID: env.Machines()[0].ID}
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		change datagen.ChangeEvent
		over   time.Time
	}{
		"outage":               {datagen.ChangeEvent{Outage: time.Minute}, at.Add(time.Minute)},
		"outage, then slow":    {datagen.ChangeEvent{Outage: time.Minute, Lasts: 5 * time.Minute, Latency: 2}, at.Add(6 * time.Minute)},
		"longer than it lasts": {datagen.ChangeEvent{Outage: 5 * time.Minute, Lasts: time.Minute, Latency: 2}, at.Add(6 * time.Minute)},
		"slow for good":        {datagen.ChangeEvent{Latency: 2}, time.Time{}},
	} {
		t.Run(name, func(t *testing.T) {
			tc.change.Time, tc.change.Kind, tc.change.Target = at, datagen.ChangeUpgrade, target
			env.ChangeEvents = []*datagen.ChangeEvent{&tc.change}
			timeline, err := timelineOf(env)
			require.NoError(t, err)
			require.NotEmpty(t, timeline)
			require.Equal(t, tc.over, timeline[0].until)
			require.True(t, timeline[0].goesOn(at.Add(time.Second)))
			require.Equal(t, tc.over.IsZero(), timeline[0].goesOn(at.Add(6*time.Minute)))
		})
	}
}

func TestReachIsLoggedOnlyWithPartitions(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	require.NoError(t, logReach(zap.New(core), hookEnv(t, cascadeGenerators()...)))
	seed := int64(3)
	quiet, err := buildSharedEnvironment(zap.NewNop(), config.EnvironmentConfig{SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}}, cascadeGenerators(), nil, "a", "b")
	require.NoError(t, err)
	require.NoError(t, quiet.SpeakFor("a"))
	require.NoError(t, logReach(zap.New(core), quiet), "nothing ever happens there")
	require.Zero(t, logs.Len())
}

func TestReachNeedsAValidEnvironment(t *testing.T) {
	env := hookEnv(t, cascadeGenerators()...)
	env.Partitions = []*datagen.Partition{{Instance: "a"}}
	for _, m := range env.Machines() {
		env.Partitions[0].MachineIDs = append(env.Partitions[0].MachineIDs, m.ID)
	}
	require.NoError(t, env.SpeakFor("a"))
	env.Failures = []*datagen.Failure{{ID: "failure-1", Targets: []datagen.Endpoint{{MachineID: env.Machines()[0].ID}}}}
	env.Relationships = append(env.Relationships, &datagen.Relationship{Type: "x"})
	require.Error(t, logReach(zap.NewNop(), env))
	_, err := timelineOf(env)
	require.Error(t, err)
	node, err := NewCoordination(zap.NewNop(), config.Coordination{}, embed.NopTelemetry())
	require.NoError(t, err)
	require.Error(t, traceTimeline(t.Context(), envshare.NewLoad(node), env))
}

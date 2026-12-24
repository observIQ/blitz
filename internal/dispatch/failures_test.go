package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
)

var (
	nginxOnA = datagen.Endpoint{MachineID: "system/a", Software: "nginx"}
	nodeOnB  = datagen.Endpoint{MachineID: "system/b", Software: "Node.js"}
)

// failing is an environment in which nginx on a passes requests to Node.js on b,
// behind the switch fw.
func failing(failures ...*datagen.Failure) *datagen.Environment {
	need := func(from, to datagen.Endpoint, name string) *datagen.Relationship {
		return &datagen.Relationship{Type: datagen.DependsOn, From: from, To: to, Requirement: name, Needed: 1, Effect: datagen.EffectDown}
	}
	return &datagen.Environment{
		Systems: []*datagen.SystemIdentity{
			{Hostname: "a", Applications: []*datagen.ApplicationIdentity{{Name: "nginx"}}},
			{Hostname: "b", Applications: []*datagen.ApplicationIdentity{{Name: "Node.js"}}},
		},
		NetworkSystems: []*datagen.NetworkSystemIdentity{{Hostname: "fw"}},
		Relationships: []*datagen.Relationship{
			need(nginxOnA, nodeOnB, datagen.RequirementBackend),
			need(datagen.Endpoint{MachineID: "system/b"}, datagen.Endpoint{MachineID: "network_system/fw"}, datagen.RequirementNetwork),
		},
		Failures: failures,
	}
}

func TestEffectsOfEachFailure(t *testing.T) {
	machine := datagen.Endpoint{MachineID: "system/b"}
	until := changeTime.Add(time.Minute)
	backend := condition.Effect{Target: nginxOnA, From: changeTime, Until: until, ErrorShare: 1}
	for name, tc := range map[string]struct {
		failure datagen.Failure
		want    []condition.Effect
	}{
		"crash": {
			datagen.Failure{Kind: datagen.FailureCrash, State: datagen.FailureDown, Targets: []datagen.Endpoint{nodeOnB}},
			[]condition.Effect{{Target: nodeOnB, From: changeTime, Until: until, Absent: true}, backend},
		},
		"hang, which ends with a restart": {
			datagen.Failure{Kind: datagen.FailureHang, State: datagen.FailureUnreachable, Targets: []datagen.Endpoint{nodeOnB}},
			[]condition.Effect{
				{Target: nodeOnB, From: changeTime, Until: until, Absent: true, Isolated: true, Rate: 0.001},
				{Target: nodeOnB, From: until.Add(-time.Second), Until: until, Absent: true},
				backend,
			},
		},
		"uplink": {
			datagen.Failure{Kind: datagen.FailurePartition, State: datagen.FailureUnreachable, Targets: []datagen.Endpoint{machine}},
			[]condition.Effect{{Target: machine, From: changeTime, Until: until, Absent: true, Isolated: true}, backend},
		},
		"disk": {
			datagen.Failure{Kind: datagen.FailureDisk, State: datagen.FailureDegraded, Targets: []datagen.Endpoint{machine}, Component: "disk-1", Latency: 3},
			[]condition.Effect{
				{Target: machine, From: changeTime, Until: until, Component: "disk-1", Health: condition.HealthFailed},
				{Target: machine, From: changeTime, Until: until, Latency: 3},
			},
		},
		"memory module": {
			datagen.Failure{Kind: datagen.FailureMemory, State: datagen.FailureDown, Targets: []datagen.Endpoint{machine}, Component: "dimm-1"},
			[]condition.Effect{
				{Target: machine, From: changeTime, Until: until, Component: "dimm-1", Health: condition.HealthFailed},
				{Target: machine, From: changeTime, Until: until, Absent: true},
				backend,
			},
		},
		"only port": {
			datagen.Failure{Kind: datagen.FailurePort, State: datagen.FailureDegraded, Targets: []datagen.Endpoint{machine}, Component: "eth0"},
			[]condition.Effect{
				{Target: machine, From: changeTime, Until: until, Component: "eth0", Health: condition.HealthFailed},
				{Target: machine, From: changeTime, Until: until, Absent: true, Isolated: true},
				backend,
			},
		},
		"feed of the only supply": {
			datagen.Failure{Kind: datagen.FailurePowerFeed, State: datagen.FailureDegraded, Targets: []datagen.Endpoint{machine}, Feeds: []string{"pdu-a"}},
			[]condition.Effect{
				{Target: machine, From: changeTime, Until: until, Feed: "pdu-a"},
				{Target: machine, From: changeTime, Until: until, Absent: true, PowerLost: true},
				backend,
			},
		},
		"rack without power": {
			datagen.Failure{Kind: datagen.FailureRackPower, State: datagen.FailureDown, Targets: []datagen.Endpoint{{MachineID: "network_system/fw"}}, Feeds: []string{"pdu-a", "pdu-b"}},
			[]condition.Effect{
				{Target: machine, From: changeTime, Until: until, Feed: "pdu-a"},
				{Target: datagen.Endpoint{MachineID: "network_system/fw"}, From: changeTime, Until: until, Absent: true, PowerLost: true},
				{Target: machine, From: changeTime, Until: until, Absent: true, Isolated: true},
				backend,
			},
		},
		"unknown, that fails": {
			datagen.Failure{Kind: "odd", State: datagen.FailureFailing, Targets: []datagen.Endpoint{nodeOnB}, Rate: 2},
			[]condition.Effect{{Target: nodeOnB, From: changeTime, Until: until, ErrorShare: 1, Rate: 2}, backend},
		},
		"switch": {
			datagen.Failure{Kind: datagen.FailureNetworkDevice, State: datagen.FailureDown, Targets: []datagen.Endpoint{{MachineID: "network_system/fw"}}},
			[]condition.Effect{
				{Target: datagen.Endpoint{MachineID: "network_system/fw"}, From: changeTime, Until: until, Absent: true},
				{Target: machine, From: changeTime, Until: until, Absent: true, Isolated: true},
				backend,
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tc.failure.ID, tc.failure.Time, tc.failure.Lasts = "f", changeTime, time.Minute
			env := failing(&tc.failure)
			env.Systems[1].Hardware = &datagen.Hardware{SuppliesNeeded: 1, Components: []datagen.Component{
				{ID: "psu-1", Type: datagen.ComponentPowerSupply, Feed: "pdu-a"}, {ID: "eth0", Type: datagen.ComponentNetwork},
				{ID: "disk-1", Type: datagen.ComponentPhysicalDisk}, {ID: "disk-2", Type: datagen.ComponentPhysicalDisk},
				{ID: "dimm-1", Type: datagen.ComponentMemory}, {ID: "dimm-2", Type: datagen.ComponentMemory},
			}}
			require.NoError(t, datagen.ValidateFailures(env))
			require.ElementsMatch(t, tc.want, EffectsOf(env))
		})
	}
	t.Run("out of memory", func(t *testing.T) {
		env := failing(&datagen.Failure{ID: "f", Kind: datagen.FailureOutOfMemory, State: datagen.FailureDown, Targets: []datagen.Endpoint{nodeOnB},
			Time: changeTime.Add(-time.Minute), Lead: time.Minute, Lasts: time.Minute, Latency: 4})
		require.Equal(t, []condition.Effect{
			{Target: nodeOnB, From: changeTime.Add(-time.Minute), Until: changeTime, Latency: 4},
			{Target: nodeOnB, From: changeTime, Until: until, Absent: true},
			backend,
		}, EffectsOf(env))
	})
}

// A hang that is shorter than a restart is one.
func TestAShortHang(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	hang := func(id string, at time.Time) *datagen.Failure {
		return &datagen.Failure{ID: id, Kind: datagen.FailureHang, State: datagen.FailureUnreachable, Targets: []datagen.Endpoint{nodeOnB}, Time: at, Lasts: 100 * time.Millisecond}
	}
	later := changeTime.Add(time.Minute)
	env := failing(hang("f1", changeTime), hang("f2", later))
	require.Contains(t, EffectsOf(env), condition.Effect{Target: nodeOnB, From: later, Until: later.Add(100 * time.Millisecond), Absent: true})
	require.NoError(t, logFailures(zap.New(core), env))
	require.Equal(t, later.Add(100*time.Millisecond), logs.FilterMessage("failures planned").All()[0].ContextMap()["last_end"])
}

// The effects of changes and failures go together.
func TestChangesAndFailuresAtOnce(t *testing.T) {
	env := failing(&datagen.Failure{ID: "f", Kind: datagen.FailureCrash, State: datagen.FailureDown, Targets: []datagen.Endpoint{nodeOnB}, Time: changeTime, Lasts: time.Minute})
	env.ChangeEvents = []*datagen.ChangeEvent{{Kind: datagen.ChangeConfig, Target: nginxOnA, Time: changeTime, Rate: 2}}
	require.Len(t, EffectsOf(env), len(changeEffects(env))+2)
}

// The log tells every failure and all that follows, with stable fields.
func TestFailuresAreLogged(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	env := failing(
		&datagen.Failure{ID: "failure-1", Kind: datagen.FailureOutOfMemory, State: datagen.FailureDown, Targets: []datagen.Endpoint{nodeOnB},
			Subject: "s", Time: changeTime, Lead: time.Second, Lasts: time.Minute, Latency: 4, ErrorShare: 0.5, Rate: 2})
	env.Bind(datagen.Machine{Identity: env.Systems[0]}, datagen.GeneratorBinding{Type: "nginx", Program: "nginx", ShowsErrors: true})
	_, err := ConditionsOf(zap.New(core), clockwork.NewRealClock(), env)
	require.NoError(t, err)
	begin, end := changeTime.Add(time.Second), changeTime.Add(61*time.Second)

	planned := logs.FilterMessage("failures planned").All()
	require.Len(t, planned, 1)
	require.Equal(t, map[string]any{"failures": int64(1), "consequences": int64(1), "reach_generators": int64(1), "first": changeTime, "last_end": end}, planned[0].ContextMap())
	entries := logs.FilterMessage("failure").All()
	require.Len(t, entries, 1)
	require.Equal(t, map[string]any{
		"id": "failure-1", "kind": "out_of_memory", "state": "down", "start": changeTime, "end": end, "lead": time.Second, "subject": "s",
		"targets":     []any{map[string]any{"machine": "system/b", "software": "Node.js"}},
		"error_share": 0.5, "latency": 4.0, "rate": 2.0,
	}, entries[0].ContextMap())
	entries = logs.FilterMessage("failure consequence").All()
	require.Len(t, entries, 1)
	require.Equal(t, map[string]any{
		"machine": "system/a", "software": "nginx", "state": "failing", "start": begin, "end": end, "requirement": "backend",
		"lost":   []any{map[string]any{"machine": "system/b", "software": "Node.js"}},
		"causes": []any{"failure-1"}, "combined": false, "failover": false, "error_share": 1.0,
	}, entries[0].ContextMap())
}

func TestAnEnvironmentWithoutAGraphHasNoFailures(t *testing.T) {
	env := failing(&datagen.Failure{ID: "f", State: datagen.FailureDown, Targets: []datagen.Endpoint{nodeOnB}, Time: changeTime, Lasts: 1})
	env.Relationships = append(env.Relationships, nil)
	_, err := ConditionsOf(zap.NewNop(), clockwork.NewRealClock(), env)
	require.Error(t, err)
}

// databaseFailure runs traces while the database of their program fails, and
// returns the spans. The environment is one in which it has a standby, or not.
func databaseFailure(t *testing.T, standby bool, from, until, failover time.Duration) (began time.Time, out *sink) {
	t.Helper()
	gens := []config.Generator{{Type: config.GeneratorTypeTraces, Traces: config.TracesGeneratorConfig{Workers: 1, Rate: 2 * fast}}}
	for seed := range int64(200) {
		env := seededEnv(t, seed, 40, gens)
		graph, err := env.RelationshipGraph()
		require.NoError(t, err)
		program := endpointOf(t, env, gens[0])
		program.Software = hostIdentity(env, gens[0], 0).Program()
		var servers []datagen.Endpoint
		for r := range graph.From(program.MachineID, datagen.DependsOn) {
			if r.From == program && r.Requirement == datagen.RequirementDatabase {
				servers = append(servers, r.To)
			}
		}
		if len(servers) == 0 || standby != (len(servers) == 2) || servers[0].MachineID == program.MachineID {
			continue
		}
		began = time.Now()
		env.Failures = []*datagen.Failure{{
			ID: "f", Kind: datagen.FailureCrash, State: datagen.FailureDown, Targets: servers[:1],
			Time: began.Add(from), Lasts: until - from, Failover: failover,
		}}
		require.NoError(t, datagen.ValidateFailures(env))
		conds, err := NewConditions(zap.NewNop(), clockwork.NewRealClock(), env, EffectsOf(env))
		require.NoError(t, err)
		out = &sink{}
		mod, err := ForEmbedAt(zap.NewNop(), gens[0], 0, out.consumers(), nil, env, conds, embed.NopTelemetry())
		require.NoError(t, err)
		require.NoError(t, mod.Start(t.Context()))
		eventually(t, func() bool { // a request goes well after all of it
			_, roots := databaseCalls(out)
			for _, r := range roots {
				if r.StartTime.After(began.Add(until+time.Second)) && r.StatusCode == 0 {
					return true
				}
			}
			return false
		})
		require.NoError(t, mod.Stop(t.Context()))
		return began, out
	}
	t.Fatal("no environment is like that")
	return began, out
}

// A lost database gives each trace one failed request, and the call to the
// database as its reason. The calls and the requests agree on when the standby
// takes over.
func TestATraceFailsOnceAndFailsOver(t *testing.T) {
	const from, over, until = 1 * time.Second, 2 * time.Second, 3 * time.Second
	for name, standby := range map[string]bool{"no standby": false, "standby": true} {
		t.Run(name, func(t *testing.T) {
			began, out := databaseFailure(t, standby, from, until, over-from)
			end := until
			if standby {
				end = over
			}
			calls, roots := databaseCalls(out)
			during, after := 0, 0
			within := func(at time.Time, a, b time.Duration) bool {
				return !at.Before(began.Add(a)) && at.Before(began.Add(b))
			}
			for _, c := range calls {
				switch {
				case within(c.StartTime, from, end) && within(c.EndTime, from, end):
					during++
					require.Equal(t, "connection failed", c.StatusMessage)
				case within(c.StartTime, end, time.Hour):
					after++
					require.Empty(t, c.StatusMessage, "the standby or the repaired one answers")
				}
			}
			assert.Positive(t, during)
			assert.Positive(t, after)

			errors, healthy := map[string]int{}, 0
			for _, s := range out.spans {
				if s.StatusCode != 0 && s.ParentSpanID != "" && s.Metadata.Attributes["db.system"] != "postgresql" {
					errors[s.TraceID]++
				}
			}
			for id, r := range roots {
				require.Zero(t, errors[id], "no other call fails")
				if within(r.StartTime, from, end) {
					require.NotZero(t, r.StatusCode, "the request fails with or without its call to the database")
				}
				if within(r.StartTime, end, time.Hour) && r.StatusCode == 0 {
					healthy++
				}
			}
			assert.Positive(t, healthy)
		})
	}
}

// The generators of a run are known when its failures are planned, and one of
// those shows in their records.
func TestAFailureReachesAGenerator(t *testing.T) {
	cfg := config.EnvironmentConfig{Counts: config.EnvironmentCounts{Systems: 200}, Failures: config.EnvironmentFailures{Enabled: true}}
	for _, typ := range []config.GeneratorType{
		config.GeneratorTypeJSON, config.GeneratorTypeTraces, config.GeneratorTypeNginx, config.GeneratorTypePostgres, config.GeneratorTypeKubernetes,
		config.GeneratorTypeWel, config.GeneratorTypeHostMetrics, config.GeneratorTypePaloAlto, config.GeneratorTypeFlow, config.GeneratorTypeOkta, config.GeneratorTypeHardware,
	} {
		for seed := range int64(5) {
			cfg.SeedConfig.Shared = &seed
			g := config.Generator{Type: typ}
			env, err := BuildEnvironment(zap.NewNop(), cfg, []config.Generator{g})
			require.NoError(t, err)
			consequences, err := datagen.Consequences(env)
			require.NoError(t, err)
			ids := datagen.FailuresOnGenerators(env, consequences)
			for _, m := range env.Machines() {
				for _, on := range env.GeneratorsOn(m) {
					require.Equal(t, typ == config.GeneratorTypeHardware, on.ShowsComponents, typ)
				}
			}
			if !g.DescribesHost() && !describesDevice(g) {
				require.Empty(t, ids, "%s describes no machine", typ)
				continue
			}
			if len(ids) == 0 {
				// Only a device that most hosts need may not fail at all.
				require.True(t, describesDevice(g), "%s, seed %d", typ, seed)
				graph, err := env.RelationshipGraph()
				require.NoError(t, err)
				silent := map[string]bool{}
				for _, i := range graph.Affected(datagen.Endpoint{MachineID: "network_system/" + deviceFor(env, g, 0).Hostname}) {
					if i.Effect == datagen.EffectDown && i.On.Software == "" && strings.HasPrefix(i.On.MachineID, "system/") {
						silent[i.On.MachineID] = true
					}
				}
				require.Greater(t, len(silent), len(env.Systems)/2, "%s, seed %d", typ, seed)
				continue
			}

			// What the planner counts is what the generator's hook tells.
			clock := clockwork.NewFakeClockAt(time.Now().Add(-time.Hour))
			conds, err := NewConditions(zap.NewNop(), clock, env, EffectsOf(env))
			require.NoError(t, err)
			hook := conds.host(g, 0)
			if hook == nil {
				hook = conds.device(g, 0)
			}
			seen := false
			for _, f := range env.Failures {
				state := hook.At(f.Begin().Add(f.Lasts / 2))
				if g.Type == config.GeneratorTypeHardware {
					seen = seen || state.Isolated || state.PowerLost || len(state.Components)+len(state.Feeds) > 0
					continue
				}
				seen = seen || state.Absent || g.ShowsErrors() && state.ErrorShare >= 0.5
			}
			require.True(t, seen, "%s, seed %d", typ, seed)
		}
	}
}

// A disk tells that it is about to fail before it does.
func TestAComponentAnnouncesItsFailure(t *testing.T) {
	machine := datagen.Endpoint{MachineID: "system/b"}
	env := failing(&datagen.Failure{ID: "f", Kind: datagen.FailureDisk, State: datagen.FailureDegraded, Targets: []datagen.Endpoint{machine}, Component: "disk-1", Latency: 3,
		Time: changeTime, Lead: time.Minute, Lasts: time.Minute})
	env.Systems[1].Hardware = &datagen.Hardware{Components: []datagen.Component{{ID: "disk-1", Type: datagen.ComponentPhysicalDisk}, {ID: "disk-2", Type: datagen.ComponentPhysicalDisk}}}
	conds, err := NewConditions(zap.NewNop(), clockwork.NewFakeClockAt(changeTime), env, EffectsOf(env))
	require.NoError(t, err)
	hook := conds.set.Hook(machine)
	require.Equal(t, condition.HealthPredictedFailure, hook.At(changeTime).Components["disk-1"])
	require.Equal(t, 1.0, hook.At(changeTime).Latency, "nothing has to be rebuilt yet")
	require.Equal(t, condition.HealthFailed, hook.At(changeTime.Add(time.Minute)).Components["disk-1"])
	require.Equal(t, 3.0, hook.At(changeTime.Add(time.Minute)).Latency)
	require.Empty(t, hook.At(changeTime.Add(2*time.Minute)).Components, "it has been replaced")
}

// A pair is logged with what the machine lacks and both causes.
func TestAPairIsLogged(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	machine := datagen.Endpoint{MachineID: "system/b"}
	env := failing(
		&datagen.Failure{ID: "f1", Kind: datagen.FailurePowerSupply, State: datagen.FailureDegraded, Targets: []datagen.Endpoint{machine}, Component: "psu-1", Time: changeTime, Lasts: time.Minute},
		&datagen.Failure{ID: "f2", Kind: datagen.FailurePowerFeed, State: datagen.FailureDegraded, Targets: []datagen.Endpoint{machine}, Feeds: []string{"pdu-b"}, Time: changeTime, Lasts: time.Minute})
	env.Systems[1].Hardware = &datagen.Hardware{SuppliesNeeded: 1, Components: []datagen.Component{
		{ID: "psu-1", Type: datagen.ComponentPowerSupply, Feed: "pdu-a"}, {ID: "psu-2", Type: datagen.ComponentPowerSupply, Feed: "pdu-b"}}}
	require.NoError(t, logFailures(zap.New(core), env))
	failures := logs.FilterMessage("failure").All()
	require.Len(t, failures, 2)
	require.Equal(t, "psu-1", failures[0].ContextMap()["component"])
	require.NotContains(t, failures[0].ContextMap(), "feeds")
	require.Equal(t, []any{"pdu-b"}, failures[1].ContextMap()["feeds"])
	require.NotContains(t, failures[1].ContextMap(), "component")
	line := logs.FilterMessage("failure consequence").All()[0].ContextMap()
	require.Equal(t, map[string]any{
		"causes": []any{"f1", "f2"}, "combined": true, "state": "down", "machine": "system/b", "requirement": "power", "lost": []any{},
		"parts": []any{"pdu-b", "psu-1"}, "power_lost": true, "failover": false, "start": changeTime, "end": changeTime.Add(time.Minute),
	}, line)
}

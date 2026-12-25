package datagen

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// crossed returns the IDs of the failures that clearly show in the partition of
// another instance, worked out from the consequences alone.
func crossed(t *testing.T, env *Environment) map[string]bool {
	t.Helper()
	p := partitionsOf(t, env)
	consequences, err := Consequences(env)
	require.NoError(t, err)
	out := map[string]bool{}
	for _, f := range env.Failures {
		for _, c := range consequences {
			if slices.Contains(c.Causes, f.ID) && !c.Failover && (c.State.Silent() || c.ErrorShare >= 0.5) &&
				!slices.ContainsFunc(f.Targets, func(e Endpoint) bool { return p.Owner(e.MachineID) == p.Owner(c.On.MachineID) }) {
				out[f.ID] = true
			}
		}
	}
	return out
}

// With several partitions, at least one failure makes something of another
// instance fail. There are as many as asked for, and they make as much sense.
func TestAFailureCrossesPartitions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		hosts, count, instances int
		changes                 bool
		seeds                   int64
	}{{0, 4, 2, false, 20}, {0, 4, 3, true, 40}, {0, 1, 5, false, 20}, {60, 4, 4, true, 20}, {60, 4, 2, false, 20}, {1000, 4, 5, true, 2}} {
		for seed := range tc.seeds {
			opts := partitionNeeds(EnvironmentOpts{SystemCount: tc.hosts, Failures: tenMinutes}, tc.instances)
			opts.Failures.Count = tc.count
			if tc.changes {
				opts.Changes = ChangeOpts{Duration: 10 * time.Minute, Period: month}
			}
			env := failingEnvironment(t, seed, opts)
			require.NoError(t, ValidateFailures(env))
			checkFailures(t, env, tenMinutes)
			require.NotEmpty(t, crossed(t, env), "%+v, seed %d", tc, seed)
			drawn := slices.DeleteFunc(slices.Clone(env.Failures), func(f *Failure) bool { return class(f.Kind) == "date" })
			require.LessOrEqual(t, len(drawn), tc.count)
			require.Equal(t, env.Failures, failingEnvironment(t, seed, opts).Failures, "the same seed gives the same plan")
		}
	}
}

// showing returns the instances whose generators show a failure clearly. Each has those
// that bind binds.
func showing(t *testing.T, env *Environment, bind func(*Environment) error) (out []string) {
	t.Helper()
	consequences, err := Consequences(env)
	require.NoError(t, err)
	for _, p := range env.Partitions {
		require.NoError(t, env.SpeakFor(p.Instance))
		require.NoError(t, bind(env))
		if len(FailuresOnGenerators(env, consequences)) > 0 {
			out = append(out, p.Instance)
		}
		env.unbind()
	}
	return out
}

// Every instance shows a failure while there are enough of them, and one still crosses.
// With more instances than failures, a failure can show on several, and some instances
// show none.
func TestAFailureShowsOnEveryInstance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		hosts, count, instances int
		changes                 bool
		seeds                   int64
	}{{0, 4, 2, false, 20}, {0, 4, 3, false, 40}, {0, 4, 3, true, 40}, {0, 4, 4, false, 20}, {60, 6, 5, true, 10}, {1000, 4, 3, false, 2}, {0, 1, 3, false, 20}, {0, 2, 6, false, 20}} {
		shown, all, mixed := 0, 0, 0
		for seed := range tc.seeds {
			opts := partitionNeeds(EnvironmentOpts{SystemCount: tc.hosts, Failures: tenMinutes, Bind: webAndProgram}, tc.instances)
			opts.RequiredHosts = append(opts.RequiredHosts, nginxHost, programHost)
			opts.Failures.Count = tc.count
			if tc.changes {
				opts.Changes = ChangeOpts{Duration: 10 * time.Minute, Period: month}
			}
			env := failingEnvironment(t, seed, opts)
			require.Empty(t, env.Instance(), "the environment speaks for nobody yet")
			require.Empty(t, bindingsByMachine(env))
			require.NoError(t, ValidateFailures(env))
			checkFailures(t, env, tenMinutes)
			require.NotEmpty(t, crossed(t, env), "%+v, seed %d", tc, seed)
			drawn := slices.DeleteFunc(slices.Clone(env.Failures), func(f *Failure) bool { return class(f.Kind) == "date" })
			require.LessOrEqual(t, len(drawn), tc.count, "they take the place of others")
			require.Equal(t, env.Failures, failingEnvironment(t, seed, opts).Failures, "the same seed gives the same plan")
			on := showing(t, env, webAndProgram)
			if tc.count >= tc.instances {
				require.Len(t, on, tc.instances, "%+v, seed %d", tc, seed)
			}
			require.GreaterOrEqual(t, len(on), min(tc.count, tc.instances), "%+v, seed %d", tc, seed)
			shown, all = shown+len(on), all+tc.instances
			classes := map[string]bool{}
			for _, f := range drawn {
				classes[class(f.Kind)] = true
			}
			if len(classes) == 4 {
				mixed++
			}
		}
		t.Logf("%+v: %d of %d, %d of %d plans have every class", tc, shown, all, mixed, tc.seeds)
		if tc.count == 4 && tc.instances == 3 && tc.hosts == 0 {
			require.GreaterOrEqual(t, mixed, int(tc.seeds)*3/4, "a failure mostly replaces one of its own class")
		}
	}
}

// The class of each failure in the plan is known after every goal, also of those that took
// the place of a drawn one, and that of no other.
func TestThePlanKnowsEveryClass(t *testing.T) {
	replaced := 0
	for seed := range int64(20) {
		opts := partitionNeeds(EnvironmentOpts{Failures: tenMinutes}, 3)
		opts.RequiredHosts = append(opts.RequiredHosts, nginxHost, programHost)
		env := failingEnvironment(t, seed, opts)
		byInstance, err := env.bindEach(webAndProgram)
		require.NoError(t, err)
		p, err := newFailurePlanner(env, changeStart, tenMinutes)
		require.NoError(t, err)
		check := func() {
			require.Len(t, p.classOf, len(p.planned))
			for _, f := range p.planned {
				of, known := p.classOf[f]
				require.True(t, known, "seed %d: %s", seed, f.Kind)
				require.Equal(t, class(f.Kind), class(p.classes[of][0].Kind))
			}
		}
		p.draw(seededRNG(seed, "drawn"))
		check()
		drawn := slices.Clone(p.planned)
		require.NoError(t, p.crossPartitions(seededRNG(seed, "partitions"), 0))
		check()
		for _, bound := range byInstance {
			p.reachGenerators(seededRNG(seed, "reach"), 0, bound, true)
			check()
		}
		for _, f := range p.planned {
			if !slices.Contains(drawn, f) {
				replaced++
			}
		}
	}
	require.Greater(t, replaced, 20)
}

// An instance that cannot bind its generators says so itself when it starts. The
// others still show a failure.
func TestAnInstanceThatCannotBind(t *testing.T) {
	opts := partitionNeeds(EnvironmentOpts{Failures: tenMinutes}, 3)
	opts.RequiredHosts = append(opts.RequiredHosts, nginxHost, programHost)
	opts.Bind = func(env *Environment) error {
		if env.Instance() == instanceNames(3)[1] {
			return errors.New("no host")
		}
		return webAndProgram(env)
	}
	env := failingEnvironment(t, 1, opts)
	on := showing(t, env, webAndProgram)
	require.Contains(t, on, instanceNames(3)[0])
	require.Contains(t, on, instanceNames(3)[2])
}

func TestFailuresReaching(t *testing.T) {
	reached, described := 0, 0
	for seed := range int64(10) {
		env := failingEnvironment(t, seed, partitionNeeds(EnvironmentOpts{Failures: tenMinutes}, 3))
		for _, s := range env.Systems {
			env.Bind(Machine{Identity: s}, GeneratorBinding{Type: "hostmetrics"})
		}
		p := partitionsOf(t, env)
		consequences, err := Consequences(env)
		require.NoError(t, err)
		for _, instance := range instanceNames(3) {
			got, err := FailuresReaching(env, instance, consequences)
			require.NoError(t, err)
			byID := map[string]FailureReach{}
			for _, x := range got {
				reached++
				byID[x.ID] = x
				require.NotContains(t, x.Instances, instance)
				for _, e := range x.Targets {
					require.Contains(t, x.Instances, p.Owner(e.MachineID))
				}
				for _, e := range x.Described {
					described++
					require.Contains(t, x.On, e)
					require.Empty(t, e.Software, "hostmetrics speaks for no program")
				}
			}
			for _, c := range consequences {
				for _, id := range c.Causes {
					f := env.Failures[slices.IndexFunc(env.Failures, func(f *Failure) bool { return f.ID == id })]
					own := slices.ContainsFunc(f.Targets, func(e Endpoint) bool { return p.Owner(e.MachineID) == instance })
					x, ok := byID[id]
					if own || p.Owner(c.On.MachineID) != instance {
						require.False(t, ok && (own || slices.Contains(x.On, c.On)))
						continue
					}
					require.True(t, ok, "%s reaches %s", id, instance)
					require.Contains(t, x.On, c.On)
					require.False(t, c.From.Before(x.From) || c.Until.After(x.Until))
				}
			}
		}
	}
	require.Positive(t, reached)
	require.Positive(t, described)
}

func TestChangesReaching(t *testing.T) {
	t.Parallel()
	peers, clients, talking := 0, 0, 0
	for seed := range int64(8) {
		for _, traffic := range []bool{false, true} {
			opts := partitionNeeds(EnvironmentOpts{SystemCount: 60, Changes: ChangeOpts{Duration: 10 * time.Minute, Period: month}}, 3)
			opts.RequiredHosts = append(opts.RequiredHosts, nginxHost, programHost)
			env := failingEnvironment(t, seed, opts)
			require.NoError(t, webAndProgram(env))
			if traffic {
				env.Traffic = &Traffic{}
			}
			p := partitionsOf(t, env)
			g, err := env.RelationshipGraph()
			require.NoError(t, err)
			for _, instance := range instanceNames(3) {
				got, err := ChangesReaching(env, instance)
				require.NoError(t, err)
				for _, x := range got {
					require.Equal(t, p.Owner(x.Target.MachineID), x.Instance)
					require.NotEqual(t, instance, x.Instance)
					for _, e := range slices.Concat(x.Peers, x.Clients) {
						require.Equal(t, instance, p.Owner(e.MachineID))
					}
					for _, e := range x.Peers {
						peers++
						require.Contains(t, x.ChangeEvent.Peers, e)
					}
					for _, e := range x.Clients {
						require.Positive(t, x.Outage)
						needs := slices.ContainsFunc(slices.Collect(g.From(e.MachineID, DependsOn)), func(r Relationship) bool {
							return r.From == e && r.To.MachineID == x.Target.MachineID && !r.Standby
						})
						if needs {
							clients++
						} else {
							require.True(t, traffic, "%v does not need %v", e, x.Target)
							talking++
						}
					}
				}
			}
		}
	}
	require.Positive(t, peers)
	require.Positive(t, clients)
	require.Positive(t, talking)
}

func TestReachingNeedsAValidEnvironment(t *testing.T) {
	broken := &Environment{Partitions: []*Partition{nil}, ChangeEvents: []*ChangeEvent{{}}}
	_, err := FailuresReaching(broken, "a", nil)
	require.ErrorContains(t, err, "partitions[0]")
	_, err = ChangesReaching(broken, "a")
	require.ErrorContains(t, err, "partitions[0]")
	broken.Partitions, broken.Relationships = nil, []*Relationship{{}}
	_, err = ChangesReaching(broken, "a")
	require.Error(t, err)
}

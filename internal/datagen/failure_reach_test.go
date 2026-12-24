package datagen

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// webAndProgram binds two generators: one for a web server and one for a program
// of the user's own.
func webAndProgram(env *Environment) error {
	bind := func(key string, req HostRequirement, program func(*SystemIdentity) string) {
		if s := env.SystemFor(key, 0, req); s != nil {
			env.Bind(Machine{Identity: s}, GeneratorBinding{Type: key, Program: program(s), ShowsErrors: true})
		}
	}
	bind("nginx", nginxHost, func(*SystemIdentity) string { return AppNginx })
	bind("json", programHost, (*SystemIdentity).Program)
	return nil
}

var (
	nginxHost   = HostRequirement{Roles: []SystemRole{RoleServer}, Applications: []string{AppNginx}}
	programHost = HostRequirement{Roles: []SystemRole{RoleServer}, Apps: true}
)

func described(hosts, count int, changes bool, bind func(*Environment) error) EnvironmentOpts {
	opts := EnvironmentOpts{SystemCount: hosts, RequiredHosts: []HostRequirement{nginxHost, programHost}, Failures: tenMinutes, Bind: bind}
	opts.Failures.Count = count
	if changes {
		opts.Changes = ChangeOpts{Duration: 10 * time.Minute, Period: month}
	}
	return opts
}

// One failure shows in what the generators describe, and nearly always because
// something else failed. The others are those that there are without generators.
func TestOneFailureReachesAGenerator(t *testing.T) {
	t.Parallel()
	runs, inTurn, elsewhere := 0, 0, 0
	for _, tc := range []struct {
		hosts, count int
		changes      bool
		seeds        int64
	}{{5, 4, false, 20}, {20, 4, true, 20}, {200, 4, false, 10}, {200, 4, true, 20}, {200, 1, true, 10}, {1000, 4, true, 3}} {
		for seed := range tc.seeds {
			env := failingEnvironment(t, seed, described(tc.hosts, tc.count, tc.changes, webAndProgram))
			require.NoError(t, ValidateFailures(env))
			checkFailures(t, env, tenMinutes)
			consequences, err := Consequences(env)
			require.NoError(t, err)
			ids := FailuresOnGenerators(env, consequences)
			require.NotEmpty(t, ids, "%d hosts, seed %d", tc.hosts, seed)
			runs++
			if slices.ContainsFunc(consequences, func(c Consequence) bool {
				return !c.Failover && !c.State.Silent() && c.ErrorShare == 1 && onGenerator(env, c.On)
			}) || slices.ContainsFunc(consequences, func(c Consequence) bool { return c.State.Silent() && onGenerator(env, c.On) }) {
				inTurn++
			}

			if seed == 0 {
				again := failingEnvironment(t, seed, described(tc.hosts, tc.count, tc.changes, webAndProgram))
				require.Equal(t, env.Failures, again.Failures)
			}
			plain := failingEnvironment(t, seed, described(tc.hosts, tc.count, tc.changes, nil))
			require.Len(t, env.Failures, len(plain.Failures))
			changed := 0
			for _, f := range env.Failures {
				if !slices.ContainsFunc(plain.Failures, func(p *Failure) bool {
					same := *p
					same.ID = f.ID
					return assert.ObjectsAreEqual(&same, f)
				}) {
					changed++
					if !slices.ContainsFunc(f.Targets, func(e Endpoint) bool { return hasGenerator(env, e.MachineID) }) {
						elsewhere++
					}
				}
			}
			require.LessOrEqual(t, changed, 1, "%d hosts, seed %d", tc.hosts, seed)
		}
	}
	t.Logf("%d of %d in turn", inTurn, runs)
	require.Greater(t, inTurn, runs*9/10)
	require.Positive(t, elsewhere, "the cause can be on another machine")
}

func hasGenerator(env *Environment, id string) bool {
	return slices.ContainsFunc(env.Machines(), func(m Machine) bool { return m.ID == id && len(env.GeneratorsOn(m)) > 0 })
}

func onGenerator(env *Environment, e Endpoint) bool {
	for _, m := range env.Machines() {
		if m.ID == e.MachineID {
			return slices.ContainsFunc(env.GeneratorsOn(m), func(b GeneratorBinding) bool { return e.Software == "" || e.Software == b.Program })
		}
	}
	return false
}

// A network device mostly has to fail itself. When nothing at all may reach what
// is described, such as a switch that nearly every host needs, or a mainframe
// that no kind of failure is about, the plan is the one without generators.
func TestWhatNothingElseCanReach(t *testing.T) {
	t.Parallel()
	direct, out := 0, 0
	for name, machine := range map[string]func(*Environment) any{
		"switch":    func(env *Environment) any { return env.NetworkSystems[0] },
		"mainframe": func(env *Environment) any { return env.Mainframes[0] },
	} {
		for seed := range int64(30) {
			opts := EnvironmentOpts{SystemCount: 10, NetworkSystemCount: 6, MainframeCount: 1, Failures: tenMinutes}
			plain := failingEnvironment(t, seed, opts)
			opts.Bind = func(env *Environment) error {
				env.Bind(Machine{Identity: machine(env)}, GeneratorBinding{Type: "x"})
				return nil
			}
			env := failingEnvironment(t, seed, opts)
			checkFailures(t, env, tenMinutes)
			consequences, err := Consequences(env)
			require.NoError(t, err)
			if len(FailuresOnGenerators(env, consequences)) == 0 {
				require.Equal(t, plain.Failures, env.Failures, "%s, seed %d", name, seed)
				out++
			} else if !slices.ContainsFunc(consequences, func(c Consequence) bool { return onGenerator(env, c.On) }) {
				direct++
			}
		}
	}
	t.Logf("%d direct, %d out of reach", direct, out)
	require.Positive(t, direct)
	require.Positive(t, out)
}

// When there is no room for as many as asked for, one that shows can come on top.
func TestAPlanWithRoomLeft(t *testing.T) {
	env := failingEnvironment(t, 1, described(20, 4, false, webAndProgram))
	p, err := newFailurePlanner(env, changeStart, tenMinutes)
	require.NoError(t, err)
	p.classes = [][]failureCandidate{p.hardware(), p.services(), p.network(), p.power()}
	p.reachGenerators(seededRNG(1, "reach"), 0, bindingsByMachine(env), false)
	require.Len(t, p.planned, 1)
}

// One failure can undo what another does. Then the plan stays as it was.
func TestAPlanKeepsItsGoals(t *testing.T) {
	env := failingEnvironment(t, 1, described(20, 4, false, webAndProgram))
	p, err := newFailurePlanner(env, changeStart, tenMinutes)
	require.NoError(t, err)
	p.draw(seededRNG(1, "drawn"))
	bound := bindingsByMachine(env)
	before := slices.Clone(p.planned)
	direct, inTurn := bound.reachedBy(before, cascade(p.graph, before))
	require.Empty(t, len(direct)+len(inTurn), "the test needs a plan that shows nothing")
	never := goal{met: func([]*Failure, []Consequence) (map[string]bool, map[string]bool) { return map[string]bool{}, nil }}
	p.goals = []goal{never}
	p.reachGenerators(seededRNG(1, "reach"), 0, bound, true)
	require.Equal(t, before, p.planned)
	require.Len(t, p.goals, 1)

	p.goals = nil
	p.reachGenerators(seededRNG(1, "reach"), 0, bound, true)
	require.NotEqual(t, before, p.planned)
	require.Len(t, p.goals, 1)
}

// A failure that does what it has to only when it is alone is no use, also for the first
// goal and without partitions.
func TestAPlanTakesNothingThatDoesNotHelp(t *testing.T) {
	env := failingEnvironment(t, 1, described(20, 4, false, webAndProgram))
	p, err := newFailurePlanner(env, changeStart, tenMinutes)
	require.NoError(t, err)
	p.draw(seededRNG(1, "drawn"))
	before := slices.Clone(p.planned)
	tried := 0
	p.meet(seededRNG(1, "reach"), 0, goal{
		upstream: map[string]bool{env.Machines()[0].ID: true},
		met: func(failures []*Failure, _ []Consequence) (secondBest, best map[string]bool) {
			if len(failures) > 1 {
				return map[string]bool{}, nil
			}
			tried++
			return map[string]bool{}, map[string]bool{failures[0].ID: true}
		},
	})
	require.Positive(t, tried)
	require.Equal(t, before, p.planned)
	require.Empty(t, p.goals)
}

// An object store in several datacenters has no location. No place takes all of it
// down.
func TestAStoreInNoSinglePlace(t *testing.T) {
	env := failingEnvironment(t, 1, EnvironmentOpts{})
	store := env.ObjectStores[0]
	store.Location = nil
	p, err := newFailurePlanner(env, changeStart, tenMinutes)
	require.NoError(t, err)
	place := PhysicalLocation{Site: store.Nodes[0].Location.Site}
	in := p.wholeIn(place)
	require.NotEmpty(t, in)
	require.NotContains(t, in, Endpoint{MachineID: string(KindObjectStore) + "/" + store.Hostname})
}

// What counts is what the records can show.
func TestFailuresOnGenerators(t *testing.T) {
	for name, tc := range map[string]struct {
		on      string
		binding GeneratorBinding
		failure *Failure
		want    []string
	}{
		"in turn":             {"web", GeneratorBinding{Program: AppNginx, ShowsErrors: true}, broken("f1", FailureDown, 10, 60, onApp1, onApp2), []string{"f1"}},
		"shows no errors":     {"web", GeneratorBinding{Program: AppNginx}, broken("f1", FailureDown, 10, 60, onApp1, onApp2), nil},
		"another program":     {"web", GeneratorBinding{Program: "x", ShowsErrors: true}, broken("f1", FailureDown, 10, 60, onApp1, onApp2), nil},
		"only the machine":    {"web", GeneratorBinding{ShowsErrors: true}, broken("f1", FailureDown, 10, 60, onApp1, onApp2), nil},
		"cut off":             {"web", GeneratorBinding{}, broken("f1", FailureDown, 10, 60, device("sw1")), []string{"f1"}},
		"direct":              {"web", GeneratorBinding{Program: AppNginx}, broken("f1", FailureDown, 10, 60, onWeb), []string{"f1"}},
		"only slow":           {"app1", GeneratorBinding{Program: appNodeJS, ShowsErrors: true}, broken("f1", FailureDown, 10, 60, onCache), nil},
		"only a failover":     {"app1", GeneratorBinding{Program: appNodeJS, ShowsErrors: true}, broken("f1", FailureDown, 10, 60, onDB1), nil},
		"fails without share": {"db1", GeneratorBinding{Program: AppPostgreSQL, ShowsErrors: true}, broken("f1", FailureFailing, 10, 60, onDB1), []string{"f1"}},
		"no generator":        {"", GeneratorBinding{}, broken("f1", FailureDown, 10, 60, onWeb), nil},
	} {
		t.Run(name, func(t *testing.T) {
			env := shop()
			for _, s := range env.Systems {
				if s.Hostname == tc.on {
					env.Bind(Machine{Identity: s}, tc.binding)
				}
			}
			require.Equal(t, tc.want, FailuresOnGenerators(env, cascadeOf(t, env, tc.failure)))
		})
	}
}

func TestBindCanFail(t *testing.T) {
	_, err := GenerateEnvironment(sharedSeed(1), &EnvironmentOpts{Bind: func(*Environment) error { return errors.New("no host") }})
	require.EqualError(t, err, "no host")
}

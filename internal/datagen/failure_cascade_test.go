package datagen

import (
	"fmt"
	"math/rand"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/scaletest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shop is a small fleet: a web server on two programs, their database with a
// standby on another array, a cache, and a switch for each side.
//
//	web -> app1, app2 (one is enough) -> db1, standby db2 -> array1, array2
//	app1 -> cache
//	web, app1 behind sw1; app2, db1, db2, cache behind sw2
func shop() *Environment {
	system := func(name string, apps ...string) *SystemIdentity {
		s := &SystemIdentity{Hostname: name, Role: RoleServer}
		for _, a := range apps {
			s.Applications = append(s.Applications, &ApplicationIdentity{Name: a})
		}
		return s
	}
	env := &Environment{
		Systems: []*SystemIdentity{
			system("web", AppNginx), system("app1", AppNodeJS), system("app2", AppNodeJS),
			system("db1", AppPostgreSQL), system("db2", AppPostgreSQL), system("cache", AppRedis),
		},
		StorageSystems: []*StorageSystemIdentity{{Serial: "a1"}, {Serial: "a2"}},
		NetworkSystems: []*NetworkSystemIdentity{{Hostname: "sw1"}, {Hostname: "sw2"}},
	}
	need := func(from, to Endpoint, requirement string, effect FailureEffect, standby bool) {
		env.Relationships = append(env.Relationships, &Relationship{
			Type: DependsOn, From: from, To: to, Requirement: requirement, Needed: 1, Effect: effect, Standby: standby,
		})
	}
	array := func(serial string) Endpoint { return Endpoint{MachineID: "storage_system/" + serial} }
	need(onWeb, onApp1, RequirementBackend, EffectDown, false)
	need(onWeb, onApp2, RequirementBackend, EffectDown, false)
	for _, app := range []Endpoint{onApp1, onApp2} {
		need(app, onDB1, RequirementDatabase, EffectDown, false)
		need(app, onDB2, RequirementDatabase, EffectDown, true)
	}
	need(onApp1, onCache, RequirementCache, EffectDegraded, false)
	need(onDB1, array("a1"), RequirementStorage, EffectDown, false)
	need(onDB2, array("a2"), RequirementStorage, EffectDown, false)
	for _, s := range env.Systems {
		name := "sw2"
		if s.Hostname == "web" || s.Hostname == "app1" {
			name = "sw1"
		}
		need(host(s.Hostname), device(name), RequirementNetwork, EffectDown, false)
	}
	return env
}

func host(name string) Endpoint   { return Endpoint{MachineID: "system/" + name} }
func device(name string) Endpoint { return Endpoint{MachineID: "network_system/" + name} }

var (
	onWeb   = Endpoint{"system/web", AppNginx}
	onApp1  = Endpoint{"system/app1", AppNodeJS}
	onApp2  = Endpoint{"system/app2", AppNodeJS}
	onDB1   = Endpoint{"system/db1", AppPostgreSQL}
	onDB2   = Endpoint{"system/db2", AppPostgreSQL}
	onCache = Endpoint{"system/cache", AppRedis}
)

// second is a time in the scenario.
func second(n int) time.Time { return changeStart.Add(time.Duration(n) * time.Second) }

func broken(id string, state FailureState, from, until int, targets ...Endpoint) *Failure {
	return &Failure{
		ID: id, Time: second(from), Kind: FailureCrash, State: state, Targets: targets,
		Lasts: time.Duration(until-from) * time.Second, Failover: 5 * time.Second,
	}
}

func cascadeOf(t *testing.T, env *Environment, failures ...*Failure) []Consequence {
	t.Helper()
	env.Failures = failures
	require.NoError(t, ValidateFailures(env))
	out, err := Consequences(env)
	require.NoError(t, err)
	return out
}

func TestALostDatabaseFailsOverToItsStandby(t *testing.T) {
	got := cascadeOf(t, shop(), broken("f1", FailureDown, 10, 60, onDB1))
	failover := func(on Endpoint) Consequence {
		return Consequence{
			From: second(10), Until: second(15), On: on, State: FailureFailing, ErrorShare: 1,
			Requirement: RequirementDatabase, Lost: []Endpoint{onDB1}, Failover: true, Causes: []string{"f1"},
		}
	}
	require.Equal(t, []Consequence{failover(onApp1), failover(onApp2)}, got, "errors for a short time, then normal, and nothing upstream")
}

// Another failure in the middle does not end the time that it takes.
func TestAFailoverGoesOnWhenSomethingElseFails(t *testing.T) {
	got := cascadeOf(t, shop(), broken("f1", FailureDown, 10, 60, onDB1), broken("f2", FailureDown, 12, 40, onWeb))
	require.Len(t, got, 2)
	for _, c := range got {
		require.True(t, c.Failover)
		require.Equal(t, second(10), c.From)
		require.Equal(t, second(15), c.Until)
	}
}

func TestAnUnusedStandbyIsNotMissed(t *testing.T) {
	require.Empty(t, cascadeOf(t, shop(), broken("f1", FailureDown, 10, 60, onDB2)))
}

func TestAFailureThatOnlyDegradesDoesNotSpread(t *testing.T) {
	require.Empty(t, cascadeOf(t, shop(), broken("f1", FailureDegraded, 10, 60, onDB1)))
}

// The array takes its database down, and with the standby gone too everything in
// front of it fails. Only then, and only as long as both are gone.
func TestTwoFailuresTogetherBeatTheRedundancy(t *testing.T) {
	env := shop()
	got := cascadeOf(t, env,
		broken("f1", FailureDown, 10, 60, Endpoint{MachineID: "storage_system/a1"}),
		broken("f2", FailureDown, 30, 90, host("db2")),
	)
	find := func(on Endpoint, failover bool) (out []Consequence) {
		for _, c := range got {
			if c.On == on && c.Failover == failover {
				out = append(out, c)
			}
		}
		return out
	}
	require.Equal(t, []Consequence{{
		From: second(10), Until: second(60), On: onDB1, State: FailureDown,
		Requirement: RequirementStorage, Lost: []Endpoint{{MachineID: "storage_system/a1"}}, Causes: []string{"f1"},
	}}, find(onDB1, false), "one stretch, although f2 begins in the middle of it")
	for _, app := range []Endpoint{onApp1, onApp2} {
		require.Equal(t, []Consequence{{
			From: second(30), Until: second(60), On: app, State: FailureFailing, ErrorShare: 1,
			Requirement: RequirementDatabase, Lost: []Endpoint{onDB1, onDB2}, Causes: []string{"f1", "f2"}, Combined: true,
		}}, find(app, false))
		require.Len(t, find(app, true), 1, "it had turned to the standby before")
	}
	require.Equal(t, []Consequence{{
		From: second(30), Until: second(60), On: onWeb, State: FailureFailing, ErrorShare: 1,
		Requirement: RequirementBackend, Lost: []Endpoint{onApp1, onApp2}, Causes: []string{"f1", "f2"}, Combined: true,
	}}, find(onWeb, false))
	require.Empty(t, find(onDB2, false), "its machine is gone")
}

func TestEitherOfTwoCausesIsNotCombined(t *testing.T) {
	got := cascadeOf(t, shop(), broken("f1", FailureDown, 10, 60, onCache), broken("f2", FailureUnreachable, 10, 60, host("cache")))
	require.Equal(t, []Consequence{{
		From: second(10), Until: second(60), On: onApp1, State: FailureDegraded, Latency: 3,
		Requirement: RequirementCache, Lost: []Endpoint{onCache}, Causes: []string{"f1", "f2"},
	}}, got)
}

// Of two backends in use, each has half of the requests, which fail until the web
// server leaves out the one that is gone.
func TestALostBackendCostsItsShareOfTheRequests(t *testing.T) {
	require.Equal(t, []Consequence{{
		From: second(10), Until: second(15), On: onWeb, State: FailureDegraded, ErrorShare: 0.5,
		Requirement: RequirementBackend, Lost: []Endpoint{onApp2}, Failover: true, Causes: []string{"f1"},
	}}, cascadeOf(t, shop(), broken("f1", FailureUnreachable, 10, 60, onApp2)))
}

// A failed switch cuts off its hosts. They run on, each by itself, so the
// programs that need another machine fail until it is back.
func TestASwitchCutsOffItsHosts(t *testing.T) {
	got := cascadeOf(t, shop(), broken("f1", FailureDown, 10, 60, device("sw1")))
	require.Len(t, got, 4)
	for i, on := range []Endpoint{host("web"), host("app1")} {
		require.Equal(t, Consequence{
			From: second(10), Until: second(60), On: on, State: FailureUnreachable,
			Requirement: RequirementNetwork, Lost: []Endpoint{device("sw1")}, Causes: []string{"f1"},
		}, got[i])
	}
	for i, want := range []Consequence{
		{On: onWeb, Requirement: RequirementBackend, Lost: []Endpoint{onApp1, onApp2}},
		{On: onApp1, Requirement: RequirementDatabase, Lost: []Endpoint{onDB1, onDB2}},
	} {
		want.From, want.Until, want.State, want.ErrorShare, want.Rate = second(10), second(60), FailureFailing, 1, 0.1
		want.Causes = []string{"f1"}
		require.Equal(t, want, got[i+2])
	}
}

// Both sides of a partition. Inside are a program, its database and the array:
// they work among themselves, and nobody hears of it. The web server is outside
// and still has the other program, which has lost the database.
func TestBothSidesOfAPartition(t *testing.T) {
	inside := []Endpoint{host("app2"), host("db1"), {MachineID: "storage_system/a1"}}
	got := cascadeOf(t, shop(), broken("f1", FailureUnreachable, 10, 60, inside...))
	on := map[Endpoint]Consequence{}
	for _, c := range got {
		on[c.On] = c
	}
	require.NotContains(t, on, onApp2, "its database is on its side")
	require.NotContains(t, on, onDB1)
	require.True(t, on[onApp1].Failover, "outside, the standby takes over")
	require.True(t, on[onWeb].Failover)
	require.Len(t, got, 2)

	// Without the database on its side, the program inside fails as well.
	got = cascadeOf(t, shop(), broken("f1", FailureUnreachable, 10, 60, host("app2"), host("cache")))
	require.Contains(t, got, Consequence{
		From: second(10), Until: second(60), On: onApp2, State: FailureFailing, ErrorShare: 1, Rate: 0.1,
		Requirement: RequirementDatabase, Lost: []Endpoint{onDB1, onDB2}, Causes: []string{"f1"},
	})
}

// The same machine cut off by two failures suffers once, from both of them while they
// overlap and from each for the rest.
func TestAMachineIsCutOffTwice(t *testing.T) {
	got := cascadeOf(t, shop(), broken("f1", FailureUnreachable, 10, 60, host("app1")), broken("f2", FailureUnreachable, 30, 90, host("app1")))
	inside := func(from, until int, causes ...string) Consequence {
		return Consequence{
			From: second(from), Until: second(until), On: onApp1, State: FailureFailing, ErrorShare: 1, Rate: 0.1,
			Requirement: RequirementDatabase, Lost: []Endpoint{onDB1, onDB2}, Causes: causes,
		}
	}
	require.Equal(t, []Consequence{
		inside(10, 30, "f1"),
		{
			From: second(10), Until: second(15), On: onWeb, State: FailureDegraded, ErrorShare: 0.5,
			Requirement: RequirementBackend, Lost: []Endpoint{onApp1}, Failover: true, Causes: []string{"f1"},
		},
		inside(30, 60, "f1", "f2"), inside(60, 90, "f2"),
	}, got)
}

// Machines that one failure cuts off together do not reach each other while another
// one cuts off only some of them.
func TestAPartitionInsideAPartition(t *testing.T) {
	got := cascadeOf(t, shop(),
		broken("f1", FailureUnreachable, 10, 60, host("app2"), host("db1"), Endpoint{MachineID: "storage_system/a1"}),
		broken("f2", FailureUnreachable, 30, 90, host("db1"), Endpoint{MachineID: "storage_system/a1"}),
	)
	require.Equal(t, []Consequence{{
		From: second(30), Until: second(60), On: onApp2, State: FailureFailing, ErrorShare: 1, Rate: 0.1,
		Requirement: RequirementDatabase, Lost: []Endpoint{onDB1, onDB2}, Causes: []string{"f1", "f2"}, Combined: true,
	}}, slices.DeleteFunc(slices.Clone(got), func(c Consequence) bool { return c.Failover }))
}

// The nodes of a cluster that a switch cuts off miss the others just once, and also
// those that still work out of their reach.
func TestACutOffClusterFailsOnce(t *testing.T) {
	env := shop()
	cluster := func(needed int, from string, to ...string) {
		for _, name := range to {
			env.Relationships = append(env.Relationships, &Relationship{
				Type: DependsOn, From: host(from), To: host(name), Requirement: RequirementCluster, Needed: needed, Effect: EffectDown,
			})
		}
	}
	cluster(2, "web", "app1", "db1")
	cluster(1, "app1", "web")
	got := cascadeOf(t, env, broken("f1", FailureDown, 10, 60, device("sw1")))
	down := func(name string, lost ...Endpoint) Consequence {
		return Consequence{
			From: second(10), Until: second(60), On: host(name), State: FailureDown,
			Requirement: RequirementCluster, Lost: lost, Causes: []string{"f1"},
		}
	}
	require.Equal(t, []Consequence{down("web", host("app1"), host("db1")), down("app1", host("web"))},
		slices.DeleteFunc(got, func(c Consequence) bool { return c.Requirement != RequirementCluster }))
}

// A vSAN cluster that loses more hosts than it can has objects that nobody reaches, but the
// other hosts go on. A Nutanix cluster stops.
func TestWhatAClusterDoesBeyondItsLosses(t *testing.T) {
	for name, tc := range map[string]struct {
		env  *Environment
		want FailureState
	}{
		"vSAN":    {clusterOf(4, "VMware", "vSAN", OSESXi), FailureDegraded},
		"Nutanix": {clusterOf(4, "Nutanix", "AOS", OSESXi), FailureDown},
	} {
		t.Run(name, func(t *testing.T) {
			node := func(i int) Endpoint { return Endpoint{MachineID: fmt.Sprintf("hci_node/node-%d", i)} }
			got := cascadeOf(t, tc.env, broken("f1", FailureDown, 10, 60, node(0)), broken("f2", FailureDown, 30, 60, node(1)))
			require.Len(t, got, 2, "nothing while one node is down")
			for i, c := range got {
				require.Equal(t, second(30), c.From)
				require.Equal(t, node(i+2), c.On)
				require.Equal(t, tc.want, c.State)
				require.Subset(t, c.Lost, []Endpoint{node(0), node(1)})
			}
		})
	}
}

// Whatever fails twice at once, a consequence comes once at a time, and is there just
// when one failure for all that time would cause it.
func TestEachConsequenceComesOnce(t *testing.T) {
	type key struct {
		on          Endpoint
		requirement string
		failover    bool
	}
	keys := func(cs []Consequence, at time.Time) map[key]int {
		out := map[key]int{}
		for _, c := range cs {
			if !at.Before(c.From) && at.Before(c.Until) {
				out[key{c.On, c.Requirement, c.Failover}]++
			}
		}
		return out
	}
	states := []FailureState{FailureDown, FailureUnreachable, FailureFailing, FailureDegraded}
	twice := func(t *testing.T, g *RelationshipGraph, fail func(id string, state FailureState, from, until int) *Failure) (found int) {
		for _, a := range states {
			for _, b := range states {
				got := cascade(g, []*Failure{fail("f1", a, 10, 60), fail("f2", b, 30, 90)})
				for _, at := range []int{20, 45, 75} {
					for k, n := range keys(got, second(at)) {
						found++
						require.Equal(t, 1, n, "%s and %s: %+v at %d", a, b, k, at)
					}
				}
				if a != b {
					continue
				}
				alone := cascade(g, []*Failure{fail("f", a, 10, 90)})
				for _, at := range []int{20, 45, 75} {
					require.Equal(t, keys(alone, second(at)), keys(got, second(at)), "%s at %d", a, at)
				}
			}
		}
		return found
	}
	found := 0
	for seed := range int64(3) {
		env := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{SystemCount: 30, NetworkSystemCount: 6, StorageSystemCount: 3, HCINodeCount: 4, ObjectStoreCount: 1, MainframeCount: 1})
		g, err := NewRelationshipGraph(env)
		require.NoError(t, err)
		for _, m := range env.Machines() {
			found += twice(t, g, func(id string, state FailureState, from, until int) *Failure {
				return broken(id, state, from, until, Endpoint{MachineID: m.ID})
			})
			for _, h := range m.Hardware() {
				for _, c := range h.Components {
					if c.Type != ComponentNetwork && c.Type != ComponentDiskController {
						continue // these can stop a machine by themselves
					}
					found += twice(t, g, func(id string, state FailureState, from, until int) *Failure {
						f := broken(id, state, from, until, Endpoint{MachineID: m.ID})
						f.Component = c.ID
						return f
					})
				}
			}
		}
	}
	require.Greater(t, found, 1000)
}

// What fails inside of a partition by itself is still down there.
func TestAFailureInsideAPartition(t *testing.T) {
	got := cascadeOf(t, shop(),
		broken("f1", FailureUnreachable, 10, 60, host("app2"), host("db1"), Endpoint{MachineID: "storage_system/a1"}),
		broken("f2", FailureDown, 10, 60, onDB1),
	)
	require.Contains(t, got, Consequence{
		From: second(10), Until: second(60), On: onApp2, State: FailureFailing, ErrorShare: 1, Rate: 0.1,
		Requirement: RequirementDatabase, Lost: []Endpoint{onDB1, onDB2}, Causes: []string{"f1", "f2"}, Combined: true,
	})
}

// Every requirement in a generated fleet that a failure leaves unmet is reported,
// and nothing else is.
func TestConsequencesAgreeWithTheGraph(t *testing.T) {
	checked := 0
	for seed := range int64(6) {
		env := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{SystemCount: 40, NetworkSystemCount: 8, StorageSystemCount: 3})
		g, err := NewRelationshipGraph(env)
		require.NoError(t, err)
		for _, m := range env.Machines() {
			f := broken("f", FailureDown, 0, 100, Endpoint{MachineID: m.ID})
			silent := map[string]bool{m.ID: true}
			got := map[[2]string]bool{}
			consequences := cascade(g, []*Failure{f})
			for _, c := range consequences {
				if c.On.Software == "" && c.State.Silent() {
					silent[c.On.MachineID] = true
				}
			}
			for _, c := range consequences {
				if !c.Failover && (c.On.Software == "" && c.State.Silent() || !silent[c.On.MachineID]) {
					got[[2]string{c.On.MachineID + "|" + c.On.Software, c.Requirement}] = true
				}
			}
			want := map[[2]string]bool{}
			for _, i := range g.Affected(Endpoint{MachineID: m.ID}) {
				if !silent[i.On.MachineID] || i.Requirement == RequirementNetwork || i.Requirement == RequirementWAN || i.Requirement == RequirementCluster {
					want[[2]string{i.On.MachineID + "|" + i.On.Software, i.Requirement}] = true
				}
			}
			require.Equal(t, want, got, m.ID)
			checked += len(want)
		}
	}
	assert.Greater(t, checked, 200)
}

func TestTheSymptomOfEachRequirement(t *testing.T) {
	program, machine := Endpoint{"m", "p"}, Endpoint{MachineID: "m"}
	for _, tc := range []struct {
		requirement string
		effect      FailureEffect
		on          Endpoint
		want        symptom
	}{
		{RequirementNetwork, EffectDown, machine, symptom{state: FailureUnreachable}},
		{RequirementWAN, EffectDown, machine, symptom{state: FailureUnreachable}},
		{RequirementCluster, EffectDown, machine, symptom{state: FailureDown}},
		{RequirementCluster, EffectDegraded, machine, symptom{state: FailureDegraded, errorShare: 0.3}},
		{RequirementStorage, EffectDown, program, symptom{state: FailureDown}},
		{RequirementStorage, EffectDown, machine, symptom{state: FailureFailing, errorShare: 1, latency: 8}},
		{RequirementDatabase, EffectDown, program, symptom{state: FailureFailing, errorShare: 1}},
		{RequirementDirectory, EffectDown, program, symptom{state: FailureFailing, errorShare: 1}},
		{RequirementDirectory, EffectDegraded, machine, symptom{state: FailureDegraded, errorShare: 0.1}},
		{RequirementCache, EffectDegraded, program, symptom{state: FailureDegraded, latency: 3}},
		{RequirementObjectStorage, EffectDegraded, program, symptom{state: FailureDegraded, errorShare: 0.3}},
		{"something new", EffectDegraded, program, symptom{state: FailureDegraded, errorShare: 0.3}},
	} {
		require.Equal(t, tc.want, symptomOf(tc.requirement, tc.effect, tc.on), "%s of %v", tc.requirement, tc.on)
	}
}

// A failure can name the service instead of the application.
func TestAFailedServiceIsItsApplication(t *testing.T) {
	env := shop()
	for _, s := range env.Systems {
		if s.Hostname == "db1" {
			s.Services = []*ServiceIdentity{{Name: "postgresql"}}
		}
	}
	service := Endpoint{"system/db1", "postgresql"}
	env.Failures = []*Failure{broken("f1", FailureDown, 10, 60, onDB1)}
	want, err := Consequences(env)
	require.NoError(t, err)
	require.Len(t, want, 2)
	env.Failures = []*Failure{broken("f1", FailureDown, 10, 60, service)}
	got, err := Consequences(env)
	require.NoError(t, err)
	require.Equal(t, want, got)

	// Inside of a partition too.
	env.Failures = []*Failure{broken("f1", FailureUnreachable, 10, 60, host("app2"), host("db1"), Endpoint{MachineID: "storage_system/a1"}), broken("f2", FailureDown, 10, 60, service)}
	got, err = Consequences(env)
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(got, func(c Consequence) bool {
		return c.On == onApp2 && c.Requirement == RequirementDatabase && slices.Contains(c.Causes, "f2")
	}))
}

func TestNoFailuresHaveNoConsequences(t *testing.T) {
	env := &Environment{Relationships: []*Relationship{nil}}
	got, err := Consequences(env)
	require.NoError(t, err)
	require.Empty(t, got)
	require.NoError(t, ValidateFailures(env))
}

func TestTheCascadeGrowsWithTheFleet(t *testing.T) {
	scaletest.RequireLinear(t, 1500, func(machines int) func() {
		env := clockEnvironment(t, sharedSeed(42), EnvironmentOpts{SystemCount: machines})
		g, err := NewRelationshipGraph(env)
		require.NoError(t, err)
		f := &Failure{ID: "failure-1", State: FailureDown, Time: clockNow, Lasts: time.Minute}
		for _, s := range env.Systems {
			f.Targets = append(f.Targets, Endpoint{MachineID: systemID(s.Hostname)})
		}
		return func() { cascade(g, []*Failure{f}) }
	})
}

func TestFailuresInTurnTakeLinearTime(t *testing.T) {
	scaletest.RequireLinear(t, 3000, func(failures int) func() {
		env := &Environment{Systems: []*SystemIdentity{{Hostname: "web"}}}
		for i := range failures {
			env.Failures = append(env.Failures, broken(strconv.Itoa(i), FailureDown, 2*i, 2*i+1, host("web")))
		}
		return func() {
			_, err := Consequences(env)
			require.NoError(t, err)
		}
	})
}

func TestHoldingFailuresAreInTheirOrder(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for range 200 {
		var failures []*Failure
		var bounds []time.Time
		for i := range 12 {
			from := r.Intn(20)
			f := broken(strconv.Itoa(i), FailureDown, from, from+r.Intn(8), host("web"))
			f.Lead = time.Duration(r.Intn(3)) * time.Second
			failures = append(failures, f)
			bounds = append(bounds, f.Begin(), f.End())
		}
		slices.SortFunc(bounds, time.Time.Compare)
		holding := holdingAt(failures)
		for _, at := range bounds {
			var want []*Failure
			for _, f := range failures {
				if !f.Begin().After(at) && f.End().After(at) {
					want = append(want, f)
				}
			}
			require.Equal(t, want, holding(at))
		}
	}
}

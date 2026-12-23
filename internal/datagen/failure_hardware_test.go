package datagen

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// builtShop is shop with hardware in the hosts: two power supplies on two feeds,
// two mirrored disks and two network ports. The cache and app2 have a single
// supply on feed a, and app2 has a single port.
func builtShop() *Environment {
	env := shop()
	for _, s := range env.Systems {
		h := &Hardware{SuppliesNeeded: 1, ManagementController: "iDRAC9"}
		add := func(t ComponentType, feed string, ids ...string) {
			for _, id := range ids {
				h.Components = append(h.Components, Component{ID: id, Type: t, Feed: feed})
			}
		}
		add(ComponentPowerSupply, "a", "psu-1")
		add(ComponentFan, "", "fan-1", "fan-2")
		add(ComponentDiskController, "", "raid-1")
		add(ComponentPhysicalDisk, "", "disk-1", "disk-2")
		add(ComponentMemory, "", "dimm-1", "dimm-2")
		add(ComponentNetwork, "", "eth0")
		if s.Hostname != "app2" {
			add(ComponentNetwork, "", "eth1")
			if s.Hostname != "cache" {
				add(ComponentPowerSupply, "b", "psu-2")
			}
		}
		s.Hardware = h
	}
	return env
}

// part is a component that fails, or a power feed with every host on it.
func part(id string, from, until int, host, component string) *Failure {
	f := broken(id, FailureDegraded, from, until, Endpoint{MachineID: "system/" + host})
	f.Component = component
	return f
}

func feed(id string, from, until int, name string) *Failure {
	f := broken(id, FailureDegraded, from, until)
	f.Feeds = []string{name}
	for _, s := range builtShop().Systems {
		if slices.ContainsFunc(s.Hardware.Components, func(c Component) bool { return c.Feed == name }) {
			f.Targets = append(f.Targets, Endpoint{MachineID: "system/" + s.Hostname})
		}
	}
	return f
}

func TestAMachineStopsForWantOfItsParts(t *testing.T) {
	stopped := func(name, requirement string, powerLost bool, from, until int, parts []string, causes ...string) Consequence {
		return Consequence{
			From: second(from), Until: second(until), On: host(name), State: FailureDown,
			Requirement: requirement, Parts: parts, PowerLost: powerLost, Causes: causes, Combined: len(causes) > 1,
		}
	}
	cutOff := func(from, until int, name string, parts []string, causes ...string) Consequence {
		c := stopped(name, RequirementPort, false, from, until, parts, causes...)
		c.State = FailureUnreachable
		return c
	}
	for name, tc := range map[string]struct {
		failures []*Failure
		want     []Consequence
	}{
		"a feed": {[]*Failure{feed("f1", 10, 60, "a")}, []Consequence{
			stopped("app2", RequirementPower, true, 10, 60, []string{"a"}, "f1"),
			stopped("cache", RequirementPower, true, 10, 60, []string{"a"}, "f1"),
		}},
		"the other feed":            {[]*Failure{feed("f1", 10, 60, "b")}, nil},
		"a redundant supply":        {[]*Failure{part("f1", 10, 60, "db1", "psu-1")}, nil},
		"a single supply":           {[]*Failure{part("f1", 10, 60, "app2", "psu-1")}, []Consequence{stopped("app2", RequirementPower, true, 10, 60, []string{"psu-1"}, "f1")}},
		"a supply and its own feed": {[]*Failure{part("f1", 10, 60, "db1", "psu-2"), feed("f2", 20, 40, "b")}, nil},
		"a supply and the opposite feed": {[]*Failure{part("f1", 10, 40, "web", "psu-1"), feed("f2", 20, 60, "b")}, []Consequence{
			stopped("web", RequirementPower, true, 20, 40, []string{"b", "psu-1"}, "f1", "f2"),
		}},
		"a disk of a mirror": {[]*Failure{part("f1", 10, 60, "web", "disk-1")}, nil},
		"both disks": {[]*Failure{part("f1", 10, 60, "web", "disk-1"), part("f2", 30, 50, "web", "disk-2")}, []Consequence{
			stopped("web", RequirementComponents, false, 30, 50, []string{"disk-1", "disk-2"}, "f1", "f2"),
		}},
		"the controller":  {[]*Failure{part("f1", 10, 60, "web", "raid-1")}, []Consequence{stopped("web", RequirementComponents, false, 10, 60, []string{"raid-1"}, "f1")}},
		"a fan":           {[]*Failure{part("f1", 10, 60, "web", "fan-1")}, nil},
		"the only port":   {[]*Failure{part("f1", 10, 60, "app2", "eth0")}, []Consequence{cutOff(10, 60, "app2", []string{"eth0"}, "f1")}},
		"one port of two": {[]*Failure{part("f1", 10, 60, "web", "eth0")}, nil},
		"both ports": {[]*Failure{part("f1", 10, 60, "web", "eth0"), part("f2", 20, 70, "web", "eth1")}, []Consequence{
			cutOff(20, 60, "web", []string{"eth0", "eth1"}, "f1", "f2"),
		}},
	} {
		t.Run(name, func(t *testing.T) {
			var got []Consequence
			for _, c := range cascadeOf(t, builtShop(), tc.failures...) {
				if c.On.Software == "" {
					got = append(got, c)
				}
			}
			require.Equal(t, tc.want, got)
		})
	}
}

// Every port that is simulated fails. That cuts off only a machine whose data goes
// through those ports.
func TestPortsThatAreNotSimulatedKeepAMachineOnline(t *testing.T) {
	got, want := map[string]bool{}, map[string]bool{
		"system": true, "network_system": true, "backup_appliance": true, "edge_gateway ethernet": true,
		"edge_gateway lte": false, "hci_node": false, "mainframe": false,
	}
	for _, spec := range hpeStorageModels {
		want[spec.model] = spec.model != "Alletra MP X10000"
	}
	for seed := range int64(3) {
		env := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{StorageSystemCount: 60, EdgeGatewayCount: 10})
		for _, m := range env.Machines() {
			name := string(m.Kind)
			switch id := m.Identity.(type) {
			case *StorageSystemIdentity:
				name = id.Model
			case *EdgeGatewayIdentity:
				name += " " + id.Uplink
			}
			ports := map[string]bool{}
			for _, h := range m.Hardware() {
				for _, c := range h.OfType(ComponentNetwork) {
					ports[c.ID] = true
				}
			}
			if len(ports) == 0 {
				continue // a virtual machine or an object store
			}
			s, cut := stopOf(m, func(string) bool { return false }, func(id string) bool { return ports[id] })
			if before, seen := got[name]; seen {
				require.Equal(t, before, cut, m.ID)
			}
			got[name] = cut
			if cut {
				require.Equal(t, RequirementPort, s.requirement, m.ID)
			}
		}
	}
	require.Equal(t, want, got)
}

// Such a machine still stops when it lacks power.
func TestAMachineWithOtherPortsStillNeedsPower(t *testing.T) {
	env := clockEnvironment(t, sharedSeed(1), EnvironmentOpts{})
	m := Machine{}
	for _, m = range env.Machines() {
		if m.Kind == KindMainframe {
			break
		}
	}
	require.Equal(t, KindMainframe, m.Kind)
	s, stops := stopOf(m, func(string) bool { return true }, func(string) bool { return true })
	require.True(t, stops)
	require.Equal(t, RequirementPower, s.requirement)
}

// One that needs none of its supplies can stop first and lose its power later.
func TestAStoppedMachineLosesItsPowerLater(t *testing.T) {
	env := builtShop()
	for _, s := range env.Systems {
		s.Hardware.SuppliesNeeded = 0
	}
	got := cascadeOf(t, env, part("f1", 10, 60, "cache", "raid-1"), feed("f2", 30, 60, "a"))
	stopped := func(from, until int, powerLost bool) Consequence {
		return Consequence{
			From: second(from), Until: second(until), On: host("cache"), State: FailureDown, Requirement: RequirementComponents,
			Parts: []string{"raid-1"}, PowerLost: powerLost, Causes: []string{"f1"},
		}
	}
	require.Equal(t, []Consequence{stopped(10, 30, false), stopped(30, 60, true)},
		slices.DeleteFunc(got, func(c Consequence) bool { return c.On != host("cache") }))
}

// A machine that its hardware stops does to the others what a crash does. Both
// failures of a pair are behind it.
func TestAStoppedMachineTakesOthersWithIt(t *testing.T) {
	without := func(cs []Consequence) []Consequence {
		cs = slices.DeleteFunc(cs, func(c Consequence) bool { return len(c.Parts) > 0 })
		for i := range cs {
			cs[i].Causes, cs[i].Combined = nil, false
		}
		return cs
	}
	crash := broken("f1", FailureDown, 20, 40, host("db1"))
	want := without(cascadeOf(t, builtShop(), crash))
	require.NotEmpty(t, want)
	got := cascadeOf(t, builtShop(), part("f1", 10, 40, "db1", "psu-1"), feed("f2", 20, 60, "b"))
	for _, c := range got {
		require.Equal(t, []string{"f1", "f2"}, c.Causes)
		require.True(t, c.Combined)
	}
	require.Equal(t, want, without(got))

	cut := without(cascadeOf(t, builtShop(), broken("f1", FailureUnreachable, 10, 40, host("app2"))))
	require.Equal(t, cut, without(cascadeOf(t, builtShop(), part("f1", 10, 40, "app2", "eth0"))))
}

// What fails is there, and announces itself when it can.
func TestComponentsFail(t *testing.T) {
	t.Parallel()
	types := map[FailureKind]ComponentType{
		FailureDisk: ComponentPhysicalDisk, FailureMemory: ComponentMemory, FailureProcessor: ComponentCPU,
		FailureDiskController: ComponentDiskController, FailureBattery: ComponentBattery, FailurePowerSupply: ComponentPowerSupply,
		FailureFan: ComponentFan, FailurePort: ComponentNetwork,
	}
	announces := []FailureKind{FailureDisk, FailureMemory, FailurePort}
	kinds, machines := map[FailureKind]int{}, map[MachineKind]int{}
	for seed := range int64(150) {
		env := failingEnvironment(t, seed, EnvironmentOpts{Failures: FailureOpts{Count: 8, Duration: time.Hour, Period: month}})
		byID := machinesByID(env)
		for _, f := range env.Failures {
			want, ok := types[f.Kind]
			require.Equal(t, ok, f.Component != "", "%s", f.Kind)
			if !ok {
				continue
			}
			kinds[f.Kind]++
			require.Len(t, f.Targets, 1)
			m := byID[f.Targets[0].MachineID]
			machines[m.Kind]++
			var c *Component
			for _, h := range m.Hardware() {
				if found := h.Component(f.Component); found != nil {
					c = found
				}
			}
			require.NotNil(t, c, "%s has no %s", m.ID, f.Component)
			require.Equal(t, want, c.Type)
			require.Equal(t, slices.Contains(announces, f.Kind), f.Lead > 0, "%s", f.Kind)
			require.Equal(t, f.Kind == FailureMemory || f.Kind == FailureProcessor, f.State == FailureDown, "%s", f.Kind)
			s, isHost := m.Identity.(*SystemIdentity)
			require.False(t, isHost && s.Role == RoleWorkstation && f.Kind != FailurePort)
			require.Equal(t, isHost && f.Kind == FailureDisk, f.Latency > 0, "only a host answers slowly")
		}
	}
	t.Log(kinds, machines)
	for kind := range types {
		assert.Positive(t, kinds[kind], kind)
	}
	for _, kind := range []MachineKind{KindSystem, KindStorageSystem, KindNetworkSystem, KindObjectStore} {
		assert.Positive(t, machines[kind], kind)
	}
}

// A machine with more parts of a type does not lose one more often, apart from
// disks. A fan in a power supply is one of its fans.
func TestRatesOfComponents(t *testing.T) {
	env := failingEnvironment(t, 1, EnvironmentOpts{NetworkSystemCount: 20})
	p, err := newFailurePlanner(env, changeStart, tenMinutes)
	require.NoError(t, err)
	sums, disks, supplyFans := map[string]map[FailureKind]float64{}, map[string]int{}, 0
	for _, c := range append(p.hardware(), p.network()...) {
		if c.Component == "" {
			continue
		}
		id := c.Targets[0].MachineID
		if sums[id] == nil {
			sums[id] = map[FailureKind]float64{}
		}
		sums[id][c.Kind] += c.rate
		if c.Kind == FailureDisk {
			disks[id]++
		}
		for _, h := range machinesByID(env)[id].Hardware() {
			if part := h.Component(c.Component); c.Kind == FailureFan && part != nil && part.Parent != "" {
				supplyFans++
			}
		}
	}
	require.Positive(t, supplyFans)
	require.NotEmpty(t, disks)
	for id, kinds := range sums {
		for kind, sum := range kinds {
			want := map[FailureKind]float64{
				FailureDisk: float64(disks[id]) * 0.0136, FailureMemory: 0.013, FailureProcessor: 0.00258, FailureDiskController: 0.0048,
				FailureBattery: 0.0048, FailurePowerSupply: 0.01183, FailureFan: 0.00258, FailurePort: 0.054,
			}[kind]
			require.InEpsilon(t, want, sum, 0.01, "%s of %s", kind, id)
		}
	}
}

// Now and then a second failure hits while redundancy is gone, and takes a
// machine down that would survive either.
func TestPairsTakeMachinesDown(t *testing.T) {
	t.Parallel()
	requirements, runs, seed := map[string]int{}, 0, int64(0)
	// Few of all disks are in a server, where the other one of a mirror can follow.
	for ; seed < 200 || requirements[RequirementComponents] == 0; seed++ {
		require.Less(t, seed, int64(2000))
		opts := EnvironmentOpts{Failures: tenMinutes}
		if seed%2 == 1 {
			opts.Changes = ChangeOpts{Duration: 10 * time.Minute, Period: month}
		}
		env := failingEnvironment(t, seed, opts)
		checkFailures(t, env, tenMinutes)
		consequences, err := Consequences(env)
		require.NoError(t, err)
		found := false
		for _, c := range consequences {
			if c.Combined && len(c.Parts) > 0 {
				require.Len(t, c.Causes, 2)
				requirements[c.Requirement]++
				found = true
			}
		}
		if found {
			runs++
		}
	}
	t.Log(seed, runs, requirements)
	require.Greater(t, runs, 4)
	require.Less(t, int64(runs), seed/2, "it stays an exception")
	require.Positive(t, requirements[RequirementPower])
}

// A hardware generator shows components, and goes on without the operating system.
func TestFailuresOnAHardwareGenerator(t *testing.T) {
	down := broken("f1", FailureDown, 10, 60, host("web"))
	dark := broken("f1", FailureDown, 10, 60, host("web"))
	dark.Feeds = []string{"a", "b"}
	for name, tc := range map[string]struct {
		failure    *Failure
		controller bool
		want       []string
	}{
		"a fan":                  {part("f1", 10, 60, "web", "fan-1"), true, []string{"f1"}},
		"a fan of another":       {part("f1", 10, 60, "db1", "fan-1"), true, nil},
		"a feed":                 {feed("f1", 10, 60, "b"), true, []string{"f1"}},
		"a crash":                {down, true, nil},
		"a crash, no controller": {down, false, []string{"f1"}},
		"no power":               {dark, true, []string{"f1"}},
		"cut off":                {broken("f1", FailureDown, 10, 60, device("sw1")), true, []string{"f1"}},
		"a program on it":        {broken("f1", FailureDown, 10, 60, onWeb), false, nil},
		"what its program needs": {broken("f1", FailureDown, 10, 60, onApp1, onApp2), true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			env := builtShop()
			if !tc.controller {
				env.Systems[0].Hardware.ManagementController = ""
			}
			env.Bind(Machine{Identity: env.Systems[0]}, GeneratorBinding{Type: "hardware", ShowsComponents: true})
			require.Equal(t, tc.want, FailuresOnGenerators(env, cascadeOf(t, env, tc.failure)))
		})
	}
}

// The guarantee holds for a hardware generator alone, on any kind of machine.
func TestAFailureReachesAHardwareGenerator(t *testing.T) {
	t.Parallel()
	for _, kind := range MachineKinds() {
		for seed := range int64(6) {
			opts := EnvironmentOpts{SystemCount: 30, Failures: tenMinutes}
			opts.Bind = func(env *Environment) error {
				m, ok := env.MachineFor("hardware", 0, kind)
				require.True(t, ok)
				env.Bind(m, GeneratorBinding{Type: "hardware", ShowsComponents: true})
				return nil
			}
			env := failingEnvironment(t, seed, opts)
			checkFailures(t, env, tenMinutes)
			consequences, err := Consequences(env)
			require.NoError(t, err)
			require.NotEmpty(t, FailuresOnGenerators(env, consequences), "%s, seed %d", kind, seed)
		}
	}
}

// One that shows components does not only see power feeds fail.
func TestAHardwareGeneratorSeesComponentsFail(t *testing.T) {
	t.Parallel()
	kinds := map[FailureKind]int{}
	for seed := range int64(60) {
		opts := EnvironmentOpts{Failures: tenMinutes}
		opts.Bind = func(env *Environment) error {
			m, _ := env.MachineFor("hardware", 0, KindStorageSystem)
			env.Bind(m, GeneratorBinding{Type: "hardware", ShowsComponents: true})
			return nil
		}
		env := failingEnvironment(t, seed, opts)
		for _, f := range env.Failures {
			if slices.ContainsFunc(f.Targets, func(e Endpoint) bool { return hasGenerator(env, e.MachineID) }) {
				kinds[f.Kind]++
			}
		}
	}
	t.Log(kinds)
	require.Greater(t, kinds[FailureDisk], 5)
	require.Greater(t, kinds[FailurePowerFeed], 5)
	require.Greater(t, len(kinds), 4)
}

// An object store goes on while one of its nodes does.
func TestAnObjectStoreOutlivesANode(t *testing.T) {
	node := func(name string) ObjectStoreNode {
		return ObjectStoreNode{Name: name, Hardware: &Hardware{SuppliesNeeded: 1, Components: []Component{{ID: name + "/psu-1", Type: ComponentPowerSupply}}}}
	}
	m := Machine{ID: "object_store/s", Kind: KindObjectStore, Identity: &ObjectStoreIdentity{Hostname: "s", Nodes: []ObjectStoreNode{node("n1"), node("n2")}}}
	stops := func(failed ...string) bool {
		_, ok := stopOf(m, func(string) bool { return false }, func(id string) bool { return slices.Contains(failed, id) })
		return ok
	}
	require.False(t, stops("n1/psu-1"))
	require.False(t, stops("n2/psu-1"))
	require.True(t, stops("n1/psu-1", "n2/psu-1"))
}

// The nodes can be in several racks. Then it is a target of no failure of a whole rack,
// but two of them take the power from all of it.
func TestAnObjectStoreWithoutPowerInAnyRack(t *testing.T) {
	env := builtShop()
	node := func(name string) ObjectStoreNode {
		return ObjectStoreNode{Name: name, Hardware: &Hardware{SuppliesNeeded: 1, Components: []Component{{ID: name + "/psu-1", Type: ComponentPowerSupply, Feed: name + "-feed"}}}}
	}
	env.ObjectStores = append(env.ObjectStores, &ObjectStoreIdentity{Hostname: "s", Nodes: []ObjectStoreNode{node("n1"), node("n2")}})
	dark := func(id, rack string) *Failure {
		return &Failure{ID: id, Kind: FailureRackPower, State: FailureDown, Feeds: []string{rack + "-feed"}, Targets: []Endpoint{{MachineID: "system/app2"}}, Time: changeStart, Lasts: time.Minute}
	}
	store := Endpoint{MachineID: "object_store/s"}
	down := func(failures ...*Failure) bool {
		return slices.ContainsFunc(cascadeOf(t, env, failures...), func(c Consequence) bool { return c.On == store && c.State == FailureDown && c.PowerLost })
	}
	require.False(t, down(dark("f1", "n1")))
	require.True(t, down(dark("f1", "n1"), dark("f2", "n2")))
}

// Each node counts for itself, so parts has what stops or cuts off each of them, and
// nothing that a node can do without.
func TestWhatStopsTheNodesOfAnObjectStore(t *testing.T) {
	store := func(names ...string) Machine {
		id := &ObjectStoreIdentity{Hostname: "s"}
		for _, n := range names {
			h := &Hardware{SuppliesNeeded: 1}
			for _, c := range []Component{
				{ID: "psu-1", Type: ComponentPowerSupply, Feed: n + "-left"}, {ID: "psu-2", Type: ComponentPowerSupply, Feed: n + "-right"},
				{ID: "raid", Type: ComponentDiskController}, {ID: "disk-1", Type: ComponentPhysicalDisk}, {ID: "disk-2", Type: ComponentPhysicalDisk},
				{ID: "cpu", Type: ComponentCPU}, {ID: "eth0", Type: ComponentNetwork}, {ID: "eth1", Type: ComponentNetwork},
			} {
				c.ID = n + "/" + c.ID
				h.Components = append(h.Components, c)
			}
			id.Nodes = append(id.Nodes, ObjectStoreNode{Name: n, Hardware: h})
		}
		return Machine{ID: "object_store/s", Kind: KindObjectStore, Identity: id}
	}
	for name, tc := range map[string]struct {
		nodes, failed []string
		want          stoppedMachine // without parts when it goes on
	}{
		"power and a processor": {
			[]string{"a", "b"}, []string{"a-left", "a-right", "b/cpu"},
			stoppedMachine{need: need{requirement: RequirementPower}, state: FailureDown, parts: []string{"a-left", "a-right", "b/cpu"}},
		},
		"a supply that is not missed": {
			[]string{"a", "b"}, []string{"a-left", "a/psu-2", "b/cpu", "b/psu-1", "b-right"},
			stoppedMachine{need: need{requirement: RequirementPower}, state: FailureDown, parts: []string{"a-left", "a/psu-2", "b-right", "b/psu-1"}, powerLost: true},
		},
		"one supply left": {
			[]string{"a", "b"}, []string{"a-left", "a-right", "b/cpu", "b/psu-1"},
			stoppedMachine{need: need{requirement: RequirementPower}, state: FailureDown, parts: []string{"a-left", "a-right", "b/cpu"}},
		},
		"other components": {
			[]string{"a", "b"}, []string{"a/raid", "a/disk-1", "b/disk-1", "b/disk-2"},
			stoppedMachine{need: need{requirement: RequirementComponents}, state: FailureDown, parts: []string{"a/raid", "b/disk-1", "b/disk-2"}},
		},
		"one node, a disk that is not missed": {
			[]string{"a"}, []string{"a/raid", "a/disk-1"},
			stoppedMachine{need: need{requirement: RequirementComponents}, state: FailureDown, parts: []string{"a/raid"}},
		},
		"all ports": {
			[]string{"a", "b"}, []string{"a/eth0", "a/eth1", "b/eth0", "b/eth1"},
			stoppedMachine{need: need{requirement: RequirementPort}, state: FailureUnreachable, parts: []string{"a/eth0", "a/eth1", "b/eth0", "b/eth1"}},
		},
		"off, and cut off": {
			[]string{"a", "b"}, []string{"a-left", "a-right", "a/eth0", "b/eth0", "b/eth1", "b/disk-1"},
			stoppedMachine{need: need{requirement: RequirementPort}, state: FailureUnreachable, parts: []string{"a-left", "a-right", "b/eth0", "b/eth1"}},
		},
		"a third node":   {[]string{"a", "b", "c"}, []string{"a-left", "a-right", "b/cpu", "c/disk-1"}, stoppedMachine{}},
		"a port is left": {[]string{"a", "b"}, []string{"a-left", "a-right", "b/eth0"}, stoppedMachine{}},
	} {
		t.Run(name, func(t *testing.T) {
			failed := func(id string) bool { return slices.Contains(tc.failed, id) }
			got, ok := stopOf(store(tc.nodes...), failed, failed)
			require.Equal(t, tc.want.parts != nil, ok)
			if ok {
				tc.want.on = Endpoint{MachineID: "object_store/s"}
				require.Equal(t, tc.want, got)
			}
		})
	}
}

// A machine that its own part stops did not fail because of something else.
func TestAMachineIsHitByItsOwnPart(t *testing.T) {
	for host, own := range map[string]bool{"db1": true, "app2": false} {
		env := builtShop()
		for _, s := range env.Systems {
			if s.Hostname == host {
				env.Bind(Machine{Identity: s}, GeneratorBinding{Type: "json"})
			}
		}
		failure := part("f1", 10, 60, "db1", "raid-1")
		if !own {
			failure = feed("f1", 10, 60, "a")
		}
		direct, inTurn := bindingsByMachine(env).reachedBy([]*Failure{failure}, cascadeOf(t, env, failure))
		require.Equal(t, own, direct["f1"], host)
		require.Equal(t, !own, inTurn["f1"], host)
	}
}

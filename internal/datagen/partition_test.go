package datagen

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// partitionNeeds is what each instance needs in the tests: some machines that
// every fleet has, and some that are always added.
func partitionNeeds(opts EnvironmentOpts, instances int) EnvironmentOpts {
	opts.RequiredHosts = []HostRequirement{
		{OS: OSWindows, Roles: []SystemRole{RoleDC}}, {OS: OSWindows, Roles: []SystemRole{RoleWorkstation}}, {OS: OSMacOS}, {OS: OSAIX},
		{OS: OSLinux, Roles: []SystemRole{RoleServer}}, appServer(AppNginx), appServer(AppPostgreSQL), appServer(AppPostgreSQL),
	}
	opts.RequiredVendors = []ApplianceVendor{VendorPaloAlto, VendorCisco, VendorArista, VendorCisco}
	opts.RequiredRouters = 6
	opts.Partitions = instanceNames(instances)
	return opts
}

func instanceNames(n int) []string {
	var names []string
	for i := range n {
		names = append(names, fmt.Sprintf("blitz-%d", i))
	}
	return names
}

// threeDatacenters is a fleet that fills one room each of a second and a third
// datacenter with mainframes.
var threeDatacenters = EnvironmentOpts{SystemCount: 60, MainframeCount: 13, NetworkSystemCount: 12, EdgeGatewayCount: 6}

var partitionFleets = map[string]EnvironmentOpts{
	"smallest":          {SystemCount: 1, NetworkSystemCount: 1, StorageSystemCount: 1, HCINodeCount: 1},
	"default":           {},
	"three datacenters": threeDatacenters,
}

func partitionsOf(t testing.TB, env *Environment) *PartitionMap {
	t.Helper()
	p, err := NewPartitionMap(env)
	require.NoError(t, err)
	return p
}

// datacentersOf lists the datacenters that machines are in, sorted.
func datacentersOf(machines []Machine) []string {
	var out []string
	for _, m := range machines {
		if dc := m.Location().Datacenter; dc != "" && !slices.Contains(out, dc) {
			out = append(out, dc)
		}
	}
	slices.Sort(out)
	return out
}

func TestPartitionsHaveNoGapsAndNoOverlaps(t *testing.T) {
	t.Parallel()
	kinds := map[MachineKind]bool{}
	for name, opts := range partitionFleets {
		for seed := range int64(8) {
			for n := 1; n <= 7; n++ {
				env := clockEnvironment(t, sharedSeed(seed), partitionNeeds(opts, n))
				_, err := NewPhysicalLayout(env)
				require.NoError(t, err)
				_, err = NewTimeCoordinator(env)
				require.NoError(t, err)
				require.NoError(t, ValidateSecurity(env))
				requireOwnPorts(t, env)
				p := partitionsOf(t, env)
				require.Len(t, env.Partitions, n)
				seen := map[string]string{}
				for i, part := range env.Partitions {
					require.Equal(t, instanceNames(n)[i], part.Instance)
					require.NotEmpty(t, part.MachineIDs, "%s, seed %d: %s of %d", name, seed, part.Instance, n)
					for _, id := range part.MachineIDs {
						require.Empty(t, seen[id], id)
						seen[id] = part.Instance
					}
					require.Len(t, p.Machines(part.Instance), len(part.MachineIDs))
				}
				for _, m := range env.Machines() {
					kinds[m.Kind] = true
					require.NotEmpty(t, seen[m.ID], m.ID)
					require.Equal(t, seen[m.ID], p.Owner(m.ID))
				}
				require.Len(t, seen, len(env.Machines()))
			}
		}
	}
	require.Len(t, kinds, 8)
}

func TestPartitionsFollowDatacenters(t *testing.T) {
	t.Parallel()
	for seed := range int64(5) {
		for n := 1; n <= 8; n++ {
			env := clockEnvironment(t, sharedSeed(seed), partitionNeeds(threeDatacenters, n))
			p := partitionsOf(t, env)
			perDatacenter := map[string]int{}
			for _, instance := range env.Partitions {
				in := datacentersOf(p.Machines(instance.Instance))
				require.NotEmpty(t, in)
				if n >= 3 {
					require.Len(t, in, 1, "%d instances: %s", n, instance.Instance)
				}
				for _, dc := range in {
					perDatacenter[dc]++
				}
			}
			require.Len(t, perDatacenter, 3)
			for dc, instances := range perDatacenter {
				if n <= 3 {
					require.Equal(t, 1, instances, "%d instances: %s is not shared", n, dc)
				}
			}
			if n > 3 {
				require.Equal(t, n-2, perDatacenter["datacenter-01"], "nearly all machines are there, so more instances go there")
			}
			// What is at a site but in no datacenter goes with the site's.
			at := map[string][]string{}
			for _, m := range env.Machines() {
				if dc := m.Location().Datacenter; dc != "" && !slices.Contains(at[m.Location().Site], p.Owner(m.ID)) {
					at[m.Location().Site] = append(at[m.Location().Site], p.Owner(m.ID))
				}
			}
			for _, m := range env.Machines() {
				if l := m.Location(); l.Datacenter == "" && !strings.HasPrefix(l.Site, "field") {
					require.Contains(t, at[l.Site], p.Owner(m.ID), "%s at %s", m.ID, l)
				}
			}
		}
	}
}

// TestEveryPartitionHasWhatItsInstanceNeeds pins that no instance depends on
// luck for the machines its generators describe, wherever it is.
func TestEveryPartitionHasWhatItsInstanceNeeds(t *testing.T) {
	t.Parallel()
	for name, fleet := range partitionFleets {
		for seed := range int64(8) {
			for _, n := range []int{1, 2, 3, 6} {
				opts := partitionNeeds(fleet, n)
				env := clockEnvironment(t, sharedSeed(seed), opts)
				p := partitionsOf(t, env)
				for _, part := range env.Partitions {
					own := clockEnvironment(t, sharedSeed(seed), opts)
					require.NoError(t, own.SpeakFor(part.Instance))
					for _, kind := range MachineKinds() {
						m, ok := own.MachineFor("hardware", 0, kind)
						require.True(t, ok, "%s, seed %d: no %s for %s of %d", name, seed, kind, part.Instance, n)
						require.Equal(t, part.Instance, p.Owner(m.ID))
					}
					mine := &Environment{}
					for _, m := range p.Machines(part.Instance) {
						switch id := m.Identity.(type) {
						case *SystemIdentity:
							mine.Systems = append(mine.Systems, id)
						case *NetworkSystemIdentity:
							mine.NetworkSystems = append(mine.NetworkSystems, id)
						}
					}
					var placements []Placement
					for _, r := range opts.RequiredHosts {
						placements = append(placements, Placement{Requirement: r})
					}
					unplaced := mine.Place(placements)
					require.Equal(t, -1, unplaced, "%s, seed %d: %s of %d", name, seed, part.Instance, n)
					for _, v := range opts.RequiredVendors {
						require.GreaterOrEqual(t, vendorCount(mine.NetworkSystems, v), vendorCount([]*NetworkSystemIdentity{{Vendor: v}}, v))
					}
					require.GreaterOrEqual(t, vendorCount(mine.NetworkSystems, VendorCisco), 2)
					require.GreaterOrEqual(t, routerCount(mine.NetworkSystems), opts.RequiredRouters)
				}
			}
		}
	}
}

// TestOneMoreInstance pins what appending an instance does to a fleet: every
// machine stays what and where it was, and only the new instance takes over
// machines, except for the few that are set aside for an instance's needs.
func TestOneMoreInstance(t *testing.T) {
	t.Parallel()
	moves, movedElsewhere, total, kept, related := 0, 0, 0, 0, 0
	for name, fleet := range partitionFleets {
		for seed := range int64(8) {
			env := clockEnvironment(t, sharedSeed(seed), partitionNeeds(fleet, 1))
			for n := 2; n <= 6; n++ {
				opts := partitionNeeds(fleet, n)
				more := clockEnvironment(t, sharedSeed(seed), opts)
				at := fmt.Sprintf("%s, seed %d, %d instances", name, seed, n)
				now := machinesByID(more)
				owner, before := partitionsOf(t, more), partitionsOf(t, env)
				added := opts.Partitions[n-1]
				elsewhere := 0
				for _, m := range env.Machines() {
					total++
					want, err := json.Marshal(m.Identity) // with its clock and location
					require.NoError(t, err)
					got, err := json.Marshal(now[m.ID].Identity)
					require.NoError(t, err)
					require.JSONEq(t, string(want), string(got), "%s: %s", at, m.ID)
					switch owner.Owner(m.ID) {
					case before.Owner(m.ID):
					case added:
						moves++
					default:
						elsewhere++
					}
				}
				require.LessOrEqual(t, elsewhere, (n-1)*(len(opts.RequiredHosts)+opts.RequiredRouters), at)
				movedElsewhere += elsewhere
				kept += requireRelationshipsKept(t, env, more, at)
				related += len(env.Relationships)
				env = more
			}
		}
	}
	require.NotZero(t, moves)
	require.Greater(t, kept, related/2)
	require.Less(t, movedElsewhere*50, total, "%d of %d", movedElsewhere, total)
}

// TestLargeFleetIsSharedEvenly leaves out the requirements, so the hash decides
// about all but the one machine of each kind that every instance has.
func TestLargeFleetIsSharedEvenly(t *testing.T) {
	env := clockEnvironment(t, sharedSeed(3), EnvironmentOpts{SystemCount: 400, Partitions: instanceNames(4)})
	more := clockEnvironment(t, sharedSeed(3), EnvironmentOpts{SystemCount: 400, Partitions: instanceNames(5)})
	p, q := partitionsOf(t, env), partitionsOf(t, more)
	machines := env.Machines()
	for _, part := range env.Partitions {
		require.InDelta(t, len(machines)/4, len(part.MachineIDs), float64(len(machines))/12, part.Instance)
	}
	moved, elsewhere := 0, 0
	for _, m := range machines {
		switch q.Owner(m.ID) {
		case p.Owner(m.ID):
		case "blitz-4":
			moved++
		default:
			require.NotContains(t, []MachineKind{KindSystem, KindNetworkSystem}, m.Kind)
			elsewhere++
		}
	}
	require.LessOrEqual(t, elsewhere, 4)
	require.InDelta(t, len(machines)/5, moved, float64(len(machines))/15)
}

// TestPartitionsOnlyAddMachines pins that dividing a fleet changes none of the
// machines it has without partitions.
func TestPartitionsOnlyAddMachines(t *testing.T) {
	t.Parallel()
	for seed := range int64(10) {
		for name, fleet := range partitionFleets {
			plain, divided := clockEnvironment(t, sharedSeed(seed), fleet), clockEnvironment(t, sharedSeed(seed), partitionNeeds(fleet, 3))
			require.Empty(t, plain.Partitions)
			now := machinesByID(divided)
			for _, m := range plain.Machines() {
				want, err := json.Marshal(m.Identity)
				require.NoError(t, err)
				got, err := json.Marshal(now[m.ID].Identity)
				require.NoError(t, err)
				require.JSONEq(t, string(want), string(got), "%s, seed %d: %s", name, seed, m.ID)
			}
			requireRelationshipsKept(t, plain, divided, name)
		}
	}
}

func TestPartitionsAreReproducible(t *testing.T) {
	opts := partitionNeeds(threeDatacenters, 4)
	first := clockEnvironment(t, sharedSeed(9), opts)
	require.Equal(t, first, clockEnvironment(t, sharedSeed(9), opts))
	require.NotEqual(t, first.Partitions, clockEnvironment(t, sharedSeed(10), opts).Partitions)
}

// TestTheTimelineCoversEveryPartition pins that the change events are planned
// once the machines of every partition are there.
func TestTheTimelineCoversEveryPartition(t *testing.T) {
	t.Parallel()
	changed := map[string]int{} // events by the instance that shows them
	added := 0
	for seed := range int64(6) {
		plain := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{})
		had := machinesByID(plain)
		opts := partitionNeeds(EnvironmentOpts{}, 3)
		quiet := clockEnvironment(t, sharedSeed(seed), opts)
		opts.Changes = ChangeOpts{Duration: time.Hour, Period: month}
		env := clockEnvironment(t, sharedSeed(seed), opts)
		require.NoError(t, ValidateChangeEvents(env))
		require.Equal(t, env.ChangeEvents, clockEnvironment(t, sharedSeed(seed), opts).ChangeEvents)
		checkAlternativesStayUp(t, env)
		checkTiersInOrder(t, env)
		p := partitionsOf(t, env)
		for _, c := range env.ChangeEvents {
			changed[p.Owner(c.Target.MachineID)]++
			if _, ok := had[c.Target.MachineID]; !ok {
				added++
			}
		}
		// One more instance plans the timeline anew, and it is as sound.
		opts.Partitions = instanceNames(4)
		more := clockEnvironment(t, sharedSeed(seed), opts)
		checkAlternativesStayUp(t, more)
		checkTiersInOrder(t, more)
		require.NotEqual(t, env.ChangeEvents, more.ChangeEvents)

		env.ChangeEvents, env.UserPrograms = nil, nil
		require.Equal(t, quiet, env, "the events change neither machines nor partitions")
	}
	require.Len(t, changed, 3)
	require.NotContains(t, changed, "")
	require.NotZero(t, added, "machines that partitions add change as well")
}

// TestFailuresCoverEveryPartition pins the same for the failures, those of
// components and power included, and that machines added for an instance are built
// like all others.
func TestFailuresCoverEveryPartition(t *testing.T) {
	t.Parallel()
	failed := map[string]int{} // targets by the instance that shows them
	added, components, dark := 0, 0, 0
	for seed := range int64(6) {
		had := machinesByID(clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{}))
		opts := partitionNeeds(EnvironmentOpts{}, 3)
		opts.Changes = ChangeOpts{Duration: time.Hour, Period: month}
		quiet := clockEnvironment(t, sharedSeed(seed), opts)
		opts.Failures = FailureOpts{Duration: time.Hour, Count: 12}
		env := clockEnvironment(t, sharedSeed(seed), opts)
		require.NoError(t, ValidateFailures(env))
		require.NoError(t, ValidateHardware(env))
		layout, err := NewPhysicalLayout(env)
		require.NoError(t, err)
		for _, m := range env.Machines() {
			require.NotEmpty(t, m.Hardware(), m.ID)
			if _, ok := had[m.ID]; ok || m.Location().Rack == "" {
				continue
			}
			feeds := layout.PowerFeeds(*m.Location())
			require.NotEmpty(t, feeds, m.ID)
			for _, s := range m.Hardware()[0].OfType(ComponentPowerSupply) {
				require.Contains(t, feeds, s.Feed, m.ID)
			}
		}
		p := partitionsOf(t, env)
		for _, f := range env.Failures {
			for _, e := range f.Targets {
				failed[p.Owner(e.MachineID)]++
				if _, ok := had[e.MachineID]; !ok {
					added++
					if f.Component != "" {
						components++
					}
					if len(f.Feeds) > 0 {
						dark++
					}
				}
			}
		}
		require.Equal(t, env.Failures, clockEnvironment(t, sharedSeed(seed), opts).Failures)
		env.Failures = nil
		require.Equal(t, quiet, env, "the failures change neither machines, partitions nor change events")
	}
	require.Len(t, failed, 3)
	require.NotContains(t, failed, "")
	require.NotZero(t, added, "machines that partitions add fail as well")
	require.NotZero(t, components, "and so do their components")
	require.NotZero(t, dark, "and they lose their power")
}

func TestInstanceDescribesOnlyItsMachines(t *testing.T) {
	opts := partitionNeeds(EnvironmentOpts{}, 3)
	whole := clockEnvironment(t, sharedSeed(4), opts)
	p := partitionsOf(t, whole)
	hosts, devices := map[string]string{}, map[string]string{}
	for _, instance := range opts.Partitions {
		env := clockEnvironment(t, sharedSeed(4), opts)
		require.NoError(t, env.SpeakFor(instance))
		require.Equal(t, instance, env.Instance())
		mine := func(kind MachineKind, name string) {
			t.Helper()
			require.Equal(t, instance, p.Owner(string(kind)+"/"+name), name)
		}
		// More entries than machines: they share some, but never leave.
		for i := range 60 {
			host := env.SystemFor("json", i, HostRequirement{}).Hostname
			mine(KindSystem, host)
			require.Contains(t, []string{"", instance}, hosts[host])
			hosts[host] = instance
			mine(KindSystem, env.SystemFor("postgres", i, appServer(AppPostgreSQL)).Hostname)
			device := env.FlowExporterFor("flow", i, "").Hostname
			mine(KindNetworkSystem, device)
			require.Contains(t, []string{"", instance}, devices[device])
			devices[device] = instance
			mine(KindNetworkSystem, env.ApplianceFor("palo-alto", i, VendorPaloAlto).Hostname)
		}
		require.Equal(t, -1, env.Place([]Placement{{Requirement: HostRequirement{OS: OSAIX}, Members: []GeneratorRef{{Key: "x"}}}}))
		mine(KindSystem, env.SystemFor("x", 0, HostRequirement{}).Hostname)
	}
	require.Len(t, devices, len(whole.NetworkSystems), "together they reach every device")

	require.Error(t, whole.SpeakFor("nobody"))
	require.Error(t, whole.SpeakFor(""))
	require.Error(t, (&Environment{}).SpeakFor("blitz-0"))
	whole.Partitions = whole.Partitions[1:]
	require.ErrorContains(t, whole.SpeakFor("blitz-1"), "no partition")
}

func TestNewPartitionMapRejects(t *testing.T) {
	env := func(partitions ...*Partition) *Environment {
		return &Environment{Systems: []*SystemIdentity{{Hostname: "one"}, {Hostname: "two"}}, Partitions: partitions}
	}
	for name, tc := range map[string]struct {
		partitions []*Partition
		want       string
	}{
		"nil":             {[]*Partition{nil}, "partitions[0] is nil"},
		"no instance":     {[]*Partition{{MachineIDs: []string{"system/one"}}}, "partitions[0] has no instance"},
		"instance twice":  {[]*Partition{{Instance: "a"}, {Instance: "a"}}, `"a" has two partitions`},
		"unknown machine": {[]*Partition{{Instance: "a", MachineIDs: []string{"system/three"}}}, `"system/three"`},
		"overlap":         {[]*Partition{{Instance: "a", MachineIDs: []string{"system/one"}}, {Instance: "b", MachineIDs: []string{"system/one"}}}, `"system/one" is in the partitions of "a" and "b"`},
		"gap":             {[]*Partition{{Instance: "a", MachineIDs: []string{"system/one"}}}, `"system/two" is in no partition`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewPartitionMap(env(tc.partitions...))
			require.ErrorContains(t, err, tc.want)
		})
	}

	p, err := NewPartitionMap(env())
	require.NoError(t, err, "an environment that is not divided")
	assert.Empty(t, p.Owner("system/one"))
	assert.Empty(t, p.Machines("a"))
	p, err = NewPartitionMap(env(&Partition{Instance: "a", MachineIDs: []string{"system/two", "system/one"}}, &Partition{Instance: "b"}))
	require.NoError(t, err)
	assert.Equal(t, "a", p.Owner("system/one"))
	assert.Empty(t, p.Owner("system/three"))
	assert.Empty(t, p.Machines("b"))
	machines := p.Machines("a")
	require.Len(t, machines, 2)
	assert.Equal(t, "system/one", machines[0].ID, "in the order of Machines")
	machines[0].ID = "changed"
	assert.Equal(t, "system/one", p.Machines("a")[0].ID)
}

func TestOwnerDoesNotAllocate(t *testing.T) {
	env := clockEnvironment(t, sharedSeed(1), partitionNeeds(EnvironmentOpts{}, 3))
	p := partitionsOf(t, env)
	id := env.Machines()[5].ID
	require.Zero(t, testing.AllocsPerRun(100, func() { _ = p.Owner(id) }))
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for _, m := range env.Machines() {
				assert.NotEmpty(t, p.Owner(m.ID))
			}
		})
	}
	wg.Wait()
}

// TestDivideOddFleets covers fleets that generation does not produce.
func TestDivideOddFleets(t *testing.T) {
	fleet := func(names ...string) *Environment {
		env := &Environment{Domain: &DomainIdentity{Name: "blitz.local"}, Networks: generateNetworksList(1, 4)}
		for _, name := range names {
			env.Systems = append(env.Systems, &SystemIdentity{Hostname: name})
		}
		return env
	}
	book := func(env *Environment) *addressBook {
		b, err := newAddressBook(env)
		require.NoError(t, err)
		return b
	}
	nowhere := fleet("one", "two", "three")
	require.NoError(t, addPartitions(nowhere, newPlacer(1), book(nowhere), sharedSeed(1), &EnvironmentOpts{Partitions: instanceNames(2)}, nowhere.Domain))
	partitionsOf(t, nowhere)
	more := fleet("one")
	require.NoError(t, addPartitions(more, newPlacer(1), book(more), sharedSeed(1), &EnvironmentOpts{Partitions: instanceNames(3)}, more.Domain))
	require.Len(t, more.Partitions, 3)
	partitionsOf(t, more)
}

// TestFullDatacenterGetsARoom pins that machines added for an instance stay in
// its datacenter when all planned racks there are taken.
func TestFullDatacenterGetsARoom(t *testing.T) {
	p := newPlacer(1)
	for range roomsPerDatacenter * 14 * racksPerBay {
		p.reserveRack(poolServers)
	}
	p.datacenter = "datacenter-01"
	s := &SystemIdentity{Hostname: "web", Role: RoleServer, Arch: ArchAMD64}
	at := p.system("system/web", s)
	require.Equal(t, "datacenter-01", at.Datacenter)
	require.Equal(t, "room-03", at.Room)
	p.datacenter = "datacenter-02"
	require.Equal(t, "datacenter-02", p.system("system/web", s).Datacenter)
	p.datacenter = ""
	require.Equal(t, "datacenter-02", p.system("system/web", s).Datacenter, "anything else goes where it always did")
	sites := p.sites()
	require.Len(t, sites, 2)
	require.Len(t, sites[0].Datacenters[0].Rooms, 3)
}

// TestDivideFollowsTheLoad uses datacenters of 10, 40, 5 and 30 machines.
func TestDivideFollowsTheLoad(t *testing.T) {
	var machines []Machine
	for i, count := range []int{10, 40, 5, 30} {
		for k := range count {
			at := &PhysicalLocation{Site: fmt.Sprintf("site-%02d", i+1), Datacenter: fmt.Sprintf("datacenter-%02d", i+1)}
			machines = append(machines, Machine{ID: fmt.Sprintf("system/%d-%d", i, k), Identity: &SystemIdentity{Location: at}})
		}
	}
	for n, want := range [][][]int{
		{{0}, {0}, {0}, {0}},
		{{0}, {0}, {1}, {1}},       // 50 and 35
		{{0}, {2}, {1}, {1}},       // 10, 35 and 40
		{{0}, {2}, {3}, {1}},       // one each
		{{0}, {2, 4}, {3}, {1}},    // the largest is shared first
		{{0}, {2, 4}, {3}, {1, 5}}, // now that has 20 for each, and the last had 30
	} {
		d := divide(machines, instanceNames(n+1))
		require.Equal(t, want, d.owners, "%d instances", n+1)
	}
}

// An added mainframe does not take part in the sysplex of a drawn one.
func TestAnAddedMainframeHasASysplexOfItsOwn(t *testing.T) {
	env := &Environment{Domain: &DomainIdentity{Name: "corp.example"}}
	for i := 1; i <= 99; i++ {
		env.Mainframes = append(env.Mainframes, &MainframeIdentity{Hostname: fmt.Sprintf("mf-%d", i), Sysplex: fmt.Sprintf("PLEX%02d", i)})
	}
	seeds := NewSeedConfig()
	seeds.Shared = 1
	for _, need := range kindNeeds(env, newPlacer(1), nil, seeds, nil) {
		if need.accepts(env.Mainframes[0]) {
			added, _, err := need.add()
			require.NoError(t, err)
			require.Equal(t, "PLEX100", added.(*MainframeIdentity).Sysplex)
		}
	}
	require.Len(t, env.Mainframes, 100)
}

package datagen

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/observiq/blitz/internal/scaletest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slot is something that fills rack units: a machine, or a node of an object
// store.
type slot struct {
	name  string
	units int // what its model fills, or 0 when it has none
	at    PhysicalLocation
}

// slots lists everything in env that fills rack units.
func slots(env *Environment) []slot {
	var out []slot
	add := func(name string, units int, l *PhysicalLocation) {
		if l != nil && l.Unit > 0 {
			out = append(out, slot{name, units, *l})
		}
	}
	for _, m := range env.Machines() {
		units := 0
		switch id := m.Identity.(type) {
		case *StorageSystemIdentity:
			units = arrayUnits(id)
		case *NetworkSystemIdentity:
			units = modelMounts[id.Model].units
		case *HCINodeIdentity:
			units = modelMounts[id.Model].units
		case *BackupApplianceIdentity:
			units = backupUnits(id.Model, id.Capacity.UsableCapacityTB)
		case *ObjectStoreIdentity:
			for _, n := range id.Nodes {
				add(m.ID+"/"+n.Name, modelMounts[id.Model].units, n.Location)
			}
		}
		add(m.ID, units, m.Location())
	}
	return out
}

// rackOf is l without its rack units.
func rackOf(l PhysicalLocation) PhysicalLocation {
	l.Unit, l.Units = 0, 0
	return l
}

func rowOf(l PhysicalLocation) PhysicalLocation {
	l = rackOf(l)
	l.Rack = ""
	return l
}

func locations(env *Environment) map[string]*PhysicalLocation {
	out := map[string]*PhysicalLocation{}
	for _, m := range env.Machines() {
		out[m.ID] = m.Location()
	}
	return out
}

// assignLocations gives every machine of env its location, and env the sites
// they are in.
func assignLocations(env *Environment, seed int64) {
	p := newPlacer(seed)
	p.place(env)
	p.addSites(env)
}

// dropLocations removes what assignLocations adds.
func dropLocations(env *Environment) {
	env.Sites = nil
	for _, m := range env.Machines() {
		*m.location() = nil
	}
	for _, o := range env.ObjectStores {
		for i := range o.Nodes {
			o.Nodes[i].Location = nil
		}
	}
}

// fleetEnvironments has the environments of fleets by name. Many tests go over them,
// and to generate them takes much longer than to check them. Tests that run at the same
// time share them too, so no test may change one.
var fleetEnvironments sync.Map

// fleets are the environments the placement rules are checked on: the default
// one, one with several of each kind, and a large one. All tests get the same ones,
// so check must leave them as they were.
func fleets(t *testing.T, check func(t *testing.T, env *Environment)) {
	t.Helper()
	run := func(name string, seed int64, opts EnvironmentOpts) {
		name = fmt.Sprintf("%s fleet, seed %d", name, seed)
		t.Run(name, func(t *testing.T) {
			env, _ := fleetEnvironments.LoadOrStore(name, sync.OnceValue(func() *Environment { return clockEnvironment(t, sharedSeed(seed), opts) }))
			check(t, env.(func() *Environment)())
		})
	}
	for seed := range int64(40) {
		run("default", seed, EnvironmentOpts{})
		run("mixed", seed, EnvironmentOpts{
			SystemCount: 100, StorageSystemCount: 30, NetworkSystemCount: 60, ObjectStoreCount: 6,
			BackupApplianceCount: 6, HCINodeCount: 70, MainframeCount: 5, EdgeGatewayCount: 5,
			RequiredHosts: []HostRequirement{{OS: OSMacOS}, {OS: OSAIX}, {OS: OSESXi}},
		})
	}
	run("large", 1, EnvironmentOpts{
		SystemCount: 4000, UserCount: 10, StorageSystemCount: 200, NetworkSystemCount: 400, ObjectStoreCount: 40,
		BackupApplianceCount: 60, HCINodeCount: 500, MainframeCount: 12, EdgeGatewayCount: 100,
	})
}

func TestEveryModelHasAHeight(t *testing.T) {
	var models []string
	for _, m := range hpeStorageModels {
		models = append(models, m.model)
	}
	for _, m := range networkModels {
		models = append(models, m.model)
	}
	for _, o := range clockEnvironment(t, sharedSeed(1), EnvironmentOpts{ObjectStoreCount: 50}).ObjectStores {
		models = append(models, o.Model)
	}
	for _, m := range backupApplianceModels {
		models = append(models, m.model)
	}
	for _, m := range hciModels {
		models = append(models, m.model)
	}
	for _, model := range models {
		units := modelMounts[model].units
		assert.True(t, units >= 1 && units <= usableUnits, "%s needs a height in modelMounts, has %d", model, units)
	}
	for model, m := range modelMounts {
		if m.mount == topOfRack {
			assert.LessOrEqual(t, m.units, rackHeight-usableUnits, "%s must fit above the servers", model)
		}
	}
}

// An array is as high as its enclosure and its drive shelves together.
func TestArrayUnits(t *testing.T) {
	for model, want := range map[string]struct{ own, shelf int }{
		"Nimble HF20": {4, 4}, "Nimble HF40": {4, 4}, "Nimble AF40": {4, 4}, "Nimble AF80": {4, 4},
		"3PAR 8200": {2, 2}, "3PAR 8440": {2, 2}, "3PAR 9450": {8, 2},
		"Alletra 6010": {4, 4}, "Alletra 6030": {4, 4}, "Alletra MP B10000": {2, 2}, "Alletra MP X10000": {4, 2},
		"StoreOnce 3660": {2, 2}, "StoreOnce 5260": {2, 2},
	} {
		heights := map[int]bool{}
		for _, s := range arrays(t, model) {
			shelves := len(s.Shelves)
			if s.Shelves[0].Model == model {
				shelves-- // the enclosure's own bays
			}
			require.Equal(t, want.own+shelves*want.shelf, arrayUnits(s), "%s with %d shelves", model, shelves)
			heights[shelves] = true
		}
		require.Greater(t, len(heights), 1, model)
	}
	for _, spec := range hpeStorageModels {
		require.Contains(t, shelfUnits, spec.drives.shelfModel)
	}
}

// The rack space Quantum states for each capacity.
func TestBackupUnits(t *testing.T) {
	for _, tc := range []struct {
		model    string
		usableTB float64
		want     int
	}{
		{"DXi4800", 8, 2}, {"DXi4800", 27, 2}, {"DXi4800", 45, 4}, {"DXi4800", 99, 4}, {"DXi4800", 117, 6}, {"DXi4800", 171, 6},
		{"DXi4800", 189, 8}, {"DXi4800", 243, 8}, {"DXi4800", 261, 10}, {"DXi4800", 315, 10},
		{"DXi9000", 51, 4}, {"DXi9000", 102, 4}, {"DXi9000", 153, 6}, {"DXi9000", 510, 12}, {"DXi9000", 561, 14}, {"DXi9000", 1020, 22},
		{"DXi T10-60", 60, 1}, {"DXi T10-480", 480, 1}, {"unknown", 480, 0},
	} {
		assert.Equal(t, tc.want, backupUnits(tc.model, tc.usableTB), "%s with %v TB", tc.model, tc.usableTB)
	}
}

// Nothing that generation can draw is too high for a rack, which would leave it without one.
func TestTheLargestEnclosuresFitInARack(t *testing.T) {
	for _, spec := range hpeStorageModels {
		d := spec.drives
		s := &StorageSystemIdentity{Model: spec.model, Shelves: make([]StorageShelf, d.maxEnclosures)}
		for i := range s.Shelves {
			s.Shelves[i].Model = d.shelfModel
		}
		if d.own > 0 { // the first is the array itself
			s.Shelves[0].Model = spec.model
		}
		assert.LessOrEqual(t, arrayUnits(s), usableUnits, spec.model)
	}
	for _, spec := range backupApplianceModels {
		for _, usableTB := range spec.usableTB {
			assert.LessOrEqual(t, backupUnits(spec.model, float64(usableTB)), usableUnits, "%s with %d TB", spec.model, usableTB)
		}
	}
}

func TestEveryMachineIsSomewherePossible(t *testing.T) {
	fleets(t, func(t *testing.T, env *Environment) {
		layout, err := NewPhysicalLayout(env)
		require.NoError(t, err)

		racks := map[PhysicalLocation]*Rack{}
		for _, s := range env.Sites {
			rooms := map[string][]*Room{"": s.Rooms}
			for _, d := range s.Datacenters {
				rooms[d.Name] = d.Rooms
			}
			for datacenter, rooms := range rooms {
				for _, room := range rooms {
					for _, row := range room.Rows {
						for _, rack := range row.Racks {
							place := PhysicalLocation{Site: s.Name, Datacenter: datacenter, Room: room.Name, Row: row.Name, Rack: rack.Name}
							racks[place] = rack
							assert.NotEmpty(t, layout.MachinesIn(place), "%s is empty", place)
						}
					}
				}
			}
		}
		require.NotEmpty(t, racks)

		for id, l := range locations(env) {
			require.NotNil(t, l, id)
			assert.NotEmpty(t, l.Site, id)
		}
		for _, s := range env.StorageSystems {
			assert.NotZero(t, s.Location.Unit, "%s is in no rack", s.Model)
		}
		for _, b := range env.BackupAppliances {
			assert.NotZero(t, b.Location.Unit, "%s is in no rack", b.Model)
		}
		filled := map[string]string{}
		for _, s := range slots(env) {
			rack := racks[rackOf(s.at)]
			require.NotNil(t, rack, "%s is in %s, which is not in a site", s.name, s.at)
			assert.LessOrEqual(t, s.at.Unit+s.at.Units-1, rack.Units, "%s sticks out of its rack", s.name)
			if s.units != 0 {
				assert.Equal(t, s.units, s.at.Units, "%s has the height of its model", s.name)
			}
			for u := s.at.Unit; u < s.at.Unit+s.at.Units; u++ {
				key := fmt.Sprintf("%s U%d", rackOf(s.at), u)
				assert.Empty(t, filled[key], "%s and %s share %s", s.name, filled[key], key)
				filled[key] = s.name
			}
		}
	})
}

func TestSystemsArePlacedByRole(t *testing.T) {
	seen := map[SystemRole]int{}
	macs := 0
	fleets(t, func(t *testing.T, env *Environment) {
		var controllers []PhysicalLocation
		perRack := map[PhysicalLocation]int{} // domain controllers
		rows := map[PhysicalLocation]map[PhysicalLocation]bool{}
		for _, s := range env.Systems {
			require.NotNil(t, s.Location, s.Hostname)
			seen[s.Role]++
			if s.Role == RoleWorkstation {
				assert.Equal(t, PhysicalLocation{Site: "site-01"}, *s.Location, "%s is on or under a desk", s.Hostname)
				if s.OSInfo.Type == OSMacOS {
					macs++
				}
				continue
			}
			assert.NotEmpty(t, s.Location.Datacenter, s.Hostname)
			assert.Contains(t, serverUnits[s.Arch], s.Location.Units, s.Hostname)
			if s.Role == RoleDC {
				controllers = append(controllers, *s.Location)
				perRack[rackOf(*s.Location)]++
			}
			row := rowOf(*s.Location)
			if rows[row] == nil {
				rows[row] = map[PhysicalLocation]bool{}
			}
			rows[row][rackOf(*s.Location)] = true
		}
		if len(controllers) > 1 {
			assert.NotEqual(t, rackOf(controllers[0]), rackOf(controllers[1]), "one rack must not hold the only two domain controllers")
		}
		for rack, n := range perRack {
			assert.LessOrEqual(t, n, len(controllers)/3+1, "%s has too many of the %d domain controllers", rack, len(controllers))
		}
	})
	for _, role := range []SystemRole{RoleServer, RoleDC, RoleRouter, RoleWorkstation} {
		assert.NotZero(t, seen[role], "no fleet has a %s", role)
	}
	assert.NotZero(t, macs)
}

// The racks of a bay fill up evenly, so a top-of-rack switch in one of them soon
// has servers to connect.
func TestServersFillRacksEvenly(t *testing.T) {
	for seed := range int64(20) {
		env := &Environment{}
		for i := range racksPerBay {
			env.Systems = append(env.Systems, &SystemIdentity{Hostname: fmt.Sprintf("web-%d", i), Role: RoleServer, Arch: ArchAMD64})
		}
		assignLocations(env, seed)
		racks := map[PhysicalLocation]bool{}
		for _, s := range env.Systems {
			racks[rackOf(*s.Location)] = true
		}
		assert.Len(t, racks, racksPerBay)
	}
}

func TestNetworkDevicesArePlacedByModel(t *testing.T) {
	seen := map[mount]int{}
	fleets(t, func(t *testing.T, env *Environment) {
		servers := map[PhysicalLocation]bool{}
		for _, s := range env.Systems {
			require.NotNil(t, s.Location, s.Hostname)
			if s.Location.Rack != "" {
				servers[rackOf(*s.Location)] = true
			}
		}
		top := map[PhysicalLocation]bool{}
		closets := map[PhysicalLocation]int{}
		models := map[string][]PhysicalLocation{}
		for _, n := range env.NetworkSystems {
			require.NotNil(t, n.Location, n.Hostname)
			rack := rackOf(*n.Location)
			m := modelMounts[n.Model].mount
			seen[m]++
			switch m {
			case inCloset:
				assert.Empty(t, rack.Datacenter, "%s serves desks", n.Hostname)
				assert.True(t, strings.HasPrefix(rack.Room, "closet-"), rack.Room)
				closets[rack]++
			case topOfRack:
				assert.Equal(t, rackHeight, n.Location.Unit+n.Location.Units-1, "%s is at the top", n.Hostname)
				assert.False(t, top[rack], "%s has two top-of-rack switches", rack)
				top[rack] = true
			default:
				assert.False(t, servers[rack], "%s is among the servers", n.Hostname)
				models[n.Model] = append(models[n.Model], rack)
			}
		}
		// Which racks of a bay get their first servers is random, so the switch
		// may be in the one next to them when there are as many as racks.
		if len(top)+2 <= len(servers) {
			for rack := range top {
				assert.True(t, servers[rack], "the switch in %s has servers to connect", rack)
			}
		}
		for closet, n := range closets {
			assert.LessOrEqual(t, n, 8, "%s holds more than one stack", closet)
		}
		for model, racks := range models {
			if len(racks) > 1 {
				assert.NotEqual(t, racks[0], racks[1], "two %s are a redundant pair", model)
			}
		}
	})
	assert.NotZero(t, seen[inRack])
	assert.NotZero(t, seen[topOfRack])
	assert.NotZero(t, seen[inCloset])
}

// The nodes of a cluster are near each other, but no rack holds more of them
// than an even spread over three racks needs.
func TestClustersAreSpreadOverNearbyRacks(t *testing.T) {
	spread := 0
	fleets(t, func(t *testing.T, env *Environment) {
		clusters := map[string][]PhysicalLocation{}
		add := func(name string, l *PhysicalLocation) {
			require.NotNil(t, l, name)
			require.Positive(t, l.Unit, name)
			clusters[name] = append(clusters[name], *l)
		}
		for _, h := range env.HCINodes {
			add(h.ClusterName, h.Location)
		}
		for _, o := range env.ObjectStores {
			for _, n := range o.Nodes {
				add(o.Hostname, n.Location)
			}
			require.NotNil(t, o.Location, o.Hostname)
			assert.Equal(t, rowOf(*o.Nodes[0].Location), *o.Location, "the store is in the row that holds its nodes")
		}
		for name, nodes := range clusters {
			racks := map[PhysicalLocation]int{}
			for _, l := range nodes {
				assert.Equal(t, rowOf(nodes[0]), rowOf(l), "%s is in one row", name)
				racks[rackOf(l)]++
			}
			assert.Len(t, racks, min(3, len(nodes)), name)
			for rack, n := range racks {
				assert.LessOrEqual(t, n, (len(nodes)+2)/3, "%s holds too much of %s", rack, name)
			}
			if len(racks) == 3 {
				spread++
			}
		}
	})
	assert.NotZero(t, spread)
}

func TestMainframesAreRacksOfTheirOwn(t *testing.T) {
	fleets(t, func(t *testing.T, env *Environment) {
		layout, err := NewPhysicalLayout(env)
		require.NoError(t, err)
		require.NotEmpty(t, env.Mainframes)
		for _, m := range env.Mainframes {
			require.NotNil(t, m.Location, m.Hostname)
			require.NotEmpty(t, m.Location.Rack, m.Hostname)
			assert.Equal(t, rackOf(*m.Location), *m.Location, "%s is the whole rack", m.Hostname)
			assert.Equal(t, []string{m.Hostname}, machineNames(layout.MachinesIn(*m.Location)))
		}
	})
}

// Each gateway is in the field, at a place of its own.
func TestEdgeGatewaysAreInTheField(t *testing.T) {
	fleets(t, func(t *testing.T, env *Environment) {
		for i, g := range env.EdgeGateways {
			require.NotNil(t, g.Location, g.Hostname)
			assert.Equal(t, PhysicalLocation{Site: fmt.Sprintf("field-%02d", i+1)}, *g.Location)
		}
	})
}

// The default fleet fits in one datacenter, and a large one needs several.
func TestDatacentersFollowTheSizeOfTheFleet(t *testing.T) {
	t.Parallel()
	count := func(env *Environment) int {
		n := 0
		for _, s := range env.Sites {
			n += len(s.Datacenters)
		}
		return n
	}
	assert.Equal(t, 1, count(clockEnvironment(t, sharedSeed(42), EnvironmentOpts{})))
	assert.Greater(t, count(clockEnvironment(t, sharedSeed(42), EnvironmentOpts{SystemCount: 5000})), 1)
}

func TestPhysicalLocationsSeedDrivesOnlyTheLocations(t *testing.T) {
	first := clockEnvironment(t, sharedSeed(42), EnvironmentOpts{})
	require.NotEmpty(t, first.Sites)
	assert.Equal(t, first, clockEnvironment(t, sharedSeed(42), EnvironmentOpts{}))

	seeds := sharedSeed(42)
	seeds.PhysicalLocations = 43
	other := clockEnvironment(t, seeds, EnvironmentOpts{})
	assert.NotEqual(t, locations(first), locations(other))
	dropLocations(first)
	dropLocations(other)
	// The height of a server says which model it is, and its rack where it is plugged in.
	dropHardware(first)
	dropHardware(other)
	assert.Equal(t, first, other)
}

// More machines leave the others where they were.
func TestLocationsSurviveAGrowingFleet(t *testing.T) {
	small := locations(clockEnvironment(t, sharedSeed(42), EnvironmentOpts{SystemCount: 30}))
	large := locations(clockEnvironment(t, sharedSeed(42), EnvironmentOpts{
		SystemCount: 30, ObjectStoreCount: 4, BackupApplianceCount: 5, MainframeCount: 4, EdgeGatewayCount: 9,
		RequiredHosts:   []HostRequirement{{OS: OSMacOS}, {OS: OSESXi}, {OS: OSAIX}, {OS: OSESXi}},
		RequiredVendors: []ApplianceVendor{VendorF5, VendorF5, VendorPaloAlto, VendorPaloAlto},
	}))
	require.Greater(t, len(large), len(small)+15)
	for id, l := range small {
		require.NotNil(t, l, id)
		assert.Equal(t, l, large[id], id)
	}
}

// The clocks draw from the same shared seed and the same IDs.
func TestLocationsDoNotFollowTheClocks(t *testing.T) {
	seen := map[string]int{}
	for seed := range int64(5) {
		for _, s := range clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{SystemCount: 100}).Systems {
			if s.OSInfo.Type == OSLinux && s.Role == RoleServer && len(serverUnits[s.Arch]) == 2 {
				seen[fmt.Sprintf("%s, %d units", s.Clock.Upstream, s.Location.Units)]++
			}
		}
	}
	require.Len(t, seen, 4, "two time servers, two heights: %v", seen)
	for combination, n := range seen {
		assert.Greater(t, n, 10, "%s", combination)
	}
}

// The first and second device of a model are in different racks, the third and fourth, and
// so on.
func TestPairsOfNetworkDevicesAreApart(t *testing.T) {
	pairs := 0
	for seed := range int64(20) {
		models := map[string][]PhysicalLocation{}
		for _, n := range clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{NetworkSystemCount: 60}).NetworkSystems {
			if modelMounts[n.Model].mount == inRack {
				models[n.Model] = append(models[n.Model], rackOf(*n.Location))
			}
		}
		for model, racks := range models {
			for i := 1; i < len(racks); i += 2 {
				pairs++
				assert.NotEqual(t, racks[i-1], racks[i], "%s %d and %d", model, i-1, i)
			}
		}
	}
	assert.Greater(t, pairs, 100)
}

func TestPlacingGrowsWithTheFleet(t *testing.T) {
	scaletest.RequireLinear(t, 2000, func(machines int) func() {
		env := &Environment{}
		for i := range machines { // each fills a rack
			env.Mainframes = append(env.Mainframes, &MainframeIdentity{Hostname: strconv.Itoa(i)})
		}
		return func() { assignLocations(env, 1) }
	})
}

// layoutEnv is a hand-built environment: two servers, two hyperconverged nodes
// and an object store over two racks, a mainframe, a closet and a workstation.
func layoutEnv() *Environment {
	at := func(rack string, unit, units int) *PhysicalLocation {
		return &PhysicalLocation{Site: "hq", Datacenter: "dc", Room: "hall", Row: "a", Rack: rack, Unit: unit, Units: units}
	}
	return &Environment{
		Sites: []*Site{
			{
				Name: "hq",
				Datacenters: []*Datacenter{{Name: "dc", Rooms: []*Room{{Name: "hall", Rows: []*Row{
					{Name: "a", Racks: []*Rack{
						{Name: "1", Units: 42, PowerFeeds: []string{"1a", "1b"}},
						{Name: "2", Units: 42, PowerFeeds: []string{"2a"}},
						{Name: "3", Units: 42, PowerFeeds: []string{"3a"}},
					}},
					{Name: "b", Racks: []*Rack{{Name: "1", Units: 10}}},
				}}}}},
				Rooms: []*Room{{Name: "closet", Rows: []*Row{{Name: "a", Racks: []*Rack{{Name: "1", Units: 12, PowerFeeds: []string{"c"}}}}}}},
			},
			{Name: "field"},
		},
		Systems: []*SystemIdentity{
			{Hostname: "web-1", Location: at("1", 1, 2)},
			{Hostname: "web-2", Location: at("2", 42, 1)},
			{Hostname: "desk", Location: &PhysicalLocation{Site: "hq"}},
			{Hostname: "vm"},
		},
		NetworkSystems: []*NetworkSystemIdentity{
			{Hostname: "sw", Location: &PhysicalLocation{Site: "hq", Room: "closet", Row: "a", Rack: "1", Unit: 1, Units: 1}},
		},
		ObjectStores: []*ObjectStoreIdentity{{
			Hostname: "obj",
			Nodes:    []ObjectStoreNode{{Name: "n1", Location: at("1", 3, 2)}, {Name: "n2", Location: at("2", 1, 2)}, {Name: "n3", Location: at("2", 3, 2)}},
			Location: at("", 0, 0),
		}},
		HCINodes: []*HCINodeIdentity{
			{Hostname: "hci-1", Location: at("1", 10, 2)},
			{Hostname: "hci-2", Location: at("1", 12, 2)},
		},
		Mainframes:   []*MainframeIdentity{{Hostname: "mf", Location: at("3", 0, 0)}},
		EdgeGateways: []*EdgeGatewayIdentity{{Hostname: "gw", Location: &PhysicalLocation{Site: "field"}}},
	}
}

func machineNames(machines []Machine) []string {
	var out []string
	for _, m := range machines {
		_, name, _ := strings.Cut(m.ID, "/")
		out = append(out, name)
	}
	return out
}

func TestMachinesIn(t *testing.T) {
	env := layoutEnv()
	l, err := NewPhysicalLayout(env)
	require.NoError(t, err)
	hall := []string{"web-1", "web-2", "obj", "hci-1", "hci-2", "mf"}
	for name, tc := range map[string]struct {
		place PhysicalLocation
		want  []string
	}{
		"rack 1":              {PhysicalLocation{Site: "hq", Datacenter: "dc", Room: "hall", Row: "a", Rack: "1"}, []string{"web-1", "obj", "hci-1", "hci-2"}},
		"a machine's rack":    {*env.Systems[1].Location, []string{"web-2", "obj"}},
		"mainframe":           {*env.Mainframes[0].Location, []string{"mf"}},
		"row":                 {PhysicalLocation{Site: "hq", Datacenter: "dc", Room: "hall", Row: "a"}, hall},
		"empty row":           {PhysicalLocation{Site: "hq", Datacenter: "dc", Room: "hall", Row: "b"}, nil},
		"room":                {PhysicalLocation{Site: "hq", Datacenter: "dc", Room: "hall"}, hall},
		"datacenter":          {PhysicalLocation{Site: "hq", Datacenter: "dc"}, hall},
		"closet":              {PhysicalLocation{Site: "hq", Room: "closet"}, []string{"sw"}},
		"site":                {PhysicalLocation{Site: "hq"}, []string{"web-1", "web-2", "desk", "sw", "obj", "hci-1", "hci-2", "mf"}},
		"field":               {PhysicalLocation{Site: "field"}, []string{"gw"}},
		"nowhere":             {PhysicalLocation{}, nil},
		"unknown place":       {PhysicalLocation{Site: "mars"}, nil},
		"room, no datacenter": {PhysicalLocation{Site: "hq", Room: "hall"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, machineNames(l.MachinesIn(tc.place)))
		})
	}
	in := l.MachinesIn(*env.Mainframes[0].Location)
	require.Len(t, in, 1)
	assert.Same(t, env.Mainframes[0], in[0].Identity)
}

func TestPowerFeeds(t *testing.T) {
	env := layoutEnv()
	l, err := NewPhysicalLayout(env)
	require.NoError(t, err)

	feeds := l.PowerFeeds(*env.Systems[0].Location)
	require.Equal(t, []string{"1a", "1b"}, feeds)
	for _, feed := range feeds {
		assert.Equal(t, []string{"web-1", "obj", "hci-1", "hci-2"}, machineNames(l.MachinesPoweredBy(feed)))
	}
	assert.Equal(t, []string{"sw"}, machineNames(l.MachinesPoweredBy("c")))
	assert.Empty(t, l.MachinesPoweredBy("nope"))
	assert.Empty(t, l.PowerFeeds(*env.Systems[2].Location), "nothing is known about the power of a desk")
	assert.Empty(t, l.PowerFeeds(PhysicalLocation{}))

	// A caller cannot change what the next one gets.
	feeds[0] = "changed"
	env.Sites[0].Datacenters[0].Rooms[0].Rows[0].Racks[0].PowerFeeds[0] = "changed"
	assert.Equal(t, []string{"1a", "1b"}, l.PowerFeeds(*env.Systems[0].Location))
	l.MachinesIn(PhysicalLocation{Site: "hq"})[0].ID = "changed"
	assert.Equal(t, "system/web-1", l.MachinesIn(PhysicalLocation{Site: "hq"})[0].ID)
}

// Racks in a datacenter have two feeds, and every feed has its own ID.
func TestGeneratedRacksHavePower(t *testing.T) {
	fleets(t, func(t *testing.T, env *Environment) {
		l, err := NewPhysicalLayout(env)
		require.NoError(t, err)
		seen := 0
		for _, s := range slots(env) {
			seen++
			feeds := l.PowerFeeds(s.at)
			want := 2
			if s.at.Datacenter == "" {
				want = 1
			}
			require.Len(t, feeds, want, s.at)
			assert.Len(t, l.MachinesPoweredBy(feeds[0]), len(l.MachinesIn(rackOf(s.at))))
		}
		assert.NotZero(t, seen)
	})
}

func TestProximity(t *testing.T) {
	env := layoutEnv()
	web, desk, obj := env.Systems[0].Location, env.Systems[2].Location, env.ObjectStores[0]
	with := func(change func(*PhysicalLocation)) *PhysicalLocation {
		l := *web
		change(&l)
		return &l
	}
	for name, tc := range map[string]struct {
		a, b *PhysicalLocation
		want Proximity
	}{
		"itself":                    {web, web, SameRack},
		"one rack":                  {web, obj.Nodes[0].Location, SameRack},
		"one row":                   {web, env.Systems[1].Location, SameRow},
		"a store over the row":      {web, obj.Location, SameRow},
		"two stores over the row":   {obj.Location, obj.Location, SameRow},
		"somewhere in one room":     {&PhysicalLocation{Site: "hq", Room: "closet"}, &PhysicalLocation{Site: "hq", Room: "closet"}, SameRoom},
		"one room":                  {web, with(func(l *PhysicalLocation) { l.Row = "b" }), SameRoom},
		"one datacenter":            {web, with(func(l *PhysicalLocation) { l.Room = "other" }), SameDatacenter},
		"another datacenter":        {web, with(func(l *PhysicalLocation) { l.Datacenter = "other" }), SameSite},
		"a desk":                    {web, desk, SameSite},
		"two desks":                 {desk, desk, SameSite},
		"one closet":                {env.NetworkSystems[0].Location, &PhysicalLocation{Site: "hq", Room: "closet"}, SameRoom},
		"two closets":               {env.NetworkSystems[0].Location, &PhysicalLocation{Site: "hq", Room: "closet-2"}, SameSite},
		"another site, same labels": {web, with(func(l *PhysicalLocation) { l.Site = "field" }), DifferentSites},
		"mainframe":                 {env.Mainframes[0].Location, env.Mainframes[0].Location, SameRack},
		"no location":               {web, nil, ProximityUnknown},
		"empty location":            {&PhysicalLocation{}, &PhysicalLocation{}, ProximityUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.a.ProximityTo(tc.b))
			assert.Equal(t, tc.want, tc.b.ProximityTo(tc.a))
		})
	}
	assert.Greater(t, SameRack, SameRow, "a larger value is closer")
}

func TestPhysicalLocationString(t *testing.T) {
	env := layoutEnv()
	assert.Equal(t, "hq/dc/hall/a/1 U1", env.Systems[0].Location.String())
	assert.Equal(t, "hq/closet/a/1", rackOf(*env.NetworkSystems[0].Location).String())
	assert.Equal(t, "hq", env.Systems[2].Location.String())
}

func TestNewPhysicalLayoutRejects(t *testing.T) {
	hall := func(e *Environment) *Room { return e.Sites[0].Datacenters[0].Rooms[0] }
	for name, tc := range map[string]struct {
		change func(*Environment)
		want   string
	}{
		"nil site":             {func(e *Environment) { e.Sites[1] = nil }, "nil"},
		"nil datacenter":       {func(e *Environment) { e.Sites[0].Datacenters[0] = nil }, "nil"},
		"nil room":             {func(e *Environment) { e.Sites[0].Rooms[0] = nil }, "nil"},
		"nil row":              {func(e *Environment) { hall(e).Rows[0] = nil }, "nil"},
		"nil rack":             {func(e *Environment) { hall(e).Rows[0].Racks[0] = nil }, "nil"},
		"unnamed site":         {func(e *Environment) { e.Sites[1].Name = "" }, "no name"},
		"unnamed datacenter":   {func(e *Environment) { e.Sites[0].Datacenters[0].Name = "" }, "no name"},
		"unnamed room":         {func(e *Environment) { e.Sites[0].Rooms[0].Name = "" }, "no name"},
		"unnamed row":          {func(e *Environment) { hall(e).Rows[1].Name = "" }, "no name"},
		"unnamed rack":         {func(e *Environment) { hall(e).Rows[1].Racks[0].Name = "" }, "no name"},
		"two sites, one name":  {func(e *Environment) { e.Sites[1].Name = "hq" }, `"hq" is there twice`},
		"two racks, one name":  {func(e *Environment) { hall(e).Rows[0].Racks[1].Name = "1" }, "twice"},
		"rack without height":  {func(e *Environment) { hall(e).Rows[1].Racks[0].Units = 0 }, "height"},
		"endless rack":         {func(e *Environment) { hall(e).Rows[1].Racks[0].Units = maxRackHeight + 1 }, "height"},
		"feed in two racks":    {func(e *Environment) { hall(e).Rows[0].Racks[1].PowerFeeds[0] = "1a" }, `"1a"`},
		"unnamed feed":         {func(e *Environment) { hall(e).Rows[0].Racks[1].PowerFeeds[0] = "" }, "power feed"},
		"empty location":       {func(e *Environment) { e.Systems[0].Location = &PhysicalLocation{} }, "system/web-1"},
		"unknown rack":         {func(e *Environment) { e.Systems[0].Location.Rack = "9" }, "hq/dc/hall/a/9"},
		"gap in the nesting":   {func(e *Environment) { e.Systems[0].Location.Row = "" }, "not in this environment"},
		"unit without a rack":  {func(e *Environment) { e.Systems[2].Location.Unit, e.Systems[2].Location.Units = 1, 1 }, "units"},
		"unit without height":  {func(e *Environment) { e.Systems[0].Location.Units = 0 }, "units"},
		"height without unit":  {func(e *Environment) { e.Systems[0].Location.Unit = 0 }, "units"},
		"negative unit":        {func(e *Environment) { e.Systems[0].Location.Unit = -1 }, "units"},
		"negative height":      {func(e *Environment) { e.Systems[0].Location.Units = -1 }, "units"},
		"above the rack":       {func(e *Environment) { e.Systems[1].Location.Units = 2 }, "units"},
		"overflowing height":   {func(e *Environment) { e.Systems[1].Location.Units = int(^uint(0) >> 1) }, "units"},
		"two in one unit":      {func(e *Environment) { e.Systems[0].Location.Units = 3 }, "system/web-1"},
		"overlapping units":    {func(e *Environment) { e.HCINodes[1].Location.Unit = 11 }, "hci_node/hci-1"},
		"node of unknown rack": {func(e *Environment) { e.ObjectStores[0].Nodes[2].Location.Rack = "9" }, "object_store/obj/n3"},
		"node on another node": {func(e *Environment) { e.ObjectStores[0].Nodes[2].Location.Unit = 2 }, "object_store/obj/n2"},
		"node outside the store": {func(e *Environment) {
			e.ObjectStores[0].Nodes[2].Location = &PhysicalLocation{Site: "field"}
		}, "outside"},
		"edge gateway": {func(e *Environment) { e.EdgeGateways[0].Location.Site = "mars" }, "edge_gateway/gw"},
	} {
		t.Run(name, func(t *testing.T) {
			env := layoutEnv()
			_, err := NewPhysicalLayout(env)
			require.NoError(t, err)
			tc.change(env)
			l, err := NewPhysicalLayout(env)
			require.ErrorContains(t, err, tc.want)
			assert.Nil(t, l)
		})
	}
}

// A machine whose rack is known but whose slot is not is somewhere in the rack.
func TestNewPhysicalLayoutAcceptsPartialLocations(t *testing.T) {
	env := layoutEnv()
	env.Systems[0].Location.Unit, env.Systems[0].Location.Units = 0, 0
	env.ObjectStores[0].Location = nil
	env.ObjectStores[0].Nodes[0].Location = nil
	l, err := NewPhysicalLayout(env)
	require.NoError(t, err)
	assert.Equal(t, []string{"web-1", "hci-1", "hci-2"}, machineNames(l.MachinesIn(*env.Systems[0].Location)))
	assert.Equal(t, []string{"web-2", "obj"}, machineNames(l.MachinesIn(*env.Systems[1].Location)))
}

// Run with -race.
func TestPhysicalLayoutIsSafeForConcurrentUse(t *testing.T) {
	env := layoutEnv()
	l, err := NewPhysicalLayout(env)
	require.NoError(t, err)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				assert.Len(t, l.MachinesIn(PhysicalLocation{Site: "hq"}), 8)
				assert.Len(t, l.PowerFeeds(*env.Systems[0].Location), 2)
				assert.Len(t, l.MachinesPoweredBy("1b"), 4)
			}
		})
	}
	wg.Wait()
}

// A store too large for one datacenter is in no place that holds all of it.
func TestObjectStoreOverSeveralDatacenters(t *testing.T) {
	store := &ObjectStoreIdentity{Hostname: "o", Model: clockEnvironment(t, sharedSeed(1), EnvironmentOpts{}).ObjectStores[0].Model}
	for i := range 300 {
		store.Nodes = append(store.Nodes, ObjectStoreNode{Name: fmt.Sprintf("n%03d", i+1)})
	}
	env := &Environment{ObjectStores: []*ObjectStoreIdentity{store}}
	assignLocations(env, 1)
	assert.Nil(t, store.Location)
	l, err := NewPhysicalLayout(env)
	require.NoError(t, err)
	require.Len(t, env.Sites, 2)
	for _, site := range env.Sites {
		assert.Len(t, l.MachinesIn(PhysicalLocation{Site: site.Name}), 1, site.Name)
	}
	for _, n := range store.Nodes {
		require.NotNil(t, n.Location, n.Name)
		assert.Positive(t, n.Location.Unit, n.Name)
	}
}

// Nothing is claimed about hardware the package has no height for.
func TestHardwareOfUnknownHeight(t *testing.T) {
	env := &Environment{
		Systems:          []*SystemIdentity{{Hostname: "z", Role: RoleServer, Arch: ArchS390X}},
		StorageSystems:   []*StorageSystemIdentity{{Serial: "1", Model: "new"}},
		NetworkSystems:   []*NetworkSystemIdentity{{Hostname: "n", Model: "new"}},
		ObjectStores:     []*ObjectStoreIdentity{{Hostname: "o", Model: "new", Nodes: []ObjectStoreNode{{Name: "n1"}}}, {Hostname: "none"}},
		BackupAppliances: []*BackupApplianceIdentity{{Hostname: "b", Model: "new"}},
		HCINodes:         []*HCINodeIdentity{{Hostname: "h", Model: "new"}},
	}
	assignLocations(env, 1)
	_, err := NewPhysicalLayout(env)
	require.NoError(t, err)
	for id, l := range locations(env) {
		assert.Equal(t, &PhysicalLocation{Site: "site-01"}, l, id)
	}
	assert.Equal(t, &PhysicalLocation{Site: "site-01"}, env.ObjectStores[0].Nodes[0].Location)

	assert.Nil(t, Machine{ID: "robot/r2", Identity: &struct{}{}}.Location())
}

func TestNewPhysicalLayoutKeepsNoTextForEachUnit(t *testing.T) {
	const nodes = 1000
	store := &ObjectStoreIdentity{Hostname: strings.Repeat("o", 100_000)}
	row := &Row{Name: "o"}
	for i := range nodes {
		rack := strconv.Itoa(i / maxRackHeight)
		if i%maxRackHeight == 0 {
			row.Racks = append(row.Racks, &Rack{Name: rack, Units: maxRackHeight})
		}
		store.Nodes = append(store.Nodes, ObjectStoreNode{Name: strconv.Itoa(i), Location: &PhysicalLocation{
			Site: "s", Room: "r", Row: "o", Rack: rack, Unit: i%maxRackHeight + 1, Units: 1,
		}})
	}
	env := &Environment{
		Sites:        []*Site{{Name: "s", Rooms: []*Room{{Name: "r", Rows: []*Row{row}}}}},
		ObjectStores: []*ObjectStoreIdentity{store},
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := NewPhysicalLayout(env)
	runtime.ReadMemStats(&after)
	require.NoError(t, err)
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(20<<20), "the store's name times its nodes would be 100 MB")
}

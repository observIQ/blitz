package datagen

import (
	"cmp"
	"fmt"
	"math"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/observiq/blitz/internal/scaletest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// everyModel is an environment with a machine of each model that Blitz has.
func everyModel(t *testing.T, seed int64) *Environment {
	t.Helper()
	r := rand.New(rand.NewSource(seed)) // #nosec G404
	env := &Environment{Domain: &DomainIdentity{Name: "blitz.local"}, Networks: GenerateDefaultNetworks()}
	for _, spec := range hpeStorageModels {
		env.StorageSystems = append(env.StorageSystems, generateStorageSystem(r, spec))
	}
	for _, spec := range networkModels {
		env.NetworkSystems = append(env.NetworkSystems, generateNetworkSystem(r, spec))
	}
	assignApplianceHostnames(env.NetworkSystems)
	for i, arch := range []Arch{ArchAMD64, ArchAMD64, ArchAMD64, ArchAMD64, ArchAMD64, ArchARM64, ArchPPC64} {
		env.Systems = append(env.Systems, &SystemIdentity{
			Hostname: "server-" + string(rune('a'+i)), Arch: arch, Role: RoleServer, CPUCores: 4 + 10*i, MemoryMB: 20_000 * (i + 1), DiskGB: 500,
			Interfaces: []NetworkInterface{{Name: "eth0"}},
		})
	}
	env.Systems = append(env.Systems, &SystemIdentity{Hostname: "desk", Arch: ArchAMD64, Role: RoleWorkstation, CPUCores: 8, MemoryMB: 20_000, DiskGB: 256})
	addMachineTypes(env, seed, &EnvironmentOpts{ObjectStoreCount: 1, BackupApplianceCount: 40, HCINodeCount: 200, MainframeCount: 20, EdgeGatewayCount: 1})
	assignLocations(env, seed)
	assignHardware(env, seed)
	return env
}

func modelOf(m Machine, h *Hardware) string {
	switch id := m.Identity.(type) {
	case *StorageSystemIdentity:
		return id.Model
	case *NetworkSystemIdentity:
		return id.Model
	case *ObjectStoreIdentity:
		return id.Model
	case *BackupApplianceIdentity:
		return id.Model
	case *HCINodeIdentity:
		return id.Model
	case *MainframeIdentity:
		return id.Model
	case *EdgeGatewayIdentity:
		return id.Model
	}
	return h.Model
}

// The numbers are those of the vendors' data sheets and hardware guides, which
// docs/environment.md lists. An unknown number of fans is -1.
func TestEveryModelHasItsPublishedParts(t *testing.T) {
	type parts struct {
		supplies    []int // the numbers that the model comes with
		needed      int
		watts, fans int
		supplyFans  bool
	}
	one, two, either := []int{1}, []int{2}, []int{1, 2}
	want := map[string]parts{
		"PowerEdge R660":       {two, 1, 800, 8, false},
		"PowerEdge R760":       {either, 1, 800, 6, false},
		"ProLiant RL300 Gen11": {either, 1, 800, 7, false},
		"Power S1022":          {two, 1, 2000, -1, false},
		"":                     {one, 1, 0, -1, false}, // a workstation

		"Nimble HF20":       {two, 1, 1200, -1, false},
		"Nimble HF40":       {two, 1, 1200, -1, false},
		"Nimble AF40":       {two, 1, 1200, -1, false},
		"Nimble AF80":       {two, 1, 1200, -1, false},
		"3PAR 8200":         {two, 1, 764, -1, true},
		"3PAR 8440":         {two, 1, 764, -1, true},
		"3PAR 9450":         {two, 1, 0, -1, false},
		"Alletra 6010":      {[]int{4}, 2, 800, -1, false},
		"Alletra 6030":      {[]int{4}, 2, 1600, -1, false},
		"Alletra MP B10000": {two, 1, 1600, -1, false},
		"Alletra MP X10000": {[]int{4}, 2, 1600, -1, false},
		"StoreOnce 3660":    {two, 1, 0, -1, false},
		"StoreOnce 5260":    {two, 1, 0, -1, false},

		"Catalyst 9300-48P":    {either, 1, 715, 3, false},
		"Catalyst 9500-48Y4C":  {either, 1, 650, 4, true},
		"Nexus 9336C-FX2":      {two, 1, 1100, 6, false},
		"Catalyst 9800-40 WLC": {either, 1, 0, -1, false},
		"DCS-7050SX3-48YC8":    {two, 1, 500, 2, false},
		"DCS-7280SR3-48YC8":    {two, 1, 500, 2, false},
		"EX4300-48T":           {either, 1, 350, 2, true},
		"SRX1500":              {either, 1, 400, 4, true},
		"MX240":                {two, 1, 2050, 3, true},
		"BIG-IP i5800":         {either, 1, 650, -1, false},
		"PA-3220":              {two, 1, 650, 3, false},
		"FortiGate 100F":       {two, 1, 0, 2, false},

		"Slicestor 2212A": {two, 1, 750, -1, false},
		"HX220C-M5SX":     {either, 1, 770, 7, false},
		"HX240C-M5SX":     {either, 1, 1050, 6, false},
		"HXAF240C-M5SX":   {either, 1, 1050, 6, false},
		"DXi4800":         {two, 1, 0, -1, false},
		"DXi9000":         {two, 1, 1500, -1, false},
		"DXi T10-60":      {two, 1, 0, -1, false},
		"DXi T10-120":     {two, 1, 0, -1, false},
		"DXi T10-240":     {two, 1, 0, -1, false},
		"DXi T10-480":     {two, 1, 0, -1, false},
		"z15 T01":         {[]int{4}, 2, 0, 5, true},
		"z16 A01":         {[]int{4}, 2, 0, 5, true},
		"z16 A02":         {[]int{4}, 2, 2000, 5, true},
		"IR1101-K9":       {[]int{0}, 0, 0, -1, false},
	}
	seen := map[string]map[int]bool{}
	for seed := range int64(12) {
		for _, m := range everyModel(t, seed).Machines() {
			all := m.Hardware()
			require.NotEmpty(t, all, m.ID)
			for _, h := range all {
				model := modelOf(m, h)
				w, known := want[model]
				require.True(t, known, "%s has a model without a published number of parts: %q", m.ID, model)
				supplies := h.OfType(ComponentPowerSupply)
				require.Contains(t, w.supplies, len(supplies), model)
				if seen[model] == nil {
					seen[model] = map[int]bool{}
				}
				seen[model][len(supplies)] = true
				require.Equal(t, w.needed, h.SuppliesNeeded, model)
				chassis, inSupply := 0, 0
				for _, f := range h.OfType(ComponentFan) {
					if f.Parent == "" {
						chassis++
						continue
					}
					require.Equal(t, ComponentPowerSupply, h.Component(f.Parent).Type)
					inSupply++
				}
				require.Equal(t, max(w.fans, 0), chassis, model)
				if w.supplyFans {
					require.Equal(t, len(supplies), inSupply, model)
				} else {
					require.Zero(t, inSupply, model)
				}
				for _, s := range supplies {
					require.Equal(t, w.watts, s.Watts, model)
				}
				if h.MaxWatts > 0 {
					require.Positive(t, h.MinWatts, model)
					require.Less(t, h.MinWatts, h.MaxWatts, model)
					if w.watts > 0 {
						require.LessOrEqual(t, h.MaxWatts, float64(w.needed*w.watts), "%s must run on the supplies it needs", model)
					}
				}
			}
		}
	}
	for model, w := range want {
		assert.Len(t, seen[model], len(w.supplies), "numbers of supplies of %q", model)
	}
}

// The table in the docs is the second copy of what the vendors publish.
func TestTheDocsHaveTheHardwareOfEachModel(t *testing.T) {
	doc, err := os.ReadFile("../../docs/environment.md")
	require.NoError(t, err)
	_, table, _ := strings.Cut(string(doc), "| Management controller |\n")
	table, _, _ = strings.Cut(table, "\n\n")
	rows := strings.Split(table, "\n")[1:]
	require.Len(t, rows, len(modelHardware))
	for _, row := range rows {
		cells := strings.Split(strings.Trim(row, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		spec, ok := modelHardware[cells[0]]
		require.True(t, ok, cells[0])

		supplies := "none"
		if spec.supplies > 0 {
			supplies = strconv.Itoa(spec.supplies)
			if spec.optional {
				supplies = fmt.Sprintf("%d or %d", spec.supplies/2, spec.supplies)
			}
			if spec.watts > 0 {
				supplies += fmt.Sprintf(" x %d W", spec.watts)
			}
			if spec.supply != "" {
				supplies += " (" + spec.supply + ")"
			}
			if spec.supplyFans {
				supplies += ", each with a fan"
			}
		}
		fans, draw, air := "not known", "not known", "not known"
		if spec.fans > 0 {
			fans = strconv.Itoa(spec.fans)
		} else if cells[3] == "none" {
			fans = "none"
		}
		if spec.minWatts > 0 {
			draw = fmt.Sprintf("%v to %v", spec.minWatts, spec.maxWatts)
		} else if spec.maxWatts > 0 {
			draw = fmt.Sprintf("up to %v", spec.maxWatts)
		}
		if spec.inletMax > spec.inletMin {
			air = fmt.Sprintf("%d to %d", spec.inletMin, spec.inletMax)
		}
		require.Equal(t, []string{cells[0], supplies, strconv.Itoa(spec.needed), fans, draw, air, cmp.Or(spec.management, "not known")}, cells)
	}
}

// Every part of a server, with the assumptions that the docs list.
func TestThePartsOfAServer(t *testing.T) {
	parts := func(s *SystemIdentity) (*Hardware, []string) {
		s.Hostname, s.MemoryMB, s.DiskGB = "a", 30000, 100
		s.Location = &PhysicalLocation{Units: 2}
		s.Interfaces = []NetworkInterface{{Name: "eth0"}}
		assignHardware(&Environment{Systems: []*SystemIdentity{s}}, 1)
		var out []string
		for _, c := range s.Hardware.Components {
			out = append(out, fmt.Sprintf("%s %s %q in %q %s %dW %dB %dV raid%s", c.ID, c.Type, c.Name, c.Parent, c.Model, c.Watts, c.Bytes, c.Volts, c.RAIDLevel))
		}
		return s.Hardware, out
	}
	h, got := parts(&SystemIdentity{Arch: ArchAMD64, CPUCores: 33})
	require.Equal(t, "Dell PowerEdge R760", h.Vendor+" "+h.Model)
	require.Equal(t, []any{"iDRAC9", 200.0, 600.0, 10, 35}, []any{h.ManagementController, h.MinWatts, h.MaxWatts, h.InletMinCelsius, h.InletMaxCelsius})
	want := []string{
		`psu-1 power_supply "" in ""  800W 0B 0V raid`,
		`psu-1-voltage voltage "input" in "psu-1"  0W 0B 230V raid`,
		`psu-2 power_supply "" in ""  800W 0B 0V raid`,
		`psu-2-voltage voltage "input" in "psu-2"  0W 0B 230V raid`,
	}
	for i := range 6 {
		want = append(want, fmt.Sprintf(`fan-%d fan "" in ""  0W 0B 0V raid`, i+1))
	}
	want = append(want,
		`cpu-1 cpu "" in ""  0W 0B 0V raid`,
		`cpu-2 cpu "" in ""  0W 0B 0V raid`,
		`dimm-1 memory "" in ""  0W 17179869184B 0V raid`,
		`dimm-2 memory "" in ""  0W 17179869184B 0V raid`,
		`raid-1 disk_controller "" in "" PERC H755 0W 0B 0V raid`,
		`raid-1-battery battery "" in "raid-1"  0W 0B 0V raid`,
		`volume-1 logical_disk "" in "raid-1"  0W 100000000000B 0V raid1`,
		`disk-1 physical_disk "" in "raid-1"  0W 100000000000B 0V raid`,
		`disk-2 physical_disk "" in "raid-1"  0W 100000000000B 0V raid`,
		`eth0 network "" in ""  0W 0B 0V raid`,
		`cpu-1-temperature temperature "cpu" in "cpu-1"  0W 0B 0V raid`,
		`cpu-2-temperature temperature "cpu" in "cpu-2"  0W 0B 0V raid`,
		`inlet-temperature temperature "inlet" in ""  0W 0B 0V raid`,
		`chassis-temperature temperature "chassis" in ""  0W 0B 0V raid`,
	)
	require.Equal(t, want, got)

	for cores, sockets := range map[int]int{1: 1, 32: 1, 33: 2} {
		h, _ := parts(&SystemIdentity{Arch: ArchAMD64, CPUCores: cores})
		require.Len(t, h.OfType(ComponentCPU), sockets)
	}
	h, _ = parts(&SystemIdentity{Arch: ArchARM64, CPUCores: 64})
	require.Len(t, h.OfType(ComponentCPU), 1)
	require.Equal(t, "iLO 6", h.ManagementController)
}

// The parts of the other machines, besides those of the table in the docs.
func TestThePartsOfOtherMachines(t *testing.T) {
	seen := map[string]bool{}
	for seed := range int64(12) {
		for _, m := range everyModel(t, seed).Machines() {
			for i, h := range m.Hardware() {
				batteries, controllers, supplies := h.OfType(ComponentBattery), h.OfType(ComponentDiskController), h.OfType(ComponentPowerSupply)
				var sensors []string
				for _, s := range append(h.OfType(ComponentTemperature), h.OfType(ComponentVoltage)...) {
					sensors = append(sensors, s.Name)
				}
				if s, ok := m.Identity.(*SystemIdentity); ok && s.Role == RoleWorkstation {
					require.Equal(t, []string{"cpu"}, sensors, m.ID)
					require.Len(t, h.OfType(ComponentCPU), 1)
					require.Len(t, h.OfType(ComponentPhysicalDisk), 1)
					require.Equal(t, int64(8)<<30, h.OfType(ComponentMemory)[0].Bytes)
					require.Empty(t, append(batteries, controllers...))
					seen["workstation"] = true
					continue
				}
				count := map[string]int{}
				for _, s := range sensors {
					count[s]++
				}
				want := map[string]int{"inlet": 1, "chassis": 1}
				if n := len(h.OfType(ComponentCPU)); n > 0 {
					want["cpu"] = n
				}
				if len(supplies) > 0 {
					want["input"] = len(supplies)
				}
				require.Equal(t, want, count, m.ID)

				switch id := m.Identity.(type) {
				case *StorageSystemIdentity:
					if id.Model == "3PAR 8200" || id.Model == "3PAR 8440" {
						require.Len(t, batteries, len(supplies))
						for j, b := range batteries {
							require.Equal(t, supplies[j].ID, b.Parent)
						}
						seen["3PAR"] = true
					} else {
						require.Empty(t, batteries, id.Model)
					}
					require.Len(t, controllers, len(id.Controllers))
				case *ObjectStoreIdentity:
					require.Len(t, controllers, 1)
					require.Len(t, h.OfType(ComponentPhysicalDisk), id.Nodes[i].Drives+2, "two hold the operating system")
					seen["object store"] = true
				case *HCINodeIdentity:
					require.Len(t, h.OfType(ComponentCPU), 2)
					modules := 12
					if id.MemoryGB > 768 {
						modules = 24
					}
					require.Len(t, h.OfType(ComponentMemory), modules)
					seen[fmt.Sprintf("%d modules", modules)] = true
				}
			}
		}
	}
	for _, s := range []string{"workstation", "3PAR", "object store", "12 modules", "24 modules"} {
		assert.True(t, seen[s], s)
	}
}

// Half of the supplies are on each feed of the rack, and a single supply on one
// of them, not always the same.
func TestSuppliesAreSpreadOverTheFeeds(t *testing.T) {
	t.Parallel()
	single := map[string]int{}
	fleets(t, func(t *testing.T, env *Environment) {
		layout, err := NewPhysicalLayout(env)
		require.NoError(t, err)
		for _, m := range env.Machines() {
			locations := []*PhysicalLocation{m.Location()}
			if o, ok := m.Identity.(*ObjectStoreIdentity); ok {
				locations = nil
				for _, n := range o.Nodes {
					locations = append(locations, n.Location)
				}
			}
			for i, h := range m.Hardware() {
				feeds := layout.PowerFeeds(*locations[i])
				supplies := h.OfType(ComponentPowerSupply)
				on := map[string]int{}
				for _, s := range supplies {
					on[s.Feed]++
				}
				switch {
				case len(supplies) == 0:
				case len(feeds) == 0:
					require.Equal(t, map[string]int{"": len(supplies)}, on, m.ID)
				case len(feeds) == 1:
					require.Equal(t, map[string]int{feeds[0]: len(supplies)}, on, m.ID)
				case len(supplies) == 1:
					require.Contains(t, feeds, supplies[0].Feed)
					single[supplies[0].Feed[strings.LastIndex(supplies[0].Feed, "/")+1:]]++
				default:
					require.Equal(t, map[string]int{feeds[0]: len(supplies) / 2, feeds[1]: len(supplies) / 2}, on, m.ID)
				}
			}
		}
	})
	assert.Positive(t, single["pdu-a"])
	assert.Positive(t, single["pdu-b"])
}

func TestMachinesRunOnTheSuppliesTheyHave(t *testing.T) {
	hardware := func(needed int, feeds ...string) *Hardware {
		h := &Hardware{SuppliesNeeded: needed}
		for i, f := range feeds {
			h.Components = append(h.Components, Component{ID: "psu-" + string(rune('1'+i)), Type: ComponentPowerSupply, Feed: f})
		}
		return h
	}
	one, two, four := hardware(1, "a"), hardware(1, "a", "b"), hardware(2, "a", "b", "a", "b")
	single := hardware(1, "a", "a") // a rack with one feed
	cpus := hardware(1, "a", "b")
	cpus.Components = append(cpus.Components, Component{ID: "cpu-1", Type: ComponentCPU}, Component{ID: "cpu-2", Type: ComponentCPU}, Component{ID: "dimm-1", Type: ComponentMemory})
	disks := &Hardware{Components: []Component{{ID: "raid-1", Type: ComponentDiskController}, {ID: "disk-1", Type: ComponentPhysicalDisk}, {ID: "disk-2", Type: ComponentPhysicalDisk}}}
	for name, tc := range map[string]struct {
		h             *Hardware
		failed        []string
		runs, powered bool
	}{
		"one supply":                       {one, nil, true, true},
		"one supply, its feed":             {one, []string{"a"}, false, false},
		"one supply, the other feed":       {one, []string{"b"}, true, true},
		"one supply, failed":               {one, []string{"psu-1"}, false, false},
		"two supplies, one feed":           {two, []string{"a"}, true, true},
		"two supplies, both feeds":         {two, []string{"a", "b"}, false, false},
		"two supplies, one and its feed":   {two, []string{"psu-1", "a"}, true, true},
		"two supplies, one and other feed": {two, []string{"psu-1", "b"}, false, false},
		"two supplies, both failed":        {two, []string{"psu-1", "psu-2"}, false, false},
		"four supplies, one feed":          {four, []string{"a"}, true, true},
		"four supplies, one failed":        {four, []string{"psu-1"}, true, true},
		"four supplies, one and own feed":  {four, []string{"psu-1", "a"}, true, true},
		"four supplies, one and opposite":  {four, []string{"psu-1", "b"}, false, true},
		"four supplies, both feeds":        {four, []string{"a", "b"}, false, false},
		"one feed":                         {single, []string{"a"}, false, false},
		"one feed, one supply":             {single, []string{"psu-1"}, true, true},
		"a processor":                      {cpus, []string{"cpu-1"}, true, true},
		"every processor":                  {cpus, []string{"cpu-1", "cpu-2"}, false, true},
		"every memory module":              {cpus, []string{"dimm-1"}, false, true},
		"one disk of a mirror":             {disks, []string{"disk-1"}, true, true},
		"both disks of a mirror":           {disks, []string{"disk-1", "disk-2"}, false, true},
		"the only disk controller":         {disks, []string{"raid-1"}, false, true},
		"no supplies of its own":           {&Hardware{}, []string{"a"}, true, true},
		"nothing is known":                 {nil, []string{"a"}, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			failed := func(id string) bool { return slices.Contains(tc.failed, id) }
			assert.Equal(t, tc.runs, tc.h.Runs(failed, failed), "runs")
			assert.Equal(t, tc.powered, tc.h.Powered(failed, failed), "powered")
		})
	}
}

// Hardware says the same as the rest of the machine.
func TestHardwareAgreesWithTheMachine(t *testing.T) {
	check := func(t *testing.T, env *Environment) {
		for _, m := range env.Machines() {
			all := m.Hardware()
			require.NotEmpty(t, all)
			h := all[0]
			var ports, drives []string
			for _, p := range h.OfType(ComponentNetwork) {
				ports = append(ports, p.ID)
			}
			var bytes, memory int64
			for _, d := range h.OfType(ComponentPhysicalDisk) {
				drives, bytes = append(drives, d.Name), bytes+d.Bytes
			}
			for _, d := range h.OfType(ComponentMemory) {
				memory += d.Bytes
			}
			switch id := m.Identity.(type) {
			case *SystemIdentity:
				for _, i := range id.Interfaces {
					require.Contains(t, ports, i.Name)
				}
				for _, d := range h.OfType(ComponentPhysicalDisk) {
					require.Equal(t, int64(id.DiskGB)*1e9, d.Bytes)
				}
				require.GreaterOrEqual(t, memory, int64(id.MemoryMB)<<20, "the OS cannot see more than there is")
				require.NotEmpty(t, h.OfType(ComponentCPU))
			case *NetworkSystemIdentity:
				require.Len(t, ports, len(id.Interfaces)+1)
				require.Equal(t, id.Interfaces[0].Name, ports[0])
				require.Contains(t, ports, id.ManagementInterface.Name)
			case *StorageSystemIdentity:
				require.Len(t, h.OfType(ComponentDiskController), len(id.Controllers))
				require.Equal(t, id.Controllers[0].ID, h.OfType(ComponentDiskController)[0].Name)
				require.Len(t, drives, len(id.Drives))
				require.Equal(t, id.Drives[0].Slot, drives[0])
				require.InDelta(t, id.Drives[0].CapacityTB*1e12*float64(len(drives)), float64(bytes), 1e3)
				require.Contains(t, ports, id.ManagementInterface.Name)
				require.Len(t, ports, len(id.WWPN)+1)
			case *HCINodeIdentity:
				require.Len(t, h.OfType(ComponentCPU), 2)
				require.Len(t, drives, len(id.Drives))
				require.Equal(t, int64(id.MemoryGB)<<30, memory)
			case *ObjectStoreIdentity:
				require.Len(t, all, len(id.Nodes))
				total := int64(0)
				for _, n := range all {
					for _, d := range n.OfType(ComponentPhysicalDisk) {
						total += d.Bytes
					}
				}
				require.InDelta(t, id.Capacity.RawCapacityTB*1e12, float64(total), 1e3)
			case *BackupApplianceIdentity:
				require.InDelta(t, id.Capacity.RawCapacityTB*1e12, float64(bytes), 1e3)
			}
		}
		require.NoError(t, ValidateHardware(env))
	}
	fleets(t, check)
	check(t, everyModel(t, 3))
}

func TestSystemsHaveTheHardwareOfTheirHeight(t *testing.T) {
	seen := map[string]int{}
	fleets(t, func(t *testing.T, env *Environment) {
		for _, s := range env.Systems {
			seen[s.Hardware.Model]++
			switch s.Hardware.Model {
			case "":
				require.Equal(t, RoleWorkstation, s.Role)
				require.Empty(t, s.Hardware.ManagementController)
			case "PowerEdge R660":
				require.Equal(t, 1, s.Location.Units)
				require.Equal(t, "Dell", s.Hardware.Vendor)
				require.Equal(t, "iDRAC9", s.Hardware.ManagementController)
			case "PowerEdge R760":
				require.Equal(t, 2, s.Location.Units)
			case "ProLiant RL300 Gen11":
				require.Equal(t, ArchARM64, s.Arch)
				require.Empty(t, s.Hardware.OfType(ComponentDiskController), "it has no storage controllers")
			default:
				require.Equal(t, "Power S1022", s.Hardware.Model)
				require.Equal(t, ArchPPC64, s.Arch)
			}
		}
	})
	assert.Len(t, seen, 5)
}

// components lists every machine's hardware by the machine's ID.
func components(env *Environment) map[string][]*Hardware {
	out := map[string][]*Hardware{}
	for _, m := range env.Machines() {
		out[m.ID] = m.Hardware()
	}
	return out
}

func dropHardware(env *Environment) {
	for _, m := range env.Machines() {
		for _, h := range m.hardware() {
			*h = nil
		}
	}
}

func TestHardwareSeedDrivesOnlyTheHardware(t *testing.T) {
	seeds := sharedSeed(42)
	first, again := clockEnvironment(t, seeds, EnvironmentOpts{}), clockEnvironment(t, seeds, EnvironmentOpts{})
	assert.Equal(t, components(first), components(again))
	seeds.Hardware = 7
	other := clockEnvironment(t, seeds, EnvironmentOpts{})
	assert.NotEqual(t, components(first), components(other))
	dropHardware(first)
	dropHardware(other)
	assert.Equal(t, first, other)
}

// More machines change nothing in the others.
func TestHardwareSurvivesAGrowingFleet(t *testing.T) {
	small := components(clockEnvironment(t, sharedSeed(42), EnvironmentOpts{SystemCount: 30}))
	large := components(clockEnvironment(t, sharedSeed(42), EnvironmentOpts{SystemCount: 30, ObjectStoreCount: 3, EdgeGatewayCount: 5, RequiredHosts: []HostRequirement{{OS: OSAIX}, {OS: OSESXi}}}))
	require.Greater(t, len(large), len(small))
	for id, h := range small {
		require.NotEmpty(t, h, id)
		require.Equal(t, h, large[id], id)
	}
}

func TestValidateHardware(t *testing.T) {
	supply := func(id, feed string) Component {
		return Component{ID: id, Type: ComponentPowerSupply, Feed: feed}
	}
	for name, tc := range map[string]struct {
		h    Hardware
		want string
	}{
		"valid":            {Hardware{SuppliesNeeded: 1, Components: []Component{supply("psu-1", "feed-a"), {ID: "f", Type: ComponentFan, Parent: "psu-1"}}}, ""},
		"no ID":            {Hardware{Components: []Component{{Type: ComponentFan}}}, "no ID or no type"},
		"no type":          {Hardware{Components: []Component{{ID: "f"}}}, "no ID or no type"},
		"same ID":          {Hardware{Components: []Component{{ID: "f", Type: ComponentFan}, {ID: "f", Type: ComponentFan}}}, `"f" is there twice`},
		"no such parent":   {Hardware{Components: []Component{{ID: "f", Type: ComponentFan, Parent: "psu-9"}}}, `"psu-9"`},
		"own parent":       {Hardware{Components: []Component{{ID: "f", Type: ComponentFan, Parent: "f"}}}, `"f"`},
		"feed elsewhere":   {Hardware{SuppliesNeeded: 1, Components: []Component{supply("psu-1", "feed-c")}}, `"feed-c"`},
		"feed of nowhere":  {Hardware{SuppliesNeeded: 1, Components: []Component{supply("psu-1", "feed-b"), supply("psu-2", "nowhere")}}, `"nowhere"`},
		"too many needed":  {Hardware{SuppliesNeeded: 2, Components: []Component{supply("psu-1", "feed-a")}}, "needs 2 of 1"},
		"none needed":      {Hardware{Components: []Component{supply("psu-1", "feed-a")}}, "needs 0 of 1"},
		"negative needed":  {Hardware{SuppliesNeeded: -1}, "needs -1 of 0"},
		"negative watts":   {Hardware{MinWatts: -1}, "draws -1 to 0 W"},
		"less at full":     {Hardware{MinWatts: 9, MaxWatts: 3}, "draws 9 to 3 W"},
		"watts no number":  {Hardware{MinWatts: math.NaN(), MaxWatts: math.NaN()}, "draws NaN to NaN W"},
		"endless watts":    {Hardware{MaxWatts: math.Inf(1)}, "draws 0 to +Inf W"},
		"inlet the wrong":  {Hardware{InletMinCelsius: 9, InletMaxCelsius: 3}, "9 to 3 C"},
		"negative size":    {Hardware{Components: []Component{{ID: "d", Type: ComponentPhysicalDisk, Bytes: -1}}}, "negative"},
		"negative supply":  {Hardware{SuppliesNeeded: 1, Components: []Component{{ID: "d", Type: ComponentPowerSupply, Watts: -1}}}, "negative"},
		"negative voltage": {Hardware{Components: []Component{{ID: "d", Type: ComponentVoltage, Volts: -1}}}, "negative"},
	} {
		t.Run(name, func(t *testing.T) {
			at := PhysicalLocation{Site: "s", Room: "r", Row: "o", Rack: "k"}
			env := &Environment{
				Sites:   []*Site{{Name: "s", Rooms: []*Room{{Name: "r", Rows: []*Row{{Name: "o", Racks: []*Rack{{Name: "k", Units: 9, PowerFeeds: []string{"feed-a", "feed-b"}}}}}}}}},
				Systems: []*SystemIdentity{{Hostname: "web", Location: &at, Hardware: &tc.h}},
			}
			err := ValidateHardware(env)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, "system/web")
		})
	}
	t.Run("outside every rack", func(t *testing.T) {
		env := &Environment{Systems: []*SystemIdentity{{Hostname: "web", Hardware: &Hardware{SuppliesNeeded: 1, Components: []Component{supply("psu-1", "feed-a")}}}}}
		require.ErrorContains(t, ValidateHardware(env), `"feed-a", which is not in its rack`)
	})
	t.Run("same ID in two nodes", func(t *testing.T) {
		h := func() *Hardware { return &Hardware{Components: []Component{{ID: "f", Type: ComponentFan}}} }
		env := &Environment{ObjectStores: []*ObjectStoreIdentity{{Hostname: "o", Nodes: []ObjectStoreNode{{}, {Hardware: h()}, {Hardware: h()}}}}}
		require.ErrorContains(t, ValidateHardware(env), `"f" is there twice`)
	})
	for want, s := range map[string]SystemIdentity{
		"has -1 processors, want 0 to 8192":             {CPUCores: -1},
		"has 8193 processors, want 0 to 8192":           {CPUCores: 8193},
		"has -1 MB of memory, want 0 to 268435456":      {MemoryMB: -1},
		"has 268435457 MB of memory":                    {MemoryMB: 268435457},
		"has -1 GB of disk space, want 0 to 1073741824": {DiskGB: -1},
		"has 1073741825 GB of disk space":               {DiskGB: 1073741825},
	} {
		t.Run(want, func(t *testing.T) {
			s.Hostname = "web"
			require.ErrorContains(t, ValidateHardware(&Environment{Systems: []*SystemIdentity{&s}}), "system/web "+want)
		})
	}
	t.Run("the largest system", func(t *testing.T) {
		s := &SystemIdentity{Hostname: "web", CPUCores: 8192, MemoryMB: 268435456, DiskGB: 1073741824}
		require.NoError(t, ValidateHardware(&Environment{Systems: []*SystemIdentity{s}}))
	})
	t.Run("broken sites", func(t *testing.T) {
		require.Error(t, ValidateHardware(&Environment{Sites: []*Site{nil}}))
	})
}

func TestUnknownMachinesHaveNoHardware(t *testing.T) {
	assert.Empty(t, Machine{}.Hardware())
	assert.Empty(t, Machine{Identity: &SystemIdentity{}}.Hardware())
	var h *Hardware
	assert.Nil(t, h.Component("x"))
	assert.Empty(t, h.OfType(ComponentFan))
	assert.Nil(t, (&Hardware{}).Component("x"))

	env := &Environment{StorageSystems: []*StorageSystemIdentity{{Serial: "1", Model: "a model from another writer"}}, Sites: []*Site{nil}}
	assignHardware(env, 1)
	assert.Nil(t, env.StorageSystems[0].Hardware)
}

func TestValidatingHardwareTakesLinearTime(t *testing.T) {
	t.Run("components of a machine", func(t *testing.T) {
		scaletest.RequireLinear(t, 5000, func(components int) func() {
			h := &Hardware{}
			for i := range components {
				h.Components = append(h.Components, Component{ID: fmt.Sprintf("fan-%06d", i), Type: ComponentFan, Parent: "last"})
			}
			h.Components = append(h.Components, Component{ID: "last", Type: ComponentFan})
			env := &Environment{Systems: []*SystemIdentity{{Hostname: "web", Hardware: h}}}
			return func() { require.NoError(t, ValidateHardware(env)) }
		})
	})
	t.Run("machines and feeds of a rack", func(t *testing.T) {
		scaletest.RequireLinear(t, 5000, func(machines int) func() {
			rack := &Rack{Name: "k", Units: 9}
			env := &Environment{Sites: []*Site{{Name: "s", Rooms: []*Room{{Name: "r", Rows: []*Row{{Name: "o", Racks: []*Rack{rack}}}}}}}}
			for i := range machines {
				feed := fmt.Sprintf("feed-%06d", i)
				rack.PowerFeeds = append(rack.PowerFeeds, feed)
				env.Systems = append(env.Systems, &SystemIdentity{
					Hostname: fmt.Sprintf("web-%d", i), Location: &PhysicalLocation{Site: "s", Room: "r", Row: "o", Rack: "k"},
					Hardware: &Hardware{SuppliesNeeded: 1, Components: []Component{{ID: "psu", Type: ComponentPowerSupply, Feed: feed}}},
				})
			}
			return func() { require.NoError(t, ValidateHardware(env)) }
		})
	})
}

// One seed serves every kind of value, so each kind needs random numbers of its own.
// Otherwise the clock of a machine would tell how many power supplies it has.
func TestHardwareDoesNotFollowTheClocks(t *testing.T) {
	seeds := sharedSeed(1)
	same, machines := 0, 0
	for _, s := range clockEnvironment(t, seeds, EnvironmentOpts{SystemCount: 200}).Systems {
		if s.Hardware == nil || !modelHardware[s.Hardware.Model].optional {
			continue
		}
		r := seededRNG(seeds.ResolveSeed(IdentityTime), systemID(s.Hostname))
		machines++
		if (r.Intn(singleSupplyShare) == 0) == (len(s.Hardware.OfType(ComponentPowerSupply)) == 1) {
			same++
		}
	}
	require.Greater(t, machines, 20)
	require.Less(t, same, machines)
}

func TestMachineForFindsAMachineOfEachKind(t *testing.T) {
	env := everyModel(t, 1)
	for _, kind := range MachineKinds() {
		m, ok := env.MachineFor("hardware", 0, kind)
		require.True(t, ok, "%s", kind)
		require.Equal(t, kind, m.Kind)
		require.NotEmpty(t, m.Hardware())
		require.Contains(t, env.Machines(), m)
		again, _ := env.MachineFor("hardware", 0, kind)
		require.Equal(t, m, again)
		same, ok := env.MachineOf(m.Identity)
		require.True(t, ok)
		require.Equal(t, m, same)
	}
	first, _ := env.MachineFor("hardware", 0, KindStorageSystem)
	second, _ := env.MachineFor("hardware", 1, KindStorageSystem)
	require.NotEqual(t, first, second, "entries of one type get machines of their own")

	_, ok := (&Environment{Systems: []*SystemIdentity{{Hostname: "virtual"}}}).MachineFor("hardware", 0, KindSystem)
	require.False(t, ok, "a machine without hardware does not count")
	_, ok = env.MachineOf(&SystemIdentity{})
	require.False(t, ok)
}

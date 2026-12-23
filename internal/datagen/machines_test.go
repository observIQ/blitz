package datagen

import (
	"fmt"
	"math/rand"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// machineEnv builds a seeded environment with several machines of each of the
// kinds the machine_types seed drives.
func machineEnv(t *testing.T, seed int64) *Environment {
	t.Helper()
	seeds := NewSeedConfig()
	seeds.Shared = seed
	env, err := GenerateEnvironment(seeds, &EnvironmentOpts{
		DomainName:           "contoso.local",
		ObjectStoreCount:     4,
		BackupApplianceCount: 4,
		HCINodeCount:         6,
		MainframeCount:       4,
		EdgeGatewayCount:     4,
	})
	require.NoError(t, err)
	return env
}

func TestMachineTypeDefaultCounts(t *testing.T) {
	env, err := GenerateEnvironment(NewSeedConfig(), nil)
	require.NoError(t, err)
	assert.Len(t, env.ObjectStores, 1)
	assert.Len(t, env.BackupAppliances, 1)
	assert.Len(t, env.HCINodes, 3)
	assert.Len(t, env.Mainframes, 1)
	assert.Len(t, env.EdgeGateways, 2)
}

func TestMachineTypesAreReproducible(t *testing.T) {
	types := func(e *Environment) []any {
		return []any{e.ObjectStores, e.BackupAppliances, e.HCINodes, e.Mainframes, e.EdgeGateways}
	}
	a, b, other := machineEnv(t, 7), machineEnv(t, 7), machineEnv(t, 8)
	require.Len(t, a.ObjectStores, 4)
	assert.Equal(t, types(a), types(b))
	for i := range types(a) {
		assert.NotEqual(t, types(a)[i], types(other)[i])
	}
}

// Asking for more of one kind keeps the machines there were, and every other
// kind.
func TestCountsAreIndependent(t *testing.T) {
	seeds := NewSeedConfig()
	seeds.Shared = 3
	few, err := GenerateEnvironment(seeds, &EnvironmentOpts{ObjectStoreCount: 2})
	require.NoError(t, err)
	many, err := GenerateEnvironment(seeds, &EnvironmentOpts{ObjectStoreCount: 5})
	require.NoError(t, err)
	require.Len(t, many.ObjectStores, 5)
	assert.Equal(t, few.ObjectStores, many.ObjectStores[:2])
	assert.Equal(t, few.BackupAppliances, many.BackupAppliances)
	assert.Equal(t, few.HCINodes, many.HCINodes)
	assert.Equal(t, few.Mainframes, many.Mainframes)
	assert.Equal(t, few.EdgeGateways, many.EdgeGateways)
}

func TestMachineTypesSeedMovesOnlyMachineTypes(t *testing.T) {
	build := func(machineTypes int64) *Environment {
		seeds := NewSeedConfig()
		seeds.Shared, seeds.MachineTypes = 1, machineTypes
		env, err := GenerateEnvironment(seeds, nil)
		require.NoError(t, err)
		return env
	}
	a, b := build(5), build(6)
	require.NotEmpty(t, a.Mainframes)
	assert.NotEqual(t, a.Mainframes, b.Mainframes)
	assert.Equal(t, a.StorageSystems, b.StorageSystems)
	assert.Equal(t, a.NetworkSystems, b.NetworkSystems)
}

func TestMachineTypeIdentities(t *testing.T) {
	models := map[string]bool{}
	for seed := range int64(40) {
		env := machineEnv(t, seed)
		mgmt := netip.MustParsePrefix(managementNetwork(env.Networks).CIDR)
		names := map[string]bool{}
		check := func(host, fqdn, model string, iface *NetworkInterface, err error) {
			t.Helper()
			require.NoError(t, err, model)
			assert.Equal(t, host+".contoso.local", fqdn)
			assert.False(t, names[host], "hostname %s is used twice", host)
			names[host] = true
			models[model] = true
			require.NotNil(t, iface, model)
			assert.True(t, mgmt.Contains(netip.MustParseAddr(iface.IPv4)), "%s is outside %s", iface.IPv4, mgmt)
			assert.Equal(t, managementNetwork(env.Networks).ID, iface.SubnetID)
			assert.NotEmpty(t, iface.MACAddress)
		}
		for _, n := range env.NetworkSystems {
			names[n.Hostname] = true
		}
		for _, s := range env.Systems {
			names[s.Hostname] = true
		}
		require.Len(t, env.ObjectStores, 4)
		require.Len(t, env.BackupAppliances, 4)
		require.Len(t, env.HCINodes, 6)
		require.Len(t, env.Mainframes, 4)
		require.Len(t, env.EdgeGateways, 4)
		for _, o := range env.ObjectStores {
			check(o.Hostname, o.FQDN, o.Model, o.ManagementInterface, o.Validate())
			checkObjectStore(t, o)
		}
		for _, b := range env.BackupAppliances {
			check(b.Hostname, b.FQDN, b.Model, b.ManagementInterface, b.Validate())
			checkBackupAppliance(t, b)
		}
		for _, h := range env.HCINodes {
			check(h.Hostname, h.FQDN, h.Model, h.ManagementInterface, h.Validate())
			checkHCINode(t, h)
		}
		for _, m := range env.Mainframes {
			check(m.Hostname, m.FQDN, m.Model, m.ManagementInterface, m.Validate())
			checkMainframe(t, m)
		}
		for _, g := range env.EdgeGateways {
			check(g.Hostname, g.FQDN, g.Model, g.ManagementInterface, g.Validate())
			checkEdgeGateway(t, g)
		}
	}
	for _, model := range []string{
		"Slicestor 2212A",
		"DXi4800", "DXi9000", "DXi T10-60", "DXi T10-120", "DXi T10-240", "DXi T10-480",
		"HX220C-M5SX", "HX240C-M5SX", "HXAF240C-M5SX",
		"z15 T01", "z16 A01", "z16 A02",
		"IR1101-K9",
	} {
		assert.True(t, models[model], "no seed drew a %s", model)
	}
}

func checkObjectStore(t *testing.T, o *ObjectStoreIdentity) {
	t.Helper()
	assert.Equal(t, VendorIBM, o.Vendor)
	assert.Equal(t, FamilyClevOS, o.OS.Family)
	assert.Equal(t, "https://"+o.FQDN, o.S3Endpoint)
	assert.Empty(t, o.ManagementInterface.Name)
	assert.Positive(t, o.Buckets)
	assert.LessOrEqual(t, o.Buckets, 1000, "the limit for vaults")
	require.Len(t, o.Nodes, 12)
	for i, n := range o.Nodes {
		assert.Equal(t, fmt.Sprintf("node%02d", i+1), n.Name)
		assert.Equal(t, 12, n.Drives)
	}
	assert.Contains(t, []float64{4, 6, 8, 10}, o.Capacity.RawCapacityTB/144)
	assert.InDelta(t, o.Capacity.RawCapacityTB/2, o.Capacity.UsableCapacityTB, 0, "a 12/6/8 code stores two bytes per byte")
	assert.InDelta(t, o.Capacity.UsableCapacityTB, o.Capacity.EffectiveCapacityTB, 0)
	assert.InDelta(t, 1, o.Capacity.DataReductionRatio, 0)
}

func checkBackupAppliance(t *testing.T, b *BackupApplianceIdentity) {
	t.Helper()
	want := map[string]struct {
		min, max float64
		step     int     // between licensed capacities
		raw      float64 // 0: not published
	}{
		"DXi4800":     {8, 315, 1, 0},
		"DXi9000":     {51, 1020, 51, 0},
		"DXi T10-60":  {15, 60, 15, 92.16},
		"DXi T10-120": {30, 120, 15, 153.6},
		"DXi T10-240": {60, 240, 15, 307.2},
		"DXi T10-480": {120, 480, 15, 614.4},
	}[b.Model]
	usable := b.Capacity.UsableCapacityTB
	assert.GreaterOrEqual(t, usable, want.min, b.Model)
	assert.LessOrEqual(t, usable, want.max, b.Model)
	assert.Zero(t, int(usable)%want.step, "%s has no %g TB license", b.Model, usable)
	if b.Model == "DXi4800" {
		assert.Contains(t, []float64{8, 11, 16, 27, 45, 63, 81, 99, 117, 135, 153, 171, 189, 207, 225, 243, 261, 279, 297, 315}, usable)
	}
	assert.InDelta(t, want.raw, b.Capacity.RawCapacityTB, 1e-9, b.Model)
	assert.GreaterOrEqual(t, b.Capacity.DataReductionRatio, 10.0)
	assert.LessOrEqual(t, b.Capacity.DataReductionRatio, 50.0)
	assert.InDelta(t, usable*b.Capacity.DataReductionRatio, b.Capacity.EffectiveCapacityTB, 1e-9)
	assert.Equal(t, VendorQuantum, b.Vendor)
	assert.Equal(t, FamilyDXi, b.OS.Family)
	assert.Equal(t, []string{"nfs", "smb", "ost", "vtl"}, b.Protocols)
	assert.Equal(t, "eth0", b.ManagementInterface.Name)
	assert.Regexp(t, `^SV2[45]`+week+`BVX\d{5}$`, b.Serial)
}

// week matches the week of a manufacturing date in a serial number.
const week = `(0[1-9]|[1-4]\d|5[0-2])`

func checkHCINode(t *testing.T, h *HCINodeIdentity) {
	t.Helper()
	assert.Equal(t, VendorCisco, h.Vendor)
	assert.Equal(t, FamilyHXDP, h.OS.Family)
	assert.Equal(t, OSESXi, h.Hypervisor.Type)
	assert.Equal(t, map[string]string{
		"5.5(2b)": "8.0.3 24280767",
		"5.5(2a)": "8.0.3 24022510",
		"5.0(2d)": "7.0.3 23794027",
	}[h.OS.Version], h.Hypervisor.Version+" "+h.Hypervisor.BuildID, "%s runs on one hypervisor release", h.OS)
	assert.Regexp(t, `^WZJ(19|2[0-2])`+week+`[0-9A-Z]{4}$`, h.Serial)
	assert.Equal(t, "vmk0", h.ManagementInterface.Name)
	assert.Contains(t, []int{32, 36, 40, 44, 48, 56}, h.CPUCores)
	assert.Contains(t, []int{192, 384, 768, 1536}, h.MemoryGB)

	want := map[string]struct {
		firstBay, maxDrives int
		drives              map[string]float64
	}{
		"HX220C-M5SX":   {3, 8, map[string]float64{"HX-HD12TB10K12N": 1.2, "HX-HD18TB10K4KN": 1.8, "HX-HD24TB10K4KN": 2.4}},
		"HX240C-M5SX":   {2, 23, map[string]float64{"HX-HD12TB10K12N": 1.2, "HX-HD18TB10K4KN": 1.8, "HX-HD24TB10K4KN": 2.4}},
		"HXAF240C-M5SX": {2, 23, map[string]float64{"HX-SD960G6S1X-EV": 0.96, "HX-SD19T6S1X-EV": 1.9, "HX-SD38T6S1X-EV": 3.8, "HX-SD76T6S1X-EV": 7.6}},
	}[h.Model]
	assert.GreaterOrEqual(t, len(h.Drives), 6)
	assert.LessOrEqual(t, len(h.Drives), want.maxDrives, h.Model)
	for i, d := range h.Drives {
		assert.Equal(t, fmt.Sprint(want.firstBay+i), d.Slot, h.Model)
		assert.Equal(t, h.Drives[0].Model, d.Model)
		assert.InDelta(t, want.drives[d.Model], d.CapacityTB, 0, "%s in a %s", d.Model, h.Model)
		assert.Equal(t, strings.HasPrefix(d.Model, "HX-SD"), d.Type == "ssd")
		assert.Empty(t, d.Serial)
	}
}

func checkMainframe(t *testing.T, m *MainframeIdentity) {
	t.Helper()
	assert.Equal(t, VendorIBM, m.Vendor)
	want := map[string]struct {
		machineType              string
		maxCPs, maxZIIPs, maxPUs int
		maxMemory                int
		offered, notOffered      []int
	}{
		"z15 T01": {"8561", 34, 22, 34, 7936, []int{512, 768, 896, 7936}, []int{4096, 800, 2176}},
		"z16 A01": {"3931", 39, 38, 39, 9984, []int{512, 768, 896, 9984}, []int{4096, 800, 2176}},
		"z16 A02": {"3932", 6, 67, 68, 16224, []int{512, 544, 608, 864, 2400, 16224}, []int{1024, 2048, 4096}},
	}[m.Model]
	assert.Equal(t, want.machineType, m.MachineType)
	assert.Positive(t, m.CPs)
	assert.LessOrEqual(t, m.CPs, want.maxCPs, m.Model)
	assert.LessOrEqual(t, m.ZIIPs, want.maxZIIPs, m.Model)
	assert.LessOrEqual(t, m.CPs+m.ZIIPs+m.IFLs, want.maxPUs, m.Model)
	if m.Model == "z15 T01" {
		assert.LessOrEqual(t, m.ZIIPs, 2*m.CPs, "the z15 allows two zIIPs per CP")
	}
	i := slices.IndexFunc(mainframeModels, func(s mainframeSpec) bool { return s.model == m.Model })
	offered := mainframeModels[i].memorySizes()
	assert.Contains(t, offered, m.MemoryGB)
	assert.Equal(t, 512, offered[0])
	assert.Equal(t, want.maxMemory, offered[len(offered)-1])
	assert.Subset(t, offered, want.offered)
	for _, size := range want.notOffered {
		assert.NotContains(t, offered, size, m.Model)
	}
	assert.Regexp(t, `^0{7}[0-9A-F]{5}$`, m.Serial)
	assert.Empty(t, m.ManagementInterface.Name)
	form := `^7\d\d$`
	if m.Model == "z16 A02" {
		form = `^[A-Z]0[1-6]$`
	}
	assert.Regexp(t, form, m.CapacityModel)
	assert.Equal(t, fmt.Sprintf("%02d", m.CPs), m.CapacityModel[1:], "the capacity identifier ends in the number of CPs")
	memory, vm := 0, false
	for _, l := range m.LPARs {
		memory += l.MemoryGB
		assert.Positive(t, l.MemoryGB)
		assert.Zero(t, l.MemoryGB%64)
		assert.Positive(t, l.LogicalProcessors)
		assert.Regexp(t, regexp.MustCompile(`^[A-Z][A-Z0-9]{0,7}$`), l.Name)
		if l.OS.Family == FamilyZVM {
			vm = true
			assert.LessOrEqual(t, l.LogicalProcessors, m.IFLs)
			assert.LessOrEqual(t, l.MemoryGB, 4096, "z/VM uses at most 4 TB")
		} else {
			assert.LessOrEqual(t, l.LogicalProcessors, m.CPs)
		}
	}
	assert.LessOrEqual(t, memory, m.MemoryGB)
	assert.Equal(t, m.IFLs > 0, vm, "z/VM runs on IFLs")
	assert.Regexp(t, `^PLEX[0-9A-Z]{2,3}$`, m.Sysplex)
}

func checkEdgeGateway(t *testing.T, g *EdgeGatewayIdentity) {
	t.Helper()
	assert.Contains(t, []string{"ethernet", "lte"}, g.Uplink)
	assert.Equal(t, VendorCisco, g.Vendor)
	assert.Equal(t, FamilyIOSXE, g.OS.Family)
	assert.Regexp(t, `^FCW2[2-5]`+week+`[0-9A-Z]{4}$`, g.Serial)
	assert.Equal(t, "GigabitEthernet0/0/0", g.ManagementInterface.Name)
	assert.Equal(t, []string{"dnp3", "iec-101", "iec-104"}, g.Protocols)
}

// The nodes of one cluster are the same hardware and run the same release.
func TestHCIClusters(t *testing.T) {
	for seed := range int64(20) {
		seeds := NewSeedConfig()
		seeds.Shared = seed
		env, err := GenerateEnvironment(seeds, &EnvironmentOpts{HCINodeCount: 33})
		require.NoError(t, err)
		clusters := map[string][]*HCINodeIdentity{}
		for _, h := range env.HCINodes {
			clusters[h.ClusterName] = append(clusters[h.ClusterName], h)
		}
		require.Len(t, clusters, 2, "a cluster holds at most 32 nodes")
		for name, nodes := range clusters {
			assert.GreaterOrEqual(t, len(nodes), 16, "nodes are spread evenly")
			first := nodes[0]
			serials := map[string]bool{}
			for _, h := range nodes {
				assert.Equal(t, first.Model, h.Model, name)
				assert.Equal(t, first.OS, h.OS, name)
				assert.Equal(t, first.CPUCores, h.CPUCores, name)
				assert.Equal(t, first.MemoryGB, h.MemoryGB, name)
				assert.Equal(t, first.Drives, h.Drives, name)
				serials[h.Serial] = true
			}
			assert.Len(t, serials, len(nodes))
		}
	}
}

func TestMachineTypeValidate(t *testing.T) {
	env := machineEnv(t, 1)
	require.NotEmpty(t, env.ObjectStores)
	require.NotEmpty(t, env.BackupAppliances)
	require.NotEmpty(t, env.HCINodes)
	require.NotEmpty(t, env.Mainframes)
	require.NotEmpty(t, env.EdgeGateways)
	type validator interface{ Validate() error }
	object := func(change func(*ObjectStoreIdentity)) validator {
		v := *env.ObjectStores[0]
		change(&v)
		return &v
	}
	backup := func(change func(*BackupApplianceIdentity)) validator {
		v := *env.BackupAppliances[0]
		change(&v)
		return &v
	}
	hci := func(change func(*HCINodeIdentity)) validator {
		v := *env.HCINodes[0]
		change(&v)
		return &v
	}
	mainframe := func(change func(*MainframeIdentity)) validator {
		v := *env.Mainframes[0]
		v.LPARs = slices.Clone(v.LPARs)
		change(&v)
		return &v
	}
	edge := func(change func(*EdgeGatewayIdentity)) validator {
		v := *env.EdgeGateways[0]
		change(&v)
		return &v
	}
	for name, tc := range map[string]struct {
		v    validator
		want string
	}{
		"object store without a vendor":     {object(func(o *ObjectStoreIdentity) { o.Vendor = "" }), "vendor"},
		"object store without a model":      {object(func(o *ObjectStoreIdentity) { o.Model = "" }), "model"},
		"backup appliance without a serial": {backup(func(b *BackupApplianceIdentity) { b.Serial = "" }), "serial"},
		"hci node without a serial":         {hci(func(h *HCINodeIdentity) { h.Serial = "" }), "serial"},
		"edge gateway without a serial":     {edge(func(g *EdgeGatewayIdentity) { g.Serial = "" }), "serial"},
		"backup appliance over its raw capacity": {backup(func(b *BackupApplianceIdentity) {
			b.Capacity = StorageCapacity{RawCapacityTB: 1, UsableCapacityTB: 2, EffectiveCapacityTB: 2}
		}), "capacity"},
		"backup appliance with less effective than usable capacity": {backup(func(b *BackupApplianceIdentity) {
			b.Capacity = StorageCapacity{RawCapacityTB: 3, UsableCapacityTB: 2, EffectiveCapacityTB: 1}
		}), "capacity"},
		"object store without an OS":        {object(func(o *ObjectStoreIdentity) { o.OS = nil }), "nil OS"},
		"object store with another OS":      {object(func(o *ObjectStoreIdentity) { o.OS = &ApplianceOS{VendorCisco, FamilyClevOS, "3.10.0.141"} }), "must have vendor"},
		"object store without management":   {object(func(o *ObjectStoreIdentity) { o.ManagementInterface = nil }), "management interface"},
		"object store without nodes":        {object(func(o *ObjectStoreIdentity) { o.Nodes = nil }), "no nodes"},
		"object store without an endpoint":  {object(func(o *ObjectStoreIdentity) { o.S3Endpoint = "" }), "S3 endpoint"},
		"object store without capacity":     {object(func(o *ObjectStoreIdentity) { o.Capacity = StorageCapacity{} }), "capacity"},
		"backup appliance without a vendor": {backup(func(b *BackupApplianceIdentity) { b.Vendor = "" }), "vendor"},
		"backup appliance without an OS":    {backup(func(b *BackupApplianceIdentity) { b.OS = nil }), "nil OS"},
		"hci node without an OS":            {hci(func(h *HCINodeIdentity) { h.OS = nil }), "nil OS"},
		"edge gateway without an OS":        {edge(func(g *EdgeGatewayIdentity) { g.OS = nil }), "nil OS"},
		"backup appliance without protocol": {backup(func(b *BackupApplianceIdentity) { b.Protocols = nil }), "no protocols"},
		"backup appliance without capacity": {backup(func(b *BackupApplianceIdentity) { b.Capacity = StorageCapacity{} }), "capacity"},
		"hci node without a vendor":         {hci(func(h *HCINodeIdentity) { h.Vendor = "" }), "vendor"},
		"hci node without a cluster":        {hci(func(h *HCINodeIdentity) { h.ClusterName = "" }), "no cluster"},
		"hci node without a hypervisor":     {hci(func(h *HCINodeIdentity) { h.Hypervisor = OSInfo{} }), "no hypervisor"},
		"hci node without drives":           {hci(func(h *HCINodeIdentity) { h.Drives = nil }), "no drives"},
		"mainframe without a vendor":        {mainframe(func(m *MainframeIdentity) { m.Vendor = "" }), "vendor"},
		"mainframe without a model":         {mainframe(func(m *MainframeIdentity) { m.Model = "" }), "model"},
		"mainframe without a serial":        {mainframe(func(m *MainframeIdentity) { m.Serial = "" }), "serial"},
		"mainframe without management":      {mainframe(func(m *MainframeIdentity) { m.ManagementInterface = nil }), "management interface"},
		"mainframe without partitions":      {mainframe(func(m *MainframeIdentity) { m.LPARs = nil }), "no partitions"},
		"partition without an OS":           {mainframe(func(m *MainframeIdentity) { m.LPARs[0].OS = nil }), "nil OS"},
		"partition with an invalid OS":      {mainframe(func(m *MainframeIdentity) { m.LPARs[0].OS = &ApplianceOS{} }), "must not be empty"},
		"partitions over the memory":        {mainframe(func(m *MainframeIdentity) { m.MemoryGB = 1 }), "memory"},
		"edge gateway without a vendor":     {edge(func(g *EdgeGatewayIdentity) { g.Vendor = "" }), "vendor"},
		"edge gateway without protocols":    {edge(func(g *EdgeGatewayIdentity) { g.Protocols = nil }), "no protocols"},
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, tc.v.Validate(), tc.want)
		})
	}
}

// Partitions of different mainframes have the same names, so a shared sysplex would have
// one name twice.
func TestEveryMainframeHasItsOwnSysplex(t *testing.T) {
	for seed := range int64(50) {
		seeds := NewSeedConfig()
		seeds.Shared = seed
		env, err := GenerateEnvironment(seeds, &EnvironmentOpts{MainframeCount: 150})
		require.NoError(t, err)
		used := map[string]bool{}
		for _, m := range env.Mainframes {
			require.False(t, used[m.Sysplex], "seed %d: %s twice", seed, m.Sysplex)
			used[m.Sysplex] = true
			require.Regexp(t, `^PLEX[0-9A-Z]{2,3}$`, m.Sysplex)
		}
	}
}

func TestSysplexNames(t *testing.T) {
	b := &machineBuilder{r: rand.New(rand.NewSource(1)), names: map[string]int{"PLEX100": 1}} // #nosec G404 -- test
	used := map[string]bool{"PLEX100": true}
	for range 12_000 {
		name := b.sysplex()
		require.False(t, used[name], "%s twice", name)
		used[name] = true
		require.Regexp(t, `^PLEX[0-9A-Z]{2,4}$`, name, "at most 8 characters")
	}
}

func TestMachinesListsEveryMachineOnce(t *testing.T) {
	env := machineEnv(t, 11)
	machines := env.Machines()
	require.Len(t, machines, len(env.Systems)+len(env.StorageSystems)+len(env.NetworkSystems)+
		len(env.ObjectStores)+len(env.BackupAppliances)+len(env.HCINodes)+len(env.Mainframes)+len(env.EdgeGateways))

	ids := map[string]bool{}
	count := map[MachineKind]int{}
	for _, m := range machines {
		assert.False(t, ids[m.ID], "%s is used twice", m.ID)
		ids[m.ID] = true
		assert.True(t, strings.HasPrefix(m.ID, string(m.Kind)+"/"), m.ID)
		count[m.Kind]++
		switch v := m.Identity.(type) {
		case *SystemIdentity:
			assert.Equal(t, KindSystem, m.Kind)
			assert.Equal(t, "system/"+v.Hostname, m.ID)
		case *StorageSystemIdentity:
			assert.Equal(t, KindStorageSystem, m.Kind)
			assert.Equal(t, "storage_system/"+v.Serial, m.ID)
		case *NetworkSystemIdentity:
			assert.Equal(t, KindNetworkSystem, m.Kind)
			assert.Equal(t, "network_system/"+v.Hostname, m.ID)
		case *ObjectStoreIdentity:
			assert.Equal(t, KindObjectStore, m.Kind)
			assert.Equal(t, "object_store/"+v.Hostname, m.ID)
		case *BackupApplianceIdentity:
			assert.Equal(t, KindBackupAppliance, m.Kind)
			assert.Equal(t, "backup_appliance/"+v.Hostname, m.ID)
		case *HCINodeIdentity:
			assert.Equal(t, KindHCINode, m.Kind)
			assert.Equal(t, "hci_node/"+v.Hostname, m.ID)
		case *MainframeIdentity:
			assert.Equal(t, KindMainframe, m.Kind)
			assert.Equal(t, "mainframe/"+v.Hostname, m.ID)
		case *EdgeGatewayIdentity:
			assert.Equal(t, KindEdgeGateway, m.Kind)
			assert.Equal(t, "edge_gateway/"+v.Hostname, m.ID)
		default:
			t.Errorf("unexpected identity %T", v)
		}
	}
	assert.Len(t, count, 8)

	again := machineEnv(t, 11).Machines()
	for i := range machines {
		assert.Equal(t, machines[i].ID, again[i].ID)
	}
	assert.Same(t, env.Systems[0], machines[0].Identity)
}

// Storage arrays have no hostname and their random serials could repeat, as
// could names in a hand-built environment.
func TestMachineIDsStayUniqueWhenNamesRepeat(t *testing.T) {
	env := &Environment{StorageSystems: []*StorageSystemIdentity{{Serial: "A"}, {Serial: "A#2"}, {Serial: "A"}, {Serial: "A"}}}
	var ids []string
	for _, m := range env.Machines() {
		ids = append(ids, m.ID)
	}
	assert.Equal(t, []string{"storage_system/A", "storage_system/A#2", "storage_system/A#3", "storage_system/A#4"}, ids)
}

// Other instances and the user's own notes refer to machines by ID, so repeated names
// always get the same ones: each takes the first number that is free.
func TestIDsOfRepeatedNames(t *testing.T) {
	firstFree := func(names []string) []string {
		var ids []string
		for _, name := range names {
			id := "hci_node/" + name
			for n := 2; slices.Contains(ids, id); n++ {
				id = fmt.Sprintf("hci_node/%s#%d", name, n)
			}
			ids = append(ids, id)
		}
		return ids
	}
	idsOf := func(names []string) []string {
		env := &Environment{}
		for _, name := range names {
			env.HCINodes = append(env.HCINodes, &HCINodeIdentity{Hostname: name})
		}
		var ids []string
		for _, m := range env.Machines() {
			ids = append(ids, m.ID)
		}
		return ids
	}

	require.Equal(t, []string{"hci_node/a#2", "hci_node/a", "hci_node/a#3", "hci_node/a#2#2", "hci_node/a#4"}, idsOf([]string{"a#2", "a", "a", "a#2", "a"}))
	names := []string{"", "a", "a#2", "a#3", "a#5", "a#02", "a#2#2", "#2"}
	r := rand.New(rand.NewSource(1))
	for range 2000 {
		var draw []string
		for range 1 + r.Intn(20) {
			draw = append(draw, names[r.Intn(len(names))])
		}
		require.Equal(t, firstFree(draw), idsOf(draw), "names %q", draw)
	}
}

// The environment can come from another process, with one name for all machines.
func TestIDsOfRepeatedNamesTakeLinearTime(t *testing.T) {
	env := &Environment{}
	for range 1000 {
		env.HCINodes = append(env.HCINodes, &HCINodeIdentity{Hostname: "node"})
	}
	// Each number that is tried takes a new string.
	require.Less(t, testing.AllocsPerRun(1, func() { env.Machines() }), 10.0*float64(len(env.HCINodes)))
}

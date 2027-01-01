package datagen

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strconv"
)

// The values below are assumptions, not published ones. docs/environment.md
// lists them.
const (
	// singleSupplyShare is one in how many machines of a model with an optional
	// second power supply comes without it.
	singleSupplyShare = 5
	// alletraSuppliesNeeded is how many of the four supplies of an Alletra 6010 or
	// 6030 carry it. HPE says that they are redundant, and connects two to each feed.
	alletraSuppliesNeeded = 2
	// A machine without a published draw takes this share of what the supplies
	// that it needs deliver, at full load.
	assumedMaxPercent = 75
	// A machine without a published idle or typical draw takes one part in this
	// many of its highest. HPE's StoreOnce 3660 and 5260 idle at about a third.
	assumedIdleDivisor = 3
	// feedVolts is the voltage of the power feeds. Every supply here takes it.
	feedVolts = 230
	// coresPerSocket is up to how many cores a system has one processor.
	coresPerSocket = 32
	// Memory modules: the smallest that the server vendors sell, and one for
	// workstations.
	serverModuleGiB      = 16
	workstationModuleGiB = 8
)

// hardwareSpec is what every machine of a model is built from. Watts of 0
// are not published. It covers the main enclosure, not the drive shelves next to it. Only the
// draw of a StoreOnce is that of its base configuration, which has the smallest capacity.
type hardwareSpec struct {
	supplies int  // of the full configuration
	optional bool // sold with half of the supplies too
	needed   int
	watts    int    // of one supply
	supply   string // its model

	supplyFans bool // each supply has a fan of its own
	fans       int  // in the chassis, 0 for none or not published

	minWatts, maxWatts float64 // the lower one is idle, or typical where that is published
	inletMin, inletMax int     // both 0 when not published

	management string
}

// modelHardware is the hardware of each model, from the vendors. The table in
// docs/environment.md repeats all of it, and TestTheDocsHaveTheHardwareOfEachModel
// compares the two. A new model needs an entry.
var modelHardware = map[string]hardwareSpec{
	"PowerEdge R660":       {supplies: 2, needed: 1, watts: 800, fans: 8, inletMin: 10, inletMax: 35, management: "iDRAC9"},
	"PowerEdge R760":       {supplies: 2, optional: true, needed: 1, watts: 800, fans: 6, inletMin: 10, inletMax: 35, management: "iDRAC9"},
	"ProLiant RL300 Gen11": {supplies: 2, optional: true, needed: 1, watts: 800, fans: 7, inletMin: 10, inletMax: 35, management: "iLO 6"},
	// IBM measures up to 2240 W, and one 2000 W supply has to be enough.
	"Power S1022": {supplies: 2, needed: 1, watts: 2000, maxWatts: 2000, inletMin: 5, inletMax: 40, management: "eBMC"},

	"Nimble HF20":  {supplies: 2, needed: 1, watts: 1200, maxWatts: 750, inletMin: 10, inletMax: 35},
	"Nimble HF40":  {supplies: 2, needed: 1, watts: 1200, maxWatts: 850, inletMin: 10, inletMax: 35},
	"Nimble AF40":  {supplies: 2, needed: 1, watts: 1200, maxWatts: 800, inletMin: 10, inletMax: 35},
	"Nimble AF80":  {supplies: 2, needed: 1, watts: 1200, maxWatts: 1200, inletMin: 10, inletMax: 35},
	"3PAR 8200":    {supplies: 2, needed: 1, watts: 764, supplyFans: true, inletMin: 5, inletMax: 40},
	"3PAR 8440":    {supplies: 2, needed: 1, watts: 764, supplyFans: true, inletMin: 5, inletMax: 40},
	"3PAR 9450":    {supplies: 2, needed: 1, inletMin: 5, inletMax: 35},
	"Alletra 6010": {supplies: 4, needed: alletraSuppliesNeeded, watts: 800, maxWatts: 1118, inletMin: 10, inletMax: 35},
	"Alletra 6030": {supplies: 4, needed: alletraSuppliesNeeded, watts: 1600, maxWatts: 1478, inletMin: 10, inletMax: 35},

	"Alletra MP B10000": {supplies: 2, needed: 1, watts: 1600, inletMin: 5, inletMax: 35},
	// Two enclosures without drives, one with two controllers and one with the third. HPE
	// gives 780 and 1072 W for the first and nothing for the other, which counts as half.
	"Alletra MP X10000": {supplies: 4, needed: 2, watts: 1600, minWatts: 1170, maxWatts: 1608, inletMin: 5, inletMax: 35},
	// With 56 TB usable, all in the server.
	"StoreOnce 3660": {supplies: 2, needed: 1, minWatts: 270, maxWatts: 804, inletMin: 10, inletMax: 35, management: "iLO"},
	// With 144 TB usable: the server, which has no drives for data, and one shelf.
	"StoreOnce 5260": {supplies: 2, needed: 1, minWatts: 500, maxWatts: 1452, inletMin: 10, inletMax: 35, management: "iLO"},

	"Catalyst 9300-48P":   {supplies: 2, optional: true, needed: 1, watts: 715, supply: "PWR-C1-715WAC-P", fans: 3, inletMin: -5, inletMax: 45},
	"Catalyst 9500-48Y4C": {supplies: 2, optional: true, needed: 1, watts: 650, supplyFans: true, fans: 4, maxWatts: 544, inletMax: 40},
	"Nexus 9336C-FX2":     {supplies: 2, needed: 1, watts: 1100, fans: 6, minWatts: 337, maxWatts: 719, inletMax: 40},
	// The data sheet names supplies of 750 W and of 1100 W.
	"Catalyst 9800-40 WLC": {supplies: 2, optional: true, needed: 1, maxWatts: 381, inletMax: 40},
	"DCS-7050SX3-48YC8":    {supplies: 2, needed: 1, watts: 500, fans: 2, minWatts: 124, maxWatts: 301, inletMax: 40},
	"DCS-7280SR3-48YC8":    {supplies: 2, needed: 1, watts: 500, supply: "PWR-511", fans: 2, minWatts: 154, maxWatts: 324, inletMax: 40},
	"EX4300-48T":           {supplies: 2, optional: true, needed: 1, watts: 350, supplyFans: true, fans: 2, inletMax: 45},
	"SRX1500":              {supplies: 2, optional: true, needed: 1, watts: 400, supplyFans: true, fans: 4, minWatts: 150, maxWatts: 180, inletMax: 40},
	"MX240":                {supplies: 2, needed: 1, watts: 2050, supplyFans: true, fans: 3, inletMax: 40},
	"BIG-IP i5800":         {supplies: 2, optional: true, needed: 1, watts: 650, minWatts: 265, maxWatts: 330, inletMax: 40},
	"PA-3220":              {supplies: 2, needed: 1, watts: 650, fans: 3, minWatts: 195, maxWatts: 240, inletMax: 50},
	"FortiGate 100F":       {supplies: 2, needed: 1, fans: 2, minWatts: 26.5, maxWatts: 29.5, inletMax: 40},

	"Slicestor 2212A": {supplies: 2, needed: 1, watts: 750, maxWatts: 320, inletMin: 10, inletMax: 35, management: "BMC"},
	"HX220C-M5SX":     {supplies: 2, optional: true, needed: 1, watts: 770, fans: 7, inletMin: 10, inletMax: 35, management: "CIMC"},
	"HX240C-M5SX":     {supplies: 2, optional: true, needed: 1, watts: 1050, fans: 6, inletMin: 10, inletMax: 35, management: "CIMC"},
	"HXAF240C-M5SX":   {supplies: 2, optional: true, needed: 1, watts: 1050, fans: 6, inletMin: 10, inletMax: 35, management: "CIMC"},

	"DXi4800":     {supplies: 2, needed: 1, maxWatts: 457, inletMin: 10, inletMax: 35},
	"DXi9000":     {supplies: 2, needed: 1, watts: 1500, maxWatts: 635, inletMin: 10, inletMax: 35, management: "iDRAC"},
	"DXi T10-60":  {supplies: 2, needed: 1, maxWatts: 613, inletMin: 10, inletMax: 35},
	"DXi T10-120": {supplies: 2, needed: 1, maxWatts: 670, inletMin: 10, inletMax: 35},
	"DXi T10-240": {supplies: 2, needed: 1, maxWatts: 680, inletMin: 10, inletMax: 35},
	"DXi T10-480": {supplies: 2, needed: 1, maxWatts: 690, inletMin: 10, inletMax: 35},

	// One processor drawer. It loses nothing with one of a pair of power
	// distribution units, which is half of its supplies.
	"z15 T01": {supplies: 4, needed: 2, supplyFans: true, fans: 5, inletMin: 5, inletMax: 40, management: "Support Element"},
	"z16 A01": {supplies: 4, needed: 2, supplyFans: true, fans: 5, inletMin: 5, inletMax: 40, management: "Support Element"},
	"z16 A02": {supplies: 4, needed: 2, watts: 2000, supplyFans: true, fans: 5, inletMin: 5, inletMax: 40, management: "Support Element"},

	// Runs on direct current, without a supply of its own.
	"IR1101-K9": {minWatts: 6.6, maxWatts: 12, inletMin: -40, inletMax: 60},
}

// workstationHardware is an assumption: nothing says what a workstation is.
var workstationHardware = hardwareSpec{supplies: 1, needed: 1}

// serverModel returns the vendor and model of a server, by the height that
// serverUnits gave it.
func serverModel(arch Arch, units int) (vendor, model string) {
	switch {
	case arch == ArchARM64:
		return "HPE", "ProLiant RL300 Gen11"
	case arch == ArchPPC64:
		return "IBM", "Power S1022"
	case units == 1:
		return "Dell", "PowerEdge R660"
	default:
		return "Dell", "PowerEdge R760"
	}
}

// assignHardware gives every machine of env its hardware. Each machine has its
// own RNG, so that a machine more or less changes nothing in the others. The purpose is
// part of its seed, since the clocks use the ID alone.
func assignHardware(env *Environment, seed int64) {
	layout, err := NewPhysicalLayout(env)
	if err != nil {
		layout = &PhysicalLayout{} // Safety net: generated places are valid.
	}
	for _, m := range env.Machines() {
		b := &hardwareBuilder{r: seededRNG(seed, "hardware/"+m.ID), feeds: layout.PowerFeeds(m.placeOf(0))}
		switch id := m.Identity.(type) {
		case *SystemIdentity:
			id.Hardware = b.system(id)
		case *StorageSystemIdentity:
			id.Hardware = b.storage(id)
		case *NetworkSystemIdentity:
			id.Hardware = b.model(id.Model, func() {
				for i := range id.Interfaces {
					b.port(&id.Interfaces[i])
				}
				b.port(id.ManagementInterface)
			})
		case *ObjectStoreIdentity:
			drives := 0
			for _, n := range id.Nodes {
				drives += n.Drives
			}
			for i := range id.Nodes {
				n := &id.Nodes[i]
				b.feeds, b.prefix = layout.PowerFeeds(m.placeOf(i)), n.Name+"/"
				n.Hardware = b.model(id.Model, func() {
					b.add(Component{ID: "raid-1", Type: ComponentDiskController})
					for d := range n.Drives {
						b.add(Component{ID: fmt.Sprintf("disk-%d", d+1), Type: ComponentPhysicalDisk, Bytes: terabytes(id.Capacity.RawCapacityTB / float64(drives))})
					}
					// The two that hold the operating system.
					b.add(Component{ID: "os-disk-1", Type: ComponentPhysicalDisk})
					b.add(Component{ID: "os-disk-2", Type: ComponentPhysicalDisk})
				})
			}
		case *BackupApplianceIdentity:
			id.Hardware = b.model(id.Model, func() {
				for _, spec := range backupApplianceModels {
					if spec.model != id.Model {
						continue
					}
					for d := range spec.disks {
						b.add(Component{ID: fmt.Sprintf("disk-%d", d+1), Type: ComponentPhysicalDisk, Bytes: terabytes(spec.diskTB)})
					}
				}
				b.port(id.ManagementInterface)
			})
		case *HCINodeIdentity:
			id.Hardware = b.model(id.Model, func() {
				b.processors(2)
				b.memory(hciModules(id.MemoryGB), int64(id.MemoryGB)<<30)
				b.drives(id.Drives)
				b.port(id.ManagementInterface)
			})
		case *MainframeIdentity:
			id.Hardware = b.model(id.Model, func() { b.port(id.ManagementInterface) })
		case *EdgeGatewayIdentity:
			id.Hardware = b.model(id.Model, func() { b.port(id.ManagementInterface) })
		}
	}
}

// hardwareBuilder builds the hardware of one machine.
type hardwareBuilder struct {
	r      *rand.Rand
	feeds  []string // of the rack
	prefix string   // of the component IDs
	h      *Hardware
}

func (b *hardwareBuilder) add(c Component) {
	c.ID = b.prefix + c.ID
	if c.Parent != "" {
		c.Parent = b.prefix + c.Parent
	}
	b.h.Components = append(b.h.Components, c)
}

// model builds a machine of a model, with the parts that more adds. It returns
// nil for a model that is not known.
func (b *hardwareBuilder) model(model string, more func()) *Hardware {
	spec, ok := modelHardware[model]
	if !ok {
		// Safety net: TestEveryModelHasItsPublishedParts keeps generated machines
		// out of here.
		return nil
	}
	return b.build(spec, more)
}

func (b *hardwareBuilder) build(spec hardwareSpec, more func()) *Hardware {
	if spec.maxWatts == 0 {
		spec.maxWatts = float64(spec.needed * spec.watts * assumedMaxPercent / 100)
	}
	if spec.minWatts == 0 {
		spec.minWatts = math.Round(spec.maxWatts / assumedIdleDivisor)
	}
	b.h = &Hardware{
		ManagementController: spec.management,
		SuppliesNeeded:       spec.needed,
		MinWatts:             spec.minWatts,
		MaxWatts:             spec.maxWatts,
		InletMinCelsius:      spec.inletMin,
		InletMaxCelsius:      spec.inletMax,
	}
	b.supplies(spec)
	for i := range spec.fans {
		b.add(Component{ID: fmt.Sprintf("fan-%d", i+1), Type: ComponentFan})
	}
	more()
	for _, c := range b.h.OfType(ComponentCPU) {
		b.h.Components = append(b.h.Components, Component{ID: c.ID + "-temperature", Type: ComponentTemperature, Name: "cpu", Parent: c.ID})
	}
	if spec != workstationHardware {
		b.add(Component{ID: "inlet-temperature", Type: ComponentTemperature, Name: "inlet"})
		b.add(Component{ID: "chassis-temperature", Type: ComponentTemperature, Name: "chassis"})
	}
	return b.h
}

// supplies adds the power supplies, half on each feed of the rack.
func (b *hardwareBuilder) supplies(spec hardwareSpec) {
	n := spec.supplies
	// Drawn for every machine, so that the model decides nothing else.
	single, first := b.r.Intn(singleSupplyShare) == 0, b.r.Intn(2) // #nosec G404
	if spec.optional && single {
		n /= 2
	}
	if n > 1 {
		first = 0 // the first supply is on the first feed
	}
	for i := range n {
		c := Component{ID: fmt.Sprintf("psu-%d", i+1), Type: ComponentPowerSupply, Model: spec.supply, Watts: spec.watts}
		if len(b.feeds) > 0 {
			c.Feed = b.feeds[(first+i)%len(b.feeds)]
		}
		b.add(c)
		if spec.supplyFans {
			b.add(Component{ID: c.ID + "-fan", Type: ComponentFan, Parent: c.ID})
		}
		if spec != workstationHardware {
			b.add(Component{ID: c.ID + "-voltage", Type: ComponentVoltage, Name: "input", Parent: c.ID, Volts: feedVolts})
		}
	}
}

func (b *hardwareBuilder) processors(n int) {
	for i := range n {
		b.add(Component{ID: fmt.Sprintf("cpu-%d", i+1), Type: ComponentCPU})
	}
}

func (b *hardwareBuilder) memory(modules int, bytes int64) {
	for i := range modules {
		b.add(Component{ID: fmt.Sprintf("dimm-%d", i+1), Type: ComponentMemory, Bytes: bytes / int64(modules)})
	}
}

func (b *hardwareBuilder) drives(drives []StorageDrive) {
	for _, d := range drives {
		b.add(Component{ID: "disk-" + d.Slot, Type: ComponentPhysicalDisk, Name: d.Slot, Bytes: terabytes(d.CapacityTB)})
	}
}

// port adds a network port, under the name of its interface.
func (b *hardwareBuilder) port(i *NetworkInterface) {
	if i == nil {
		return // Safety net: generated machines have one.
	}
	id := i.Name
	if id == "" {
		id = "management"
	}
	b.add(Component{ID: id, Type: ComponentNetwork})
}

func (b *hardwareBuilder) system(s *SystemIdentity) *Hardware {
	bytes := int64(s.DiskGB) * 1e9
	if s.Role == RoleWorkstation {
		return b.build(workstationHardware, func() {
			b.processors(1)
			b.modules(s.MemoryMB, workstationModuleGiB)
			b.add(Component{ID: "disk-1", Type: ComponentPhysicalDisk, Bytes: bytes})
			b.ports(s)
		})
	}
	units := 0
	if s.Location != nil {
		units = s.Location.Units
	}
	vendor, model := serverModel(s.Arch, units)
	h := b.model(model, func() {
		sockets := 1
		if s.CPUCores > coresPerSocket && s.Arch != ArchARM64 {
			sockets = 2 // the RL300 has one socket
		}
		b.processors(sockets)
		b.modules(s.MemoryMB, serverModuleGiB)
		// The two disks mirror each other. The PowerEdge has a controller for that.
		raid := ""
		if vendor == "Dell" {
			raid = "raid-1"
			b.add(Component{ID: raid, Type: ComponentDiskController, Model: "PERC H755"})
			b.add(Component{ID: "raid-1-battery", Type: ComponentBattery, Parent: raid})
			b.add(Component{ID: "volume-1", Type: ComponentLogicalDisk, Parent: raid, Bytes: bytes, RAIDLevel: "1"})
		}
		b.add(Component{ID: "disk-1", Type: ComponentPhysicalDisk, Parent: raid, Bytes: bytes})
		b.add(Component{ID: "disk-2", Type: ComponentPhysicalDisk, Parent: raid, Bytes: bytes})
		b.ports(s)
	})
	h.Vendor, h.Model = vendor, model
	return h
}

func (b *hardwareBuilder) ports(s *SystemIdentity) {
	for i := range s.Interfaces {
		b.port(&s.Interfaces[i])
	}
}

// modules adds the smallest set of memory modules that holds what the operating
// system sees, which is less than what is installed. Their number is a power of
// two.
func (b *hardwareBuilder) modules(memoryMB, moduleGiB int) {
	n := 1
	for n*moduleGiB*1024 < memoryMB {
		n *= 2
	}
	b.memory(n, int64(n)*int64(moduleGiB)<<30)
}

func (b *hardwareBuilder) storage(s *StorageSystemIdentity) *Hardware {
	return b.model(s.Model, func() {
		for _, c := range s.Controllers {
			b.add(Component{ID: c.ID, Type: ComponentDiskController, Name: c.ID})
		}
		// The power cooling modules of a 3PAR 8000 hold a battery each.
		if slices.Contains([]string{"3PAR 8200", "3PAR 8440"}, s.Model) {
			for _, p := range b.h.OfType(ComponentPowerSupply) {
				b.add(Component{ID: p.ID + "-battery", Type: ComponentBattery, Parent: p.ID})
			}
		}
		b.drives(s.Drives)
		for i, wwpn := range s.WWPN {
			b.add(Component{ID: "fc-" + strconv.Itoa(i+1), Type: ComponentNetwork, Name: wwpn})
		}
		b.port(s.ManagementInterface)
	})
}

// hciModules is how many equal modules make up the memory of a node: one for
// each of the 12 channels of its two processors, or two when that takes a module
// of over 64 GB.
func hciModules(memoryGB int) int {
	if memoryGB/12 <= 64 {
		return 12
	}
	return 24
}

func terabytes(tb float64) int64 { return int64(math.Round(tb * 1e12)) }

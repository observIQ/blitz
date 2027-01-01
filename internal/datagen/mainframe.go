package datagen

import (
	"fmt"
	"strconv"
	"strings"
)

// LPARIdentity is a logical partition of a mainframe.
type LPARIdentity struct {
	Name              string // up to 8 characters, such as "PROD1"
	OS                *ApplianceOS
	LogicalProcessors int
	MemoryGB          int
}

// MainframeIdentity is an IBM Z mainframe.
type MainframeIdentity struct {
	Hostname      string
	FQDN          string
	Vendor        ApplianceVendor
	MachineType   string // "3931"
	Model         string // "z16 A01"
	CapacityModel string // the capacity identifier, "705": five full-speed CPs
	Serial        string // as z/OS displays it, "0000000FD77D"

	CPs      int // general purpose processors
	ZIIPs    int
	IFLs     int // processors for Linux and z/VM
	MemoryGB int
	Sysplex  string // the one the z/OS partitions form
	LPARs    []LPARIdentity

	ManagementInterface *NetworkInterface

	// Clock is how the mainframe keeps time (populated by environment generation).
	Clock *MachineClock
	// Location is where the mainframe is (populated by environment generation).
	Location *PhysicalLocation
	// Hardware is what the mainframe is built from (populated by environment
	// generation).
	Hardware *Hardware
}

// mainframeSpec describes a mainframe model with one of its processor features: the
// smallest of the z15 T01 (Max34) and the z16 A01 (Max39), and the largest of the z16
// A02 (Max68).
type mainframeSpec struct {
	machineType    string
	model          string
	maxCPs         int
	maxZIIPs       int
	maxZIIPsPerCP  int // 0 for no such limit
	maxProcessors  int // CPs, zIIPs and IFLs together
	memoryRangesGB []memoryRange
}

// memoryRange is a run of memory sizes on offer.
type memoryRange struct{ from, to, step int }

// memorySizes lists the memory sizes on offer, in GB.
func (s mainframeSpec) memorySizes() []int {
	var sizes []int
	for _, m := range s.memoryRangesGB {
		sizes = append(sizes, steps(m.from, m.to, m.step)...)
	}
	return sizes
}

var mainframeModels = []mainframeSpec{
	{"8561", "z15 T01", 34, 22, 2, 34, []memoryRange{{512, 768, 64}, {896, 2048, 128}, {2304, 3840, 256}, {4352, 7936, 512}}},
	{"3931", "z16 A01", 39, 38, 0, 39, []memoryRange{{512, 768, 64}, {896, 2048, 128}, {2304, 3840, 256}, {4352, 9984, 512}}},
	{"3932", "z16 A02", 6, 67, 0, 68, []memoryRange{{512, 544, 32}, {608, 736, 64}, {864, 2144, 128}, {2400, 3936, 256}, {4448, 16224, 512}}},
}

const (
	// maxZVMMemoryGB is the most memory z/VM uses.
	maxZVMMemoryGB = 4096
	// lparMemoryStepGB is a step that partition memory can take at any size
	// here.
	lparMemoryStepGB = 64
)

func (b *machineBuilder) mainframe() *MainframeIdentity {
	spec := oneOf(b.r, mainframeModels)
	cps := randRange(b.r, 1, spec.maxCPs)
	maxZIIPs := min(spec.maxZIIPs, spec.maxProcessors-cps)
	if spec.maxZIIPsPerCP > 0 {
		maxZIIPs = min(maxZIIPs, spec.maxZIIPsPerCP*cps)
	}
	ziips := randRange(b.r, 0, maxZIIPs)
	ifls := randRange(b.r, 0, spec.maxProcessors-cps-ziips)
	// The identifier is a speed and the number of CPs: 7 is full speed on the
	// large models, and A to Z the settings of the A02.
	speed := "7"
	if spec.model == "z16 A02" {
		speed = letter(randRange(b.r, 0, 25))
	}
	memoryGB := oneOf(b.r, spec.memorySizes())

	zos := b.os(FamilyZOS) // a sysplex usually runs one release
	names := []string{"PROD1", "PROD2", "TEST1", "DEV1"}[:randRange(b.r, 1, 4)]
	lpars := make([]LPARIdentity, 0, len(names)+1)
	share := memoryGB / (len(names) + 1) / lparMemoryStepGB * lparMemoryStepGB
	for _, name := range names {
		os := *zos
		lpars = append(lpars, LPARIdentity{Name: name, OS: &os, LogicalProcessors: randRange(b.r, 1, cps), MemoryGB: share})
	}
	if ifls > 0 {
		lpars = append(lpars, LPARIdentity{
			Name: "ZVM1", OS: b.os(FamilyZVM), LogicalProcessors: randRange(b.r, 1, ifls), MemoryGB: min(share, maxZVMMemoryGB),
		})
	}
	hostname, fqdn := b.name(VendorIBM, "mf")
	return &MainframeIdentity{
		Hostname:            hostname,
		FQDN:                fqdn,
		Vendor:              VendorIBM,
		MachineType:         spec.machineType,
		Model:               spec.model,
		CapacityModel:       fmt.Sprintf("%s%02d", speed, cps),
		Serial:              fmt.Sprintf("%012X", b.r.Intn(1<<20)), // #nosec G404
		CPs:                 cps,
		ZIIPs:               ziips,
		IFLs:                ifls,
		MemoryGB:            memoryGB,
		Sysplex:             b.sysplex(),
		LPARs:               lpars,
		ManagementInterface: b.managementInterface(""),
	}
}

// sysplex returns a name that is not in use, of at most 8 characters: PLEX01 to PLEX99,
// or when the drawn one is taken, the next free one from PLEX100 on, counted in base 36.
func (b *machineBuilder) sysplex() string {
	name := fmt.Sprintf("PLEX%02d", randRange(b.r, 1, 99))
	for b.names[name] > 0 {
		const first = 36 * 36 // "100"
		name = "PLEX" + strings.ToUpper(strconv.FormatInt(int64(first+b.names["PLEX"]), 36))
		b.names["PLEX"]++
	}
	b.names[name]++
	return name
}

// Validate reports whether the identity is well-formed.
func (m *MainframeIdentity) Validate() error {
	const kind = "mainframe"
	if err := validateMachine(kind, m.Model, m.Vendor, m.ManagementInterface); err != nil {
		return err
	}
	if err := validateMachineSerial(kind, m.Model, m.Serial); err != nil {
		return err
	}
	if len(m.LPARs) == 0 {
		return fmt.Errorf("%s %q has no partitions", kind, m.Model)
	}
	memoryGB := 0
	for _, l := range m.LPARs {
		if err := validateMachineOS("partition", l.Name, l.OS); err != nil {
			return err
		}
		memoryGB += l.MemoryGB
	}
	if memoryGB > m.MemoryGB {
		return fmt.Errorf("%s %q partitions have %d GB of its %d GB memory", kind, m.Model, memoryGB, m.MemoryGB)
	}
	return nil
}

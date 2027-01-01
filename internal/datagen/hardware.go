package datagen

import (
	"errors"
	"fmt"
	"math"
)

// ComponentType is the kind of a hardware component. The values are those of
// hw.type in the OpenTelemetry hardware conventions.
type ComponentType string

// The types of component.
const (
	ComponentBattery        ComponentType = "battery"
	ComponentCPU            ComponentType = "cpu"
	ComponentDiskController ComponentType = "disk_controller"
	ComponentFan            ComponentType = "fan"
	ComponentLogicalDisk    ComponentType = "logical_disk"
	ComponentMemory         ComponentType = "memory"
	ComponentNetwork        ComponentType = "network"
	ComponentPhysicalDisk   ComponentType = "physical_disk"
	ComponentPowerSupply    ComponentType = "power_supply"
	ComponentTemperature    ComponentType = "temperature"
	ComponentVoltage        ComponentType = "voltage"
)

// Component is a part of a machine that the machine monitors itself.
type Component struct {
	// ID is unique in the machine and the same on every run with the same seeds.
	// A network port has the name of its interface.
	ID   string
	Type ComponentType
	// Name is what the component is called elsewhere in the environment: the slot
	// of a drive, the ID of a storage controller, the WWPN of a Fibre Channel port.
	// For a sensor it is where the sensor is.
	Name string
	// Parent is the ID of the component this one is part of, or "" for one that is
	// part of the machine itself.
	Parent string
	Model  string

	// Feed is the power feed a power supply is plugged in to, one of its rack's
	// Rack.PowerFeeds. Empty for a machine outside a rack.
	Feed string
	// Watts is the most a power supply delivers. 0 when it is not known.
	Watts int
	// Bytes is the size of a disk or a memory module. 0 when it is not known.
	Bytes int64
	// Volts is the voltage that a voltage sensor should read.
	Volts int
	// RAIDLevel is the level of a logical disk, such as "1".
	RAIDLevel string
}

// Hardware is what a machine is built from, and the limits it works in. A Watts, Model
// or limit of 0 or "" is not known, unless the field says otherwise.
type Hardware struct {
	// Vendor and Model are only set for a machine whose identity does not have
	// them, which is a general-purpose system.
	Vendor string
	Model  string
	// ManagementController is what the vendor calls the processor that watches the
	// hardware while the operating system is down, such as "iDRAC9". Empty when the
	// machine has none that is known.
	ManagementController string

	// SuppliesNeeded is how many power supplies have to work for the machine to
	// run. 0 only for a machine without power supplies of its own.
	SuppliesNeeded int
	// MinWatts and MaxWatts are what the machine draws at no and at full load. Where
	// the vendor publishes a typical draw instead, MinWatts is that. Both are 0 when
	// they are not known.
	MinWatts float64
	MaxWatts float64
	// InletMinCelsius and InletMaxCelsius are the air temperatures that the vendor
	// allows. Both are 0 when they are not known. Next to a maximum, a minimum of 0
	// is a real one.
	InletMinCelsius int
	InletMaxCelsius int

	Components []Component
}

// Component returns the component with the ID, or nil.
func (h *Hardware) Component(id string) *Component {
	if h == nil {
		return nil
	}
	for i := range h.Components {
		if h.Components[i].ID == id {
			return &h.Components[i]
		}
	}
	return nil
}

// OfType returns the components of one type, in order.
func (h *Hardware) OfType(t ComponentType) []*Component {
	if h == nil {
		return nil
	}
	var out []*Component
	for i := range h.Components {
		if h.Components[i].Type == t {
			out = append(out, &h.Components[i])
		}
	}
	return out
}

// Powered reports whether any power still reaches the machine, which is enough
// for its management controller. The functions tell whether the feed or the
// component with an ID has failed.
func (h *Hardware) Powered(feedFailed, componentFailed func(id string) bool) bool {
	working, all := h.supplies(feedFailed, componentFailed)
	return working > 0 || all == 0
}

// essentialComponents are the types of which a machine needs one that works.
var essentialComponents = []ComponentType{ComponentCPU, ComponentMemory, ComponentDiskController, ComponentPhysicalDisk}

// allFailed returns the IDs of the components of a type if none of them works.
func (h *Hardware) allFailed(t ComponentType, componentFailed func(id string) bool) []string {
	var ids []string
	for _, c := range h.OfType(t) {
		if !componentFailed(c.ID) {
			return nil
		}
		ids = append(ids, c.ID)
	}
	return ids
}

// Runs reports whether the machine can run its operating system without the
// failed power feeds and components. It cannot with too few power supplies, or
// when none of its processors, memory modules, disk controllers or disks works. The
// two disks of a server mirror each other, and a storage array has one, two or three
// controllers.
func (h *Hardware) Runs(feedFailed, componentFailed func(id string) bool) bool {
	if h == nil {
		return true
	}
	for _, t := range essentialComponents {
		if len(h.allFailed(t, componentFailed)) > 0 {
			return false
		}
	}
	working, _ := h.supplies(feedFailed, componentFailed)
	return working >= h.SuppliesNeeded
}

// supplies counts the power supplies that work and that have power, and all.
func (h *Hardware) supplies(feedFailed, componentFailed func(id string) bool) (working, all int) {
	for _, c := range h.OfType(ComponentPowerSupply) {
		all++
		if !componentFailed(c.ID) && (c.Feed == "" || !feedFailed(c.Feed)) {
			working++
		}
	}
	return working, all
}

// Hardware returns what the machine is built from: one entry, or one for each
// node of an object store. It is empty when nothing is known, as for a virtual
// machine. Component IDs are unique in all of them together.
func (m Machine) Hardware() []*Hardware {
	var out []*Hardware
	for _, h := range m.hardware() {
		if *h != nil {
			out = append(out, *h)
		}
	}
	return out
}

// hardware returns where the machine holds its hardware. A new kind of machine
// needs a Hardware field and a case here.
func (m Machine) hardware() []**Hardware {
	switch id := m.Identity.(type) {
	case *SystemIdentity:
		return []**Hardware{&id.Hardware}
	case *StorageSystemIdentity:
		return []**Hardware{&id.Hardware}
	case *NetworkSystemIdentity:
		return []**Hardware{&id.Hardware}
	case *ObjectStoreIdentity:
		out := make([]**Hardware, len(id.Nodes))
		for i := range id.Nodes {
			out[i] = &id.Nodes[i].Hardware
		}
		return out
	case *BackupApplianceIdentity:
		return []**Hardware{&id.Hardware}
	case *HCINodeIdentity:
		return []**Hardware{&id.Hardware}
	case *MainframeIdentity:
		return []**Hardware{&id.Hardware}
	case *EdgeGatewayIdentity:
		return []**Hardware{&id.Hardware}
	}
	return nil
}

// The most that a system can have. The processors are what Linux can be built for
// (CONFIG_NR_CPUS). The others are more than any machine has.
const (
	maxCPUCores = 8192
	maxMemoryMB = 1 << 28
	maxDiskGB   = 1 << 30
)

// checkSizes reports a size that no system has. Generators and the hardware keep
// something for each processor and memory module, so a wrong size could take all
// memory. 0 means that the size is not known.
func (s *SystemIdentity) checkSizes() error {
	switch {
	case s.CPUCores < 0 || s.CPUCores > maxCPUCores:
		return fmt.Errorf("has %d processors, want 0 to %d", s.CPUCores, maxCPUCores)
	case s.MemoryMB < 0 || s.MemoryMB > maxMemoryMB:
		return fmt.Errorf("has %d MB of memory, want 0 to %d", s.MemoryMB, maxMemoryMB)
	case s.DiskGB < 0 || s.DiskGB > maxDiskGB:
		return fmt.Errorf("has %d GB of disk space, want 0 to %d", s.DiskGB, maxDiskGB)
	}
	return nil
}

// ValidateHardware reports whether the hardware in env fits together: component
// IDs are unique in their machine, parents exist, and power supplies are on a
// feed of the rack that their machine is in. It also refuses a system with a size
// that is negative or that no machine has.
func ValidateHardware(env *Environment) error {
	layout, err := NewPhysicalLayout(env)
	if err != nil {
		return err
	}
	for _, m := range env.Machines() {
		if s, ok := m.Identity.(*SystemIdentity); ok {
			if err := s.checkSizes(); err != nil {
				return fmt.Errorf("%s %w", m.ID, err)
			}
		}
		used := map[string]bool{}
		for i, h := range m.hardware() {
			if *h == nil {
				continue
			}
			place := m.placeOf(i).place()
			inRack := func(feed string) bool {
				rack, ok := layout.racksOf[feed]
				return ok && rack == place
			}
			if err := (*h).validate(inRack, used); err != nil {
				return fmt.Errorf("hardware of %s: %w", m.ID, err)
			}
		}
	}
	return nil
}

// placeOf returns where the machine's Hardware number i is.
func (m Machine) placeOf(i int) PhysicalLocation {
	at := m.Location()
	if o, ok := m.Identity.(*ObjectStoreIdentity); ok {
		at = o.Nodes[i].Location
	}
	if at == nil {
		return PhysicalLocation{}
	}
	return *at
}

// validate checks h. inRack reports whether a power feed is in its rack, and used holds
// the component IDs of the machine so far.
func (h *Hardware) validate(inRack func(feed string) bool, used map[string]bool) error {
	switch n := len(h.OfType(ComponentPowerSupply)); {
	case h.SuppliesNeeded < min(n, 1) || h.SuppliesNeeded > n: // with 0 of 2, it would run without power
		return fmt.Errorf("needs %d of %d power supplies", h.SuppliesNeeded, n)
	case !(h.MinWatts >= 0 && h.MaxWatts >= h.MinWatts) || math.IsInf(h.MaxWatts, 0): // or NaN
		return fmt.Errorf("draws %v to %v W", h.MinWatts, h.MaxWatts)
	case h.InletMaxCelsius < h.InletMinCelsius:
		return fmt.Errorf("allows air of %d to %d C", h.InletMinCelsius, h.InletMaxCelsius)
	}
	there := make(map[string]bool, len(h.Components))
	for _, c := range h.Components {
		there[c.ID] = true
	}
	for _, c := range h.Components {
		switch {
		case c.ID == "" || c.Type == "":
			return errors.New("a component has no ID or no type")
		case used[c.ID]:
			return fmt.Errorf("component %q is there twice", c.ID)
		case c.Parent != "" && (c.Parent == c.ID || !there[c.Parent]):
			return fmt.Errorf("component %q is part of %q, which is not there", c.ID, c.Parent)
		case c.Feed != "" && !inRack(c.Feed):
			return fmt.Errorf("component %q is on power feed %q, which is not in its rack", c.ID, c.Feed)
		case c.Watts < 0 || c.Bytes < 0 || c.Volts < 0:
			return fmt.Errorf("component %q has a negative size, power or voltage", c.ID)
		}
		used[c.ID] = true
	}
	return nil
}

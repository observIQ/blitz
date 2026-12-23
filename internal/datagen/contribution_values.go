package datagen

import (
	"fmt"
	"net/netip"
	"regexp"
)

// The most that a contributed machine can have, besides the sizes that ValidateHardware
// limits for every environment. Each is above the largest that is sold, and low enough
// that a part for each drive takes little memory.
const (
	maxCapacityTB = 1_000_000     // 1 EB
	maxReduction  = 1000          // of deduplication and compression
	maxDrives     = 1000          // in one enclosure
	maxCount      = 1_000_000_000 // of rules, routes, tunnels and so on
)

// componentName matches the IDs that the hardware of a machine has besides those that
// come from the machine's own names. TestReservedComponentNames keeps it complete.
var componentName = regexp.MustCompile(`^((psu|fan|cpu|dimm|raid|volume|fc)-\d.*|(os-)?disk-.*|(inlet|chassis)-temperature)$`)

// valueCheck collects the first thing that is wrong with the values of a machine.
type valueCheck struct{ err error }

func (v *valueCheck) fail(format string, args ...any) {
	if v.err == nil {
		v.err = fmt.Errorf(format, args...)
	}
}

// number refuses a value outside of 0 to most. NaN is outside of everything.
func (v *valueCheck) number(what string, value, most float64) {
	if !(value >= 0 && value <= most) {
		v.fail("%s is %v, and has to be from 0 to %.0f", what, value, most)
	}
}

func (v *valueCheck) count(what string, value, most int) {
	if value < 0 || value > most {
		v.fail("%s is %d, and has to be from 0 to %d", what, value, most)
	}
}

func (v *valueCheck) capacity(c StorageCapacity) {
	v.number("the raw capacity in TB", c.RawCapacityTB, maxCapacityTB)
	v.number("the usable capacity in TB", c.UsableCapacityTB, maxCapacityTB)
	v.number("the effective capacity in TB", c.EffectiveCapacityTB, maxCapacityTB)
	v.number("the data reduction ratio", c.DataReductionRatio, maxReduction)
}

func (v *valueCheck) drives(drives []StorageDrive) {
	slots := v.names("drive", "slot", map[string]bool{})
	for _, d := range drives {
		slots(d.Slot)
		v.number(fmt.Sprintf("the capacity in TB of the drive in the slot %q", d.Slot), d.CapacityTB, maxCapacityTB)
	}
}

// names returns a function to call with the name of each thing of a kind. All need one,
// and it has to be their own. taken has the names that are there already.
func (v *valueCheck) names(kind, what string, taken map[string]bool) func(string) {
	return func(name string) {
		switch {
		case name == "":
			v.fail("there is a %s without %s", kind, what)
		case taken[name]:
			v.fail("the %s %s %q is there twice", kind, what, name)
		}
		taken[name] = true
	}
}

// checkValues checks the numbers of m, and the names from which the IDs of its hardware
// components follow.
func (m Machine) checkValues() error {
	v := &valueCheck{}
	components := map[string]bool{} // that have their name from the machine
	switch id := m.Identity.(type) {
	case *SystemIdentity:
		v.count("cpu_cores", id.CPUCores, maxCPUCores)
		v.count("memory_mb", id.MemoryMB, maxMemoryMB)
		v.count("disk_gb", id.DiskGB, maxDiskGB)
		if id.Cert != nil && !id.Cert.ValidFrom.Before(id.Cert.ValidTo) {
			v.fail("its certificate is never valid")
		}
	case *StorageSystemIdentity:
		v.capacity(id.Capacity)
		v.drives(id.Drives)
		shelf := v.names("shelf", "ID", map[string]bool{})
		for _, s := range id.Shelves {
			shelf(s.ID)
			v.count(fmt.Sprintf("the number of bays of the shelf %q", s.ID), s.DriveBays, maxDrives)
			v.drives(s.Drives)
		}
		controller := v.names("controller", "ID", components)
		for _, c := range id.Controllers {
			if controller(c.ID); componentName.MatchString(c.ID) {
				v.fail("the controller ID %q is the name of another part of the array", c.ID)
			}
		}
	case *NetworkSystemIdentity:
		v.facets(id)
	case *ObjectStoreIdentity:
		v.count("buckets", id.Buckets, maxCount)
		v.capacity(id.Capacity)
		node := v.names("node", "name", map[string]bool{})
		for _, n := range id.Nodes {
			node(n.Name)
			v.count(fmt.Sprintf("the number of drives of the node %q", n.Name), n.Drives, maxDrives)
		}
	case *BackupApplianceIdentity:
		v.capacity(id.Capacity)
	case *HCINodeIdentity:
		if most := id.MaxClusterNodes; most < 1 || most > maxClusterNodes {
			v.fail("max_cluster_nodes is %d, and has to be from 1 to %d", most, maxClusterNodes)
		}
		v.count("cpu_cores", id.CPUCores, maxCPUCores)
		v.count("memory_gb", id.MemoryGB, maxMemoryMB>>10)
		v.drives(id.Drives)
	case *MainframeIdentity:
		v.count("cps", id.CPs, maxCPUCores)
		v.count("ziips", id.ZIIPs, maxCPUCores)
		v.count("ifls", id.IFLs, maxCPUCores)
		v.count("memory_gb", id.MemoryGB, maxMemoryMB>>10)
		partition := v.names("partition", "name", map[string]bool{})
		for _, l := range id.LPARs {
			partition(l.Name)
			v.count(fmt.Sprintf("the number of processors of the partition %q", l.Name), l.LogicalProcessors, maxCPUCores)
			v.count(fmt.Sprintf("the memory in GB of the partition %q", l.Name), l.MemoryGB, maxMemoryMB>>10)
		}
	}
	ports := v.names("interface", "name", components)
	for _, port := range m.interfaces() {
		name := port.Name
		if name == "" {
			name = unnamedPort
		}
		if ports(name); componentName.MatchString(name) {
			v.fail("the interface name %q is the name of another part of the machine", name)
		}
		v.count(fmt.Sprintf("the VLAN of the interface %q", name), port.VLAN, maxVLAN)
	}
	return v.err
}

func (v *valueCheck) facets(n *NetworkSystemIdentity) {
	if f := n.L2Switching; f != nil {
		v.count("vlan_count", f.VLANCount, maxVLAN)
		v.count("mac_table_size", f.MACTableSize, maxCount)
	}
	if f := n.L3Routing; f != nil {
		v.count("fib_size", f.FIBSize, maxCount)
	}
	if f := n.Firewall; f != nil {
		v.count("rule_count", f.RuleCount, maxCount)
	}
	if f := n.LoadBalancing; f != nil {
		v.count("virtual_servers", f.VirtualServers, maxCount)
		v.count("pool_members", f.PoolMembers, maxCount)
	}
	if f := n.Wireless; f != nil {
		v.count("radio_count", f.RadioCount, maxCount)
		v.count("max_aps", f.MaxAPs, maxCount)
	}
	if f := n.VPNTermination; f != nil {
		v.count("site_to_site_tunnels", f.SiteToSiteTunnels, maxCount)
		v.count("remote_access_users", f.RemoteAccessUsers, maxCount)
	}
}

// checkRanges reports a network from an index on whose range overlaps the one of another,
// since an address belongs to one subnet.
func checkRanges(networks []*NetworkIdentity, from int) error {
	ranges := func(n *NetworkIdentity) (out [2]netip.Prefix) {
		out[0], _ = netip.ParsePrefix(n.CIDR)
		out[1], _ = netip.ParsePrefix(n.IPv6CIDR) // It may have none, which overlaps nothing.
		return out
	}
	for i, n := range networks {
		for _, other := range networks[:i] {
			for version, r := range ranges(n) {
				if o := ranges(other)[version]; i >= from && r.Overlaps(o) {
					return fmt.Errorf("the network %q and the network %q overlap: %s and %s", other.ID, n.ID, o, r)
				}
			}
		}
	}
	return nil
}

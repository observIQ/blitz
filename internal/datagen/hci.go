package datagen

import (
	"fmt"
	"slices"
	"strconv"
)

// HCINodeIdentity is one node of a hyperconverged cluster: a server that
// brings compute and storage to the cluster.
type HCINodeIdentity struct {
	Hostname    string
	FQDN        string
	Vendor      ApplianceVendor
	Model       string
	Serial      string
	ClusterName string
	OS          *ApplianceOS // the cluster software
	Hypervisor  OSInfo       // a release that OS supports

	CPUCores int // of both processors
	MemoryGB int
	// Drives are the ones that hold data, not the cache and system drives. They
	// have no serial numbers, since the vendor does not publish their form.
	Drives []StorageDrive

	ManagementInterface *NetworkInterface

	// Clock is how the node keeps time (populated by environment generation).
	Clock *MachineClock
	// Location is where the node is (populated by environment generation).
	Location *PhysicalLocation
}

// MinHCICluster is the fewest nodes that a HyperFlex cluster takes.
const MinHCICluster = 3

// maxHCICluster is the most nodes with storage that it takes.
const maxHCICluster = 32

// hciDrive is a data drive on offer, by its Cisco product ID.
type hciDrive struct {
	model      string
	capacityTB float64
}

// hciSpec describes a hyperconverged node model. Data drives fill the bays
// upwards from firstBay.
type hciSpec struct {
	model     string
	firstBay  int
	maxDrives int
	driveType string
	drives    []hciDrive
}

var (
	hciDisks = []hciDrive{{"HX-HD12TB10K12N", 1.2}, {"HX-HD18TB10K4KN", 1.8}, {"HX-HD24TB10K4KN", 2.4}}
	hciSSDs  = []hciDrive{{"HX-SD960G6S1X-EV", 0.96}, {"HX-SD19T6S1X-EV", 1.9}, {"HX-SD38T6S1X-EV", 3.8}, {"HX-SD76T6S1X-EV", 7.6}}

	// hciModels is the hyperconverged node pool, all Cisco HyperFlex M5.
	hciModels = []hciSpec{
		{"HX220C-M5SX", 3, 8, "hdd", hciDisks},
		{"HX240C-M5SX", 2, 23, "hdd", hciDisks},
		{"HXAF240C-M5SX", 2, 23, "ssd", hciSSDs},
	}
	// hciCores are the cores per processor of some offered with all the models,
	// and hciMemoryGB is 6 or 12 modules per processor of 16, 32 or 64 GB.
	hciCores    = []int{16, 18, 20, 22, 24, 28}
	hciMemoryGB = []int{192, 384, 768, 1536}
)

// minHCIDrives is the fewest data drives a node takes.
const minHCIDrives = 6

// hciHypervisors is a hypervisor release that each cluster software release
// supports.
var hciHypervisors = map[string]OSInfo{
	"5.5(2b)": buildExtendedOSInfo(OSESXi, osRelease{"VMware ESXi", "8.0.3", "24280767", "VMware ESXi 8.0 Update 3b (build 24280767)"}),
	"5.5(2a)": buildExtendedOSInfo(OSESXi, osRelease{"VMware ESXi", "8.0.3", "24022510", "VMware ESXi 8.0 Update 3 (build 24022510)"}),
	"5.0(2d)": buildExtendedOSInfo(OSESXi, osRelease{"VMware ESXi", "7.0.3", "23794027", "VMware ESXi 7.0 Update 3q (build 23794027)"}),
}

// hciNodes returns count nodes in as few clusters as fit, evenly filled. The
// nodes of a cluster are the same hardware on the same release.
func (b *machineBuilder) hciNodes(count int) []*HCINodeIdentity {
	clusters := (count + maxHCICluster - 1) / maxHCICluster
	nodes := make([]*HCINodeIdentity, 0, count)
	for c := range clusters {
		nodes = append(nodes, b.hciCluster(count*(c+1)/clusters-count*c/clusters)...)
	}
	return nodes
}

func (b *machineBuilder) hciCluster(size int) []*HCINodeIdentity {
	spec := oneOf(b.r, hciModels)
	cluster, _ := b.name(VendorCisco, "cluster")
	os := b.os(FamilyHXDP)
	cores := 2 * oneOf(b.r, hciCores)
	memoryGB := oneOf(b.r, hciMemoryGB)
	drive := oneOf(b.r, spec.drives)
	drives := make([]StorageDrive, randRange(b.r, minHCIDrives, spec.maxDrives))
	for i := range drives {
		drives[i] = StorageDrive{
			Slot:       strconv.Itoa(spec.firstBay + i),
			Type:       spec.driveType,
			CapacityTB: drive.capacityTB,
			Model:      drive.model,
		}
	}

	nodes := make([]*HCINodeIdentity, size)
	for i := range nodes {
		hostname, fqdn := b.name(VendorCisco, "hci")
		nodeOS := *os
		nodes[i] = &HCINodeIdentity{
			Hostname:            hostname,
			FQDN:                fqdn,
			Vendor:              VendorCisco,
			Model:               spec.model,
			Serial:              ciscoSerial(b.r, "WZJ", 19, 22),
			ClusterName:         cluster,
			OS:                  &nodeOS,
			Hypervisor:          hciHypervisors[os.Version],
			CPUCores:            cores,
			MemoryGB:            memoryGB,
			Drives:              slices.Clone(drives),
			ManagementInterface: b.managementInterface("vmk0"),
		}
	}
	return nodes
}

// Validate reports whether the identity is well-formed.
func (h *HCINodeIdentity) Validate() error {
	const kind = "hyperconverged node"
	if err := validateMachine(kind, h.Model, h.Vendor, h.ManagementInterface); err != nil {
		return err
	}
	if err := validateMachineSerial(kind, h.Model, h.Serial); err != nil {
		return err
	}
	if err := validateMachineOS(kind, h.Model, h.OS); err != nil {
		return err
	}
	switch {
	case h.ClusterName == "":
		return fmt.Errorf("%s %q is in no cluster", kind, h.Model)
	case h.Hypervisor.Type == "":
		return fmt.Errorf("%s %q has no hypervisor", kind, h.Model)
	case len(h.Drives) == 0:
		return fmt.Errorf("%s %q has no drives", kind, h.Model)
	}
	return nil
}

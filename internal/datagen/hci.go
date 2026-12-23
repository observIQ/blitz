package datagen

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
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
	// Hardware is what the node is built from (populated by environment
	// generation).
	Hardware *Hardware
}

// MinHCICluster is the fewest nodes that a HyperFlex cluster takes.
const MinHCICluster = 3

// maxHCICluster is the most nodes with storage that it takes.
const maxHCICluster = 32

// hciClusterType is what decides how large a hyperconverged cluster can be: its software
// and the hypervisor under it, without their versions.
type hciClusterType struct {
	vendor     ApplianceVendor
	software   ApplianceOSFamily
	hypervisor OSType
}

// hciClusterRule is what the vendor documents for the clusters of a type.
type hciClusterRule struct {
	most   int           // nodes
	losses []hciLoss     // by size, the smallest first
	beyond FailureEffect // what the other nodes suffer when it loses more
}

// hciLoss is how many nodes a cluster can lose, by default, if it has at least so many. A
// smaller one than the first can lose none.
type hciLoss struct{ nodes, lost int }

// hciClusterRules has the types that Blitz knows. The sources of their sizes:
//   - HyperFlex: "Converged nodes: 3-32" for HX Data Platform 5.5,
//     https://www.cisco.com/c/en/us/td/docs/hyperconverged_systems/HyperFlex_HX_DataPlatformSoftware/release-guidelines-and-support-timeline/b-recommended-hx-data-platform-sw-releases/m-software-requirements-5-5.html.
//   - Nutanix with AHV: "Maximum cluster size: 32" for AOS 6.8,
//     https://www.nutanixbible.com/5a-book-of-ahv-architecture.html.
//   - Nutanix with ESXi: "Maximum cluster size: 48" for AOS 6.8 and vSphere 7.0,
//     https://www.nutanixbible.com/6a-book-of-vsphere-architecture.html.
//   - vSAN: "the maximum size for a standard vSAN cluster is 64 hosts" for vSAN 9.1,
//     https://www.vmware.com/docs/vmw-vsan-design-large-vs-small.
//
// The sources of what they can lose. A cluster of two nodes has a witness elsewhere in the
// documents of all three vendors, which lets it go on without one of them:
//   - HyperFlex: one of 3 or 4 nodes, and two of 5 or more, with the replication factor 3
//     that Cisco wants in production and the default access policy "lenient",
//     https://www.cisco.com/c/en/us/td/docs/hyperconverged_systems/HyperFlex_HX_DataPlatformSoftware/AdminGuide/6-0/b-hxdp-admin-guide-6-0/m_hxcluster_overview.html.
//     With one more it shuts down,
//     https://www.cisco.com/c/en/us/support/docs/hyperconverged-infrastructure/hyperflex-hx-data-platform/214512-handy-hyperflex-tidbits-you-would-want-t.html.
//     Two nodes:
//     https://www.cisco.com/c/en/us/products/collateral/hyperconverged-infrastructure/hyperflex-hx-series/whitepaper-c11-741999.html.
//   - Nutanix: the default fault tolerance is "1N/1D", one node or one disk, from two nodes on,
//     https://portal.nutanix.com/page/documents/details?targetId=Prism-Central-Guide-vpc_2024_3_1:mul-create-cluster-pc-t.html and
//     https://portal.nutanix.com/page/documents/details?targetId=Web-Console-Guide-Prism-v7_6%3Awc-1nor1d-cft-c.html.
//     What happens to a cluster that loses more has no source. Blitz takes it as down.
//   - vSAN: the default storage policy tolerates 1 failure,
//     https://techdocs.broadcom.com/us/en/vmware-cis/vsan/vsan/8-0/vsan-administration/using-vsan-policies/about-the-vsan-default-storage-policy.html.
//     The Express Storage Architecture also has a default of 2 from six hosts on, which
//     the environment does not tell apart, so the lower one counts. With more failures
//     "some vSAN objects will become inaccessible", and the others stay available,
//     https://www.vmware.com/docs/vmw-vsan-faqs, which also has the two nodes.
var hciClusterRules = map[hciClusterType]hciClusterRule{
	{VendorCisco, FamilyHXDP, OSESXi}:        {maxHCICluster, []hciLoss{{2, 1}, {5, 2}}, EffectDown},
	{VendorNutanix, FamilyAOS, OSNutanixAHV}: {32, []hciLoss{{2, 1}}, EffectDown},
	{VendorNutanix, FamilyAOS, OSESXi}:       {48, []hciLoss{{2, 1}}, EffectDown},
	{VendorVMware, FamilyVSAN, OSESXi}:       {64, []hciLoss{{2, 1}}, EffectDegraded},
}

// canLose returns how many of its nodes a cluster can lose.
func (r hciClusterRule) canLose(nodes int) int {
	lost := 0
	for _, l := range r.losses {
		if nodes >= l.nodes {
			lost = l.lost
		}
	}
	return lost
}

func (t hciClusterType) String() string {
	software := strings.TrimSpace(fmt.Sprintf("%s %s", t.vendor, t.software))
	return cmp.Or(software, "no software") + " with " + cmp.Or(string(t.hypervisor), "no hypervisor")
}

// knownClusterTypes lists the types in hciClusterRules for an error.
func knownClusterTypes() string {
	var names []string
	for t := range hciClusterRules {
		names = append(names, strconv.Quote(t.String()))
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

func (h *HCINodeIdentity) clusterType() hciClusterType {
	t := hciClusterType{hypervisor: h.Hypervisor.Type}
	if h.OS != nil {
		t.vendor, t.software = h.OS.Vendor, h.OS.Family
	}
	return t
}

// checkClusters refuses a hyperconverged cluster of a type that Blitz does not know, one
// with nodes of several types, and one with more nodes than its type can have. The
// relationship graph relates each node to every other one, so without a limit a small
// environment from another process could take all memory.
func checkClusters(machines []Machine) error {
	type cluster struct {
		hciClusterType
		nodes, most int
	}
	clusters := map[string]*cluster{}
	for _, m := range machines {
		h, ok := m.Identity.(*HCINodeIdentity)
		if !ok || h.ClusterName == "" {
			continue
		}
		t, c := h.clusterType(), clusters[h.ClusterName]
		if c == nil {
			rule, known := hciClusterRules[t]
			if !known {
				return fmt.Errorf("the hyperconverged cluster %q has the type %q, and Blitz knows %s", h.ClusterName, t, knownClusterTypes())
			}
			c = &cluster{hciClusterType: t, most: rule.most}
			clusters[h.ClusterName] = c
		}
		if t != c.hciClusterType {
			return fmt.Errorf("the hyperconverged cluster %q has nodes of the types %q and %q", h.ClusterName, c.hciClusterType, t)
		}
		if c.nodes++; c.nodes > c.most {
			return fmt.Errorf("the hyperconverged cluster %q has more than %d nodes, the most of a cluster of the type %q", h.ClusterName, c.most, t)
		}
	}
	return nil
}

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

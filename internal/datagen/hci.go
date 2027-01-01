package datagen

import (
	"cmp"
	"fmt"
	"maps"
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

// maxHCICluster is the most nodes with storage and small form factor drives that it
// takes. All the models that Blitz generates have those.
const maxHCICluster = 32

// hyperFlexModel is what a HyperFlex model says about its clusters.
type hyperFlexModel struct {
	most int // nodes with storage
	// lff is whether it has large form factor drives. Such nodes "cannot be mixed within the
	// same cluster as models with small form factor (SFF) disks",
	// https://www.cisco.com/c/en/us/td/docs/unified_computing/ucs/UCS_CVDs/hx_4_vsi_vmware_esxi.html.
	lff bool
}

// hyperFlexModels has the models that Blitz knows the limit of. The sources:
//   - Table 1 for HX Data Platform 5.5, and the same for 5.0: 3 to 32 converged nodes of
//     the models with small form factor or NVMe drives, and 3 to 16 of the HX240C-M5L and
//     HX240C-M6L. The columns are only clear in the PDF,
//     https://www.cisco.com/c/en/us/td/docs/hyperconverged_systems/HyperFlex_HX_DataPlatformSoftware/release-guidelines-and-support-timeline/b-recommended-hx-data-platform-sw-releases/m-software-requirements-5-5.pdf.
//     Its column of 3 to 12 nodes is for a cluster without Fabric Interconnects, which the
//     environment does not tell apart. The validated design for 4.0 still has 16 for the
//     all-NVMe HXAF220C-M5SN, which 4.0(2b) raised to 32,
//     https://www.cisco.com/c/en/us/td/docs/hyperconverged_systems/HyperFlex_HX_DataPlatformSoftware/Cisco_HXDataPlatform_RN_4_0.html.
//   - The M4 models are in the 5.0 table with 3 to 32 nodes, without their product IDs,
//     which are in
//     https://www.cisco.com/c/en/us/td/docs/hyperconverged_systems/HyperFlex_HX_DataPlatformSoftware/hyperflex-drive-compatibility/b-hx-drive-compatibility-guide/m-drive-compatibility-matrix-for-m4-sed-nodes.html.
//   - Edge: "sets of two, three, or four edge-specific nodes",
//     https://www.cisco.com/c/en/us/products/collateral/hyperconverged-infrastructure/hyperflex-hx-series/hyperflex-hx240C-edge-m5-node.html,
//     with the product IDs of the M5 models in
//     https://www.cisco.com/c/en/us/td/docs/unified_computing/ucs/UCS_CVDs/hx_edge_4_5_aci_terraform.html,
//     and of the M6 models in
//     https://www.cisco.com/c/en/us/td/docs/hyperconverged_systems/HyperFlex_HX_DataPlatformSoftware/HyperFlex_Installation_Guide_for_Intersight/b_HyperFlex_Installation_Guide_for_Intersight/m_edge_installation.html.
//     The spec sheet writes the HX220 M6 ones without the hyphen before M6, so both count,
//     https://www.cisco.com/c/dam/en/us/products/collateral/hyperconverged-infrastructure/hyperflex-hx-series/hyperflex-hx220-m6-edge-spec-sheet.pdf.
var hyperFlexModels = map[string]hyperFlexModel{
	"HX220C-M5SX": {most: maxHCICluster}, "HXAF220C-M5SX": {most: maxHCICluster},
	"HX240C-M5SX": {most: maxHCICluster}, "HXAF240C-M5SX": {most: maxHCICluster},
	"HXAF220C-M5SN": {most: maxHCICluster},
	"HX220C-M6S":    {most: maxHCICluster}, "HXAF220C-M6S": {most: maxHCICluster},
	"HXAF220C-M6SN": {most: maxHCICluster},
	"HX240C-M6SX":   {most: maxHCICluster}, "HXAF240C-M6SX": {most: maxHCICluster},
	"HXAF240C-M6SN": {most: maxHCICluster},
	"HX225C-M6S":    {most: maxHCICluster}, "HXAF225C-M6S": {most: maxHCICluster},
	"HX245C-M6SX": {most: maxHCICluster}, "HXAF245C-M6SX": {most: maxHCICluster},
	"HXAF240C-M5SN": {most: maxHCICluster},
	"HX220C-M4S":    {most: maxHCICluster}, "HXAF220C-M4S": {most: maxHCICluster},
	"HX240C-M4SX": {most: maxHCICluster}, "HXAF240C-M4SX": {most: maxHCICluster},

	"HX240C-M5L": {most: 16, lff: true}, "HX240C-M6L": {most: 16, lff: true},

	"HX-E-220M5SX": {most: 4}, "HXAF-E-220M5SX": {most: 4},
	"HX-E-240-M5SX": {most: 4}, "HXAF-E-240-M5SX": {most: 4},
	"HX240C-M5SD": {most: 4}, "HXAF240C-M5SD": {most: 4},
	"HX-E-220M6S": {most: 4}, "HXAF-E-220M6S": {most: 4},
	"HX-E-220-M6S": {most: 4}, "HXAF-E-220-M6S": {most: 4},
	"HX-E-225M6S": {most: 4}, "HXAF-E-225M6S": {most: 4},
	"HX-E-240-M6SX": {most: 4}, "HXAF-E-240-M6SX": {most: 4},
	"HX-E-245-M6SX": {most: 4}, "HXAF-E-245-M6SX": {most: 4},
}

// most12TBNodes is the most HX240C-M5L nodes of a cluster when they have 12 TB drives:
// "limited to a maximum of eight nodes per cluster",
// https://www.cisco.com/c/en/us/td/docs/unified_computing/ucs/UCS_CVDs/hx_4_vsi_vmware_esxi.html.
// The tables for 5.x do not name the drives, and no source raises it.
const most12TBNodes = 8

// hyperFlexLimit returns how many nodes a cluster with a node like h can have, and what
// of the node says so.
func hyperFlexLimit(h *HCINodeIdentity) (most int, of string) {
	of = "with HyperFlex " + h.Model + " nodes"
	if h.Model == "HX240C-M5L" && slices.ContainsFunc(h.Drives, func(d StorageDrive) bool { return d.CapacityTB >= 12 }) {
		return most12TBNodes, of + " with 12 TB drives"
	}
	return hyperFlexModels[h.Model].most, of
}

// knownHyperFlexModels lists the models in hyperFlexModels for an error.
func knownHyperFlexModels() string {
	return strings.Join(slices.Sorted(maps.Keys(hyperFlexModels)), ", ")
}

// hciClusterType is the software of a hyperconverged cluster and the hypervisor under it,
// without their versions. It decides how large the cluster can be, except that HyperFlex
// goes by the model of the nodes, see hyperFlexLimit.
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
//   - HyperFlex: by the model of the nodes, see hyperFlexModels.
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

// checkClusters refuses a hyperconverged cluster of a type or a HyperFlex model that Blitz
// does not know, one with nodes of several types or of small and large form factor drives,
// and one with more nodes than its type or its models can have. The relationship graph
// relates each node to every other one, so without a limit it would grow with the square of
// their number.
func checkClusters(machines []Machine) error {
	type cluster struct {
		hciClusterType
		nodes, most int
		of          string // what of the cluster sets most
		model       string // of the first node
		lff         bool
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
			c = &cluster{hciClusterType: t, most: rule.most, of: fmt.Sprintf("of the type %q", t),
				model: h.Model, lff: hyperFlexModels[h.Model].lff}
			clusters[h.ClusterName] = c
		}
		if t != c.hciClusterType {
			return fmt.Errorf("the hyperconverged cluster %q has nodes of the types %q and %q", h.ClusterName, c.hciClusterType, t)
		}
		if t.software == FamilyHXDP {
			model, known := hyperFlexModels[h.Model]
			if !known {
				return fmt.Errorf("the hyperconverged cluster %q has a node of the model %q, and Blitz knows the HyperFlex models %s", h.ClusterName, h.Model, knownHyperFlexModels())
			}
			if model.lff != c.lff {
				return fmt.Errorf("the hyperconverged cluster %q has HyperFlex %s and %s nodes, and small and large form factor drives cannot be in one cluster", h.ClusterName, c.model, h.Model)
			}
			if most, of := hyperFlexLimit(h); most < c.most || c.nodes == 0 {
				c.most, c.of = most, of
			}
		}
		if c.nodes++; c.nodes > c.most {
			return fmt.Errorf("the hyperconverged cluster %q has more than %d nodes, the most of a cluster %s", h.ClusterName, c.most, c.of)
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

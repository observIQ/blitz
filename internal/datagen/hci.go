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
	// MaxClusterNodes is the largest cluster that the maker supports, from 1 to 128. A
	// plugin gives it to its nodes. It is 0 in those that Blitz generates.
	MaxClusterNodes int
	// MaxFailedNodes is how many nodes the cluster can lose and still serve its data. It is
	// nil where the vendor's default holds, as in the nodes that Blitz generates. A cluster
	// of a type that Blitz does not know has no default.
	MaxFailedNodes *int
	OS             *ApplianceOS // the cluster software
	Hypervisor     OSInfo       // a release that OS supports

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

// maxClusterNodes is the most nodes of a cluster of any type.
const maxClusterNodes = 128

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

// hciLoss is how many nodes a cluster can lose if it has at least so many: by default, and at
// most if its administrator chooses so. A smaller one than the first can lose none.
type hciLoss struct{ nodes, lost, most int }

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
//
// The administrator can choose fewer in each of them, and more here:
//   - Nutanix: "2N/2D if the cluster has a minimum of five nodes only", in the first document.
//   - vSAN: up to 3, with 2 * failures + 1 hosts,
//     https://techdocs.broadcom.com/us/en/vmware-cis/vsan/vsan/8-0/vsan-administration/using-vsan-policies/about-vsan-policies.html and
//     https://techdocs.broadcom.com/us/en/vmware-cis/vcf/vcf-9-0-and-later/9-0/vsan-deployment-administration-and-monitoring/vsan-planning-and-deployment/designing-and-sizing-a-virtual-san-cluster/design-considerations-for-a-virtual-san-cluster.html.
var hciClusterRules = map[hciClusterType]hciClusterRule{
	{VendorCisco, FamilyHXDP, OSESXi}:        {maxHCICluster, []hciLoss{{2, 1, 1}, {5, 2, 2}}, EffectDown},
	{VendorNutanix, FamilyAOS, OSNutanixAHV}: {32, []hciLoss{{2, 1, 1}, {5, 1, 2}}, EffectDown},
	{VendorNutanix, FamilyAOS, OSESXi}:       {48, []hciLoss{{2, 1, 1}, {5, 1, 2}}, EffectDown},
	{VendorVMware, FamilyVSAN, OSESXi}:       {64, []hciLoss{{2, 1, 1}, {5, 1, 2}, {7, 1, 3}}, EffectDegraded},
}

// canLose returns how many of its nodes a cluster can lose by default, and at most.
func (r hciClusterRule) canLose(nodes int) (lost, most int) {
	for _, l := range r.losses {
		if nodes >= l.nodes {
			lost, most = l.lost, l.most
		}
	}
	return lost, most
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

// complete reports whether t says what the cluster runs.
func (t hciClusterType) complete() bool {
	return t.vendor != "" && t.software != "" && t.hypervisor != ""
}

func (h *HCINodeIdentity) clusterType() hciClusterType {
	t := hciClusterType{hypervisor: h.Hypervisor.Type}
	if h.OS != nil {
		t.vendor, t.software = h.OS.Vendor, h.OS.Family
	}
	return t
}

// checkClusters returns the hyperconverged clusters by name. It refuses one with nodes of
// several types, one with more nodes than its type can have or than its nodes say, one that
// says it can lose more nodes than it can, and one of a type that Blitz does not know whose
// nodes do not say both. The relationship graph relates each node to every other one, so
// without a limit a small environment from another process could take all memory.
func checkClusters(machines []Machine) (map[string]*hciCluster, error) {
	clusters := map[string]*hciCluster{}
	for _, m := range machines {
		h, ok := m.Identity.(*HCINodeIdentity)
		if !ok || h.ClusterName == "" {
			continue
		}
		c := clusters[h.ClusterName]
		if c == nil {
			c = &hciCluster{hciClusterType: h.clusterType(), failed: h.MaxFailedNodes}
			clusters[h.ClusterName] = c
		}
		if err := c.add(h); err != nil {
			return nil, fmt.Errorf("the hyperconverged cluster %q %w", h.ClusterName, err)
		}
		c.ids = append(c.ids, m.ID)
	}
	for _, name := range slices.Sorted(maps.Keys(clusters)) {
		if err := clusters[name].finish(); err != nil {
			return nil, fmt.Errorf("the hyperconverged cluster %q %w", name, err)
		}
	}
	return clusters, nil
}

// hciCluster is what checkClusters knows of a cluster.
type hciCluster struct {
	hciClusterType
	nodes  int
	named  int  // the MaxClusterNodes of its nodes, 0 if none has it
	failed *int // the MaxFailedNodes of its nodes

	ids    []string // of its nodes
	lost   int      // how many of them it can lose
	beyond FailureEffect
}

func (c *hciCluster) add(h *HCINodeIdentity) error {
	c.nodes++
	t, named := h.clusterType(), h.MaxClusterNodes
	rule, known := hciClusterRules[t]
	switch {
	case t != c.hciClusterType:
		return fmt.Errorf("has nodes of the types %q and %q", c.hciClusterType, t)
	case !known && !t.complete():
		return fmt.Errorf("has the type %q, and Blitz knows %s", t, knownClusterTypes())
	case !known && (named == 0 || h.MaxFailedNodes == nil):
		return fmt.Errorf("has the type %q, and Blitz knows %s. Another type needs max_cluster_nodes and max_failed_nodes in each node", t, knownClusterTypes())
	case named < 0 || named > maxClusterNodes:
		return fmt.Errorf("has a node with the max_cluster_nodes %d, and that has to be from 1 to %d", named, maxClusterNodes)
	case named != 0 && c.named != 0 && named != c.named:
		return fmt.Errorf("has nodes with the max_cluster_nodes %d and %d", c.named, named)
	case intOrNone(h.MaxFailedNodes) != intOrNone(c.failed):
		return fmt.Errorf("has nodes with the max_failed_nodes %s and %s", intOrNone(c.failed), intOrNone(h.MaxFailedNodes))
	}
	c.named = cmp.Or(c.named, named)
	switch {
	case known && c.nodes > rule.most:
		return fmt.Errorf("has more than %d nodes, the most of a cluster of the type %q", rule.most, t)
	case c.named != 0 && c.nodes > c.named:
		return fmt.Errorf("has more than %d nodes, its max_cluster_nodes", c.named)
	}
	return nil
}

// finish decides how many nodes c can lose, now that all of them are there. What a cluster of
// an unknown type does when it loses more has no source either. Blitz takes it as down.
func (c *hciCluster) finish() error {
	most := c.nodes - 1
	c.beyond = EffectDown
	if rule, known := hciClusterRules[c.hciClusterType]; known {
		c.lost, most = rule.canLose(c.nodes)
		c.beyond = rule.beyond
	}
	if c.failed == nil {
		return nil
	}
	if c.lost = *c.failed; c.lost < 0 || c.lost > most {
		return fmt.Errorf("has the max_failed_nodes %d, and one of %d nodes of the type %q can lose 0 to %d", c.lost, c.nodes, c.hciClusterType, most)
	}
	return nil
}

func intOrNone(v *int) string {
	if v == nil {
		return "none"
	}
	return strconv.Itoa(*v)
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
	"5.5(2b)": {OSESXi, "VMware ESXi", "8.0.3", "24280767", "VMware ESXi 8.0 Update 3b (build 24280767)"},
	"5.5(2a)": {OSESXi, "VMware ESXi", "8.0.3", "24022510", "VMware ESXi 8.0 Update 3 (build 24022510)"},
	"5.0(2d)": {OSESXi, "VMware ESXi", "7.0.3", "23794027", "VMware ESXi 7.0 Update 3q (build 23794027)"},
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

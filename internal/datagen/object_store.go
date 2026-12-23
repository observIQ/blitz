package datagen

import (
	"fmt"
)

// ObjectStoreNode is one storage node of an object store.
type ObjectStoreNode struct {
	Name   string // "node01"
	Drives int    // drives that hold objects
	// Location is where the node is (populated by environment generation).
	Location *PhysicalLocation
	// Hardware is what the node is built from (populated by environment
	// generation).
	Hardware *Hardware
}

// ObjectStoreIdentity is a cluster of object storage appliance nodes that
// serves one S3 endpoint. It has no serial number: IBM does not publish what
// one looks like.
type ObjectStoreIdentity struct {
	Hostname string
	FQDN     string
	Vendor   ApplianceVendor
	Model    string // the storage nodes'
	OS       *ApplianceOS

	S3Endpoint string // "https://ibm-obj-01.contoso.com"
	Buckets    int
	Capacity   StorageCapacity
	Nodes      []ObjectStoreNode

	ManagementInterface *NetworkInterface

	// Clock is how the store keeps time (populated by environment generation).
	Clock *MachineClock
	// Location is the smallest place that holds all of the store's nodes, which
	// have their own (populated by environment generation). It is nil when they are
	// in several datacenters, each of which is a site.
	Location *PhysicalLocation
}

// The one object store model is an IBM Cloud Object Storage system of twelve
// Slicestor 2212A nodes, IBM's standard layout for them. Each object becomes
// twelve slices, one per node, of which any six restore it.
const (
	slicestorNodes  = 12
	slicestorDrives = 12
	slicestorUsable = 0.5
	maxVaults       = 1000 // a vault is a bucket
)

// slicestorDriveTB lists the drive sizes offered for the Slicestor 2212A.
var slicestorDriveTB = []float64{4, 6, 8, 10}

func (b *machineBuilder) objectStore() *ObjectStoreIdentity {
	nodes := make([]ObjectStoreNode, slicestorNodes)
	for i := range nodes {
		nodes[i] = ObjectStoreNode{Name: fmt.Sprintf("node%02d", i+1), Drives: slicestorDrives}
	}
	raw := slicestorNodes * slicestorDrives * oneOf(b.r, slicestorDriveTB)
	hostname, fqdn := b.name(VendorIBM, "obj")
	return &ObjectStoreIdentity{
		Hostname:   hostname,
		FQDN:       fqdn,
		Vendor:     VendorIBM,
		Model:      "Slicestor 2212A",
		OS:         b.os(FamilyClevOS),
		S3Endpoint: "https://" + fqdn,
		Buckets:    randRange(b.r, 1, maxVaults),
		Capacity: StorageCapacity{
			RawCapacityTB:       raw,
			UsableCapacityTB:    raw * slicestorUsable,
			EffectiveCapacityTB: raw * slicestorUsable,
			DataReductionRatio:  1,
		},
		Nodes:               nodes,
		ManagementInterface: b.managementInterface(""),
	}
}

// Validate reports whether the identity is well-formed.
func (o *ObjectStoreIdentity) Validate() error {
	const kind = "object store"
	if err := validateMachine(kind, o.Model, o.Vendor, o.ManagementInterface); err != nil {
		return err
	}
	if err := validateMachineOS(kind, o.Model, o.OS); err != nil {
		return err
	}
	if len(o.Nodes) == 0 {
		return fmt.Errorf("%s %q has no nodes", kind, o.Model)
	}
	if o.S3Endpoint == "" {
		return fmt.Errorf("%s %q has no S3 endpoint", kind, o.Model)
	}
	return validateMachineCapacity(kind, o.Model, o.Capacity)
}

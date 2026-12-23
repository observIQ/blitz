package datagen

import (
	"fmt"
)

// BackupApplianceIdentity is a deduplicating backup target.
type BackupApplianceIdentity struct {
	Hostname string
	FQDN     string
	Vendor   ApplianceVendor
	Model    string
	Serial   string
	OS       *ApplianceOS

	Protocols []string // what backups arrive over: "nfs", "smb", "ost", "vtl"
	// RawCapacityTB is 0 on the models whose vendor publishes only the usable
	// capacity.
	Capacity StorageCapacity

	ManagementInterface *NetworkInterface

	// Clock is how the appliance keeps time (populated by environment generation).
	Clock *MachineClock
	// Location is where the appliance is (populated by environment generation).
	Location *PhysicalLocation
	// Hardware is what the appliance is built from (populated by environment
	// generation).
	Hardware *Hardware
}

// backupApplianceSpec describes a backup appliance.
type backupApplianceSpec struct {
	model    string
	usableTB []int // the capacities it is licensed for
	disks    int   // 0 when not published
	diskTB   float64
}

// backupApplianceModels is the backup appliance pool, all Quantum DXi. HPE
// StoreOnce, also a backup appliance, is in the storage array pool.
var backupApplianceModels = []backupApplianceSpec{
	{"DXi4800", append([]int{8, 11, 16, 27}, steps(45, 315, 18)...), 0, 0},
	{"DXi9000", steps(51, 1020, 51), 0, 0},
	{"DXi T10-60", steps(15, 60, 15), 6, 15.36},
	{"DXi T10-120", steps(30, 120, 15), 10, 15.36},
	{"DXi T10-240", steps(60, 240, 15), 10, 30.72},
	{"DXi T10-480", steps(120, 480, 15), 10, 61.44},
}

func (b *machineBuilder) backupAppliance() *BackupApplianceIdentity {
	spec := oneOf(b.r, backupApplianceModels)
	usable := float64(oneOf(b.r, spec.usableTB))
	// The range the vendor states for backups, which repeat a lot.
	reduction := float64(randRange(b.r, 10, 50))
	hostname, fqdn := b.name(VendorQuantum, "bkp")
	return &BackupApplianceIdentity{
		Hostname: hostname,
		FQDN:     fqdn,
		Vendor:   VendorQuantum,
		Model:    spec.model,
		// Such as "SV2431BVX10277": year and week, then a sequence number.
		Serial:    fmt.Sprintf("SV%sBVX%s", yearWeek(b.r, 24, 25), randomDigits(b.r, 5)),
		OS:        b.os(FamilyDXi),
		Protocols: []string{"nfs", "smb", "ost", "vtl"},
		Capacity: StorageCapacity{
			RawCapacityTB:       float64(spec.disks) * spec.diskTB,
			UsableCapacityTB:    usable,
			EffectiveCapacityTB: usable * reduction,
			DataReductionRatio:  reduction,
		},
		ManagementInterface: b.managementInterface("eth0"),
	}
}

// Validate reports whether the identity is well-formed.
func (b *BackupApplianceIdentity) Validate() error {
	const kind = "backup appliance"
	if err := validateMachine(kind, b.Model, b.Vendor, b.ManagementInterface); err != nil {
		return err
	}
	if err := validateMachineSerial(kind, b.Model, b.Serial); err != nil {
		return err
	}
	if err := validateMachineOS(kind, b.Model, b.OS); err != nil {
		return err
	}
	if len(b.Protocols) == 0 {
		return fmt.Errorf("%s %q has no protocols", kind, b.Model)
	}
	return validateMachineCapacity(kind, b.Model, b.Capacity)
}

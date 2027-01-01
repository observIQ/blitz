package datagen

import (
	"fmt"
)

// EdgeGatewayIdentity is a gateway between field devices and the network.
type EdgeGatewayIdentity struct {
	Hostname string
	FQDN     string
	Vendor   ApplianceVendor
	Model    string
	Serial   string
	OS       *ApplianceOS

	Protocols []string // spoken to field devices: "dnp3", "iec-101", "iec-104"
	Uplink    string   // "ethernet" or "lte"

	ManagementInterface *NetworkInterface

	// Clock is how the gateway keeps time (populated by environment generation).
	Clock *MachineClock
	// Location is where the gateway is (populated by environment generation).
	Location *PhysicalLocation
	// Hardware is what the gateway is built from (populated by environment
	// generation).
	Hardware *Hardware
}

// The one edge gateway model is the Cisco IR1101. IOS XE translates the SCADA
// protocols but has no Modbus.
func (b *machineBuilder) edgeGateway() *EdgeGatewayIdentity {
	hostname, fqdn := b.name(VendorCisco, "edge")
	return &EdgeGatewayIdentity{
		Hostname:            hostname,
		FQDN:                fqdn,
		Vendor:              VendorCisco,
		Model:               "IR1101-K9",
		Serial:              ciscoSerial(b.r, "FCW", 22, 25),
		OS:                  b.os(FamilyIOSXE),
		Protocols:           []string{"dnp3", "iec-101", "iec-104"},
		Uplink:              oneOf(b.r, []string{"ethernet", "lte"}),
		ManagementInterface: b.managementInterface("GigabitEthernet0/0/0"),
	}
}

// Validate reports whether the identity is well-formed.
func (g *EdgeGatewayIdentity) Validate() error {
	const kind = "edge gateway"
	if err := validateMachine(kind, g.Model, g.Vendor, g.ManagementInterface); err != nil {
		return err
	}
	if err := validateMachineSerial(kind, g.Model, g.Serial); err != nil {
		return err
	}
	if err := validateMachineOS(kind, g.Model, g.OS); err != nil {
		return err
	}
	if len(g.Protocols) == 0 {
		return fmt.Errorf("%s %q has no protocols", kind, g.Model)
	}
	return nil
}

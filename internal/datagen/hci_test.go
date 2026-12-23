package datagen

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// clusterOf returns n nodes of the cluster "big", which is of a type.
func clusterOf(n int, vendor ApplianceVendor, family ApplianceOSFamily, hypervisor OSType) *Environment {
	env := &Environment{}
	for i := range n {
		env.HCINodes = append(env.HCINodes, &HCINodeIdentity{
			Hostname: fmt.Sprintf("node-%d", i), ClusterName: "big",
			OS: &ApplianceOS{Vendor: vendor, Family: family, Version: fmt.Sprintf("1.%d", i)}, Hypervisor: OSInfo{Type: hypervisor},
		})
	}
	return env
}

// The software of a cluster and its hypervisor together say how large it can be. Their
// versions do not.
func TestClusterLimits(t *testing.T) {
	for name, tc := range map[string]struct {
		vendor     ApplianceVendor
		family     ApplianceOSFamily
		hypervisor OSType
		most       int
	}{
		"Cisco HX Data Platform with esxi": {"Cisco", "HX Data Platform", "esxi", 32},
		"Nutanix AOS with nutanix-ahv":     {"Nutanix", "AOS", "nutanix-ahv", 32},
		"Nutanix AOS with esxi":            {"Nutanix", "AOS", "esxi", 48},
		"VMware vSAN with esxi":            {"VMware", "vSAN", "esxi", 64},
	} {
		t.Run(name, func(t *testing.T) {
			graphOf(t, clusterOf(tc.most, tc.vendor, tc.family, tc.hypervisor))

			_, err := NewRelationshipGraph(clusterOf(tc.most+1, tc.vendor, tc.family, tc.hypervisor))
			require.EqualError(t, err, fmt.Sprintf(`the hyperconverged cluster "big" has more than %d nodes, the most of a cluster of the type %q`, tc.most, name))
		})
	}
}

func TestClusterNeedsAKnownType(t *testing.T) {
	const known = `, and Blitz knows "Cisco HX Data Platform with esxi", "Nutanix AOS with esxi", "Nutanix AOS with nutanix-ahv", "VMware vSAN with esxi"`
	noOS := clusterOf(3, "Nutanix", "AOS", OSESXi)
	noOS.HCINodes[0].OS = nil
	mixed := clusterOf(3, "Nutanix", "AOS", OSESXi)
	mixed.HCINodes[2].Hypervisor.Type = OSNutanixAHV
	for name, tc := range map[string]struct {
		env  *Environment
		want string
	}{
		"unknown software":   {clusterOf(3, "Acme", "Pile", OSESXi), `has the type "Acme Pile with esxi"` + known},
		"unknown hypervisor": {clusterOf(3, "Cisco", "HX Data Platform", OSNutanixAHV), `has the type "Cisco HX Data Platform with nutanix-ahv"` + known},
		"another vendor":     {clusterOf(3, "Cisco", "AOS", OSESXi), `has the type "Cisco AOS with esxi"` + known},
		"no hypervisor":      {clusterOf(3, "Nutanix", "AOS", ""), `has the type "Nutanix AOS with no hypervisor"` + known},
		"no software":        {noOS, `has the type "no software with esxi"` + known},
		"two types":          {mixed, `has nodes of the types "Nutanix AOS with esxi" and "Nutanix AOS with nutanix-ahv"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewRelationshipGraph(tc.env)
			require.EqualError(t, err, `the hyperconverged cluster "big" `+tc.want)
		})
	}

	two := clusterOf(32, "Nutanix", "AOS", OSNutanixAHV)
	other := clusterOf(48, "Nutanix", "AOS", OSESXi)
	for i, n := range other.HCINodes {
		n.Hostname, n.ClusterName = fmt.Sprintf("other-%d", i), "other"
	}
	two.HCINodes = slices.Concat(two.HCINodes, other.HCINodes)
	graphOf(t, two)
}

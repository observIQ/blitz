package datagen

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// clusterOf returns n nodes of the cluster "big", which is of a type. HyperFlex nodes
// have a model with small form factor drives.
func clusterOf(n int, vendor ApplianceVendor, family ApplianceOSFamily, hypervisor OSType) *Environment {
	env := &Environment{}
	for i := range n {
		env.HCINodes = append(env.HCINodes, &HCINodeIdentity{
			Hostname: fmt.Sprintf("node-%d", i), ClusterName: "big", Model: modelFor(family),
			OS: &ApplianceOS{Vendor: vendor, Family: family, Version: fmt.Sprintf("1.%d", i)}, Hypervisor: OSInfo{Type: hypervisor},
		})
	}
	return env
}

func modelFor(family ApplianceOSFamily) string {
	if family == FamilyHXDP {
		return "HX220C-M5SX"
	}
	return ""
}

// hyperFlexOf returns n HyperFlex nodes of a model with data drives of a size.
func hyperFlexOf(n int, model string, driveTB float64) *Environment {
	env := clusterOf(n, VendorCisco, FamilyHXDP, OSESXi)
	for _, h := range env.HCINodes {
		h.Model, h.Drives = model, []StorageDrive{{Slot: "1", CapacityTB: driveTB}}
	}
	return env
}

// The model of a HyperFlex node, and for one of them the size of its drives, says how
// large its cluster can be.
func TestHyperFlexModelLimits(t *testing.T) {
	for _, tc := range []struct {
		models  []string
		driveTB float64
		most    int
		of      string
	}{
		{[]string{
			"HX220C-M5SX", "HXAF220C-M5SX", "HX240C-M5SX", "HXAF240C-M5SX", "HXAF220C-M5SN",
			"HX220C-M6S", "HXAF220C-M6S", "HXAF220C-M6SN", "HX240C-M6SX", "HXAF240C-M6SX",
			"HXAF240C-M6SN", "HX225C-M6S", "HXAF225C-M6S", "HX245C-M6SX", "HXAF245C-M6SX",
			"HXAF240C-M5SN", "HX220C-M4S", "HXAF220C-M4S", "HX240C-M4SX", "HXAF240C-M4SX",
		}, 1.2, 32, ""},
		{[]string{"HX240C-M5L"}, 8, 16, ""},
		{[]string{"HX240C-M5L"}, 12, 8, " with 12 TB drives"},
		{[]string{"HX240C-M6L"}, 12, 16, ""},
		{[]string{
			"HX-E-220M5SX", "HXAF-E-220M5SX", "HX-E-240-M5SX", "HXAF-E-240-M5SX", "HX240C-M5SD", "HXAF240C-M5SD",
			"HX-E-220M6S", "HXAF-E-220M6S", "HX-E-220-M6S", "HXAF-E-220-M6S",
			"HX-E-225M6S", "HXAF-E-225M6S", "HX-E-240-M6SX", "HXAF-E-240-M6SX",
			"HX-E-245-M6SX", "HXAF-E-245-M6SX",
		}, 1.2, 4, ""},
	} {
		for _, model := range tc.models {
			t.Run(fmt.Sprintf("%s, %g TB", model, tc.driveTB), func(t *testing.T) {
				graphOf(t, hyperFlexOf(tc.most, model, tc.driveTB))

				_, err := NewRelationshipGraph(hyperFlexOf(tc.most+1, model, tc.driveTB))
				require.EqualError(t, err, fmt.Sprintf(`the hyperconverged cluster "big" has more than %d nodes, the most of a cluster with HyperFlex %s nodes%s`, tc.most, model, tc.of))
			})
		}
	}
}

// The node with the lowest limit counts, wherever it is among the others.
func TestHyperFlexMixedCluster(t *testing.T) {
	for _, at := range []int{0, 8} {
		env := hyperFlexOf(9, "HX240C-M5L", 8)
		env.HCINodes[at].Drives = append(env.HCINodes[at].Drives, StorageDrive{Slot: "2", CapacityTB: 12})
		_, err := NewRelationshipGraph(env)
		require.EqualError(t, err, `the hyperconverged cluster "big" has more than 8 nodes, the most of a cluster with HyperFlex HX240C-M5L nodes with 12 TB drives`)
	}

	mixed := hyperFlexOf(5, "HXAF220C-M5SX", 0.96)
	mixed.HCINodes[4].Model = "HX-E-220M5SX"
	_, err := NewRelationshipGraph(mixed)
	require.EqualError(t, err, `the hyperconverged cluster "big" has more than 4 nodes, the most of a cluster with HyperFlex HX-E-220M5SX nodes`)
}

// Cisco does not take small and large form factor drives in one cluster.
func TestHyperFlexFormFactors(t *testing.T) {
	for _, models := range [][2]string{{"HX240C-M5SX", "HX240C-M5L"}, {"HX240C-M6L", "HXAF240C-M6SX"}} {
		env := hyperFlexOf(3, models[0], 1.2)
		env.HCINodes[2].Model = models[1]
		_, err := NewRelationshipGraph(env)
		require.EqualError(t, err, fmt.Sprintf(`the hyperconverged cluster "big" has HyperFlex %s and %s nodes, and small and large form factor drives cannot be in one cluster`, models[0], models[1]))
	}
}

// A HyperFlex model without a known limit is refused, like a type.
func TestHyperFlexNeedsAKnownModel(t *testing.T) {
	for _, model := range []string{"HX220C-M9", ""} {
		_, err := NewRelationshipGraph(hyperFlexOf(3, model, 1.2))
		require.ErrorContains(t, err, fmt.Sprintf(`the hyperconverged cluster "big" has a node of the model %q, and Blitz knows the HyperFlex models HX-E-220-M6S, `, model))
		require.ErrorContains(t, err, ", HXAF245C-M6SX")
	}
}

// Every model that Blitz generates has a limit, and it is that of the generated clusters.
func TestGeneratedHyperFlexModelsAreKnown(t *testing.T) {
	for _, spec := range hciModels {
		graphOf(t, hyperFlexOf(maxHCICluster, spec.model, spec.drives[0].capacityTB))
	}
}

// The software of a cluster and its hypervisor together say how large it can be, unless the
// model of the nodes says it. Their versions do not.
func TestClusterLimits(t *testing.T) {
	for name, tc := range map[string]struct {
		vendor     ApplianceVendor
		family     ApplianceOSFamily
		hypervisor OSType
		most       int
	}{
		"Nutanix AOS with nutanix-ahv": {"Nutanix", "AOS", "nutanix-ahv", 32},
		"Nutanix AOS with esxi":        {"Nutanix", "AOS", "esxi", 48},
		"VMware vSAN with esxi":        {"VMware", "vSAN", "esxi", 64},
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

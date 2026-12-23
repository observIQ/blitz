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
	const more = `. Another type needs max_cluster_nodes and max_failed_nodes in each node`
	noOS := clusterOf(3, "Nutanix", "AOS", OSESXi)
	noOS.HCINodes[0].OS = nil
	mixed := clusterOf(3, "Nutanix", "AOS", OSESXi)
	mixed.HCINodes[2].Hypervisor.Type = OSNutanixAHV
	for name, tc := range map[string]struct {
		env  *Environment
		want string
	}{
		"unknown software":   {clusterOf(3, "Acme", "Pile", OSESXi), `has the type "Acme Pile with esxi"` + known + more},
		"unknown hypervisor": {clusterOf(3, "Cisco", "HX Data Platform", OSNutanixAHV), `has the type "Cisco HX Data Platform with nutanix-ahv"` + known + more},
		"another vendor":     {clusterOf(3, "Cisco", "AOS", OSESXi), `has the type "Cisco AOS with esxi"` + known + more},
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

// limited sets the largest cluster that the nodes of env say their maker supports. The last
// value is for all further nodes.
func limited(env *Environment, most ...int) *Environment {
	for i, n := range env.HCINodes {
		n.MaxClusterNodes = most[min(i, len(most)-1)]
	}
	return env
}

// losing sets how many nodes the cluster of env can lose, as its nodes say. The last value
// is for all further nodes, and -9 is for a node that does not say it.
func losing(env *Environment, lost ...int) *Environment {
	for i, n := range env.HCINodes {
		if v := lost[min(i, len(lost)-1)]; v != -9 {
			n.MaxFailedNodes = &v
		}
	}
	return env
}

// acme returns a cluster of a type that Blitz does not know, which says all it has to.
func acme(n int) *Environment { return losing(limited(clusterOf(n, "Acme", "Pile", "kvm"), 128), 0) }

// A cluster of a type that Blitz does not know says itself how large it can be, and one of a
// known type can only lower its limit.
func TestClusterThatNamesItsLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		env  *Environment
		want string // the error, if there is one
	}{
		"smallest":                   {limited(acme(1), 1), ""},
		"largest":                    {limited(acme(128), 128), ""},
		"known type, as many":        {limited(clusterOf(48, "Nutanix", "AOS", OSESXi), 128), ""},
		"known type, some name it":   {limited(clusterOf(3, "Nutanix", "AOS", OSESXi), 0, 8, 0), ""},
		"too many":                   {limited(acme(17), 16), `has more than 16 nodes, its max_cluster_nodes`},
		"known type, fewer":          {limited(clusterOf(17, "Nutanix", "AOS", OSESXi), 16), `has more than 16 nodes, its max_cluster_nodes`},
		"known type, the last names": {limited(clusterOf(4, "Nutanix", "AOS", OSESXi), 0, 0, 0, 3), `has more than 3 nodes, its max_cluster_nodes`},
		"known type, more":           {limited(clusterOf(49, "Nutanix", "AOS", OSESXi), 128), `has more than 48 nodes, the most of a cluster of the type "Nutanix AOS with esxi"`},
		"over 128":                   {limited(acme(3), 129), `has a node with the max_cluster_nodes 129, and that has to be from 1 to 128`},
		"known type, over 128":       {limited(clusterOf(3, "Nutanix", "AOS", OSESXi), 129), `has a node with the max_cluster_nodes 129, and that has to be from 1 to 128`},
		"negative":                   {limited(acme(3), -1), `has a node with the max_cluster_nodes -1, and that has to be from 1 to 128`},
		"different":                  {limited(acme(3), 8, 8, 9), `has nodes with the max_cluster_nodes 8 and 9`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewRelationshipGraph(tc.env)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, `the hyperconverged cluster "big" `+tc.want)
		})
	}

	_, err := NewRelationshipGraph(limited(acme(3), 8, 0))
	require.ErrorContains(t, err, `has the type "Acme Pile with kvm"`, "each node names it")
	_, err = NewRelationshipGraph(losing(limited(clusterOf(3, "Acme", "Pile", ""), 8), 0))
	require.ErrorContains(t, err, `has the type "Acme Pile with no hypervisor"`, "a type that is not complete is none")
}

// A cluster of a type that Blitz does not know says itself how many nodes it can lose. In one
// of a known type that is the choice of the administrator, as far as the vendor allows it.
func TestClusterThatNamesItsLosses(t *testing.T) {
	hyperFlex := func(n int) *Environment { return clusterOf(n, "Cisco", "HX Data Platform", OSESXi) }
	nutanix := func(n int) *Environment { return clusterOf(n, "Nutanix", "AOS", OSNutanixAHV) }
	vSAN := func(n int) *Environment { return clusterOf(n, "VMware", "vSAN", OSESXi) }

	for name, tc := range map[string]struct {
		of   func(int) *Environment
		most map[int]int // to lose, by the number of nodes
	}{
		"Acme Pile with kvm":               {acme, map[int]int{1: 0, 2: 1, 3: 2, 128: 127}},
		"Cisco HX Data Platform with esxi": {hyperFlex, map[int]int{1: 0, 2: 1, 3: 1, 4: 1, 5: 2, 32: 2}},
		"Nutanix AOS with nutanix-ahv":     {nutanix, map[int]int{1: 0, 2: 1, 3: 1, 4: 1, 5: 2, 32: 2}},
		"VMware vSAN with esxi":            {vSAN, map[int]int{1: 0, 2: 1, 3: 1, 4: 1, 5: 2, 6: 2, 7: 3, 64: 3}},
	} {
		beyond := EffectDown
		if name == "VMware vSAN with esxi" {
			beyond = EffectDegraded
		}
		for size, most := range tc.most {
			t.Run(fmt.Sprintf("%s, %d nodes", name, size), func(t *testing.T) {
				for _, lost := range []int{0, most} {
					survives(t, losing(tc.of(size), lost), lost, beyond)
				}
				for _, lost := range []int{-1, most + 1} {
					_, err := NewRelationshipGraph(losing(tc.of(size), lost))
					require.EqualError(t, err, fmt.Sprintf(`the hyperconverged cluster "big" has the max_failed_nodes %d, and one of %d nodes of the type %q can lose 0 to %d`, lost, size, name, most))
				}
			})
		}
	}

	for name, tc := range map[string]struct {
		env  *Environment
		want string
	}{
		"unknown type without it":    {limited(clusterOf(3, "Acme", "Pile", "kvm"), 8), `has the type "Acme Pile with kvm"`},
		"unknown type, one lacks it": {limited(losing(clusterOf(3, "Acme", "Pile", "kvm"), 1, -9), 8), `has the type "Acme Pile with kvm"`},
		"different":                  {losing(nutanix(5), 1, 1, 2), `has nodes with the max_failed_nodes 1 and 2`},
		"the first lacks it":         {losing(nutanix(5), -9, 1), `has nodes with the max_failed_nodes none and 1`},
		"the last lacks it":          {losing(nutanix(3), 0, 0, -9), `has nodes with the max_failed_nodes 0 and none`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewRelationshipGraph(tc.env)
			require.ErrorContains(t, err, `the hyperconverged cluster "big" `+tc.want)
		})
	}
}

// The graph and the wire take the largest cluster that there can be.
func TestTheLargestCluster(t *testing.T) {
	g := graphOf(t, losing(acme(128), 3))
	require.Len(t, ofType(g, ReplicatesTo), 128*127)
	node := func(i int) Endpoint { return Endpoint{MachineID: fmt.Sprintf("hci_node/node-%d", i)} }
	require.Empty(t, g.Affected(node(0), node(1), node(2)))
	require.Len(t, g.Affected(node(0), node(1), node(2), node(3)), 124)
}

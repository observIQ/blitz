package datagen

import (
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGenerateNetworkSystem_AllModels(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	for _, spec := range networkModels {
		n := generateNetworkSystem(r, spec)

		if err := n.Validate(); err != nil {
			t.Errorf("%s: Validate() = %v, want nil", spec.model, err)
		}
		if n.Vendor != spec.vendor {
			t.Errorf("%s: vendor = %q, want %q", spec.model, n.Vendor, spec.vendor)
		}
		if n.Model != spec.model {
			t.Errorf("model = %q, want %q", n.Model, spec.model)
		}
		if n.OS == nil || n.OS.Vendor != spec.vendor || n.OS.Family != spec.osFamily {
			t.Errorf("%s: OS = %v, want vendor %q family %q", spec.model, n.OS, spec.vendor, spec.osFamily)
		}
		// Facet presence must match the spec mask exactly.
		checks := []struct {
			name    string
			present bool
			want    bool
		}{
			{"L2", n.L2Switching != nil, spec.facets.has(facetL2)},
			{"L3", n.L3Routing != nil, spec.facets.has(facetL3)},
			{"firewall", n.Firewall != nil, spec.facets.has(facetFirewall)},
			{"loadbalancing", n.LoadBalancing != nil, spec.facets.has(facetLB)},
			{"wireless", n.Wireless != nil, spec.facets.has(facetWireless)},
		}
		for _, c := range checks {
			if c.present != c.want {
				t.Errorf("%s: %s facet present = %v, want %v", spec.model, c.name, c.present, c.want)
			}
		}
		if n.ManagementInterface == nil {
			t.Errorf("%s: nil management interface", spec.model)
		}
	}
}

func TestNetworkSystemIdentity_Validate(t *testing.T) {
	good := generateNetworkSystem(rand.New(rand.NewSource(1)), networkModels[0]) // Catalyst 9300: L2+L3

	mutate := func(fn func(n *NetworkSystemIdentity)) *NetworkSystemIdentity {
		cp := *good
		fn(&cp)
		return &cp
	}

	tests := []struct {
		name    string
		n       *NetworkSystemIdentity
		wantErr bool
	}{
		{"valid", good, false},
		{"empty vendor", mutate(func(n *NetworkSystemIdentity) { n.Vendor = "" }), true},
		{"empty model", mutate(func(n *NetworkSystemIdentity) { n.Model = "" }), true},
		{"empty serial", mutate(func(n *NetworkSystemIdentity) { n.Serial = "" }), true},
		{"nil OS", mutate(func(n *NetworkSystemIdentity) { n.OS = nil }), true},
		{"invalid OS", mutate(func(n *NetworkSystemIdentity) { n.OS = &ApplianceOS{} }), true},
		// Device vendor need not equal OS vendor: appliances run base/third-party
		// OSes (an Arista box can report its underlying Fedora layer).
		{"device vendor differs from OS vendor", mutate(func(n *NetworkSystemIdentity) { n.Vendor = VendorArista }), false},
		{"OS vendor incoherent with family", mutate(func(n *NetworkSystemIdentity) {
			n.OS = &ApplianceOS{Vendor: VendorFortinet, Family: FamilyNimbleOS, Version: "6.1.2.0"}
		}), true},
		{"no facets", mutate(func(n *NetworkSystemIdentity) {
			n.L2Switching, n.L3Routing, n.Firewall, n.LoadBalancing, n.Wireless = nil, nil, nil, nil, nil
			n.VPNTermination, n.WANOptimization, n.Proxy, n.DPI = nil, nil, nil, nil
		}), true},
		{"only a proxy", mutate(func(n *NetworkSystemIdentity) {
			n.L2Switching, n.L3Routing, n.DPI = nil, nil, nil
			n.Proxy = &ProxyCapability{Reverse: true}
		}), false},
		{"proxy without a direction", mutate(func(n *NetworkSystemIdentity) { n.Proxy = &ProxyCapability{} }), true},
		{"DPI without an engine", mutate(func(n *NetworkSystemIdentity) { n.DPI = &DPICapability{} }), true},
		{"VPN without a protocol", mutate(func(n *NetworkSystemIdentity) { n.VPNTermination = &VPNTerminationCapability{} }), true},
		{"VPN on a device with no firewall", mutate(func(n *NetworkSystemIdentity) {
			n.VPNTermination = &VPNTerminationCapability{Protocols: []string{"ipsec"}}
		}), false},
		{"firewall terminates VPNs without the facet", mutate(func(n *NetworkSystemIdentity) {
			n.Firewall = &FirewallCapability{VPNTermination: true}
		}), true},
		{"VPN facet on a firewall that terminates none", mutate(func(n *NetworkSystemIdentity) {
			n.Firewall = &FirewallCapability{}
			n.VPNTermination = &VPNTerminationCapability{Protocols: []string{"ipsec"}}
		}), true},
		{"no interfaces", mutate(func(n *NetworkSystemIdentity) { n.Interfaces = nil }), true},
		{"nil management interface", mutate(func(n *NetworkSystemIdentity) { n.ManagementInterface = nil }), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.n.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestNetworkSerial_UnknownVendor(t *testing.T) {
	// An unmapped vendor falls back to a generic uppercase-alphanumeric serial.
	got := networkSerial(rand.New(rand.NewSource(3)), ApplianceVendor("acme"))
	if len(got) != 12 {
		t.Errorf("fallback serial %q has length %d, want 12", got, len(got))
	}
}

func TestRandomNetworkSystemIdentity_Deterministic(t *testing.T) {
	a := RandomNetworkSystemIdentity(rand.New(rand.NewSource(99)))
	b := RandomNetworkSystemIdentity(rand.New(rand.NewSource(99)))
	if !reflect.DeepEqual(a, b) {
		t.Error("same seed produced different network systems")
	}
	if err := a.Validate(); err != nil {
		t.Errorf("RandomNetworkSystemIdentity produced invalid system: %v", err)
	}
}

func TestApplianceVendorShortFallsBackToNet(t *testing.T) {
	if got := applianceVendorShort(ApplianceVendor("unlisted")); got != "net" {
		t.Fatalf("applianceVendorShort(unlisted) = %q, want net", got)
	}
}

// The ports are those of the vendor's data sheet, under the names that the device
// gives them.
func TestPortsAreThoseOfTheModel(t *testing.T) {
	run := func(format string, from, to int) []string {
		var out []string
		for i := from; i <= to; i++ {
			out = append(out, fmt.Sprintf(format, i))
		}
		return out
	}
	want := map[string][]string{
		"Catalyst 9300-48P":    run("GigabitEthernet1/0/%d", 1, 48),
		"Catalyst 9500-48Y4C":  slices.Concat(run("TwentyFiveGigE1/0/%d", 1, 48), run("HundredGigE1/0/%d", 49, 52)),
		"Nexus 9336C-FX2":      run("Ethernet1/%d", 1, 36),
		"Catalyst 9800-40 WLC": run("TenGigabitEthernet0/0/%d", 0, 3),
		"DCS-7050SX3-48YC8":    slices.Concat(run("Ethernet%d", 1, 48), run("Ethernet%d/1", 49, 56)),
		"DCS-7280SR3-48YC8":    slices.Concat(run("Ethernet%d", 1, 48), run("Ethernet%d/1", 49, 56)),
		"EX4300-48T":           run("ge-0/0/%d", 0, 47),
		"SRX1500":              slices.Concat(run("ge-0/0/%d", 0, 15), run("xe-0/0/%d", 16, 19)),
		"MX240":                slices.Concat(run("ge-0/0/%d", 0, 9), run("ge-0/1/%d", 0, 9), run("ge-0/2/%d", 0, 9), run("ge-0/3/%d", 0, 9), run("ge-1/0/%d", 0, 7)), // up to so many, by its cards
		"BIG-IP i5800":         slices.Concat(run("1.%d", 1, 4), run("2.%d", 1, 4), run("%d.0", 3, 6)),
		"PA-3220":              run("ethernet1/%d", 1, 20),
		"FortiGate 100F":       slices.Concat(run("port%d", 1, 20), []string{"x1", "x2", "wan1", "wan2", "dmz", "ha1", "ha2"}),
	}
	management := map[string]string{
		"Catalyst 9300-48P":    "GigabitEthernet0/0",
		"Catalyst 9500-48Y4C":  "GigabitEthernet0/0",
		"Nexus 9336C-FX2":      "mgmt0",
		"Catalyst 9800-40 WLC": "GigabitEthernet0",
		"DCS-7050SX3-48YC8":    "Management1",
		"DCS-7280SR3-48YC8":    "Management1",
		"EX4300-48T":           "me0",
		"SRX1500":              "fxp0",
		"MX240":                "fxp0",
		"BIG-IP i5800":         "mgmt",
		"PA-3220":              "mgmt",
		"FortiGate 100F":       "mgmt", // the 28th of its interfaces
	}
	require.Len(t, want, len(networkModels), "every model needs an expectation")
	require.Len(t, management, len(networkModels), "every model needs an expectation")
	for model, names := range want {
		t.Run(model, func(t *testing.T) {
			counts := map[int]bool{}
			for seed := range int64(100) {
				n := deviceOf(t, model, seed)
				var got []string
				addresses := map[string]bool{n.ManagementInterface.MACAddress: true}
				for _, i := range n.Interfaces {
					got = append(got, i.Name)
					require.False(t, addresses[i.MACAddress], "%s twice", i.MACAddress)
					addresses[i.MACAddress] = true
				}
				counts[len(got)] = true
				if model == "MX240" {
					require.GreaterOrEqual(t, len(got), 4)
					require.Equal(t, names[:len(got)], got)
				} else {
					require.Equal(t, names, got)
				}
				require.Equal(t, n, deviceOf(t, model, seed), "the same seed gives the same ports")
				require.Equal(t, management[model], n.ManagementInterface.Name)
			}
			require.Equal(t, model == "MX240", len(counts) > 1, "only the MX240 has a varying number")
		})
	}
}

func TestCatalyst9800ManagesUpTo2000AccessPoints(t *testing.T) {
	for seed := range int64(20) {
		require.Equal(t, 2000, deviceOf(t, "Catalyst 9800-40 WLC", seed).Wireless.MaxAPs)
	}
}

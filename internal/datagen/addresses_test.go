package datagen

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// drawnFleet is the fleet of clockEnvironment as the stages draw it, before
// any machine gets another address.
func drawnFleet(t *testing.T, seed int64, opts EnvironmentOpts) *Environment {
	t.Helper()
	opts.Now = clockNow
	o := defaultOpts(&opts)
	domain := GenerateDomainIdentity(seed, o.DomainName, o.Now)
	networks := generateNetworksList(seed, o.NetworkCount)
	systems, err := generateSystems(seed, seed, seed, o.SystemCount, o.RequiredHosts, DomainWindows, domain, networks, o.Now, nil)
	require.NoError(t, err)
	env := &Environment{
		DNSSuffix: o.DomainName, Domain: domain, Networks: networks, Systems: systems,
		StorageSystems: generateStorageSystems(seed, o.StorageSystemCount, networks),
		NetworkSystems: generateNetworkSystems(seed, o.NetworkSystemCount, networks, o.RequiredVendors, o.RequiredRouters),
	}
	addMachineTypes(env, seed, o)
	return env
}

// addresses lists what an interface has that no other may have.
func addresses(i *NetworkInterface) []string {
	var out []string
	for _, a := range []string{i.IPv4, i.IPv6, i.MACAddress} {
		if a != "" {
			out = append(out, a)
		}
	}
	return out
}

// reservedIn reports whether no machine may have address in network.
func reservedIn(t *testing.T, network *NetworkIdentity, address string) bool {
	t.Helper()
	ip, subnet, err := net.ParseCIDR(network.CIDR)
	require.NoError(t, err)
	last := make(net.IP, 4)
	for i, b := range subnet.IP.To4() {
		last[i] = b | ^subnet.Mask[i]
	}
	return address == network.Gateway || address == ip.String() || address == last.String()
}

// interfaceID returns the half of an IPv6 address that names the interface.
func interfaceID(t *testing.T, address string) string {
	t.Helper()
	if address == "" {
		return ""
	}
	a, err := netip.ParseAddr(address)
	require.NoError(t, err)
	b := a.As16()
	return hex.EncodeToString(b[8:])
}

// reservedID reports whether the registry of RFC 5453 has the interface ID.
func reservedID(id string) bool {
	return id == "0000000000000000" || id >= "02005efffe000000" && id <= "02005efffeffffff" || id >= "fdffffffffffff80" && id <= "fdffffffffffffff"
}

// requireOwnAddresses checks the addresses of env without ValidateAddresses,
// and then that it agrees.
func requireOwnAddresses(t *testing.T, env *Environment, at string) {
	t.Helper()
	networks := map[string]*NetworkIdentity{}
	prefixes := map[string]netip.Prefix{}
	for _, n := range env.Networks {
		require.NoError(t, n.Validate(), at)
		require.NotContains(t, networks, n.ID, at)
		networks[n.ID], prefixes[n.ID] = n, netip.MustParsePrefix(n.CIDR)
	}
	owner := map[string]string{}
	for _, m := range env.Machines() {
		ifaces := m.interfaces()
		require.NotEmpty(t, ifaces, "%s: %s", at, m.ID)
		require.NotEmpty(t, ifaces[0].IPv4, "%s: %s", at, m.ID)
		for _, i := range ifaces {
			require.NotEmpty(t, i.MACAddress, "%s: %s", at, m.ID)
			for _, a := range addresses(i) {
				if other, taken := owner[a]; taken {
					t.Fatalf("%s: %s and %s both have %s", at, other, m.ID, a)
				}
				owner[a] = m.ID
			}
			if i.IPv4 == "" {
				continue // a data port
			}
			n := networks[i.SubnetID]
			require.NotNil(t, n, "%s: %s is in subnet %q", at, m.ID, i.SubnetID)
			if !prefixes[n.ID].Contains(netip.MustParseAddr(i.IPv4)) || reservedIn(t, n, i.IPv4) {
				t.Fatalf("%s: %s has %s in %s", at, m.ID, i.IPv4, n.CIDR)
			}
			if m.Kind == KindSystem {
				require.NotEmpty(t, i.IPv6, "%s: %s", at, m.ID)
			}
			if i.IPv6 != "" && (!netip.MustParsePrefix(n.IPv6CIDR).Contains(netip.MustParseAddr(i.IPv6)) || reservedID(interfaceID(t, i.IPv6))) {
				t.Fatalf("%s: %s has %s in %s", at, m.ID, i.IPv6, n.IPv6CIDR)
			}
			vlan := 0 // a management interface names none, also after a move to another subnet
			if m.Kind == KindSystem {
				vlan = n.VLAN
			}
			if i.VLAN != vlan {
				t.Fatalf("%s: %s in subnet %s has VLAN %d, not %d", at, m.ID, n.Name, i.VLAN, vlan)
			}
		}
	}
	require.NoError(t, ValidateAddresses(env), at)
}

func TestEveryMachineHasItsOwnAddresses(t *testing.T) {
	t.Parallel()
	for _, size := range []struct{ systems, seeds int }{{1, 20}, {20, 60}, {50, 40}, {200, 20}, {1000, 6}, {5000, 2}} {
		for _, instances := range []int{0, 3} {
			for seed := range int64(size.seeds) {
				opts := EnvironmentOpts{SystemCount: size.systems}
				if instances > 0 {
					opts = partitionNeeds(opts, instances)
				}
				env := clockEnvironment(t, sharedSeed(seed), opts)
				requireOwnAddresses(t, env, fmt.Sprintf("%d systems, %d instances, seed %d", size.systems, instances, seed))
			}
		}
	}
}

// Every way to add machines, and fewer or more subnets than the default.
func TestEveryFleetHasItsOwnAddresses(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string]EnvironmentOpts{
		"one subnet":       {NetworkCount: 1, SystemCount: 300},
		"no management":    {NetworkCount: 3, SystemCount: 300, HCINodeCount: 200},
		"many subnets":     {NetworkCount: 300, SystemCount: 600},
		"many appliances":  {StorageSystemCount: 300, NetworkSystemCount: 300, HCINodeCount: 300, EdgeGatewayCount: 300, BackupApplianceCount: 40, ObjectStoreCount: 40, MainframeCount: 40},
		"required":         {SystemCount: 300, RequiredHosts: partitionNeeds(EnvironmentOpts{}, 1).RequiredHosts, RequiredVendors: []ApplianceVendor{VendorF5, VendorF5, VendorF5}, RequiredRouters: 12},
		"several instance": partitionNeeds(threeDatacenters, 6),
	} {
		for seed := range int64(5) {
			requireOwnAddresses(t, clockEnvironment(t, sharedSeed(seed), opts), fmt.Sprintf("%s, seed %d", name, seed))
		}
	}
}

// TestMachinesKeepAFreeAddress pins that an address changes only when another
// machine had it first, or when no machine may have it.
func TestMachinesKeepAFreeAddress(t *testing.T) {
	t.Parallel()
	for _, size := range []struct{ systems, seeds int }{{20, 60}, {200, 10}, {1000, 3}, {5000, 1}} {
		moved, changedMAC, machines := 0, 0, 0
		for seed := range int64(size.seeds) {
			opts := EnvironmentOpts{SystemCount: size.systems}
			drawn, env := drawnFleet(t, seed, opts), clockEnvironment(t, sharedSeed(seed), opts)
			networks := map[string]*NetworkIdentity{}
			for i, n := range drawn.Networks {
				networks[n.ID] = n
				require.Equal(t, n, env.Networks[i])
			}
			taken := map[string]bool{}
			now := env.Machines()
			for i, m := range drawn.Machines() {
				machines++
				require.Equal(t, m.ID, now[i].ID)
				for j, want := range m.interfaces() {
					got := now[i].interfaces()[j]
					require.Equal(t, want.Name, got.Name)
					if want.IPv4 != "" && !taken[want.IPv4] && !reservedIn(t, networks[want.SubnetID], want.IPv4) {
						require.Equal(t, []any{want.IPv4, want.SubnetID, want.VLAN}, []any{got.IPv4, got.SubnetID, got.VLAN}, m.ID)
					} else if want.IPv4 != "" {
						require.NotEqual(t, want.IPv4, got.IPv4, m.ID)
						moved++
					}
					if !taken[want.MACAddress] {
						require.Equal(t, want.MACAddress, got.MACAddress, m.ID)
					} else {
						require.NotEqual(t, want.MACAddress, got.MACAddress, m.ID)
						require.Equal(t, want.MACAddress[:8], got.MACAddress[:8], "only the lower half changes")
						changedMAC++
					}
					require.Equal(t, interfaceID(t, want.IPv6), interfaceID(t, got.IPv6), m.ID)
					for _, a := range addresses(want) {
						taken[a] = true
					}
				}
			}
		}
		require.NotZero(t, moved)
		t.Logf("%d systems, per fleet: %.1f of %.0f machines got another IPv4 address, %.1f interfaces another MAC address", size.systems,
			float64(moved)/float64(size.seeds), float64(machines)/float64(size.seeds), float64(changedMAC)/float64(size.seeds))
	}
}

// dropAddresses clears the addresses, which depend on the other machines, for tests of
// everything else that a seed gives.
func dropAddresses(env *Environment) {
	for _, m := range env.Machines() {
		for _, i := range m.interfaces() {
			i.IPv4, i.IPv6, i.MACAddress = "", "", ""
		}
	}
}

// hasConflict reports whether two interfaces of a drawn fleet have one address,
// or one has an address that is reserved.
func hasConflict(t *testing.T, env *Environment) bool {
	t.Helper()
	networks := map[string]*NetworkIdentity{}
	for _, n := range env.Networks {
		networks[n.ID] = n
	}
	seen := map[string]bool{}
	for _, m := range env.Machines() {
		for _, i := range m.interfaces() {
			for _, a := range addresses(i) {
				if seen[a] {
					return true
				}
				seen[a] = true
			}
			if i.IPv4 != "" && reservedIn(t, networks[i.SubnetID], i.IPv4) {
				return true
			}
		}
	}
	return false
}

// Giving machines addresses of their own must not move those of fleets in which no two
// shared one. The hash has only the interface ID of an IPv6 address, since the other
// half was random before. It changes only when a wrong value, such as a port, is
// corrected.
func TestFleetsWithoutConflictsKeepTheirAddresses(t *testing.T) {
	t.Parallel()
	h := sha256.New()
	fleets := 0
	for seed := range int64(400) {
		if hasConflict(t, drawnFleet(t, seed, EnvironmentOpts{})) {
			continue
		}
		fleets++
		env := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{})
		for _, n := range env.Networks {
			_, _ = fmt.Fprintln(h, seed, n.ID, n.Name, n.CIDR, n.IPv6CIDR, n.Gateway, n.VLAN, n.DHCPEnabled, n.Zone)
		}
		for _, m := range env.Machines() {
			for _, i := range m.interfaces() {
				_, _ = fmt.Fprintln(h, m.ID, i.Name, i.IPv4, interfaceID(t, i.IPv6), i.MACAddress, i.SubnetID, i.VLAN)
			}
		}
	}
	assert.Equal(t, 17, fleets)
	assert.Equal(t, "2dfcb1f2b03e1f56eb0de898e19d154ab1566fb2d22404921418078662339305", hex.EncodeToString(h.Sum(nil)))
}

// The addresses that machines get instead of a taken one are seeded output too.
func TestReplacedAddressesStayTheSame(t *testing.T) {
	h := sha256.New()
	env := clockEnvironment(t, sharedSeed(5), partitionNeeds(EnvironmentOpts{SystemCount: 1000}, 2))
	for _, m := range env.Machines() {
		for _, i := range m.interfaces() {
			_, _ = fmt.Fprintln(h, m.ID, i.IPv4, interfaceID(t, i.IPv6), i.MACAddress, i.SubnetID, i.VLAN)
		}
	}
	assert.Equal(t, "125b4520d22f749109b8344530ca0f9b8514aff7830cada0c3af0da505e77a2c", hex.EncodeToString(h.Sum(nil)))
}

func TestFullSubnetsGetMoreOfTheirKind(t *testing.T) {
	t.Parallel()
	for _, count := range []int{4, 7} {
		opts := EnvironmentOpts{SystemCount: 1000, NetworkCount: count}
		env := clockEnvironment(t, sharedSeed(5), opts)
		require.Equal(t, generateNetworksList(5, count), env.Networks[:count], "the configured subnets stay")
		require.Greater(t, len(env.Networks), count)
		vlans, holds := map[int]bool{}, map[string]int{}
		for _, m := range env.Machines() {
			holds[m.interfaces()[0].SubnetID]++
		}
		parents := map[string]*NetworkIdentity{}
		var prefixes []netip.Prefix
		for i, n := range env.Networks {
			require.False(t, vlans[n.VLAN], "VLAN %d", n.VLAN)
			require.True(t, n.VLAN > 0 && n.VLAN < 4095)
			vlans[n.VLAN] = true
			prefix := netip.MustParsePrefix(n.CIDR)
			for _, p := range prefixes {
				require.False(t, prefix.Overlaps(p), "%s and %s", prefix, p)
			}
			prefixes = append(prefixes, prefix)
			parents[n.Name] = n
			if i < count {
				continue
			}
			require.Equal(t, fmt.Sprintf("net-%02d", i+1), n.ID)
			parent := parents[n.Name[:strings.LastIndex(n.Name, "-")]]
			require.NotNil(t, parent, n.Name)
			require.Equal(t, []any{parent.Zone, parent.DHCPEnabled}, []any{n.Zone, n.DHCPEnabled})
			require.True(t, prefix.Contains(netip.MustParseAddr(n.Gateway)))
			require.NotEmpty(t, n.IPv6CIDR)
			require.NotZero(t, holds[n.ID], "%s is not needed", n.Name)
			require.Equal(t, 253, holds[parent.ID], "%s is not full yet", parent.Name)
		}
		require.Contains(t, parents, "Server-VLAN-04")
		require.NotContains(t, parents, "DMZ-02")
		require.Equal(t, env, clockEnvironment(t, sharedSeed(5), opts), "the same seed gives the same addresses")
	}
}

// requireKept checks that more has every machine of env, with its addresses.
func requireKept(t *testing.T, env, more *Environment, at string) {
	t.Helper()
	now := machinesByID(more)
	for _, m := range env.Machines() {
		require.Equal(t, m.interfaces(), now[m.ID].interfaces(), "%s: %s", at, m.ID)
	}
	require.Equal(t, env.Networks, more.Networks[:len(env.Networks)], at)
}

// TestAddedMachinesMoveNoAddress pins that the hosts and devices that
// generators or instances need take only what is left.
func TestAddedMachinesMoveNoAddress(t *testing.T) {
	t.Parallel()
	needs := partitionNeeds(EnvironmentOpts{}, 0)
	for _, systems := range []int{20, 246, 310} { // the last two fill a subnet
		for seed := range int64(4) {
			env := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{SystemCount: systems})
			previous := env
			for i := range needs.RequiredHosts {
				more := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{SystemCount: systems, RequiredHosts: needs.RequiredHosts[:i+1], RequiredVendors: needs.RequiredVendors})
				requireKept(t, env, more, fmt.Sprintf("%d systems, seed %d, %d required", systems, seed, i+1))
			}
			for n := 1; n <= 5; n++ {
				more := clockEnvironment(t, sharedSeed(seed), partitionNeeds(EnvironmentOpts{SystemCount: systems}, n))
				requireKept(t, previous, more, fmt.Sprintf("%d systems, seed %d, %d instances", systems, seed, n))
				previous = more
			}
		}
	}
}

func addressedHost(name, ipv4, ipv6, mac string) *SystemIdentity {
	return &SystemIdentity{Hostname: name, Interfaces: []NetworkInterface{{IPv4: ipv4, IPv6: ipv6, MACAddress: mac, SubnetID: "a", VLAN: 7}}}
}

func TestContestedAddresses(t *testing.T) {
	env := &Environment{
		Networks: []*NetworkIdentity{{ID: "a", Name: "Lab", CIDR: "10.0.0.0/29", IPv6CIDR: "fd00:a::/64", Gateway: "10.0.0.1", VLAN: 4094, Zone: "dmz", DNSServers: []string{"10.0.0.2"}}},
		Systems: []*SystemIdentity{
			addressedHost("first", "10.0.0.2", "1::ffff:ffff:ffff:ffff", "02:00:00:ff:ff:ff"),
			addressedHost("second", "10.0.0.2", "ff02::ffff:ffff:ffff:ffff", "02:00:00:ff:ff:ff"),
			addressedHost("keeps", "10.0.0.3", "2::1:0:0:0", "02:00:00:00:00:00"),
			addressedHost("gateway", "10.0.0.1", "", "02:00:00:00:00:03"),
			addressedHost("network", "10.0.0.0", "", "02:00:00:00:00:04"),
			addressedHost("broadcast", "10.0.0.7", "", "02:00:00:00:00:05"),
			addressedHost("outside", "10.9.0.7", "3::ffff:ffff:ffff:ffff", "02:00:00:00:00:06"),
		},
	}
	drawn := env.Networks[0]
	book, err := newAddressBook(env)
	require.NoError(t, err)
	require.NoError(t, book.assign(env.Machines()...))
	require.NoError(t, ValidateAddresses(env))
	first, second, keeps, outside := env.Systems[0].Interfaces[0], env.Systems[1].Interfaces[0], env.Systems[2].Interfaces[0], env.Systems[6].Interfaces[0]
	assert.Equal(t, addressedHost("", "10.0.0.2", "fd00:a::ffff:ffff:ffff:ffff", "02:00:00:ff:ff:ff").Interfaces[0], first)
	assert.Equal(t, addressedHost("", "10.0.0.3", "fd00:a:0:0:1::", "02:00:00:00:00:00").Interfaces[0], keeps)
	assert.Equal(t, "02:00:00:00:00:01", second.MACAddress, "the next free one, with the same upper half")
	assert.Equal(t, "fd00:a::1", second.IPv6, "the next free one, after the reserved zero")
	// The subnet has room for five, so two machines are in another.
	require.Len(t, env.Networks, 2)
	assert.Equal(t, &NetworkIdentity{ID: "net-02", Name: "Lab-02", CIDR: "10.11.0.0/24", IPv6CIDR: "fd00:10:11:0::/64", Gateway: "10.11.0.1", VLAN: 2, Zone: "dmz", DNSServers: []string{"10.0.0.2"}}, env.Networks[1])
	assert.Equal(t, "net-02", outside.SubnetID)
	assert.Equal(t, 2, outside.VLAN)
	assert.Equal(t, "fd00:10:11:0:ffff:ffff:ffff:ffff", outside.IPv6, "in the range of the added subnet")
	assert.Equal(t, []*NetworkIdentity{drawn}, book.planned)
}

func TestIPv6AddressesInTheirSubnet(t *testing.T) {
	for name, tc := range map[string]struct{ cidr, gateway, drawn, want string }{
		"only the prefix changes":   {"fd00:a::/64", "", "ff02:1:2:3:4:5:6:7", "fd00:a::4:5:6:7"},
		"subnet with a short range": {"fd00:a::/48", "", "1:2:3:4:5:6:7:8", "fd00:a::5:6:7:8"},
		"IPv4-only subnet":          {"", "", "1:2:3:4:5:6:7:8", ""},
		"machine without one":       {"fd00:a::/64", "", "", ""},
		"gateway":                   {"fd00:a::/64", "fd00:a::1", "1::1", "fd00:a::2"},
		"subnet router":             {"fd00:a::/64", "", "1::", "fd00:a::1"},
		"IANA Ethernet block":       {"fd00:a::/64", "", "1::200:5eff:fe00:0", "fd00:a::200:5eff:ff00:0"},
		"end of the Ethernet block": {"fd00:a::/64", "", "1::200:5eff:feff:ffff", "fd00:a::200:5eff:ff00:0"},
		"subnet anycast":            {"fd00:a::/64", "", "1::fdff:ffff:ffff:ff80", "fd00:a:0:0:fe00::"},
		"end of subnet anycast":     {"fd00:a::/64", "", "1::fdff:ffff:ffff:ffff", "fd00:a:0:0:fe00::"},
		"before subnet anycast":     {"fd00:a::/64", "", "1::fdff:ffff:ffff:ff7f", "fd00:a::fdff:ffff:ffff:ff7f"},
	} {
		t.Run(name, func(t *testing.T) {
			env := &Environment{
				Networks: []*NetworkIdentity{{ID: "a", CIDR: "10.0.0.0/24", IPv6CIDR: tc.cidr, Gateway: tc.gateway}},
				Systems:  []*SystemIdentity{addressedHost("h", "10.0.0.5", tc.drawn, "02:00:00:00:00:01")},
			}
			book, err := newAddressBook(env)
			require.NoError(t, err)
			require.NoError(t, book.assign(env.Machines()...))
			require.Equal(t, tc.want, env.Systems[0].Interfaces[0].IPv6)
			require.NoError(t, ValidateAddresses(env))
		})
	}
}

func TestNoAddressLeft(t *testing.T) {
	fleet := func(hosts int) *Environment {
		env := &Environment{Networks: []*NetworkIdentity{{ID: "a", Name: "Lab", CIDR: "10.0.0.0/29", Gateway: "10.0.0.1", VLAN: 1}}}
		for i := range hosts {
			env.Systems = append(env.Systems, addressedHost(fmt.Sprint("h", i), "10.0.0.2", "", fmt.Sprintf("02:00:00:00:00:%02x", i)))
		}
		return env
	}
	assign := func(env *Environment) error {
		book, err := newAddressBook(env)
		require.NoError(t, err)
		return book.assign(env.Machines()...)
	}
	require.NoError(t, assign(fleet(6)))

	space := fleet(6)
	space.Networks = append(space.Networks, &NetworkIdentity{ID: "b", CIDR: "10.0.0.0/8", VLAN: 2})
	require.ErrorContains(t, assign(space), "room for another subnet")

	for name, change := range map[string]func(*NetworkInterface){
		"not-an-address": func(i *NetworkInterface) { i.IPv4 = "not-an-address" },
		"not-ipv6":       func(i *NetworkInterface) { i.IPv6 = "not-ipv6" },
		"not-a-mac":      func(i *NetworkInterface) { i.MACAddress = "not-a-mac" },
		"nowhere":        func(i *NetworkInterface) { i.SubnetID = "nowhere" },
		"no-ipv4":        func(i *NetworkInterface) { i.IPv4, i.IPv6, i.SubnetID = "", "fd00::1", "no-ipv4" },
	} {
		env := fleet(2)
		change(&env.Systems[0].Interfaces[0])
		change(&env.Systems[1].Interfaces[0])
		require.ErrorContains(t, assign(env), name)
	}
	_, err := newAddressBook(&Environment{Networks: []*NetworkIdentity{{CIDR: "10.0.0.0/31"}}})
	require.ErrorContains(t, err, "10.0.0.0/31")
}

// With more subnets than VLANs, the numbers repeat, each once before one does again.
func TestAddedSubnetsRepeatVLANs(t *testing.T) {
	env := &Environment{}
	for v := 1; v <= 4094; v++ {
		env.Networks = append(env.Networks, &NetworkIdentity{ID: fmt.Sprint(v), Name: "Lab", CIDR: "192.168.0.0/24", VLAN: v})
	}
	book, err := newAddressBook(env)
	require.NoError(t, err)
	var got []int
	for _, parent := range []string{"1", "1", "1", "4093", "4093", "2"} {
		added, err := book.add(book.subnets[parent])
		require.NoError(t, err)
		got = append(got, added.network.VLAN)
	}
	require.Equal(t, []int{2, 3, 4, 4094, 5, 6}, got)
}

// A fleet that cannot have an address for each machine is an error, wherever
// the one without comes from.
func TestGenerateEnvironmentReportsMissingAddresses(t *testing.T) {
	_, err := GenerateEnvironment(sharedSeed(1), &EnvironmentOpts{NetworkCount: 60_000})
	require.ErrorContains(t, err, "10.256.0.0/24")

	nowhere := &SystemIdentity{Hostname: "h", Interfaces: []NetworkInterface{{IPv4: "10.0.0.2", SubnetID: "nowhere"}}}
	orig := genSystems
	defer func() { genSystems = orig }()
	for _, systems := range [][]*SystemIdentity{{nowhere}, {{Hostname: "drawn"}, nowhere}} {
		genSystems = func(_, _, _ int64, _ int, _ []HostRequirement, _ DomainType, _ *DomainIdentity, _ []*NetworkIdentity, _ time.Time, _ *zap.Logger) ([]*SystemIdentity, error) {
			return systems, nil
		}
		_, err := GenerateEnvironment(sharedSeed(1), &EnvironmentOpts{SystemCount: 1})
		require.ErrorContains(t, err, "nowhere")
	}

	env := drawnFleet(t, 1, EnvironmentOpts{})
	env.Networks = append(env.Networks, &NetworkIdentity{ID: "all", CIDR: "10.0.0.0/8", VLAN: 5})
	book, err := newAddressBook(env)
	require.NoError(t, err)
	for _, s := range book.subnets {
		s.full = true
	}
	opts := &EnvironmentOpts{Partitions: instanceNames(1), RequiredHosts: slices.Repeat([]HostRequirement{{OS: OSMacOS}}, 300)}
	require.ErrorContains(t, addPartitions(env, newPlacer(1), book, sharedSeed(1), opts, env.Domain), `network "Workstation-LAN" is full: no room for another subnet`)
}

func TestValidateAddresses(t *testing.T) {
	network := func(cidr, gateway string) []*NetworkIdentity {
		return []*NetworkIdentity{{ID: "a", CIDR: cidr, Gateway: gateway}}
	}
	const mac, mac2 = "02:00:00:00:00:01", "02:00:00:00:00:02"
	lab := network("10.0.0.0/24", "10.0.0.1")
	dual := []*NetworkIdentity{{ID: "a", CIDR: "10.0.0.0/24", IPv6CIDR: "fd00::/64"}}
	nowhere := addressedHost("h", "", "ff02::1", mac)
	nowhere.Interfaces[0].SubnetID = ""
	mapped := addressedHost("h", "", "::ffff:10.0.0.5", mac)
	mapped.Interfaces[0].SubnetID = ""
	array := &StorageSystemIdentity{Serial: "S1", ManagementInterface: &NetworkInterface{IPv4: "10.0.0.5", MACAddress: mac2, SubnetID: "a"}}
	device := &NetworkSystemIdentity{Hostname: "sw", Interfaces: []NetworkInterface{{MACAddress: "02-00-00-00-00-01"}}}
	for name, tc := range map[string]struct {
		env  *Environment
		want string
	}{
		"IPv4 across kinds":     {&Environment{Networks: lab, Systems: []*SystemIdentity{addressedHost("h", "10.0.0.5", "", mac)}, StorageSystems: []*StorageSystemIdentity{array}}, "system/h and storage_system/S1 both have the address 10.0.0.5"},
		"IPv6 outside":          {&Environment{Networks: dual, Systems: []*SystemIdentity{addressedHost("h", "10.0.0.5", "fd00:0:0:1::1", mac)}}, `system/h has the address fd00:0:0:1::1, which is not in subnet "a"`},
		"IPv6 in IPv4 only":     {&Environment{Networks: lab, Systems: []*SystemIdentity{addressedHost("h", "10.0.0.5", "fd00::1", mac)}}, `system/h has the address fd00::1, which is not in subnet "a"`},
		"IPv6 reserved":         {&Environment{Networks: dual, Systems: []*SystemIdentity{addressedHost("h", "10.0.0.5", "fd00::", mac)}}, "fd00::, which is reserved in subnet"},
		"IPv6 multicast":        {&Environment{Systems: []*SystemIdentity{nowhere}}, "system/h has the multicast address ff02::1"},
		"IPv6":                  {&Environment{Networks: dual, Systems: []*SystemIdentity{addressedHost("h", "", "fd00::1", mac), addressedHost("i", "", "fd00:0:0::1", mac2)}}, "system/h and system/i both have the address fd00::1"},
		"MAC of a data port":    {&Environment{Networks: lab, Systems: []*SystemIdentity{addressedHost("h", "", "", mac)}, NetworkSystems: []*NetworkSystemIdentity{device}}, "both have the address " + mac},
		"gateway":               {&Environment{Networks: lab, Systems: []*SystemIdentity{addressedHost("h", "10.0.0.1", "", mac)}}, "10.0.0.1, which is reserved in subnet"},
		"network":               {&Environment{Networks: lab, Systems: []*SystemIdentity{addressedHost("h", "10.0.0.0", "", mac)}}, "reserved"},
		"broadcast":             {&Environment{Networks: lab, Systems: []*SystemIdentity{addressedHost("h", "10.0.0.255", "", mac)}}, "reserved"},
		"outside":               {&Environment{Networks: lab, Systems: []*SystemIdentity{addressedHost("h", "10.0.1.5", "", mac)}}, `system/h has the address 10.0.1.5, which is not in subnet "a"`},
		"unknown subnet":        {&Environment{Systems: []*SystemIdentity{addressedHost("h", "10.0.1.5", "", mac)}}, `subnet "a"`},
		"impossible subnet":     {&Environment{Networks: network("10.0.0.0/40", ""), Systems: []*SystemIdentity{addressedHost("h", "10.0.1.5", "", mac)}}, "10.0.0.0/40"},
		"not an address":        {&Environment{Networks: lab, Systems: []*SystemIdentity{addressedHost("h", "ten", "", mac)}}, `"ten"`},
		"not IPv4":              {&Environment{Networks: lab, Systems: []*SystemIdentity{addressedHost("h", "fd00::1", "", mac)}}, `"fd00::1"`},
		"not IPv6":              {&Environment{Networks: lab, Systems: []*SystemIdentity{addressedHost("h", "", "10.0.0.5", mac)}}, `"10.0.0.5"`},
		"not a gateway":         {&Environment{Networks: network("10.0.0.0/24", "10.0.0.1/24"), Systems: []*SystemIdentity{addressedHost("h", "10.0.0.1", "", mac)}}, `"10.0.0.1/24"`},
		"IPv4 gateway as IPv6":  {&Environment{Networks: network("10.0.0.0/24", "::ffff:10.0.0.1"), Systems: []*SystemIdentity{addressedHost("h", "10.0.0.1", "", mac)}}, `"::ffff:10.0.0.1"`},
		"gateway with a zone":   {&Environment{Networks: network("10.0.0.0/24", "fe80::1%eth0"), Systems: []*SystemIdentity{addressedHost("h", "10.0.0.1", "", mac)}}, `"fe80::1%eth0"`},
		"unknown subnet, no IP": {&Environment{Systems: []*SystemIdentity{addressedHost("h", "", "", mac)}}, `subnet "a", which does not exist`},
		"IPv6 with a zone":      {&Environment{Networks: dual, Systems: []*SystemIdentity{addressedHost("h", "", "fd00::1%eth0", mac)}}, `"fd00::1%eth0"`},
		"IPv4 as IPv6":          {&Environment{Systems: []*SystemIdentity{mapped}}, `"::ffff:10.0.0.5"`},
		"not a MAC":             {&Environment{Networks: lab, Systems: []*SystemIdentity{addressedHost("h", "", "", "x")}}, `"x"`},
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, ValidateAddresses(tc.env), tc.want)
		})
	}
	require.NoError(t, ValidateAddresses(&Environment{}))
	require.NoError(t, ValidateAddresses(&Environment{
		Networks:       []*NetworkIdentity{{ID: "unused"}},
		Systems:        []*SystemIdentity{{Hostname: "bare"}, {Hostname: "bonded", Interfaces: []NetworkInterface{{MACAddress: mac}, {MACAddress: mac}}}},
		StorageSystems: []*StorageSystemIdentity{{Serial: "S1"}, {Serial: "S2", ManagementInterface: &NetworkInterface{IPv4: "10.0.0.1"}}},
	}), "a bond has one address on two interfaces, and an address or a subnet may be missing")
}

func BenchmarkGenerateEnvironment(b *testing.B) {
	for _, systems := range []int{20, 5000} {
		b.Run(fmt.Sprint(systems), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := GenerateEnvironment(sharedSeed(1), &EnvironmentOpts{SystemCount: systems, Now: clockNow}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

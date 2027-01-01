package datagen

import (
	"fmt"
	"hash/fnv"
	"math/rand"
	"slices"
	"strings"
)

// Capability facets. A NetworkSystemIdentity composes zero or more of these;
// a nil facet pointer means the device lacks that capability. Real products
// compose facets (a BIG-IP does load balancing + firewall + L3; a Catalyst
// 9300 does L2 + limited L3).

// L2SwitchingCapability describes layer-2 switching.
type L2SwitchingCapability struct {
	VLANCount    int
	MACTableSize int
	STPMode      string // "rstp", "mstp", "pvst+"
}

// L3RoutingCapability describes layer-3 routing.
type L3RoutingCapability struct {
	Protocols   []string // "static", "ospf", "bgp", "isis"
	FIBSize     int
	BGPEnabled  bool
	OSPFEnabled bool
}

// FirewallCapability describes stateful firewalling.
type FirewallCapability struct {
	RuleCount          int
	NAT                bool
	VPNTermination     bool
	StatefulInspection bool
}

// LoadBalancingCapability describes ADC / load-balancing.
type LoadBalancingCapability struct {
	VirtualServers int
	PoolMembers    int
	Persistence    string // "source-addr", "cookie", "ssl-sid"
	SSLOffload     bool
}

// WirelessCapability describes wireless-LAN controller function.
type WirelessCapability struct {
	RadioCount     int
	ControllerMode string // "embedded", "dedicated"
	MaxAPs         int
}

// VPNTerminationCapability describes the VPN tunnels a device terminates.
type VPNTerminationCapability struct {
	Protocols []string // "ipsec" for site-to-site tunnels, "ssl" for remote access
	// 0 on a model whose vendor publishes no limit.
	SiteToSiteTunnels int
	// 0 also on a device without remote access, which has no "ssl".
	RemoteAccessUsers int
}

// WANOptimizationCapability describes traffic reduction on the tunnels between
// a device and its peers across the WAN.
type WANOptimizationCapability struct {
	Compression   bool
	Deduplication bool
}

// ProxyCapability describes the proxy roles of a device. It has at least one.
type ProxyCapability struct {
	Forward bool // between internal clients and outside servers
	Reverse bool // between outside clients and internal servers
}

// DPICapability describes deep packet inspection: recognizing the application
// behind a flow from its payload.
type DPICapability struct {
	Engine string // the vendor's name for it, such as "App-ID" or "NBAR2"
}

// NetworkSystemIdentity is a first-class network-hardware machine: a
// vendor/model/serial box running an embedded ApplianceOS, with a set of
// composable capability facets, data interfaces, and a management interface.
type NetworkSystemIdentity struct {
	// Hostname is the device's name, as its own logs carry it.
	Hostname string
	// FQDN is Hostname in the environment's domain, the name a device's
	// syslog header carries by default (e.g. PAN-OS "Syslog HOSTNAME Format").
	FQDN   string
	Vendor ApplianceVendor
	Model  string
	Serial string
	OS     *ApplianceOS

	Interfaces          []NetworkInterface
	ManagementInterface *NetworkInterface

	// Capability facets — nil means the device lacks that capability.
	L2Switching   *L2SwitchingCapability
	L3Routing     *L3RoutingCapability
	Firewall      *FirewallCapability
	LoadBalancing *LoadBalancingCapability
	Wireless      *WirelessCapability
	// VPNTermination is set on a firewall exactly when
	// Firewall.VPNTermination is.
	VPNTermination  *VPNTerminationCapability
	WANOptimization *WANOptimizationCapability
	Proxy           *ProxyCapability
	DPI             *DPICapability

	AdminUserRef *UserIdentity

	// Clock is how the device keeps time (populated by environment generation).
	Clock *MachineClock
	// Location is where the device is (populated by environment generation).
	Location *PhysicalLocation
	// Hardware is what the device is built from (populated by environment
	// generation).
	Hardware *Hardware
}

// facetMask is a bitset of the capability facets a model composes.
type facetMask uint16

const (
	facetL2 facetMask = 1 << iota
	facetL3
	facetFirewall
	facetLB
	facetWireless
	facetVPN
	facetWANOpt
	facetProxy
	facetDPI
)

// networkModelSpec describes a concrete network model: its vendor, OS family,
// the facets it composes, and its data interfaces (ports).
type networkModelSpec struct {
	vendor   ApplianceVendor
	model    string
	osFamily ApplianceOSFamily
	// facets are the ones every device of the model has. A firewall's VPN facet
	// still follows its Firewall.VPNTermination.
	facets facetMask
	// optional are the ones that need a separate license or card, so only some
	// devices of the model have them.
	optional facetMask
	// minPorts and maxPorts are how many ports the fleet's RNG draws. Changing them
	// moves every value drawn after them.
	minPorts, maxPorts int
	// ports are the names that the device gives its ports. The MX240 has none here: its
	// cards decide, so it has as many as were drawn, named by juniperPorts.
	ports []string
	// management is the name of the management interface.
	management string
}

// portNames puts each number from first to last into format.
func portNames(format string, first, last int) []string {
	names := make([]string, 0, last-first+1)
	for i := first; i <= last; i++ {
		names = append(names, fmt.Sprintf(format, i))
	}
	return names
}

// juniperPorts are n ports on cards of 40 that have 4 PICs with 10 ports each.
func juniperPorts(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("ge-%d/%d/%d", i/40, i/10%4, i%10)
	}
	return names
}

// aristaPorts are 48 SFP ports, and 8 QSFP ports by the first lane of each.
var aristaPorts = slices.Concat(portNames("Ethernet%d", 1, 48), portNames("Ethernet%d/1", 49, 56))

// networkModels is the first vendor pool spanning the seven appliance vendors.
// Facet composition mirrors the real product's role (a Catalyst 9300 is an
// access switch: L2 + limited L3; a PA-3220 is an NGFW: firewall + L3).
var networkModels = []networkModelSpec{
	{VendorCisco, "Catalyst 9300-48P", FamilyIOSXE, facetL2 | facetL3, facetDPI, 48, 48, portNames("GigabitEthernet1/0/%d", 1, 48), "GigabitEthernet0/0"},
	{VendorCisco, "Catalyst 9500-48Y4C", FamilyIOSXE, facetL2 | facetL3, 0, 48, 52, slices.Concat(portNames("TwentyFiveGigE1/0/%d", 1, 48), portNames("HundredGigE1/0/%d", 49, 52)), "GigabitEthernet0/0"},
	{VendorCisco, "Nexus 9336C-FX2", FamilyNXOS, facetL2 | facetL3, 0, 36, 36, portNames("Ethernet1/%d", 1, 36), "mgmt0"},
	{VendorCisco, "Catalyst 9800-40 WLC", FamilyIOSXE, facetWireless | facetL3 | facetDPI, 0, 4, 8, portNames("TenGigabitEthernet0/0/%d", 0, 3), "GigabitEthernet0"},
	{VendorArista, "DCS-7050SX3-48YC8", FamilyEOS, facetL2 | facetL3, 0, 48, 56, aristaPorts, "Management1"},
	{VendorArista, "DCS-7280SR3-48YC8", FamilyEOS, facetL2 | facetL3, 0, 48, 56, aristaPorts, "Management1"},
	{VendorJuniper, "EX4300-48T", FamilyJunos, facetL2 | facetL3, 0, 48, 48, portNames("ge-0/0/%d", 0, 47), "me0"},
	{VendorJuniper, "SRX1500", FamilyJunos, facetFirewall | facetL3 | facetVPN | facetProxy | facetDPI, 0, 16, 16, slices.Concat(portNames("ge-0/0/%d", 0, 15), portNames("xe-0/0/%d", 16, 19)), "fxp0"},
	// The MX needs a services card for IPsec and DPI.
	{VendorJuniper, "MX240", FamilyJunos, facetL3, facetVPN | facetDPI, 4, 48, nil, "fxp0"},
	{VendorF5, "BIG-IP i5800", FamilyBIGIP, facetLB | facetFirewall | facetL3 | facetVPN | facetProxy, facetWANOpt | facetDPI, 8, 8, slices.Concat(portNames("1.%d", 1, 4), portNames("2.%d", 1, 4), portNames("%d.0", 3, 6)), "mgmt"},
	{VendorPaloAlto, "PA-3220", FamilyPANOS, facetFirewall | facetL3 | facetVPN | facetProxy | facetDPI, 0, 12, 12, portNames("ethernet1/%d", 1, 20), "mgmt"},
	{VendorFortinet, "FortiGate 100F", FamilyFortiOS, facetFirewall | facetL3 | facetVPN | facetProxy | facetDPI, 0, 22, 22, append(portNames("port%d", 1, 20), "x1", "x2", "wan1", "wan2", "dmz", "ha1", "ha2"), "mgmt"},
}

// vpnSpecs describes the VPN termination of each model. The limits are the
// vendor's documented capacity, or 0 where it documents none. The MX terminates
// site-to-site tunnels only.
var vpnSpecs = map[string]struct {
	maxTunnels, maxUsers int
	remoteAccess         bool
}{
	"PA-3220":        {4000, 1024, true},
	"FortiGate 100F": {2500, 500, true},
	"SRX1500":        {2000, 1000, true},
	"BIG-IP i5800":   {0, 0, true},
	"MX240":          {0, 0, false},
}

// dpiEngines is what the vendor calls application recognition on each model.
var dpiEngines = map[string]string{
	"PA-3220":              "App-ID",
	"FortiGate 100F":       "Application Control",
	"SRX1500":              "AppID",
	"MX240":                "Application Identification",
	"BIG-IP i5800":         "PEM",
	"Catalyst 9300-48P":    "NBAR2",
	"Catalyst 9800-40 WLC": "NBAR2",
}

// Validate reports whether the NetworkSystemIdentity is well-formed: a
// family-coherent OS vendor, at least one capability facet, and coherent
// interfaces. Returns an error rather than panicking, per the datagen
// error-return convention.
func (n *NetworkSystemIdentity) Validate() error {
	if n.Vendor == "" {
		return fmt.Errorf("network system vendor must not be empty")
	}
	if n.Model == "" {
		return fmt.Errorf("network system model must not be empty")
	}
	if n.Serial == "" {
		return fmt.Errorf("network system serial must not be empty")
	}
	if n.OS == nil {
		return fmt.Errorf("network system %q has nil OS", n.Model)
	}
	if err := n.OS.Validate(); err != nil {
		return fmt.Errorf("network system %q OS: %w", n.Model, err)
	}
	if n.L2Switching == nil && n.L3Routing == nil && n.Firewall == nil && n.LoadBalancing == nil && n.Wireless == nil &&
		n.VPNTermination == nil && n.WANOptimization == nil && n.Proxy == nil && n.DPI == nil {
		return fmt.Errorf("network system %q has no capability facets", n.Model)
	}
	if n.Firewall != nil && n.Firewall.VPNTermination != (n.VPNTermination != nil) {
		return fmt.Errorf("network system %q firewall and VPN facet disagree on VPN termination", n.Model)
	}
	if n.VPNTermination != nil && len(n.VPNTermination.Protocols) == 0 {
		return fmt.Errorf("network system %q terminates VPNs with no protocol", n.Model)
	}
	if n.Proxy != nil && !n.Proxy.Forward && !n.Proxy.Reverse {
		return fmt.Errorf("network system %q proxies in no direction", n.Model)
	}
	if n.DPI != nil && n.DPI.Engine == "" {
		return fmt.Errorf("network system %q has DPI with no engine", n.Model)
	}
	if len(n.Interfaces) == 0 {
		return fmt.Errorf("network system %q has no data interfaces", n.Model)
	}
	if n.ManagementInterface == nil {
		return fmt.Errorf("network system %q has nil management interface", n.Model)
	}
	return nil
}

// generateNetworkSystem builds a NetworkSystemIdentity for a specific model
// spec with deterministic output for a given RNG state.
func generateNetworkSystem(r *rand.Rand, spec networkModelSpec) *NetworkSystemIdentity {
	os := GenerateApplianceOS(r, spec.osFamily)

	macs := make([]string, randRange(r, spec.minPorts, spec.maxPorts))
	for i := range macs {
		macs[i] = RandomMAC(r)
	}

	n := &NetworkSystemIdentity{
		Vendor: spec.vendor,
		Model:  spec.model,
		Serial: networkSerial(r, spec.vendor),
		OS:     &os,
		ManagementInterface: &NetworkInterface{
			Name:       spec.management,
			IPv4:       RandomPrivateIPv4(r),
			MACAddress: RandomMAC(r),
		},
	}

	n.Interfaces = generatePorts(n.Serial, spec, macs)

	if spec.facets.has(facetL2) {
		n.L2Switching = generateL2Switching(r)
	}
	if spec.facets.has(facetL3) {
		n.L3Routing = generateL3Routing(r)
	}
	if spec.facets.has(facetFirewall) {
		n.Firewall = generateFirewall(r)
	}
	if spec.facets.has(facetLB) {
		n.LoadBalancing = generateLoadBalancing(r)
	}
	if spec.facets.has(facetWireless) {
		n.Wireless = generateWireless(r)
	}
	addServiceFacets(n, spec)
	return n
}

// generatePorts gives the ports of a device the drawn addresses. A device with more
// ports takes the rest from serialRNG.
func generatePorts(serial string, spec networkModelSpec, macs []string) []NetworkInterface {
	names := spec.ports
	if names == nil {
		names = juniperPorts(len(macs))
	}
	r := serialRNG("ports/" + serial)
	ports := make([]NetworkInterface, len(names))
	for i, name := range names {
		ports[i].Name = name
		if i < len(macs) {
			ports[i].MACAddress = macs[i]
		} else {
			ports[i].MACAddress = RandomMAC(r)
		}
	}
	return ports
}

// serialRNG is an RNG seeded from a device's serial, which the fleet's seed fixes, so
// what it draws never moves a value drawn from the fleet's RNG.
func serialRNG(serial string) *rand.Rand {
	h := fnv.New64a()
	_, _ = h.Write([]byte(serial))
	return rand.New(rand.NewSource(int64(h.Sum64()))) // #nosec G404,G115 -- any 64 bits make a seed
}

// addServiceFacets adds the VPN, WAN optimization, proxy and DPI facets,
// which it draws from serialRNG.
func addServiceFacets(n *NetworkSystemIdentity, spec networkModelSpec) {
	r := serialRNG(n.Serial)

	// One draw per optional facet, needed or not, so each stays independent.
	has := func(f facetMask) bool {
		drawn := r.Intn(2) == 0 // #nosec G404
		return spec.facets.has(f) || spec.optional.has(f) && drawn
	}
	vpn, wanOpt, proxy, dpi := has(facetVPN), has(facetWANOpt), has(facetProxy), has(facetDPI)
	if n.Firewall != nil {
		vpn = n.Firewall.VPNTermination
	}
	if vpn {
		n.VPNTermination = generateVPNTermination(r, spec.model)
	}
	// F5 dropped the module that optimizes WAN traffic in BIG-IP 16.0.
	if wanOpt && strings.HasPrefix(n.OS.Version, "15.") {
		n.WANOptimization = &WANOptimizationCapability{
			Compression:   true,
			Deduplication: r.Intn(2) == 0, // #nosec G404
		}
	}
	if proxy {
		n.Proxy = generateProxy(r, spec.vendor)
	}
	if dpi {
		n.DPI = &DPICapability{Engine: dpiEngines[spec.model]}
	}
}

func generateVPNTermination(r *rand.Rand, model string) *VPNTerminationCapability {
	spec := vpnSpecs[model]
	v := &VPNTerminationCapability{Protocols: []string{"ipsec"}}
	if spec.maxTunnels > 0 {
		v.SiteToSiteTunnels = randRange(r, 1, spec.maxTunnels)
	}
	if spec.remoteAccess {
		v.Protocols = append(v.Protocols, "ssl")
	}
	if spec.maxUsers > 0 {
		v.RemoteAccessUsers = randRange(r, 1, spec.maxUsers)
	}
	return v
}

func generateProxy(r *rand.Rand, vendor ApplianceVendor) *ProxyCapability {
	switch vendor {
	case VendorF5:
		// Every virtual server is a reverse proxy. Forward proxying is a
		// separately licensed module.
		return &ProxyCapability{Forward: r.Intn(2) == 0, Reverse: true} // #nosec G404
	case VendorPaloAlto:
		// SSL Forward Proxy only.
		return &ProxyCapability{Forward: true}
	default:
		return &ProxyCapability{Forward: true, Reverse: true}
	}
}

// RandomNetworkSystemIdentity returns a network device drawn at random from the
// built-in vendor pool.
func RandomNetworkSystemIdentity(r *rand.Rand) *NetworkSystemIdentity {
	spec := networkModels[r.Intn(len(networkModels))] // #nosec G404
	return generateNetworkSystem(r, spec)
}

// NetworkSystemIdentityFor returns a device of vendor, drawn from that
// vendor's models. It falls back to a random device for a vendor with no
// modeled hardware.
func NetworkSystemIdentityFor(r *rand.Rand, vendor ApplianceVendor) *NetworkSystemIdentity {
	var specs []networkModelSpec
	for _, spec := range networkModels {
		if spec.vendor == vendor {
			specs = append(specs, spec)
		}
	}
	if len(specs) == 0 {
		return RandomNetworkSystemIdentity(r)
	}
	return generateNetworkSystem(r, specs[r.Intn(len(specs))]) // #nosec G404
}

// assignApplianceHostnames names each device <vendor>-<role>-NN (pa-fw-01,
// f5-lb-01, cat-sw-02), numbering per prefix in fleet order so names are
// unique and deterministic.
func assignApplianceHostnames(ns []*NetworkSystemIdentity) {
	next := map[string]int{}
	for _, n := range ns {
		prefix := applianceVendorShort(n.Vendor) + "-" + applianceRole(n)
		next[prefix]++
		n.Hostname = fmt.Sprintf("%s-%02d", prefix, next[prefix])
	}
}

func applianceVendorShort(v ApplianceVendor) string {
	switch v {
	case VendorPaloAlto:
		return "pa"
	case VendorF5:
		return "f5"
	case VendorFortinet:
		return "fgt"
	case VendorJuniper:
		return "jnpr"
	case VendorArista:
		return "arista"
	case VendorCisco:
		return "cisco"
	case VendorQuantum:
		return "qtm"
	case VendorIBM:
		return "ibm"
	default:
		return "net"
	}
}

// applianceRole is the device's primary role from its capability facets.
func applianceRole(n *NetworkSystemIdentity) string {
	switch {
	case n.LoadBalancing != nil:
		return "lb"
	case n.Firewall != nil:
		return "fw"
	case n.Wireless != nil:
		return "wlc"
	case n.L2Switching != nil:
		return "sw"
	default:
		return "rtr"
	}
}

func generateL2Switching(r *rand.Rand) *L2SwitchingCapability {
	modes := []string{"rstp", "mstp", "pvst+"}
	macSizes := []int{16000, 32000, 64000, 96000}
	return &L2SwitchingCapability{
		VLANCount:    randRange(r, 8, 512),
		MACTableSize: macSizes[r.Intn(len(macSizes))], // #nosec G404
		STPMode:      modes[r.Intn(len(modes))],       // #nosec G404
	}
}

func generateL3Routing(r *rand.Rand) *L3RoutingCapability {
	bgp := r.Intn(2) == 0  // #nosec G404
	ospf := r.Intn(2) == 0 // #nosec G404
	protocols := []string{"static", "connected"}
	if ospf {
		protocols = append(protocols, "ospf")
	}
	if bgp {
		protocols = append(protocols, "bgp")
	}
	return &L3RoutingCapability{
		Protocols:   protocols,
		FIBSize:     randRange(r, 4000, 256000),
		BGPEnabled:  bgp,
		OSPFEnabled: ospf,
	}
}

func generateFirewall(r *rand.Rand) *FirewallCapability {
	return &FirewallCapability{
		RuleCount:          randRange(r, 50, 5000),
		NAT:                true,
		VPNTermination:     r.Intn(2) == 0, // #nosec G404
		StatefulInspection: true,
	}
}

func generateLoadBalancing(r *rand.Rand) *LoadBalancingCapability {
	modes := []string{"source-addr", "cookie", "ssl-sid"}
	return &LoadBalancingCapability{
		VirtualServers: randRange(r, 1, 200),
		PoolMembers:    randRange(r, 2, 500),
		Persistence:    modes[r.Intn(len(modes))], // #nosec G404
		SSLOffload:     true,
	}
}

func generateWireless(r *rand.Rand) *WirelessCapability {
	w := &WirelessCapability{
		RadioCount:     randRange(r, 2, 8),
		ControllerMode: "embedded",
		MaxAPs:         2000, // of the Catalyst 9800-40, the only controller here
	}
	r.Intn(4) // #nosec G404 -- MaxAPs was drawn once, and the values after it stay
	return w
}

// randomAlnumUpper returns n uppercase-alphanumeric characters.
func randomAlnumUpper(r *rand.Rand, n int) string {
	const cs = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = cs[r.Intn(len(cs))] // #nosec G404
	}
	return string(b)
}

// randomDigits returns n decimal digits.
func randomDigits(r *rand.Rand, n int) string {
	const cs = "0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = cs[r.Intn(len(cs))] // #nosec G404
	}
	return string(b)
}

// networkSerial returns a vendor-plausible serial number. Formats are
// representative of each vendor's real serials, not authoritative.
func networkSerial(r *rand.Rand, vendor ApplianceVendor) string {
	switch vendor {
	case VendorCisco:
		return "FCW" + randomAlnumUpper(r, 8)
	case VendorArista:
		return "JPE" + randomDigits(r, 8)
	case VendorJuniper:
		return "JN" + randomAlnumUpper(r, 10)
	case VendorF5:
		return "f5-" + randomHex(r, 6)
	case VendorPaloAlto:
		return randomDigits(r, 12)
	case VendorFortinet:
		return "FGT" + randomDigits(r, 11)
	default:
		return randomAlnumUpper(r, 12)
	}
}

// hasFacet reports whether the mask includes the given facet.
func (m facetMask) has(f facetMask) bool { return m&f != 0 }

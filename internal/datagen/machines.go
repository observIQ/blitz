package datagen

import (
	"fmt"
	"hash/fnv"
	"math/rand"
	"strings"
)

// MachineKind names one of the environment's kinds of machine, as its list is
// named in the environment.
type MachineKind string

// The kinds of machine.
const (
	KindSystem          MachineKind = "system"
	KindStorageSystem   MachineKind = "storage_system"
	KindNetworkSystem   MachineKind = "network_system"
	KindObjectStore     MachineKind = "object_store"
	KindBackupAppliance MachineKind = "backup_appliance"
	KindHCINode         MachineKind = "hci_node"
	KindMainframe       MachineKind = "mainframe"
	KindEdgeGateway     MachineKind = "edge_gateway"
)

// MachineKinds lists every kind.
func MachineKinds() []MachineKind {
	return []MachineKind{KindSystem, KindStorageSystem, KindNetworkSystem, KindObjectStore, KindBackupAppliance, KindHCINode, KindMainframe, KindEdgeGateway}
}

// Machine is one machine of the environment, of any kind.
type Machine struct {
	// ID is unique in the environment and the same on every run with the same
	// seeds, such as "system/thor-web-01".
	ID   string
	Kind MachineKind
	// Identity points at the machine itself: a *SystemIdentity,
	// *StorageSystemIdentity, *NetworkSystemIdentity, *ObjectStoreIdentity,
	// *BackupApplianceIdentity, *HCINodeIdentity, *MainframeIdentity or
	// *EdgeGatewayIdentity, according to Kind.
	Identity any
}

// Machines lists every machine of every kind, in a stable order: kind by kind,
// each in list order. A machine added at the end of its list changes no other
// machine's ID.
func (e *Environment) Machines() []Machine {
	out := make([]Machine, 0, len(e.Systems)+len(e.StorageSystems)+len(e.NetworkSystems)+
		len(e.ObjectStores)+len(e.BackupAppliances)+len(e.HCINodes)+len(e.Mainframes)+len(e.EdgeGateways))
	used := map[string]bool{}
	next := map[string]int{} // the lowest number that can be free, by repeated name
	add := func(kind MachineKind, name string, identity any) {
		base := string(kind) + "/" + name
		id := base
		for used[id] {
			n := max(next[base], 2)
			id = fmt.Sprintf("%s#%d", base, n)
			next[base] = n + 1
		}
		used[id] = true
		out = append(out, Machine{ID: id, Kind: kind, Identity: identity})
	}
	for _, s := range e.Systems {
		add(KindSystem, s.Hostname, s)
	}
	for _, s := range e.StorageSystems {
		add(KindStorageSystem, s.Serial, s) // storage arrays have no hostname
	}
	for _, n := range e.NetworkSystems {
		add(KindNetworkSystem, n.Hostname, n)
	}
	for _, o := range e.ObjectStores {
		add(KindObjectStore, o.Hostname, o)
	}
	for _, b := range e.BackupAppliances {
		add(KindBackupAppliance, b.Hostname, b)
	}
	for _, h := range e.HCINodes {
		add(KindHCINode, h.Hostname, h)
	}
	for _, m := range e.Mainframes {
		add(KindMainframe, m.Hostname, m)
	}
	for _, g := range e.EdgeGateways {
		add(KindEdgeGateway, g.Hostname, g)
	}
	return out
}

// MachineOf returns the machine that identity, one of the environment's own
// pointers, is the Machine.Identity of. It reports false when there is none.
func (e *Environment) MachineOf(identity any) (Machine, bool) {
	for _, m := range e.Machines() {
		if m.Identity == identity {
			return m, true
		}
	}
	return Machine{}, false
}

// machineBuilder is what the machine types share while one kind is built.
type machineBuilder struct {
	r      *rand.Rand
	mgmt   *NetworkIdentity
	domain string
	names  map[string]int  // devices so far per hostname prefix
	used   map[string]bool // hostnames that names does not count, or nil
}

// newMachineBuilder returns a builder for machines of a domain, with their
// management interfaces in one of networks and an RNG of its own for each id.
func newMachineBuilder(domain string, networks []*NetworkIdentity, seed int64, id string) *machineBuilder {
	return &machineBuilder{
		r:      seededRNG(seed, id),
		mgmt:   managementNetwork(networks),
		domain: domain,
		names:  map[string]int{},
	}
}

// addMachineTypes generates the kinds of machine the machine_types seed
// drives. Each kind has its own RNG, so the count of one never changes another.
func addMachineTypes(env *Environment, seed int64, opts *EnvironmentOpts) {
	builder := func(kind MachineKind) *machineBuilder {
		return newMachineBuilder(env.DNSSuffix, env.Networks, seed, string(kind))
	}
	b := builder(KindObjectStore)
	for range opts.ObjectStoreCount {
		env.ObjectStores = append(env.ObjectStores, b.objectStore())
	}
	b = builder(KindBackupAppliance)
	for range opts.BackupApplianceCount {
		env.BackupAppliances = append(env.BackupAppliances, b.backupAppliance())
	}
	env.HCINodes = builder(KindHCINode).hciNodes(opts.HCINodeCount)
	b = builder(KindMainframe)
	for range opts.MainframeCount {
		env.Mainframes = append(env.Mainframes, b.mainframe())
	}
	b = builder(KindEdgeGateway)
	for range opts.EdgeGatewayCount {
		env.EdgeGateways = append(env.EdgeGateways, b.edgeGateway())
	}
}

// name returns the next hostname <vendor>-<role>-NN, as network devices have,
// and its FQDN. Each kind has its own role, so names never meet across kinds.
func (b *machineBuilder) name(vendor ApplianceVendor, role string) (hostname, fqdn string) {
	prefix := applianceVendorShort(vendor) + "-" + role
	for hostname == "" || b.used[hostname] {
		b.names[prefix]++
		hostname = fmt.Sprintf("%s-%02d", prefix, b.names[prefix])
	}
	return hostname, fqdnFor(hostname, b.domain)
}

// taken counts a name that name returned to another builder, so that the next one
// follows it.
func (b *machineBuilder) taken(name string) {
	if at := strings.LastIndex(name, "-"); at >= 0 { // a Contributor may give any name
		b.names[name[:at]]++
	}
}

// os draws a release of family.
func (b *machineBuilder) os(family ApplianceOSFamily) *ApplianceOS {
	os := GenerateApplianceOS(b.r, family)
	return &os
}

// managementInterface returns a management port on the management subnet. name is
// what the machine's software calls the port, or "" when that is not documented.
func (b *machineBuilder) managementInterface(name string) *NetworkInterface {
	iface := &NetworkInterface{Name: name, MACAddress: RandomMAC(b.r)}
	bindManagementInterface(b.r, iface, b.mgmt)
	return iface
}

// seededRNG returns an RNG of its own for each id under one seed.
func seededRNG(seed int64, id string) *rand.Rand {
	h := fnv.New64a()
	_, _ = h.Write([]byte(id))
	return rand.New(rand.NewSource(seed ^ int64(h.Sum64()))) // #nosec G404,G115 -- any 64 bits make a seed
}

// oneOf returns a random element of items.
func oneOf[T any](r *rand.Rand, items []T) T {
	return items[r.Intn(len(items))] // #nosec G404
}

// letter returns the capital letter at index i, from 0 to 25.
func letter(i int) string {
	return "ABCDEFGHIJKLMNOPQRSTUVWXYZ"[i : i+1]
}

// validateMachine checks what every machine type has.
func validateMachine(kind, model string, vendor ApplianceVendor, mgmt *NetworkInterface) error {
	switch {
	case vendor == "":
		return fmt.Errorf("%s vendor must not be empty", kind)
	case model == "":
		return fmt.Errorf("%s model must not be empty", kind)
	case mgmt == nil:
		return fmt.Errorf("%s %q has nil management interface", kind, model)
	}
	return nil
}

// validateMachineSerial checks a serial that must be there.
func validateMachineSerial(kind, model, serial string) error {
	if serial == "" {
		return fmt.Errorf("%s %q serial must not be empty", kind, model)
	}
	return nil
}

// validateMachineOS checks an OS that must be there.
func validateMachineOS(kind, model string, os *ApplianceOS) error {
	if os == nil {
		return fmt.Errorf("%s %q has nil OS", kind, model)
	}
	if err := os.Validate(); err != nil {
		return fmt.Errorf("%s %q OS: %w", kind, model, err)
	}
	return nil
}

// validateMachineCapacity checks a capacity whose raw part may be unknown, 0.
func validateMachineCapacity(kind, model string, c StorageCapacity) error {
	if c.UsableCapacityTB <= 0 || c.RawCapacityTB != 0 && c.UsableCapacityTB > c.RawCapacityTB || c.EffectiveCapacityTB < c.UsableCapacityTB {
		return fmt.Errorf("%s %q has an impossible capacity: %+v", kind, model, c)
	}
	return nil
}

// ciscoSerial returns a serial in Cisco's form: the manufacturing site, the year
// and week, and four characters.
func ciscoSerial(r *rand.Rand, site string, fromYear, toYear int) string {
	return site + yearWeek(r, fromYear, toYear) + randomAlnumUpper(r, 4)
}

// yearWeek returns a manufacturing date such as "2431", week 31 of 2024.
func yearWeek(r *rand.Rand, fromYear, toYear int) string {
	return fmt.Sprintf("%02d%02d", randRange(r, fromYear, toYear), randRange(r, 1, 52))
}

// steps returns from, from+step and so on up to to.
func steps(from, to, step int) []int {
	var out []int
	for v := from; v <= to; v += step {
		out = append(out, v)
	}
	return out
}

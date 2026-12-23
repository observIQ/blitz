package datagen

import (
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand"
	"slices"
	"sync"
	"time"

	"go.uber.org/zap"
)

// Environment is the top-level container for all generated identities.
//
// Determinism contract: given the same (SeedConfig, opts.Now) pair, two
// calls to GenerateEnvironment produce an identical Environment. With
// opts.Now unset, defaultOpts substitutes time.Now(): the times that count from
// it, such as those of the certificates, the credentials and the change events,
// still lie the same way around "now", but their values differ across runs.
//
// For fully reproducible tests/snapshots, set opts.Now to a fixed
// timestamp; the rest of the Environment derives from the seeds.
type Environment struct {
	// Start is when the simulation started, and so when every machine booted: the
	// launch of the Blitz that built the environment. Zero when it is not known. Set
	// it with SetLaunched and read it with Launched.
	Start time.Time

	// DNSSuffix ends the FQDN of every machine, whether or not there is a domain:
	// a DNS record needs no directory.
	DNSSuffix string

	// Domain is nil when nobody asked for one. Directory and Groups are then empty,
	// and so is what a user or machine gets from a domain, such as its SID.
	Domain         *DomainIdentity
	Networks       []*NetworkIdentity
	Users          []*UserIdentity
	Groups         []*GroupIdentity
	Systems        []*SystemIdentity
	StorageSystems []*StorageSystemIdentity
	NetworkSystems []*NetworkSystemIdentity

	ObjectStores     []*ObjectStoreIdentity
	BackupAppliances []*BackupApplianceIdentity
	HCINodes         []*HCINodeIdentity
	Mainframes       []*MainframeIdentity
	EdgeGateways     []*EdgeGatewayIdentity

	// TimeServers are the NTP servers the machines' clocks follow. See
	// NewTimeCoordinator.
	TimeServers []*TimeServer

	// Sites are the places the machines' locations refer to. See
	// NewPhysicalLayout.
	Sites []*Site

	// The security identities refer to the lists above by name. See
	// ValidateSecurity.
	Directory       *Directory
	ServiceAccounts []*ServiceAccount
	Credentials     []*Credential
	Certificates    []*ServerCertificate
	AccessRoles     []*AccessRole
	AccessPolicies  []*AccessPolicy

	// ExtraIdentities are of types that only plugins know. Blitz passes them on to all
	// plugins and does not look inside.
	ExtraIdentities []*ExtraIdentity

	// Relationships are the ones that nothing else in the environment tells. Use
	// NewRelationshipGraph, which adds the rest.
	Relationships []*Relationship

	// ChangeEvents are what changes on the machines while Blitz runs, in order of
	// time. The rest of the environment is as it was before the first one. Empty
	// unless EnvironmentOpts.Changes is set.
	ChangeEvents []*ChangeEvent
	// UserPrograms are the user's own programs that change events release, one for
	// each runtime, as they are before the first event. They are there whether or
	// not a release of theirs fits into the run, and any system has the runtime.
	// Empty unless EnvironmentOpts.Changes is set.
	UserPrograms []*UserProgram

	// Failures are what breaks while Blitz runs, in order of time, without what
	// breaks in turn (see Consequences). Empty unless EnvironmentOpts.Failures is
	// set.
	Failures []*Failure

	// Partitions say which Blitz instance speaks for each machine, when several
	// divide the environment. Without any, every instance may speak for every
	// machine. See NewPartitionMap.
	Partitions []*Partition

	// Traffic describes the traffic between the machines. Nil unless
	// EnvironmentOpts.Traffic is set.
	Traffic *Traffic

	// graph is what RelationshipGraph returns, built on its first call.
	graph sharedGraph

	// mu guards the fields below, and Start.
	mu sync.Mutex
	// behind is what the clock said at SetLaunched when it was before Start.
	behind time.Time
	// hostPicks and devicePicks record pick's selections per key, so same-key
	// entries never share one. They are separate because one generator (F5)
	// describes both a host and a device.
	hostPicks   picks[*SystemIdentity]
	devicePicks picks[*NetworkSystemIdentity]
	// machinePicks are those of MachineFor, which finds machines of any kind.
	machinePicks picks[Machine]
	// bindings lists the generators bound to each machine, by Machine.Identity.
	bindings map[any][]GeneratorBinding
	// own and instance are set by SpeakFor.
	own      map[any]bool
	instance string
}

// AllStorageSystems returns the environment's storage-array identities.
func (e *Environment) AllStorageSystems() []*StorageSystemIdentity { return e.StorageSystems }

// AllNetworkSystems returns the environment's network-hardware identities.
func (e *Environment) AllNetworkSystems() []*NetworkSystemIdentity { return e.NetworkSystems }

// SystemForKey is SystemFor with no requirement.
func (e *Environment) SystemForKey(key string) *SystemIdentity {
	return e.SystemFor(key, 0, HostRequirement{})
}

// SystemFor deterministically selects, by a caller-supplied key (typically a
// generator component name) and ordinal (the entry's position among
// generators of that key, 0 for the first), one of the environment's Systems
// that meets req, skipping systems already selected for another ordinal of
// the same key so same-key entries describe distinct hosts.
// The same key, ordinal, and requirement always map to the same system for a
// given Environment and call order (loaders call in config order), so a
// generator resolves its host identity once and attributes every record it
// emits consistently. Returns nil when no system meets req.
//
// A requirement naming no application passes over hosts built to run one while
// any other host meets it, so adding an application generator to a config does
// not move the other generators.
func (e *Environment) SystemFor(key string, ordinal int, req HostRequirement) *SystemIdentity {
	fits, built := e.hostsFor(req)
	if len(fits) == 0 {
		fits = built
	}
	return pick(e, &e.hostPicks, key, ordinal, fits, req.accepts)
}

// hostsFor lists the systems that meet req. The ones built to run an
// application are apart when req names none.
func (e *Environment) hostsFor(req HostRequirement) (fits, built []*SystemIdentity) {
	mine := e.spokenFor()
	for _, s := range e.Systems {
		switch {
		case !mine(s) || !req.accepts(s):
		case s.BuiltForApps && len(req.Applications) == 0:
			built = append(built, s)
		default:
			fits = append(fits, s)
		}
	}
	return fits, built
}

// pick deterministically selects, by key and ordinal, one of the candidates
// that accepts admits, skipping any already selected for another ordinal of
// the same key so same-key entries get distinct hosts or devices. A repeated
// key and ordinal returns its earlier selection. Returns the zero value when
// no candidate is admitted, and shares a taken one when every admitted
// candidate is taken, rather than fail.
func pick[T comparable](e *Environment, made *picks[T], key string, ordinal int, candidates []T, accepts func(T) bool) T {
	var eligible []T
	mine := e.spokenFor()
	for _, c := range candidates {
		if mine(c) && accepts(c) {
			eligible = append(eligible, c)
		}
	}
	var zero T
	if len(eligible) == 0 {
		return zero
	}
	idx := firstChoice(key, ordinal, len(eligible))

	e.mu.Lock()
	defer e.mu.Unlock()
	if p, ok := (*made)[key][ordinal]; ok && accepts(p) {
		return p
	}
	taken := func(c T) bool {
		for o, p := range (*made)[key] {
			if o != ordinal && p == c {
				return true
			}
		}
		return false
	}
	chosen := eligible[idx] // every eligible candidate taken: share rather than fail
	for i := range int64(len(eligible)) {
		if c := eligible[(idx+i)%int64(len(eligible))]; !taken(c) {
			chosen = c
			break
		}
	}
	made.set(key, ordinal, chosen)
	return chosen
}

// firstChoice is which of n candidates, at least one, an entry tries first.
// ordinal offsets same-key entries (two hostmetrics entries in one generators:
// list) onto distinct candidates while eligible ones remain.
func firstChoice(key string, ordinal, n int) int64 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	// int64 throughout: uint32->int64 and int->int64 are widening (never
	// negative, never truncating), so this is correct on 32-bit targets and
	// avoids an int->uint32 narrowing conversion.
	return (int64(h.Sum32()) + int64(ordinal)) % int64(n)
}

// EnvironmentOpts controls the size and shape of the generated environment.
type EnvironmentOpts struct {
	// DomainType asks for a domain with controllers of this type. Empty means that
	// the environment has none: Windows machines are in a workgroup.
	DomainType DomainType
	// DomainName is the domain's name, or without a domain only the DNS suffix of
	// the machines. Default: "blitz.local".
	DomainName string

	SystemCount        int // number of machines. Default: 20
	UserCount          int // number of users. Default: 50
	GroupCount         int // number of groups, not counting the three of computers. Default: 10
	NetworkCount       int // number of subnets, not counting those added when one is full. Default: 4. Values beyond the built-in default catalog are synthesized using IdentityNetworks.
	StorageSystemCount int // number of storage arrays. Default: 2.
	NetworkSystemCount int // number of network devices. Default: 4.

	ObjectStoreCount     int // number of object stores. Default: 1.
	BackupApplianceCount int // number of backup appliances. Default: 1.
	HCINodeCount         int // number of hyperconverged nodes. Default: 3, the smallest cluster.
	MainframeCount       int // number of mainframes. Default: 1.
	EdgeGatewayCount     int // number of edge gateways. Default: 2.

	// RequiredVendors are appliance vendors the configured generators
	// describe, one per entry; the environment holds at least as many devices
	// of each vendor as it is listed.
	RequiredVendors []ApplianceVendor
	// RequiredHosts are hosts the configured generators describe (a domain
	// controller, a macOS host), one per entry; the environment holds at least
	// as many hosts meeting each requirement as it is listed.
	RequiredHosts []HostRequirement
	// RequiredRouters is how many routing (L3) devices of any vendor the
	// configured generators describe, such as flow exporters; the environment
	// holds at least that many.
	RequiredRouters int
	// HostsNeededBy and VendorsNeededBy say what each requirement is for, by its
	// position. They are for the error when a Contributor replaces the machines and
	// one is missing. A requirement without a name, or beyond their end, need not be met
	// then, and neither do more than NeededRouters of RequiredRouters.
	HostsNeededBy, VendorsNeededBy []string
	NeededRouters                  int
	// Contributor takes part in the build. Nil means nobody does.
	Contributor Contributor

	DomainAdminsCount int       // exact Domain Admins membership; 0 (or negative) = use the user-count-scaled default in the datagen package.
	Now               time.Time // wall-clock anchor for time-dependent fields (such as the validity windows of the certificates and the times of the credentials and the change events). Zero value = time.Now() at GenerateEnvironment call; see Environment docstring for determinism implications.
	// Partitions are the names of the Blitz instances that divide the
	// environment, if any do. The required hosts and devices are then there for
	// each of them. An instance added at the end leaves every other machine as
	// it is.
	Partitions []string
	// Changes turns the change events on.
	Changes ChangeOpts
	// Failures turns the failures on.
	Failures FailureOpts
	// Traffic turns the traffic between the machines on.
	Traffic bool
	// OSMix lists the operating systems of the machines, with the share of SystemCount
	// that each has. The machines that RequiredHosts and the domain need are part of it, so
	// there are never more than SystemCount. Those that a Contributor adds come on top. Empty means that the environment decides.
	OSMix []OSShare
	// mix is what OSMix comes to. GenerateEnvironment sets it.
	mix *osMixPlan
	// releases is what the machines may run. GenerateEnvironment sets it. Hyperconverged
	// nodes have the release that their platform comes with, and the machines of a
	// Contributor have their own.
	releases osPolicy
	// Bind, when set, binds the generators to their machines (see
	// Environment.Bind). It runs once everything but Failures and Traffic is there,
	// so that a failure can reach what a generator describes. An error from it fails
	// GenerateEnvironment.
	//
	// With Partitions it runs only if there are failures, and then once for each
	// instance, which the environment speaks for meanwhile, so that a failure can reach
	// what each of them describes. Nothing stays bound, and an error means only that
	// this instance has no such failure: it finds out itself when it binds its
	// generators.
	Bind   func(*Environment) error
	Logger *zap.Logger // logger for datagen diagnostics; nil disables logging (no global-logger fallback).
}

const defaultSystemCount = 20

// defaultOpts returns EnvironmentOpts with defaults applied.
func defaultOpts(opts *EnvironmentOpts) *EnvironmentOpts {
	if opts == nil {
		opts = &EnvironmentOpts{}
	}
	if opts.DomainName == "" {
		opts.DomainName = "blitz.local"
	}
	if opts.SystemCount <= 0 {
		opts.SystemCount = defaultSystemCount
	}
	if opts.UserCount <= 0 {
		opts.UserCount = 50
	}
	if opts.GroupCount <= 0 {
		opts.GroupCount = 10
	}
	if opts.NetworkCount <= 0 {
		opts.NetworkCount = 4
	}
	if opts.StorageSystemCount <= 0 {
		opts.StorageSystemCount = 2
	}
	if opts.NetworkSystemCount <= 0 {
		opts.NetworkSystemCount = 4
	}
	if opts.ObjectStoreCount <= 0 {
		opts.ObjectStoreCount = 1
	}
	if opts.BackupApplianceCount <= 0 {
		opts.BackupApplianceCount = 1
	}
	if opts.HCINodeCount <= 0 {
		opts.HCINodeCount = MinHCICluster
	}
	if opts.MainframeCount <= 0 {
		opts.MainframeCount = 1
	}
	if opts.EdgeGatewayCount <= 0 {
		opts.EdgeGatewayCount = 2
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	return opts
}

// OS/role distribution for system generation.
type osRoleSpec struct {
	os   OSType
	role SystemRole
	pool *Pool[string]
}

// Stage seams. GenerateEnvironment calls its identity-generation stages
// through these package-level variables so tests can force a stage to fail and
// assert that GenerateEnvironment propagates the error. Production always uses
// the real implementations; the stages cannot fail today (GenerateEnvironment
// builds a valid domain), but the propagation is kept as a regression guard for
// when a stage gains a real failure mode.
var (
	genUsers   = generateUsers
	genGroups  = GenerateGroups
	genSystems = generateSystems
)

// GenerateEnvironment produces a fully cross-referenced environment from seeds and options.
//
// Per-identity-type seeds drive each independent stage of generation:
// IdentityDomains for the domain + CA, IdentityNetworks for any synthesized
// subnets beyond the built-in defaults, IdentityUsers for users,
// IdentityGroups for groups, IdentitySystems for system core identity,
// IdentityServices for services attached to each system,
// IdentityApplications for applications attached to each system,
// IdentityStorageSystems and IdentityNetworkSystems for storage arrays and
// network devices, IdentityMachineTypes for object stores, backup appliances,
// hyperconverged nodes, mainframes and edge gateways, IdentityTime for the
// time servers and every machine's clock, IdentityPhysicalLocations for where
// every machine sits, IdentitySecurity for accounts, credentials, certificates
// and access rights, IdentityRelationships for which machines depend on,
// talk to, replicate to and back up to which, IdentityChangeEvents for what
// changes while Blitz runs, IdentityHardware for what every machine is built
// from, IdentityFailures for what breaks, and IdentityTraffic for the traffic
// between the machines. Each stage uses a fresh RNG seeded
// from its own field, so changing one seed only re-randomizes that slice of the
// output.
//
// opts.Contributor can replace the domain, the networks, the users and the groups once they
// are generated, and the machines once all of those have their addresses. Then it can add to
// all of them, before the names are final. Everything else comes after that, so it covers
// what the contributor has changed. Machines for opts.Partitions get their names from it too.
//
// The security identities, the relationships, the change events and the failures
// also follow what the stages before them made, since they name its users,
// machines and software.
func GenerateEnvironment(seeds *SeedConfig, opts *EnvironmentOpts) (*Environment, error) {
	opts = defaultOpts(opts)
	if opts.DomainType != "" {
		kind, err := ParseDomainType(string(opts.DomainType))
		if err != nil {
			return nil, err
		}
		opts.DomainType = kind
	}

	env := &Environment{DNSSuffix: opts.DomainName}
	c := &contribution{by: opts.Contributor, env: env, opts: opts, seed: seeds.Shared, checked: map[Part]int{}, replaced: map[Part]bool{}}
	values, err := contributeUserValues(opts.Contributor)
	if err != nil {
		return nil, err
	}

	// Every stage makes the built-in part first, whether or not it is replaced, so no
	// stage's RNG depends on a contributor.
	if err := c.domain(GenerateDomainIdentity(seeds.ResolveSeed(IdentityDomains), opts.DomainName, opts.Now)); err != nil {
		return nil, err
	}

	// Only now, since the controllers depend on the domain that there is in the end.
	systemSeed := seeds.ResolveSeed(IdentitySystems)
	if len(opts.OSMix) > 0 {
		if opts.mix, err = newOSMixPlan(systemSeed, opts); err != nil {
			var domain *mixDomainError
			if errors.As(err, &domain) {
				err = c.blame(PartDomain, err)
			}
			return nil, err
		}
	} else {
		opts.releases = newOSPolicy(systemSeed)
	}

	// Networks: defaults + synthesized extras when NetworkCount > default catalog size.
	env.Networks = generateNetworksList(seeds.ResolveSeed(IdentityNetworks), opts.NetworkCount)
	if err := c.override(PartNetworks); err != nil {
		return nil, err
	}

	env.Users, err = genUsers(seeds.ResolveSeed(IdentityUsers), opts.UserCount, c.draws, values)
	if err != nil {
		return nil, err
	}
	if env.Domain == nil {
		for _, u := range env.Users {
			u.SID, u.UPN, u.DN = "", "", ""
		}
	}
	if err := c.override(PartUsers); err != nil {
		return nil, err
	}

	if env.Domain != nil {
		env.Groups, err = genGroups(seeds.ResolveSeed(IdentityGroups), opts.GroupCount, opts.DomainAdminsCount, c.draws, env.Users)
		if err != nil {
			return nil, err
		}
	}
	if err := c.override(PartGroups); err != nil {
		return nil, err
	}

	// Generate systems with a mix of OS/roles. Services and applications
	// have their own seeded RNGs so changing IdentityServices or
	// IdentityApplications independently re-randomizes those slices.
	servicesSeed := seeds.ResolveSeed(IdentityServices)
	applicationsSeed := seeds.ResolveSeed(IdentityApplications)
	hosts, vendors, routers := opts.RequiredHosts, opts.RequiredVendors, opts.RequiredRouters
	if len(opts.Partitions) > 0 {
		hosts, vendors, routers = nil, nil, 0 // addPartitions sees to them
	}
	if opts.mix != nil {
		b := newSystemBuilder(systemSeed, servicesSeed, applicationsSeed, opts.DomainType, c.draws, env.Networks, opts.releases, opts.Now, opts.Logger)
		env.Systems, err = b.mixed(opts.mix, hosts)
	} else {
		env.Systems, err = genSystems(systemSeed, servicesSeed, applicationsSeed, opts.SystemCount, hosts, opts.DomainType, c.draws, env.Networks, opts.releases, opts.Now, opts.Logger)
	}
	if err != nil {
		return nil, err
	}

	// Appliance identities: storage arrays and network hardware,
	// each with its own seed and a management interface bound to a subnet.
	env.StorageSystems = generateStorageSystems(seeds.ResolveSeed(IdentityStorageSystems), opts.StorageSystemCount, env.Networks)
	env.NetworkSystems = generateNetworkSystems(seeds.ResolveSeed(IdentityNetworkSystems), opts.NetworkSystemCount, env.Networks, vendors, routers)
	for _, n := range env.NetworkSystems {
		n.FQDN = fqdnFor(n.Hostname, env.DNSSuffix)
	}
	addMachineTypes(env, seeds.ResolveSeed(IdentityMachineTypes), opts)
	book, err := assignAddresses(env, opts)
	if err != nil {
		return nil, c.blame(PartNetworks, err)
	}
	for _, step := range []func() error{func() error { return c.overrideMachines(book) }, c.add, c.name} {
		if err := step(); err != nil {
			return nil, err
		}
	}

	// Last, so they cover every machine.
	assignClocks(env, seeds.ResolveSeed(IdentityTime))
	p := newPlacer(seeds.ResolveSeed(IdentityPhysicalLocations))
	p.place(env)
	if len(opts.Partitions) > 0 {
		if err := addPartitions(env, p, book, seeds, opts, c); err != nil {
			return nil, err
		}
	}
	p.addSites(env)
	if err := c.finish(); err != nil {
		return nil, err
	}
	assignSecurity(env, seeds.ResolveSeed(IdentitySecurity), opts.Now)
	assignRelationships(env, seeds.ResolveSeed(IdentityRelationships))
	assignChangeEvents(env, seeds.ResolveSeed(IdentityChangeEvents), opts.Now, opts.Changes)
	assignHardware(env, seeds.ResolveSeed(IdentityHardware))
	var byInstance []boundGenerators
	switch {
	case opts.Bind == nil:
	case len(opts.Partitions) == 0:
		if err := opts.Bind(env); err != nil {
			return nil, err
		}
	case opts.Failures.enabled():
		if byInstance, err = env.bindEach(opts.Bind); err != nil {
			return nil, err // safety net: addPartitions has just made them
		}
	}
	if err := assignFailures(env, seeds.ResolveSeed(IdentityFailures), opts.Now, opts.Failures, opts.Logger, byInstance...); err != nil {
		return nil, err
	}
	if opts.Traffic {
		env.Traffic = &Traffic{Start: opts.Now, Seed: seeds.ResolveSeed(IdentityTraffic)}
	}
	return env, nil
}

// assignAddresses gives every machine addresses of its own. First come the
// drawn ones and then, one at a time, those that generators require, so that
// requiring one more moves no address.
func assignAddresses(env *Environment, opts *EnvironmentOpts) (*addressBook, error) {
	book, err := newAddressBook(env)
	if err != nil {
		return nil, err
	}
	required := map[any]bool{}
	for _, s := range env.Systems[min(opts.SystemCount, len(env.Systems)):] {
		required[s] = true
	}
	for _, n := range env.NetworkSystems[min(opts.NetworkSystemCount, len(env.NetworkSystems)):] {
		required[n] = true
	}
	var drawn, later []Machine
	for _, m := range env.Machines() {
		if required[m.Identity] {
			later = append(later, m)
		} else {
			drawn = append(drawn, m)
		}
	}
	if err := book.assign(drawn...); err != nil {
		return nil, err
	}
	for _, m := range later {
		if err := book.assign(m); err != nil {
			return nil, err
		}
	}
	return book, nil
}

// managementNetwork returns the subnet to bind appliance management interfaces
// to: the "management" zone if present, else the first network, else nil.
func managementNetwork(networks []*NetworkIdentity) *NetworkIdentity {
	for _, n := range networks {
		if n.Zone == "management" {
			return n
		}
	}
	if len(networks) > 0 {
		return networks[0]
	}
	return nil
}

// bindManagementInterface points a management interface at a subnet, giving it
// an in-CIDR address, which addressBook replaces when it is taken, and the
// subnet ID. A nil interface or subnet is left untouched.
func bindManagementInterface(r *rand.Rand, iface *NetworkInterface, subnet *NetworkIdentity) {
	if iface == nil || subnet == nil {
		return
	}
	iface.IPv4 = RandomIPInCIDR(r, subnet.CIDR)
	iface.SubnetID = subnet.ID
}

// generateStorageSystems builds count storage arrays from seed, binding each
// management interface to a management subnet.
func generateStorageSystems(seed int64, count int, networks []*NetworkIdentity) []*StorageSystemIdentity {
	r := rand.New(rand.NewSource(seed)) // #nosec G404
	mgmt := managementNetwork(networks)
	out := make([]*StorageSystemIdentity, count)
	for i := range out {
		s := RandomStorageSystemIdentity(r)
		bindManagementInterface(r, s.ManagementInterface, mgmt)
		out[i] = s
	}
	return out
}

// generateNetworkSystems builds count network devices from seed, binding each
// management interface to a management subnet.
// Devices for required vendors the random draw is short of are appended from
// the same RNG after the drawn fleet is bound, so the fleet stays
// deterministic per seed and requiring a vendor never moves a drawn device.
// Every device then gets a unique hostname.
func generateNetworkSystems(seed int64, count int, networks []*NetworkIdentity, required []ApplianceVendor, routers int) []*NetworkSystemIdentity {
	r := rand.New(rand.NewSource(seed)) // #nosec G404
	mgmt := managementNetwork(networks)
	out := make([]*NetworkSystemIdentity, 0, count+len(required))
	add := func(n *NetworkSystemIdentity) {
		bindManagementInterface(r, n.ManagementInterface, mgmt)
		out = append(out, n)
	}
	for i := 0; i < count; i++ {
		add(RandomNetworkSystemIdentity(r))
	}
	need := map[ApplianceVendor]int{}
	for _, v := range required {
		need[v]++
		if vendorCount(out, v) < need[v] {
			add(NetworkSystemIdentityFor(r, v))
		}
	}
	for routerCount(out) < routers {
		add(RandomNetworkSystemIdentity(r)) // every network model routes (L3)
	}
	assignApplianceHostnames(out)
	return out
}

func routerCount(ns []*NetworkSystemIdentity) int {
	n := 0
	for _, s := range ns {
		if s.L3Routing != nil {
			n++
		}
	}
	return n
}

func vendorCount(ns []*NetworkSystemIdentity, v ApplianceVendor) int {
	n := 0
	for _, s := range ns {
		if s.Vendor == v {
			n++
		}
	}
	return n
}

// The networks after the default ones have the addresses from 10.30.0.0 to 10.255.255.255,
// clear of the 10.10.x.0 of the default ones.
const (
	firstExtraOctet = 30
	defaultNetworks = 4
	// MaxNetworks is the most that EnvironmentOpts.NetworkCount can ask for.
	MaxNetworks = defaultNetworks + (256-firstExtraOctet)*256
)

// The VLAN numbers that networks have. Switches use 1 for ports without a VLAN, and
// IEEE 802.1Q reserves 4095.
const (
	minVLAN = 2
	maxVLAN = 4094
)

// vlanNumbers are the VLAN numbers in use.
type vlanNumbers map[int]bool

// next takes the first free number after the given one, and goes on from the lowest
// after the highest. When all are in use, it starts over, since a network with that
// many subnets uses a number again at another site.
func (v vlanNumbers) next(after int) int {
	vlan := after
	for tries := 0; ; tries++ {
		if tries == maxVLAN-minVLAN+1 {
			clear(v)
		}
		if vlan++; vlan < minVLAN || vlan > maxVLAN {
			vlan = minVLAN
		}
		if !v[vlan] {
			v[vlan] = true
			return vlan
		}
	}
}

// generateNetworksList returns the requested number of NetworkIdentity entries,
// starting with the built-in default catalog and synthesizing additional
// subnets (using seed for randomized DHCP/zone selection) when count exceeds
// the catalog size.
func generateNetworksList(seed int64, count int) []*NetworkIdentity {
	defaults := GenerateDefaultNetworks()
	if count <= len(defaults) {
		return defaults[:count]
	}

	r := rand.New(rand.NewSource(seed)) // #nosec G404
	zones := []string{"trust", "untrust", "dmz", "management"}

	networks := make([]*NetworkIdentity, len(defaults), count)
	copy(networks, defaults)
	vlans := vlanNumbers{}
	for _, n := range defaults {
		vlans[n.VLAN] = true
	}
	vlan := 999 // the added networks have the numbers from 1000 on
	for i := len(defaults); i < count; i++ {
		idx := i - len(defaults)
		second := firstExtraOctet + idx/256
		third := idx % 256
		cidr := fmt.Sprintf("10.%d.%d.0/24", second, third)
		vlan = vlans.next(vlan)
		networks = append(networks, &NetworkIdentity{
			ID:          fmt.Sprintf("net-%02d", i+1),
			Name:        fmt.Sprintf("Extended-Subnet-%02d", idx+1),
			CIDR:        cidr,
			Gateway:     fmt.Sprintf("10.%d.%d.1", second, third),
			VLAN:        vlan,
			DHCPEnabled: r.Intn(2) == 0,            // #nosec G404
			Zone:        zones[r.Intn(len(zones))], // #nosec G404
		})
	}
	return networks
}

// fleetSpecs and fleetWeights are the drawn fleet's OS/role distribution:
// ~10% DC, ~40% Windows server, ~30% Linux server, ~15% workstation, ~5%
// router.
var (
	fleetSpecs = []osRoleSpec{
		{OSWindows, RoleDC, GreekNames},
		{OSWindows, RoleServer, RomanNames},
		{OSLinux, RoleServer, NorseNames},
		{OSWindows, RoleWorkstation, RomanNames},
		{OSLinux, RoleRouter, EgyptianNames},
	}
	fleetWeights = []float64{0.10, 0.40, 0.30, 0.15, 0.05}
)

// systemBuilder builds the systems of one fleet.
type systemBuilder struct {
	systemSeed, servicesSeed, applicationsSeed int64
	r, rServices, rApplications                *rand.Rand

	kind     DomainType // empty for no domain
	domain   *DomainIdentity
	networks []*NetworkIdentity
	releases osPolicy
	now      time.Time
	logger   *zap.Logger
	used     map[string]bool // hostnames
	apps     []string        // that the next machine has to run
	// listed is the entry of the OS mix that the next machine is one of, if there is a mix.
	listed *osMixEntry
}

func newSystemBuilder(systemSeed, servicesSeed, applicationsSeed int64, kind DomainType, domain *DomainIdentity, networks []*NetworkIdentity, releases osPolicy, now time.Time, logger *zap.Logger) *systemBuilder {
	return &systemBuilder{
		systemSeed:       systemSeed,
		servicesSeed:     servicesSeed,
		applicationsSeed: applicationsSeed,
		r:                rand.New(rand.NewSource(systemSeed)),       // #nosec G404
		rServices:        rand.New(rand.NewSource(servicesSeed)),     // #nosec G404
		rApplications:    rand.New(rand.NewSource(applicationsSeed)), // #nosec G404
		kind:             kind,
		domain:           domain,
		networks:         networks,
		releases:         releases,
		now:              now,
		logger:           logger,
		used:             map[string]bool{},
	}
}

func (b *systemBuilder) build(spec osRoleSpec) (*SystemIdentity, error) {
	r := b.r
	sys, err := generateSystemIdentity(r, b.releases, osQuery{os: spec.os, role: spec.role, listed: b.listed, apps: b.apps}, b.domain, spec.pool, b.used, b.now)
	if err != nil {
		return nil, err
	}

	sys.Tier = weightedSelect(r, DeploymentTiers, deploymentTierWeights)
	if sys.Tier == TierProd {
		// An RNG of its own keeps the draws that follow the same for every tier.
		q := osQuery{os: spec.os, role: spec.role, arch: sys.Arch, listed: b.listed}
		sys.OSInfo = b.releases.draw(seededRNG(b.systemSeed, "production release/"+sys.Hostname), q, productionLag)
	}

	// Services and applications use their own RNGs so the seeds in
	// SeedConfig actually drive what's generated, per identity type.
	sys.Services = GenerateServicesForSystem(b.rServices, sys.OSInfo, sys.Role, sys.Hostname)
	sys.Applications = GenerateApplicationsForSystem(b.rApplications, sys.OSInfo, sys.Arch, sys.Role, sys.Hostname, b.logger)

	// Assign network interface
	if len(b.networks) > 0 {
		net := pickNetworkForRole(r, sys.Role, b.networks)
		iface := NetworkInterface{
			Name:       interfaceName(sys.OSInfo.Type),
			IPv4:       RandomIPInCIDR(r, net.CIDR),
			IPv6:       RandomIPv6(r), // addressBook puts it in the subnet
			MACAddress: RandomMAC(r),
			SubnetID:   net.ID,
			VLAN:       net.VLAN,
		}
		sys.Interfaces = []NetworkInterface{iface}
	}
	return sys, nil
}

// buildFor builds a host that meets req. With an OS mix, it is one of the machines of
// listed.
func (b *systemBuilder) buildFor(req HostRequirement, listed *osMixEntry) (*SystemIdentity, error) {
	b.listed, b.apps = listed, req.Applications
	defer func() { b.apps = nil }()
	var spec osRoleSpec
	if listed != nil {
		specs, weights := listed.specs(req, b.kind)
		spec = weightedSelect(b.r, specs, weights)
	} else {
		spec = specFor(b.r, req)
	}
	sys, err := b.build(spec)
	if err != nil {
		return nil, err
	}
	if sys.Role == RoleDC && req.OS == OSWindows && b.kind == DomainSamba {
		sys = b.demote(sys) // no controller runs Windows, so a member stands in
	}
	sys = b.settle(sys)
	if len(req.Applications) > 0 {
		installApplications(b.rApplications, sys, req.Applications)
		sys.BuiltForApps = true
	}
	return sys, nil
}

// generateSystems creates systems with a realistic OS/role distribution.
// systemSeed seeds the core identity RNG (OS choice, hostname, interface,
// resource specs). servicesSeed and applicationsSeed seed independent RNGs
// for service and application generation so changes to either seed only
// re-randomize that slice. now anchors the validity of the systems' TLS certs.
// domain is needed without a kind too, since it names the hosts.
func generateSystems(systemSeed, servicesSeed, applicationsSeed int64, count int, required []HostRequirement, kind DomainType, domain *DomainIdentity, networks []*NetworkIdentity, releases osPolicy, now time.Time, logger *zap.Logger) ([]*SystemIdentity, error) {
	b := newSystemBuilder(systemSeed, servicesSeed, applicationsSeed, kind, domain, networks, releases, now, logger)
	systems := make([]*SystemIdentity, 0, count+len(required))
	for i := 0; i < count; i++ {
		// Pick OS/role using weighted selection
		sys, err := b.build(weightedSelect(b.r, fleetSpecs, fleetWeights))
		if err != nil {
			return nil, err
		}
		systems = append(systems, sys)
	}
	// Before the required hosts, which never change a drawn one.
	for i, s := range systems {
		systems[i] = b.settle(s)
	}
	if kind != "" {
		var err error
		if systems, err = b.ensureController(systems); err != nil {
			return nil, err
		}
	}
	// Each entry's requirement needs its own host: an entry needs one host
	// beyond every earlier entry whose requirement overlaps its own, since
	// any of those may have taken a host it accepts. Hosts the fleet is short
	// of are appended from the same RNGs, so the systems before them stay
	// unchanged and the fleet stays deterministic per seed. The first pass
	// ignores named applications, so requiring one only adds hosts after a
	// fleet that is otherwise the same as without it.
	unnamed := slices.Clone(required)
	for i := range unnamed {
		unnamed[i].Applications = nil
	}
	for _, reqs := range [][]HostRequirement{unnamed, required} {
		for i, req := range reqs {
			have, need := hostCount(systems, reqs, i)
			for ; have < need; have++ {
				sys, err := b.buildFor(req, nil)
				if err != nil {
					return nil, err
				}
				systems = append(systems, sys)
			}
		}
	}

	return systems, nil
}

// hostCount returns how many systems meet requirement number i, and how many have to so
// that it gets one of its own.
func hostCount(systems []*SystemIdentity, reqs []HostRequirement, i int) (have, need int) {
	need = 1
	for _, prev := range reqs[:i] {
		if prev.overlaps(reqs[i]) {
			need++
		}
	}
	for _, s := range systems {
		if reqs[i].accepts(s) {
			have++
		}
	}
	return have, need
}

// missingHost returns the first requirement that too few systems meet, or -1.
func missingHost(systems []*SystemIdentity, reqs []HostRequirement) (i, have, need int) {
	for i := range reqs {
		if have, need := hostCount(systems, reqs, i); have < need {
			return i, have, need
		}
	}
	return -1, 0, 0
}

// specFor is the OS, role, and hostname pool of a host that meets req. When
// fleet specs fit req (OS, roles, and applications), it draws one by the
// fleet's weights, so a requirement allowing several roles gets them in fleet
// proportions. Otherwise it builds one: req's first role (a server by
// default, a workstation for macOS) and OS (by default Windows for a DC or
// workstation, Linux otherwise).
func specFor(r *rand.Rand, req HostRequirement) osRoleSpec {
	var specs []osRoleSpec
	var weights []float64
	for i, spec := range fleetSpecs {
		if (req.OS == "" || req.OS == spec.os) &&
			(len(req.Roles) == 0 || slices.Contains(req.Roles, spec.role)) &&
			req.runsOn(spec.os, spec.role) {
			specs = append(specs, spec)
			weights = append(weights, fleetWeights[i])
		}
	}
	if len(specs) > 0 {
		return weightedSelect(r, specs, weights)
	}
	role := RoleServer
	if len(req.Roles) > 0 {
		role = req.Roles[0]
	} else if req.OS == OSMacOS {
		role = RoleWorkstation
	}
	os := req.OS
	// Safety net, unreachable today: every role has a fleet spec that runs
	// applications, so a requirement without an OS always fits one. Kept so a
	// future role or application rule still gets a sensible host.
	if os == "" {
		os = OSLinux
		if role == RoleDC || role == RoleWorkstation {
			os = OSWindows
		}
	}
	switch {
	case role == RoleDC:
		return osRoleSpec{os, role, GreekNames}
	case role == RoleRouter:
		return osRoleSpec{os, role, EgyptianNames}
	case role == RoleServer && os == OSLinux:
		// Safety net, unreachable today: the fleet table has a Linux server,
		// which the draw above returns. Kept for a future table change.
		return osRoleSpec{os, role, NorseNames}
	default:
		return osRoleSpec{os, role, RomanNames}
	}
}

// weightedSelect picks an item using weighted random selection.
func weightedSelect[T any](r *rand.Rand, items []T, weights []float64) T {
	total := 0.0
	for _, w := range weights {
		total += w
	}
	roll := r.Float64() * total // #nosec G404 -- weights need not sum to 1
	cumulative := 0.0
	for i, w := range weights {
		cumulative += w
		if roll < cumulative {
			return items[i]
		}
	}
	// Safety net: float rounding can leave roll at the total, past the last
	// cumulative weight.
	return items[len(items)-1]
}

// pickNetworkForRole selects an appropriate network based on system role.
func pickNetworkForRole(r *rand.Rand, role SystemRole, networks []*NetworkIdentity) *NetworkIdentity {
	// Try to match by zone convention
	for _, n := range networks {
		switch {
		case role == RoleDC && n.Zone == "trust" && n.Name == "Server-VLAN":
			return n
		case role == RoleServer && n.Zone == "trust" && n.Name == "Server-VLAN":
			return n
		case role == RoleWorkstation && n.Name == "Workstation-LAN":
			return n
		case role == RoleRouter && n.Zone == "management":
			return n
		}
	}
	// Fallback: random network
	return networks[r.Intn(len(networks))] // #nosec G404
}

// interfaceName returns a conventional interface name for the OS.
func interfaceName(os OSType) string {
	switch os {
	case OSWindows:
		return "Ethernet0"
	case OSMacOS:
		return "en0"
	case OSESXi:
		return "vmk0" // the management VMkernel adapter
	case OSAIX:
		return "en0" // the IP interface over adapter ent0
	case OSSolaris:
		return "net0" // Solaris 11 generic link name
	case OSFreeBSD, OSOpenBSD:
		// BSD interfaces are named after their driver; em(4)
		// (Intel PRO/1000) stands in until NIC models are simulated.
		return "em0"
	case OSXenDom0:
		return "xenbr0" // XCP-ng's management bridge over eth0
	case OSNutanixAHV:
		return "br0" // the AHV host's OVS management bridge
	default:
		return "eth0"
	}
}

// FlowExporterFor deterministically selects, by key and ordinal, one of the
// environment's routing (L3) devices, the device a flow generator's records
// come from: any vendor when vendor is empty, else only that vendor's. Returns
// nil when the environment has none; build it with RequiredRouters or
// RequiredVendors to guarantee one.
func (e *Environment) FlowExporterFor(key string, ordinal int, vendor ApplianceVendor) *NetworkSystemIdentity {
	return pick(e, &e.devicePicks, key, ordinal, e.NetworkSystems, func(n *NetworkSystemIdentity) bool {
		return n.L3Routing != nil && (vendor == "" || n.Vendor == vendor)
	})
}

// ApplianceFor deterministically selects, by key, one of the environment's
// network devices of vendor, the appliance an appliance generator (Palo Alto,
// F5) describes. Returns nil when the environment has none; build it with
// EnvironmentOpts.RequiredVendors to guarantee one.
func (e *Environment) ApplianceFor(key string, ordinal int, vendor ApplianceVendor) *NetworkSystemIdentity {
	return pick(e, &e.devicePicks, key, ordinal, e.NetworkSystems, func(n *NetworkSystemIdentity) bool {
		return n.Vendor == vendor
	})
}

// MachineFor deterministically selects, by key and ordinal, one of the
// environment's machines of a kind, for a generator that describes its hardware.
// It reports false when no machine of the kind has any.
func (e *Environment) MachineFor(key string, ordinal int, kind MachineKind) (Machine, bool) {
	m := pick(e, &e.machinePicks, key, ordinal, e.Machines(), func(m Machine) bool {
		return m.Kind == kind && len(m.Hardware()) > 0
	})
	return m, m.Identity != nil
}

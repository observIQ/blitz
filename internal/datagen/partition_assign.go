package datagen

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
)

// division is how the instances share the datacenters. Instances take part in
// the order they are listed, so one added at the end changes nothing about
// where the others are, except that it takes over some of what they have.
type division struct {
	instances []string
	// areas are the datacenters that have machines, or a single "" when none
	// does. sites tells which one the rest of a site belongs to.
	areas  []string
	sites  map[string]int
	owners [][]int // instances in each area
	// home is an area that each instance is always in, however many follow it.
	// What it needs is there.
	home []int
}

// divide shares the datacenters of the machines among the instances: whole ones
// while there are enough, and otherwise with the most instances where the most
// machines are.
func divide(machines []Machine, instances []string) *division {
	d := &division{instances: instances, sites: map[string]int{}}
	for _, m := range machines {
		if at := m.Location(); at != nil && at.Datacenter != "" && !slices.Contains(d.areas, at.Datacenter) {
			d.sites[at.Site] = len(d.areas)
			d.areas = append(d.areas, at.Datacenter)
		}
	}
	if len(d.areas) == 0 {
		d.areas = []string{""}
	}
	load := make([]int, len(d.areas))
	for _, m := range machines {
		load[d.area(m)]++
	}

	d.owners = make([][]int, len(d.areas))
	has := make([][]int, len(instances)) // areas
	total := func(instance int) int {
		n := 0
		for _, a := range has[instance] {
			n += load[a]
		}
		return n
	}
	for i := range instances {
		if i == 0 {
			for a := range d.areas {
				has[0] = append(has[0], a)
				d.owners[a] = []int{0}
			}
			continue
		}
		from := -1
		for other := range i {
			if len(has[other]) > 1 && (from < 0 || total(other) > total(from)) {
				from = other
			}
		}
		if from < 0 { // no datacenter is left to hand over, so share one
			busiest := 0
			for a := range d.areas {
				if int64(load[a])*int64(len(d.owners[busiest])) > int64(load[busiest])*int64(len(d.owners[a])) {
					busiest = a
				}
			}
			has[i] = []int{busiest}
			d.owners[busiest] = append(d.owners[busiest], i)
			continue
		}
		for len(has[from]) > 1 {
			last := has[from][len(has[from])-1]
			if len(has[i]) > 0 && max(total(from)-load[last], total(i)+load[last]) >= total(from) {
				break
			}
			has[from] = has[from][:len(has[from])-1]
			has[i] = append(has[i], last)
			d.owners[last] = []int{i}
		}
	}
	for _, areas := range has {
		d.home = append(d.home, areas[0])
	}
	return d
}

// area returns the area a machine belongs to: its datacenter, else the one at
// its site. A machine at a site of its own, such as an edge gateway, has none
// nearby, so its ID decides.
func (d *division) area(m Machine) int {
	if at := m.Location(); at != nil {
		if a := slices.Index(d.areas, at.Datacenter); a >= 0 {
			return a
		}
		if a, ok := d.sites[at.Site]; ok {
			return a
		}
	}
	return highest(len(d.areas), func(i int) string { return d.areas[i] }, m.ID)
}

// owner returns the instance that speaks for a machine of an area, unless
// another one needs it. An added instance takes over an equal share of the
// machines from each of the others, and the rest stay (rendezvous hashing).
func (d *division) owner(area int, machineID string) int {
	owners := d.owners[area]
	return owners[highest(len(owners), func(i int) string { return d.instances[owners[i]] }, machineID)]
}

// highest returns which of n names scores highest for id.
func highest(n int, name func(int) string, id string) int {
	best, score := 0, uint64(0)
	for i := range n {
		if s := rendezvous(name(i), id); i == 0 || s > score {
			best, score = i, s
		}
	}
	return best
}

func rendezvous(name, id string) uint64 {
	sum := sha256.Sum256([]byte(name + "\x00" + id))
	return binary.BigEndian.Uint64(sum[:])
}

// machineNeed is one machine that an instance must have.
type machineNeed struct {
	part    Part
	accepts func(identity any) bool
	// add puts such a machine in the environment, for when there are too few. Some
	// come with others that the instance does not need itself.
	// With an OS mix, a host is one of the machines of listed.
	add func(listed *osMixEntry) (identity any, others []any, err error)
	// listed has the entry of the OS mix that the host of each instance comes from, or nil
	// where there is none. The list is nil for all other needs.
	listed []*osMixEntry
}

// stage keeps the draws for partitions apart from those of the fleet.
const stage = "partitions"

// machineNeeds lists what each instance needs: a host for each of
// opts.RequiredHosts, a device for each of opts.RequiredVendors, more devices up
// to opts.RequiredRouters, and a machine of each kind, as the undivided
// environment has. An added machine draws its address in one of networks, and gets a
// hostname that is not in used. domain names the hosts, also when env has none.
func machineNeeds(env *Environment, p *placer, networks []*NetworkIdentity, seeds *SeedConfig, opts *EnvironmentOpts, domain *DomainIdentity, used map[string]bool) []machineNeed {
	var needs []machineNeed

	systemSeed := seeds.ResolveSeed(IdentitySystems)
	servicesSeed, applicationsSeed := seeds.ResolveSeed(IdentityServices), seeds.ResolveSeed(IdentityApplications)
	// From the same seed as the fleet, since the patch level of a production host follows from it
	// and the hostname.
	b := newSystemBuilder(systemSeed, servicesSeed, applicationsSeed, opts.DomainType, domain, networks, opts.releases, opts.Now, opts.Logger)
	b.r, b.rServices, b.rApplications = seededRNG(systemSeed, stage), seededRNG(servicesSeed, stage), seededRNG(applicationsSeed, stage)
	b.used = used
	host := func(at int, req HostRequirement) machineNeed {
		return machineNeed{
			part:   PartSystems,
			listed: opts.mix.hostsAt(at),
			accepts: func(identity any) bool {
				s, ok := identity.(*SystemIdentity)
				// SystemFor also passes over the hosts built for an application.
				return ok && req.accepts(s) && (!s.BuiltForApps || len(req.Applications) > 0)
			},
			add: func(listed *osMixEntry) (any, []any, error) {
				s, err := b.buildFor(req, listed)
				if err != nil {
					// Safety net: only a domain without a CA fails.
					return nil, nil, err
				}
				env.Systems = append(env.Systems, s)
				at := p.system(string(KindSystem)+"/"+s.Hostname, s)
				s.Location = &at
				return s, nil, nil
			},
		}
	}
	for _, named := range []bool{false, true} {
		for at, req := range opts.RequiredHosts {
			if len(req.Applications) > 0 == named {
				needs = append(needs, host(at, req))
			}
		}
	}

	networkSeed := seeds.ResolveSeed(IdentityNetworkSystems)
	r := seededRNG(networkSeed, stage)
	device := func(accepts func(*NetworkSystemIdentity) bool, draw func() *NetworkSystemIdentity) machineNeed {
		return machineNeed{
			part: PartNetworkSystems,
			accepts: func(identity any) bool {
				n, ok := identity.(*NetworkSystemIdentity)
				return ok && accepts(n)
			},
			add: func(*osMixEntry) (any, []any, error) {
				n := draw()
				bindManagementInterface(r, n.ManagementInterface, managementNetwork(networks))
				env.NetworkSystems = append(env.NetworkSystems, n)
				number := 0 // as assignApplianceHostnames counts
				for _, other := range env.NetworkSystems {
					if other.hostnamePrefix() == n.hostnamePrefix() {
						number++
					}
				}
				for n.Hostname == "" || used[n.Hostname] {
					n.Hostname = fmt.Sprintf("%s-%02d", n.hostnamePrefix(), number)
					number++
				}
				used[n.Hostname] = true
				n.FQDN = fqdnFor(n.Hostname, env.DNSSuffix)
				p.networkSystem(n)
				return n, nil, nil
			},
		}
	}
	for _, v := range opts.RequiredVendors {
		needs = append(needs, device(
			func(n *NetworkSystemIdentity) bool { return n.Vendor == v },
			func() *NetworkSystemIdentity { return NetworkSystemIdentityFor(r, v) }))
	}
	for range opts.RequiredRouters - len(opts.RequiredVendors) {
		needs = append(needs, device(
			func(n *NetworkSystemIdentity) bool { return n.L3Routing != nil },
			func() *NetworkSystemIdentity { return RandomNetworkSystemIdentity(r) })) // every network model routes (L3)
	}
	return append(needs, kindNeeds(env, p, networks, seeds, used)...)
}

// kindNeeds are a machine of each kind but systems and network devices, which
// opts asks for.
func kindNeeds(env *Environment, p *placer, networks []*NetworkIdentity, seeds *SeedConfig, used map[string]bool) []machineNeed {
	seed := seeds.ResolveSeed(IdentityMachineTypes)
	builder := func(kind MachineKind) *machineBuilder {
		b := newMachineBuilder(env.DNSSuffix, networks, seed, stage+"/"+string(kind))
		b.used = used
		return b
	}
	stores, backups, nodes := builder(KindObjectStore), builder(KindBackupAppliance), builder(KindHCINode)
	mainframes, gateways := builder(KindMainframe), builder(KindEdgeGateway)
	for _, o := range env.ObjectStores {
		stores.taken(o.Hostname)
	}
	for _, b := range env.BackupAppliances {
		backups.taken(b.Hostname)
	}
	var clusters []string
	for _, h := range env.HCINodes {
		nodes.taken(h.Hostname)
		if !slices.Contains(clusters, h.ClusterName) {
			clusters = append(clusters, h.ClusterName)
			nodes.taken(h.ClusterName)
		}
	}
	for _, m := range env.Mainframes {
		mainframes.taken(m.Hostname)
	}
	for _, g := range env.EdgeGateways {
		gateways.taken(g.Hostname)
	}
	storage := seededRNG(seeds.ResolveSeed(IdentityStorageSystems), stage)

	placed := func(kind MachineKind, name string, identity any) (any, []any) {
		p.machine(Machine{ID: string(kind) + "/" + name, Kind: kind, Identity: identity})
		return identity, nil
	}
	return []machineNeed{
		kindNeed[*StorageSystemIdentity](PartStorageSystems, func() (any, []any) {
			s := RandomStorageSystemIdentity(storage)
			bindManagementInterface(storage, s.ManagementInterface, managementNetwork(networks))
			env.StorageSystems = append(env.StorageSystems, s)
			return placed(KindStorageSystem, s.Serial, s)
		}),
		kindNeed[*ObjectStoreIdentity](PartObjectStores, func() (any, []any) {
			o := stores.objectStore()
			env.ObjectStores = append(env.ObjectStores, o)
			return placed(KindObjectStore, o.Hostname, o)
		}),
		kindNeed[*BackupApplianceIdentity](PartBackupAppliances, func() (any, []any) {
			b := backups.backupAppliance()
			env.BackupAppliances = append(env.BackupAppliances, b)
			return placed(KindBackupAppliance, b.Hostname, b)
		}),
		kindNeed[*HCINodeIdentity](PartHCINodes, func() (any, []any) {
			cluster := nodes.hciCluster(MinHCICluster)
			env.HCINodes = append(env.HCINodes, cluster...)
			p.hciNodes(cluster)
			return cluster[0], []any{cluster[1], cluster[2]}
		}),
		kindNeed[*MainframeIdentity](PartMainframes, func() (any, []any) {
			m := mainframes.mainframe()
			env.Mainframes = append(env.Mainframes, m)
			return placed(KindMainframe, m.Hostname, m)
		}),
		kindNeed[*EdgeGatewayIdentity](PartEdgeGateways, func() (any, []any) {
			g := gateways.edgeGateway()
			g.Location = fieldSite(len(env.EdgeGateways))
			env.EdgeGateways = append(env.EdgeGateways, g)
			return g, nil
		}),
	}
}

// kindNeed is any machine of the kind whose Machine.Identity is a T.
func kindNeed[T any](part Part, add func() (identity any, others []any)) machineNeed {
	return machineNeed{
		part:    part,
		accepts: func(identity any) bool { _, ok := identity.(T); return ok },
		add: func(*osMixEntry) (any, []any, error) {
			identity, others := add()
			return identity, others, nil
		},
	}
}

func filter(machines []any, keep func(identity any) bool) []any {
	var out []any
	for _, m := range machines {
		if keep(m) {
			out = append(out, m)
		}
	}
	return out
}

// addPartitions divides the machines of env, which p placed, among
// opts.Partitions. Every instance gets the machines that opts requires, in its
// own datacenter. What the fleet is short of is added at the end, instance by
// instance, so one more instance changes no machine that was there without it. With an
// OS mix, the number of machines is fixed, so what an instance needs takes the place of
// drawn ones. A part that c has replaced gets no more machines, and an instance may then
// lack some.
func addPartitions(env *Environment, p *placer, book *addressBook, seeds *SeedConfig, opts *EnvironmentOpts, c *contribution) error {
	d := divide(env.Machines(), opts.Partitions)
	used := map[string]bool{}
	c.markUsed(used)
	needs := machineNeeds(env, p, book.planned, seeds, opts, c.draws, used)

	// First add machines, until each area has enough for all its instances
	// together.
	madeFor := map[any]int{}
	enough := make([]*matching[any], len(d.areas))
	supply := make([][]any, len(d.areas))
	for _, m := range env.Machines() {
		a := d.area(m)
		supply[a] = append(supply[a], m.Identity)
	}
	for a := range enough {
		enough[a] = &matching[any]{holder: map[any]int{}}
	}
	for i := range opts.Partitions {
		home := d.home[i]
		p.datacenter = d.areas[home]
		before := len(supply[home])
		for _, n := range needs {
			var listed *osMixEntry
			switch {
			case c.replaced[n.part]:
				continue
			case n.listed != nil:
				// The mix has a machine set aside for it, or none.
				if listed = n.listed[i]; listed == nil {
					continue
				}
			case enough[home].assign(filter(supply[home], n.accepts)):
				continue
			}
			added, others, err := n.add(listed)
			if err != nil {
				return err // safety net, see machineNeeds
			}
			for _, identity := range append([]any{added}, others...) {
				if err := book.assign(Machine{Identity: identity}); err != nil {
					return err
				}
			}
			madeFor[added] = i
			supply[home] = append(append(supply[home], added), others...)
			enough[home].assign([]any{added})
		}
		if len(supply[home]) > before {
			if err := c.name(); err != nil {
				return err
			}
			c.markUsed(used)
			// Now, so a machine never follows a domain controller that is only
			// there for an instance listed after it.
			assignClocks(env, seeds.ResolveSeed(IdentityTime))
		}
	}

	// Then divide each area. A need takes a machine from another instance only
	// when its own has none.
	machines := env.Machines()
	owner := make(map[any]int, len(machines))
	ids := make(map[any]string, len(machines))
	for _, m := range machines {
		ids[m.Identity] = m.ID
		i, made := madeFor[m.Identity]
		if !made {
			i = d.owner(d.area(m), m.ID)
		}
		owner[m.Identity] = i
	}
	for a, owners := range d.owners {
		if len(owners) == 1 {
			continue
		}
		type instanceNeed struct {
			instance int
			need     machineNeed
		}
		reserved := &matching[any]{holder: map[any]int{}}
		var met, unmet []instanceNeed // met is by slot
		for _, i := range owners {
			own := filter(supply[a], func(m any) bool { return owner[m] == i })
			for _, n := range needs {
				if reserved.assign(filter(own, n.accepts)) {
					met = append(met, instanceNeed{i, n})
				} else {
					unmet = append(unmet, instanceNeed{i, n})
				}
			}
		}
		// Any machine of the area will do now, in an order that depends on
		// nothing but the instance.
		anywhere := func(n instanceNeed) []any {
			instance := opts.Partitions[n.instance]
			candidates := filter(supply[a], n.need.accepts)
			slices.SortStableFunc(candidates, func(x, y any) int {
				return cmp.Compare(rendezvous(instance, ids[y]), rendezvous(instance, ids[x]))
			})
			return candidates
		}
		if len(unmet) > 0 {
			for slot, n := range met {
				reserved.candidates[slot] = append(reserved.candidates[slot], anywhere(n)...)
			}
		}
		for _, n := range unmet {
			if reserved.assign(anywhere(n)) { // always, unless a contributor has replaced the part
				met = append(met, n)
			}
		}
		for m, slot := range reserved.holder {
			owner[m] = met[slot].instance
		}
	}

	for _, instance := range opts.Partitions {
		env.Partitions = append(env.Partitions, &Partition{Instance: instance})
	}
	for _, m := range machines {
		part := env.Partitions[owner[m.Identity]]
		part.MachineIDs = append(part.MachineIDs, m.ID)
	}
	return nil
}

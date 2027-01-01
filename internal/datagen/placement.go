package datagen

import (
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strings"
)

const (
	rackHeight = 42 // the usual full-height rack
	// usableUnits leaves the top of every rack to the switches that connect it.
	usableUnits = rackHeight - 2

	racksPerBay        = 3
	roomsPerDatacenter = 2
	// closetSwitches is how many access switches a wiring closet holds: one
	// stack, which is at most eight Catalyst 9300s.
	closetSwitches = 8
)

// mainSite has the first datacenter, and the offices.
const mainSite = "site-01"

const datacenterPrefix = "datacenter-"

// rackPool is a use that racks are set aside for. Each kind of machine has its
// own, so more machines of one kind never move those of another. It also keeps
// backups out of the racks that hold the data.
type rackPool string

const (
	poolServers      rackPool = "servers"
	poolNetwork      rackPool = "network"
	poolStorage      rackPool = "storage"
	poolBackup       rackPool = "backup"
	poolObjectStores rackPool = "object stores"
	poolHCI          rackPool = "hyperconverged"
	poolMainframes   rackPool = "mainframes"
)

// floorPlan is what each datacenter room uses its bays for, row by row. A bay
// is racksPerBay racks side by side. The first two rows have a bay for every
// use, so a small fleet stays in them.
var floorPlan = [][]rackPool{
	{poolNetwork, poolStorage, poolHCI, poolObjectStores},
	{poolBackup, poolMainframes, poolServers, poolServers},
	{poolServers, poolServers, poolServers, poolServers},
	{poolServers, poolServers, poolServers, poolServers},
	{poolServers, poolServers, poolServers, poolServers},
	{poolNetwork, poolStorage, poolHCI, poolObjectStores},
}

// rackSpace is a rack that is being filled, from the bottom up.
type rackSpace struct {
	place    PhysicalLocation
	order    [4]int // datacenter, room, row and rack number
	used     int
	switched bool           // has a top-of-rack switch, above the used units
	groups   map[string]int // enclosures of each group
}

// add puts an enclosure on top of the others in the rack. It must fit.
func (s *rackSpace) add(group string, units int) PhysicalLocation {
	at := s.place
	at.Unit, at.Units = s.used+1, units
	s.used += units
	s.groups[group]++
	return at
}

func (s *rackSpace) free() int {
	return usableUnits - s.used
}

type rackBay [racksPerBay]*rackSpace

// pick returns the rack of the bay that has the fewest units used, a random one
// of several, among those with room for units. Of a group's enclosures no rack
// gets a second one before every rack has one, so losing a rack leaves the group
// as much as possible. It returns nil when the bay cannot hold the enclosure
// that way.
func (b *rackBay) pick(r *rand.Rand, group string, units int) *rackSpace {
	fewest := b[0].groups[group]
	for _, s := range b {
		fewest = min(fewest, s.groups[group])
	}
	var best []*rackSpace
	for _, s := range b {
		if s.free() < units || (group != "" && s.groups[group] != fewest) {
			continue
		}
		if len(best) > 0 && s.used < best[0].used {
			best = nil
		}
		if len(best) == 0 || s.used == best[0].used {
			best = append(best, s)
		}
	}
	if len(best) == 0 {
		return nil
	}
	return oneOf(r, best)
}

// placer gives machines their locations. A machine goes in the first bay of its
// pool that can take it, so one added at the end of its list moves no other. A
// hyperconverged cluster is placed as a whole, so one more node can move it, and the
// clusters after it.
type placer struct {
	seed int64
	bays map[rackPool][]*rackBay
	// first is what firstBay returned last.
	first map[search]int
	// extra holds the bays of the rooms added to a datacenter that is full.
	extra map[extraPool][]*rackBay
	// closets are the wiring closets of each site, by its name.
	closets map[string][]*rackSpace
	// racked counts the devices in the network racks.
	racked map[deviceModel]int
	// datacenter, when set, is the only one that machines go in, or near.
	datacenter string
}

// deviceModel is a model of network device in one datacenter, or "" for the machines that
// were drawn without one set.
type deviceModel struct{ datacenter, model string }

// search is what a bay is looked for: to take an enclosure of a height, a share of a
// cluster, or something else that not every bay can.
type search struct {
	datacenter string
	pool       rackPool
	what       string
	units      int
}

// firstBay returns the number of the first bay that is not full for a search. Nothing
// ever leaves a bay, so the next one goes on from there.
func (p *placer) firstBay(pool rackPool, what string, units int, full func(*rackBay) bool) int {
	s := search{p.datacenter, pool, what, units}
	i := p.first[s]
	for full(p.bay(pool, i)) {
		i++
	}
	p.first[s] = i
	return i
}

type extraPool struct {
	datacenter string
	pool       rackPool
}

func newPlacer(seed int64) *placer {
	return &placer{seed: seed, bays: map[rackPool][]*rackBay{}, first: map[search]int{}, extra: map[extraPool][]*rackBay{}, closets: map[string][]*rackSpace{}, racked: map[deviceModel]int{}}
}

// place gives every machine of env its location.
func (p *placer) place(env *Environment) {
	for _, m := range env.Machines() {
		p.machine(m)
	}
	p.hciNodes(env.HCINodes)
	for _, n := range env.NetworkSystems {
		p.networkSystem(n)
	}
	for i, g := range env.EdgeGateways {
		g.Location = fieldSite(i)
	}
}

// machine places a machine of a kind that is placed one at a time, and leaves the
// others, which place does after them.
func (p *placer) machine(m Machine) {
	var at PhysicalLocation
	switch id := m.Identity.(type) {
	case *SystemIdentity:
		at = p.system(m.ID, id)
	case *StorageSystemIdentity:
		at = p.enclosure(m.ID, poolStorage, "arrays", arrayUnits(id))
	case *BackupApplianceIdentity:
		at = p.enclosure(m.ID, poolBackup, "backups", backupUnits(id.Model, id.Capacity.UsableCapacityTB))
	case *ObjectStoreIdentity:
		at = p.objectStore(m.ID, id)
	case *MainframeIdentity:
		at = p.reserveRack(poolMainframes).place
	default:
		return
	}
	if at != (PhysicalLocation{}) {
		*m.location() = &at
	}
}

// fieldSite is where gateway i is: next to the field devices it connects, each at
// a place of its own.
func fieldSite(i int) *PhysicalLocation {
	return &PhysicalLocation{Site: fmt.Sprintf("field-%02d", i+1)}
}

// addSites adds the sites of the machines, once all are placed.
func (p *placer) addSites(env *Environment) {
	if len(env.Machines()) > len(env.EdgeGateways) {
		env.Sites = p.sites()
	}
	for _, g := range env.EdgeGateways {
		env.Sites = append(env.Sites, &Site{Name: g.Location.Site})
	}
}

// site is where a machine goes that is in no datacenter.
func (p *placer) site() string {
	if p.datacenter == "" {
		return mainSite
	}
	return siteOf(p.datacenter)
}

// siteOf returns the site of a datacenter. Each has one of its own.
func siteOf(datacenter string) string {
	return "site-" + strings.TrimPrefix(datacenter, datacenterPrefix)
}

// rng returns the RNG of one machine, so that a machine more or less does not
// change the draws of the others. The clocks can have the same seed, and must not get the
// same draws.
func (p *placer) rng(id string) *rand.Rand {
	return seededRNG(p.seed, "location/"+id)
}

// spots lists where in a room the floor plan has the bays of a pool, by row and
// bay.
func spots(pool rackPool) [][2]int {
	var out [][2]int
	for row, uses := range floorPlan {
		for bay, use := range uses {
			if use == pool {
				out = append(out, [2]int{row, bay})
			}
		}
	}
	return out
}

// bay returns bay number i of a pool. The rooms all follow the floor plan, so
// the number fixes where it is.
//
// With a datacenter set, it is bay number i of the pool there. One that is full
// gets more rooms.
func (p *placer) bay(pool rackPool, i int) *rackBay {
	places := spots(pool)
	if p.datacenter == "" {
		for n := len(p.bays[pool]); n <= i; n++ {
			room := n / len(places)
			p.bays[pool] = append(p.bays[pool], newBay(room/roomsPerDatacenter+1, room%roomsPerDatacenter+1, places[n%len(places)]))
		}
		return p.bays[pool][i]
	}
	var number int
	_, _ = fmt.Sscanf(p.datacenter, datacenterPrefix+"%d", &number) // one of bay's own names
	planned := roomsPerDatacenter * len(places)
	if i < planned {
		at := *p
		at.datacenter = ""
		return at.bay(pool, (number-1)*planned+i)
	}
	i -= planned
	key := extraPool{p.datacenter, pool}
	for n := len(p.extra[key]); n <= i; n++ {
		p.extra[key] = append(p.extra[key], newBay(number, roomsPerDatacenter+n/len(places)+1, places[n%len(places)]))
	}
	return p.extra[key][i]
}

// newBay returns an empty bay at a spot of a room.
func newBay(datacenter, room int, spot [2]int) *rackBay {
	name := fmt.Sprintf(datacenterPrefix+"%02d", datacenter)
	b := &rackBay{}
	for k := range b {
		rack := spot[1]*racksPerBay + k + 1
		b[k] = &rackSpace{
			place: PhysicalLocation{
				Site:       siteOf(name),
				Datacenter: name,
				Room:       fmt.Sprintf("room-%02d", room),
				Row:        fmt.Sprintf("row-%02d", spot[0]+1),
				Rack:       fmt.Sprintf("rack-%02d", rack),
			},
			order:  [4]int{datacenter, room, spot[0], rack},
			groups: map[string]int{},
		}
	}
	return b
}

// rack puts one enclosure in a rack of the pool.
func (p *placer) rack(r *rand.Rand, pool rackPool, group string, units int) PhysicalLocation {
	if units < 1 || units > usableUnits {
		// Safety net: hardware of unknown height, or higher than a rack, is somewhere on the
		// site. TestEveryModelHasAHeight and TestTheLargestEnclosuresFitInARack keep
		// generated machines out of here.
		return PhysicalLocation{Site: p.site()}
	}
	full := func(b *rackBay) bool {
		return !slices.ContainsFunc(b[:], func(s *rackSpace) bool { return s.free() >= units })
	}
	for i := p.firstBay(pool, "enclosure", units, full); ; i++ {
		if s := p.bay(pool, i).pick(r, group, units); s != nil {
			return s.add(group, units)
		}
	}
}

func (p *placer) enclosure(id string, pool rackPool, group string, units int) PhysicalLocation {
	return p.rack(p.rng(id), pool, group, units)
}

// cluster puts count enclosures of one cluster in a single bay, evenly over its
// racks: near each other, but not behind one rack's power.
func (p *placer) cluster(id string, pool rackPool, units, count int) []PhysicalLocation {
	r := p.rng(id)
	perRack := (count + racksPerBay - 1) / racksPerBay * units
	first := 0
	if perRack <= usableUnits {
		first = p.firstBay(pool, "cluster", perRack, func(b *rackBay) bool {
			return slices.ContainsFunc(b[:], func(s *rackSpace) bool { return s.free() < perRack })
		})
	}
	out := make([]PhysicalLocation, count)
	for i := range out {
		if s := p.bay(pool, first).pick(r, id, units); s != nil && units > 0 {
			out[i] = s.add(id, units)
			continue
		}
		// Safety net: a cluster too large for a bay, or of unknown hardware.
		out[i] = p.rack(r, pool, id, units)
	}
	return out
}

// reserveRack returns an empty rack of the pool that nothing else will go in.
func (p *placer) reserveRack(pool rackPool) *rackSpace {
	s := p.firstRack(pool, "empty rack", func(s *rackSpace) bool { return s.used == 0 })
	s.used = usableUnits
	return s
}

// firstRack returns the first rack of the pool that fits what is looked for.
func (p *placer) firstRack(pool rackPool, what string, fits func(*rackSpace) bool) *rackSpace {
	i := p.firstBay(pool, what, 0, func(b *rackBay) bool { return !slices.ContainsFunc(b[:], fits) })
	b := p.bay(pool, i)
	return b[slices.IndexFunc(b[:], fits)]
}

// system places a machine that runs a general-purpose OS. Nothing in the
// environment says that one is virtual, so each is hardware of its own.
func (p *placer) system(id string, s *SystemIdentity) PhysicalLocation {
	if s.Role == RoleWorkstation {
		return PhysicalLocation{Site: p.site()} // at a desk
	}
	group := "" // no two servers are known to stand in for each other
	if s.Role == RoleDC || s.Role == RoleRouter {
		group = string(s.Role)
	}
	r := p.rng(id)
	units := 0
	if heights := serverUnits[s.Arch]; len(heights) > 0 {
		units = oneOf(r, heights)
	}
	return p.rack(r, poolServers, group, units)
}

// objectStore places the nodes of a store and returns where the store is: nowhere, if
// it is so large that no place holds all of it.
func (p *placer) objectStore(id string, o *ObjectStoreIdentity) PhysicalLocation {
	if len(o.Nodes) == 0 {
		// Safety net: generated stores have nodes.
		return PhysicalLocation{Site: mainSite}
	}
	at := p.cluster(id, poolObjectStores, modelMounts[o.Model].units, len(o.Nodes))
	shared := at[0].places()
	for i := range at {
		o.Nodes[i].Location = &at[i]
		around := at[i].places()
		shared = slices.DeleteFunc(shared, func(place PhysicalLocation) bool { return !slices.Contains(around, place) })
	}
	if len(shared) == 0 {
		return PhysicalLocation{}
	}
	return shared[0] // the smallest
}

// hciNodes places hyperconverged nodes, cluster by cluster.
func (p *placer) hciNodes(nodes []*HCINodeIdentity) {
	var names []string
	clusters := map[string][]*HCINodeIdentity{}
	for _, h := range nodes {
		if clusters[h.ClusterName] == nil {
			names = append(names, h.ClusterName)
		}
		clusters[h.ClusterName] = append(clusters[h.ClusterName], h)
	}
	for _, name := range names {
		members := clusters[name]
		at := p.cluster("hci_cluster/"+name, poolHCI, modelMounts[members[0].Model].units, len(members))
		for i, h := range members {
			h.Location = &at[i]
		}
	}
}

// networkSystem places a network device. An access switch goes in a closet near
// the desks. A top-of-rack switch goes in the next server rack without one, in
// the order the racks fill up, whether or not the rack has servers yet: a switch
// that waited for them would move when servers are added. The rest are in the
// network racks. The first and second of a model are a redundant pair, then the third
// and fourth, and the two of a pair are in different racks.
func (p *placer) networkSystem(n *NetworkSystemIdentity) {
	var at PhysicalLocation
	switch m := modelMounts[n.Model]; m.mount {
	case inCloset:
		closets := p.closets[p.site()]
		if len(closets) == 0 || closets[len(closets)-1].used >= closetSwitches*m.units {
			closets = append(closets, &rackSpace{
				place:  PhysicalLocation{Site: p.site(), Room: fmt.Sprintf("closet-%02d", len(closets)+1), Row: "row-01", Rack: "rack-01"},
				groups: map[string]int{},
			})
			p.closets[p.site()] = closets
		}
		at = closets[len(closets)-1].add(n.Model, m.units)
	case topOfRack:
		rack := p.switchless()
		rack.switched = true
		at = rack.place
		at.Unit, at.Units = rackHeight-m.units+1, m.units
	default:
		of := deviceModel{p.datacenter, n.Model}
		pair := fmt.Sprintf("%s/%s/%d", of.datacenter, of.model, p.racked[of]/2)
		p.racked[of]++
		at = p.enclosure(string(KindNetworkSystem)+"/"+n.Hostname, poolNetwork, pair, m.units)
	}
	n.Location = &at
}

// switchless returns the first server rack without a top-of-rack switch.
func (p *placer) switchless() *rackSpace {
	return p.firstRack(poolServers, "rack without a switch", func(s *rackSpace) bool { return !s.switched })
}

// sites returns the sites with the racks in use, in the order of the floor.
func (p *placer) sites() []*Site {
	var racks []*rackSpace
	for _, bays := range slices.Concat(slices.Collect(maps.Values(p.bays)), slices.Collect(maps.Values(p.extra))) {
		for _, b := range bays {
			for _, s := range b {
				if s.used > 0 || s.switched {
					racks = append(racks, s)
				}
			}
		}
	}
	slices.SortFunc(racks, func(a, b *rackSpace) int { return slices.Compare(a.order[:], b.order[:]) })

	sites := []*Site{{Name: mainSite}}
	for _, s := range racks {
		site := lastNamed(&sites, s.place.Site, func(name string) *Site { return &Site{Name: name} }, func(v *Site) string { return v.Name })
		datacenter := lastNamed(&site.Datacenters, s.place.Datacenter, func(name string) *Datacenter { return &Datacenter{Name: name} }, func(v *Datacenter) string { return v.Name })
		room := lastNamed(&datacenter.Rooms, s.place.Room, func(name string) *Room { return &Room{Name: name} }, func(v *Room) string { return v.Name })
		row := lastNamed(&room.Rows, s.place.Row, func(name string) *Row { return &Row{Name: name} }, func(v *Row) string { return v.Name })
		row.Racks = append(row.Racks, s.rack("pdu-a", "pdu-b"))
	}
	for _, site := range sites {
		for _, s := range p.closets[site.Name] {
			site.Rooms = append(site.Rooms, &Room{Name: s.place.Room, Rows: []*Row{{Name: s.place.Row, Racks: []*Rack{s.rack("pdu-a")}}}})
		}
	}
	return sites
}

// lastNamed returns the last item of list, after adding one when that has
// another name.
func lastNamed[T any](list *[]T, name string, create func(string) T, nameOf func(T) string) T {
	if n := len(*list); n == 0 || nameOf((*list)[n-1]) != name {
		*list = append(*list, create(name))
	}
	return (*list)[len(*list)-1]
}

// rack describes the rack, with its power distribution units.
func (s *rackSpace) rack(pdus ...string) *Rack {
	r := &Rack{Name: s.place.Rack, Units: rackHeight}
	for _, pdu := range pdus {
		r.PowerFeeds = append(r.PowerFeeds, s.place.String()+"/"+pdu)
	}
	return r
}

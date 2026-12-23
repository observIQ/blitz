package datagen

import (
	"fmt"
	"slices"
	"strings"
)

// PhysicalLocation is where a machine physically is, from the site down to the
// rack units it fills. With Unit and Units at 0 it also names a place, such as
// a whole rack or room.
//
// It goes only as deep as the machine does. Empty fields below the last one set
// mean that the machine is somewhere in that place, not in a smaller one:
// a workstation has only a site. An empty Datacenter above a Room means that
// the room is outside of any datacenter, such as a wiring closet. A nil
// location means that nothing is known, as for a virtual machine.
type PhysicalLocation struct {
	Site       string // "site-01", or "field-01" for an edge gateway's
	Datacenter string // "datacenter-01"
	Room       string // "room-01", or "closet-01" outside a datacenter
	Row        string // "row-01"
	Rack       string // "rack-01"

	// Unit is the lowest rack unit the machine fills, counted from 1 at the
	// bottom, and Units is how many it fills. Both are 0 for a machine that is
	// not in one slot: a mainframe, which is the rack, or an object store,
	// whose nodes have their own locations.
	Unit  int
	Units int
}

// Site is a campus, a building or an outdoor location.
type Site struct {
	Name        string
	Datacenters []*Datacenter
	Rooms       []*Room // the ones outside its datacenters
}

// Datacenter is a building, or part of one, that houses machines.
type Datacenter struct {
	Name  string
	Rooms []*Room
}

// Room is a room with rows of racks.
type Room struct {
	Name string
	Rows []*Row
}

// Row is a row of racks.
type Row struct {
	Name  string
	Racks []*Rack
}

// Rack is a rack, or the frame of a mainframe.
type Rack struct {
	Name  string
	Units int // height in rack units, at most maxRackHeight
	// PowerFeeds are the power distribution units in the rack, each with an ID
	// that is unique in the environment. Component.Feed tells which one each power
	// supply is plugged in to, and Hardware.Runs whether a machine runs without
	// some of them.
	PowerFeeds []string
}

// maxRackHeight is far above any real rack. NewPhysicalLayout keeps an entry for
// every unit that is filled, so a height without a limit could take all memory.
const maxRackHeight = 100

// Proximity is how close two machines are: the smallest place they share.
// A larger value is closer.
type Proximity int

// The places that two machines can share, from none to the smallest.
const (
	ProximityUnknown Proximity = iota // a location is missing
	DifferentSites
	SameSite
	SameDatacenter
	SameRoom
	SameRow
	SameRack
)

// PhysicalLayout answers questions about where an environment's machines are.
// It does not follow later changes to the environment. It is never written
// after NewPhysicalLayout, so it is safe for concurrent use.
type PhysicalLayout struct {
	machines []Machine
	in       map[PhysicalLocation][]int // indexes into machines, by place
	racks    map[PhysicalLocation]Rack
	racksOf  map[string]PhysicalLocation // by power feed
}

// NewPhysicalLayout returns the PhysicalLayout of env. It fails when a place
// has no name or the name of another beside it, or a machine is in a place that
// env does not have, sticks out of its rack, or fills a rack unit that another
// one fills.
func NewPhysicalLayout(env *Environment) (*PhysicalLayout, error) {
	l := &PhysicalLayout{
		machines: env.Machines(),
		in:       map[PhysicalLocation][]int{},
		racks:    map[PhysicalLocation]Rack{},
		racksOf:  map[string]PhysicalLocation{},
	}
	if err := l.addSites(env.Sites); err != nil {
		return nil, err
	}

	// A thing is a machine, or one node of it. Its name is built only for an error, so
	// that a store with a long name does not take that much memory for every node.
	type thing struct {
		machine int
		node    *ObjectStoreNode
	}
	name := func(t thing) string {
		if t.node == nil {
			return l.machines[t.machine].ID
		}
		return l.machines[t.machine].ID + "/" + t.node.Name
	}
	filled := map[PhysicalLocation]thing{} // what is in each rack unit
	add := func(t thing, at *PhysicalLocation) error {
		if at == nil {
			return nil
		}
		if err := l.checkLocation(*at); err != nil {
			return fmt.Errorf("location of %s: %w", name(t), err)
		}
		for u := range at.Units {
			unit := at.place()
			unit.Unit = at.Unit + u
			if other, taken := filled[unit]; taken {
				return fmt.Errorf("%s and %s are both in %s", name(other), name(t), unit)
			}
			filled[unit] = t
		}
		for _, place := range at.places() {
			// A store is once in the rack that holds several of its nodes.
			if in := l.in[place]; len(in) == 0 || in[len(in)-1] != t.machine {
				l.in[place] = append(in, t.machine)
			}
		}
		return nil
	}
	for i, m := range l.machines {
		if err := add(thing{machine: i}, *m.location()); err != nil {
			return nil, err
		}
		store, ok := m.Identity.(*ObjectStoreIdentity)
		if !ok {
			continue
		}
		for j := range store.Nodes {
			n := &store.Nodes[j]
			t := thing{i, n}
			if n.Location != nil && store.Location != nil && !slices.Contains(n.Location.places(), store.Location.place()) {
				return nil, fmt.Errorf("%s is in %s, outside its store's %s", name(t), n.Location, store.Location)
			}
			if err := add(t, n.Location); err != nil {
				return nil, err
			}
		}
	}
	return l, nil
}

func (l *PhysicalLayout) addSites(sites []*Site) error {
	known := map[PhysicalLocation]bool{}
	// add checks a place's name. The place is where it is, with its name.
	add := func(kind, name string, place PhysicalLocation) error {
		if name == "" {
			return fmt.Errorf("a %s in %q has no name", kind, place)
		}
		if known[place] {
			return fmt.Errorf("%s %q is there twice", kind, place)
		}
		known[place] = true
		l.in[place] = nil // known, even when nothing is in it
		return nil
	}
	addRooms := func(in PhysicalLocation, rooms []*Room) error {
		for _, room := range rooms {
			if room == nil {
				return fmt.Errorf("a room in %q is nil", in)
			}
			at := in
			at.Room = room.Name
			if err := add("room", room.Name, at); err != nil {
				return err
			}
			for _, row := range room.Rows {
				if row == nil {
					return fmt.Errorf("a row in %q is nil", at)
				}
				at := at
				at.Row = row.Name
				if err := add("row", row.Name, at); err != nil {
					return err
				}
				for _, rack := range row.Racks {
					if rack == nil {
						return fmt.Errorf("a rack in %q is nil", at)
					}
					at := at
					at.Rack = rack.Name
					if err := add("rack", rack.Name, at); err != nil {
						return err
					}
					if err := l.addRack(at, *rack); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	for i, site := range sites {
		if site == nil {
			return fmt.Errorf("sites[%d] is nil", i)
		}
		at := PhysicalLocation{Site: site.Name}
		if err := add("site", site.Name, at); err != nil {
			return err
		}
		if err := addRooms(at, site.Rooms); err != nil {
			return err
		}
		for _, d := range site.Datacenters {
			if d == nil {
				return fmt.Errorf("a datacenter in %q is nil", at)
			}
			at := at
			at.Datacenter = d.Name
			if err := add("datacenter", d.Name, at); err != nil {
				return err
			}
			if err := addRooms(at, d.Rooms); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l *PhysicalLayout) addRack(place PhysicalLocation, rack Rack) error {
	if rack.Units < 1 || rack.Units > maxRackHeight {
		return fmt.Errorf("rack %q has a height of %d units, want 1 to %d", place, rack.Units, maxRackHeight)
	}
	rack.PowerFeeds = slices.Clone(rack.PowerFeeds)
	for _, feed := range rack.PowerFeeds {
		if other, taken := l.racksOf[feed]; taken || feed == "" {
			return fmt.Errorf("power feed %q of rack %q is empty or already in rack %q", feed, place, other)
		}
		l.racksOf[feed] = place
	}
	l.racks[place] = rack
	return nil
}

func (l *PhysicalLayout) checkLocation(p PhysicalLocation) error {
	if _, ok := l.in[p.place()]; !ok {
		return fmt.Errorf("%q is not in this environment's sites", p.place())
	}
	if p.Unit == 0 && p.Units == 0 {
		return nil
	}
	// A place that is no rack has a height of 0. Subtracting cannot overflow,
	// unlike adding two large values.
	if height := l.racks[p.place()].Units; p.Unit < 1 || p.Units < 1 || p.Units-1 > height-p.Unit {
		return fmt.Errorf("%d units from unit %d do not fit in %q, which has %d", p.Units, p.Unit, p.place(), height)
	}
	return nil
}

// MachinesIn returns every machine in place, which is a site, a datacenter, a
// room, a row or a rack, in the order of Environment.Machines. The rack units
// of place do not matter, so a machine's own location gives the machines in its
// rack. An object store is in every place that holds one of its nodes.
func (l *PhysicalLayout) MachinesIn(place PhysicalLocation) []Machine {
	var out []Machine
	for _, i := range l.in[place.place()] {
		out = append(out, l.machines[i])
	}
	return out
}

// PowerFeeds returns the IDs of the power feeds of the rack that place is in,
// or nil when it is not in one.
func (l *PhysicalLayout) PowerFeeds(place PhysicalLocation) []string {
	return slices.Clone(l.racks[place.place()].PowerFeeds)
}

// MachinesPoweredBy returns the machines in the rack that feed is in. Use
// Hardware.Runs to tell which of them stop without it: one with a single power
// supply may be on the other feed, and one with two keeps running on the second.
func (l *PhysicalLayout) MachinesPoweredBy(feed string) []Machine {
	return l.MachinesIn(l.racksOf[feed])
}

// ProximityTo returns how close p is to other. The location of an object store
// over several racks tells only how close the store is as a whole. Its nodes
// may be closer.
func (p *PhysicalLocation) ProximityTo(other *PhysicalLocation) Proximity {
	if p == nil || other == nil || p.Site == "" || other.Site == "" {
		return ProximityUnknown
	}
	a, b := p.place(), other.place()
	switch {
	case a.Site != b.Site:
		return DifferentSites
	case a.Datacenter != b.Datacenter:
		return SameSite
	case a.Room == "" || a.Room != b.Room:
		if a.Datacenter == "" {
			return SameSite
		}
		return SameDatacenter
	case a.Row == "" || a.Row != b.Row:
		return SameRoom
	case a.Rack == "" || a.Rack != b.Rack:
		return SameRow
	default:
		return SameRack
	}
}

// String returns the names from the site down, such as
// "site-01/datacenter-01/room-01/row-02/rack-07 U12".
func (p PhysicalLocation) String() string {
	var names []string
	for _, name := range []string{p.Site, p.Datacenter, p.Room, p.Row, p.Rack} {
		if name != "" {
			names = append(names, name)
		}
	}
	s := strings.Join(names, "/")
	if p.Unit != 0 {
		s += fmt.Sprintf(" U%d", p.Unit)
	}
	return s
}

// place is p without its rack units.
func (p PhysicalLocation) place() PhysicalLocation {
	p.Unit, p.Units = 0, 0
	return p
}

// places lists the place p names and every larger one around it.
func (p PhysicalLocation) places() []PhysicalLocation {
	var out []PhysicalLocation
	p = p.place()
	for _, level := range []*string{&p.Rack, &p.Row, &p.Room, &p.Datacenter, &p.Site} {
		if *level != "" {
			out = append(out, p)
			*level = ""
		}
	}
	return out
}

// Location returns where the machine is, or nil when that is not known.
func (m Machine) Location() *PhysicalLocation { return *m.location() }

// location returns where the machine holds its location. A new kind of machine
// needs a Location field and a case here.
func (m Machine) location() **PhysicalLocation {
	switch id := m.Identity.(type) {
	case *SystemIdentity:
		return &id.Location
	case *StorageSystemIdentity:
		return &id.Location
	case *NetworkSystemIdentity:
		return &id.Location
	case *ObjectStoreIdentity:
		return &id.Location
	case *BackupApplianceIdentity:
		return &id.Location
	case *HCINodeIdentity:
		return &id.Location
	case *MainframeIdentity:
		return &id.Location
	case *EdgeGatewayIdentity:
		return &id.Location
	}
	// Safety net: a kind without a case has no location, and
	// TestEveryMachineIsSomewherePossible fails.
	return new(*PhysicalLocation)
}

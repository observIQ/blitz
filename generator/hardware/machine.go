package hardware

import (
	"cmp"
	"hash/fnv"
	"math"
	"math/rand"
	"slices"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/generator/workload"
)

// The values below are assumptions, which docs/generator/hardware.md lists. They
// only have to be plausible beside each other.
const (
	// The air that a machine takes in, in degrees Celsius, and by how much it is
	// warmer when the machine is at its busiest.
	inletFrom, inletSpread, inletSwing = 18.0, 5.0, 2.0
	// How much warmer than that air the chassis and the processors are, at no load
	// and in addition at full load.
	chassisIdle, chassisBusy     = 6.0, 8.0
	processorIdle, processorBusy = 15.0, 25.0
	// hottest is where processors slow themselves down.
	hottest = 100.0
	// Without a fan the others make up for a part of the lost air. The rest makes
	// the difference to the inlet grow by this share, times that of the fans that
	// are lost, and double without any fan.
	lostFanHeat = 0.6
	// How fast the fans turn, as a share of their highest speed.
	fanIdle, fanBusy = 0.35, 0.35
	// A worn fan reaches this share of the speed it should have.
	wornFan = 0.6
	// wornBattery is the charge that a worn battery holds.
	wornBattery = 0.5
	// voltageSwing is how far the load moves the voltage from the nominal one, to
	// which the trim of the sensor adds up to 3% of the swing.
	voltageSwing = 0.01
	// errorInterval is how often a component that is degraded or about to fail has an
	// error.
	errorInterval = time.Minute
)

// Every machine was last without power at a time of its own in the half year from
// this day on. That is when its counters began.
var countingFrom = time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)

const countingSpread = 180 * 24 * time.Hour

// machine turns the state of a machine and its components into readings. It keeps
// nothing between two scrapes: a reading depends on the machine, the time and what
// has happened until then. So every instance that reports on it says the same. The
// conversions of products are for that too, as in workload.Load.
type machine struct {
	id     string
	source condition.Source
	since  time.Time // when the counters began
	nodes  []*node
}

// node is a server or device with power supplies of its own. A machine is one, or
// several when it is an object store.
type node struct {
	*datagen.Hardware
	id    string // hw.id of what belongs to all of it
	load  *workload.Load
	inlet float64

	parts    []*part
	byID     map[string]*part
	cooling  []*part // the fans that cool it
	supplies []*part
}

// part is a component.
type part struct {
	*datagen.Component
	attributes map[string]string // of its readings
	trim       float64           // factor close to 1, so that no two sensors are equal
	fans       []*part           // of a power supply
	disks      []*part           // of a logical disk
	states     []condition.Health
}

const healthy condition.Health = "ok"

// statesOf lists the states that hw.status can have for a type.
func statesOf(t datagen.ComponentType) []condition.Health {
	out := []condition.Health{healthy, condition.HealthDegraded, condition.HealthFailed}
	switch t {
	case datagen.ComponentCPU, datagen.ComponentMemory, datagen.ComponentPhysicalDisk:
		return append(out, condition.HealthPredictedFailure)
	case datagen.ComponentBattery:
		return append(out, "charging", "discharging")
	default:
		return out
	}
}

// errorTypes has the error.type of what each kind of component counts.
var errorTypes = map[datagen.ComponentType]string{
	datagen.ComponentMemory:       "corrected",
	datagen.ComponentPhysicalDisk: "bad_sector",
	datagen.ComponentNetwork:      "crc",
}

func newMachine(m datagen.Machine, hook *condition.Hook, launched time.Time) *machine {
	h := fnv.New64a()
	_, _ = h.Write([]byte("hardware/" + m.ID))
	r := rand.New(rand.NewSource(int64(h.Sum64()))) // #nosec G115 G404 -- any seed does, and it has to be the same everywhere
	out := &machine{
		id: m.ID, source: Source(m, hook),
		since: countingFrom.Add(time.Duration(r.Int63n(int64(countingSpread)))).Truncate(time.Second),
	}
	if !out.source.OutOfBand { // its counters are its own, and it booted at the launch
		out.since = launched
	}
	addresses := physicalAddresses(m)
	all := m.Hardware()
	for _, hw := range all {
		n := &node{Hardware: hw, id: "host", load: workload.Of(m.ID), inlet: inletFrom + float64(inletSpread*r.Float64()), byID: map[string]*part{}}
		if len(all) > 1 {
			n.id = nodeName(m, hw)
			n.load = workload.Of(m.ID + "/" + n.id)
		}
		for i := range hw.Components {
			c := &hw.Components[i]
			p := &part{Component: c, attributes: attributesOf(c, addresses), trim: 0.97 + float64(0.06*r.Float64()), states: statesOf(c.Type)}
			n.parts, n.byID[c.ID] = append(n.parts, p), p
		}
		n.link()
		out.nodes = append(out.nodes, n)
	}
	return out
}

// nodeName returns the name of the object store's node that is built from hw.
func nodeName(m datagen.Machine, hw *datagen.Hardware) string {
	if store, ok := m.Identity.(*datagen.ObjectStoreIdentity); ok {
		for i := range store.Nodes {
			if store.Nodes[i].Hardware == hw {
				return store.Nodes[i].Name
			}
		}
	}
	return "host" // Safety net: only an object store has several.
}

// link finds what depends on what.
func (n *node) link() {
	var inSupplies []*part
	for _, p := range n.parts {
		switch p.Type {
		case datagen.ComponentPowerSupply:
			n.supplies = append(n.supplies, p)
		case datagen.ComponentFan:
			if parent := n.byID[p.Parent]; parent != nil {
				parent.fans = append(parent.fans, p)
				inSupplies = append(inSupplies, p)
			} else {
				n.cooling = append(n.cooling, p)
			}
		case datagen.ComponentLogicalDisk:
			for _, d := range n.parts {
				if d.Type == datagen.ComponentPhysicalDisk && d.Parent == p.Parent {
					p.disks = append(p.disks, d)
				}
			}
		}
	}
	if len(n.cooling) == 0 {
		n.cooling = inSupplies
	}
}

func attributesOf(c *datagen.Component, addresses map[string]string) map[string]string {
	name, location, address, level := c.Name, "", "", ""
	switch c.Type {
	case datagen.ComponentTemperature, datagen.ComponentVoltage:
		name, location = "", c.Name
	case datagen.ComponentNetwork:
		// A Fibre Channel port has its WWPN as its name.
		name, address = "", cmp.Or(c.Name, addresses[c.ID])
	case datagen.ComponentLogicalDisk:
		level = "RAID" + c.RAIDLevel
	}
	out := map[string]string{"hw.id": c.ID}
	for k, v := range map[string]string{
		"hw.name": name, "hw.parent": c.Parent, "hw.model": c.Model, "hw.sensor_location": location,
		"hw.network.physical_address": address, "hw.logical_disk.raid_level": level,
	} {
		if v != "" {
			out[k] = v
		}
	}
	return out
}

// physicalAddresses returns the MAC addresses of the machine by network port.
func physicalAddresses(m datagen.Machine) map[string]string {
	out := map[string]string{}
	add := func(i *datagen.NetworkInterface) {
		if i != nil {
			out[cmp.Or(i.Name, "management")] = i.MACAddress
		}
	}
	switch id := m.Identity.(type) {
	case *datagen.SystemIdentity:
		for i := range id.Interfaces {
			add(&id.Interfaces[i])
		}
	case *datagen.NetworkSystemIdentity:
		for i := range id.Interfaces {
			add(&id.Interfaces[i])
		}
		add(id.ManagementInterface)
	case *datagen.StorageSystemIdentity:
		add(id.ManagementInterface)
	case *datagen.BackupApplianceIdentity:
		add(id.ManagementInterface)
	case *datagen.HCINodeIdentity:
		add(id.ManagementInterface)
	case *datagen.MainframeIdentity:
		add(id.ManagementInterface)
	case *datagen.EdgeGatewayIdentity:
		add(id.ManagementInterface)
	}
	return out
}

func (m *machine) components() int {
	total := 0
	for _, n := range m.nodes {
		total += len(n.parts)
	}
	return total
}

// stretch is a time in which one state held.
type stretch struct {
	from, to time.Time
	state    *condition.State
}

// past returns what has happened up to now since the counters of n began, and when
// that was. They begin anew when what keeps them has been off: the management
// controller, which only a loss of power stops, or else the device itself.
func (m *machine) past(n *node) (since time.Time, all []stretch) {
	since = m.since
	m.source.Hook.History(func(from, to time.Time, s *condition.State) {
		off := s.Stopped
		if m.source.OutOfBand {
			off = s.PowerLost
		}
		off = off || m.dark(n, s)
		switch {
		case off:
			since, all, from = to, nil, to
		case to.Before(since): // a clock from before the counters began finds them at 0
			since, from = to, to
		case from.Before(since):
			from = since
		}
		all = append(all, stretch{from, to, s})
	})
	return since, all
}

// dark reports whether n has no power while other nodes of the machine may have.
func (m *machine) dark(n *node, s *condition.State) bool {
	return len(m.nodes) > 1 && !n.Powered(s.FeedFailed, s.ComponentFailed)
}

// points returns every reading of the machine at this moment.
func (m *machine) points(res map[string]any) []embed.MetricPoint {
	out := &batch{resource: res}
	for _, n := range m.nodes {
		since, past := m.past(n)
		now := past[len(past)-1]
		out.at, out.since = now.to, since
		if !m.dark(n, now.state) {
			n.read(out, now, past)
		}
	}
	return out.points
}

func (n *node) read(out *batch, now stretch, past []stretch) {
	s, load := now.state, n.load.At(now.to, now.state)
	swing := n.load.Swing(now.to)
	inlet := n.inlet + float64(inletSwing*swing)
	whole := map[string]string{"hw.id": n.id}

	for _, p := range n.parts {
		state := n.health(p, s)
		for _, possible := range p.states {
			holds := int64(0)
			if state == possible {
				holds = 1
			}
			out.count(status, with(p.attributes, "hw.type", string(p.Type), "hw.state", string(possible)), holds)
		}
	}

	// What the supplies that work deliver together.
	watts, live := 0.0, 0
	for _, p := range n.supplies {
		if n.delivers(p, s) {
			live++
		}
	}
	if n.MaxWatts > 0 {
		watts = n.MinWatts + float64((n.MaxWatts-n.MinWatts)*load)
		out.measure(hostPower, whole, watts, 1)
		out.measure(hostEnergy, whole, n.energy(past), 0)
	}

	speed, heat := n.cool(s, load)
	for _, p := range n.parts {
		state := n.health(p, s)
		switch p.Type {
		case datagen.ComponentPowerSupply:
			if n.MaxWatts == 0 {
				break
			}
			usage := 0.0
			if n.delivers(p, s) {
				usage = watts / float64(live)
			}
			out.measure(supplyUsage, p.attributes, usage, 1)
			if p.Watts > 0 {
				out.measure(supplyUtilization, p.attributes, usage/float64(p.Watts), 3)
				out.count(supplyLimit, with(p.attributes, "hw.limit_type", "max"), int64(p.Watts))
			}
		case datagen.ComponentFan:
			out.measure(fanSpeed, p.attributes, n.turns(p, s)*min(1, speed*p.trim), 2)
		case datagen.ComponentVoltage:
			volts := float64(p.Volts) * (1 + float64(voltageSwing*(1-float64(2*swing))*p.trim))
			if !n.hasInput(n.byID[p.Parent], s) {
				volts = 0
			}
			out.measure(voltage, p.attributes, volts, 1)
			out.count(voltageNominal, p.attributes, int64(p.Volts))
		case datagen.ComponentTemperature:
			switch p.Name {
			case "inlet":
				out.measure(ambientTemperature, whole, inlet, 1)
				out.measure(temperature, p.attributes, inlet, 1)
				if n.InletMaxCelsius > n.InletMinCelsius {
					out.count(temperatureLimit, with(p.attributes, "hw.limit_type", "low.degraded"), int64(n.InletMinCelsius))
					out.count(temperatureLimit, with(p.attributes, "hw.limit_type", "high.degraded"), int64(n.InletMaxCelsius))
				}
			case "cpu":
				out.measure(temperature, p.attributes, min(hottest, inlet+float64(heat*p.trim*(processorIdle+float64(processorBusy*load)))), 1)
			default:
				out.measure(temperature, p.attributes, inlet+float64(heat*p.trim*(chassisIdle+float64(chassisBusy*load))), 1)
			}
		case datagen.ComponentBattery:
			charge := map[condition.Health]float64{healthy: 1, condition.HealthDegraded: wornBattery}[state]
			out.measure(batteryCharge, p.attributes, charge, 2)
		case datagen.ComponentNetwork:
			up := int64(1)
			if state == condition.HealthFailed {
				up = 0
			}
			out.count(networkUp, p.attributes, up)
		case datagen.ComponentLogicalDisk:
			out.count(logicalDiskLimit, p.attributes, p.Bytes)
		case datagen.ComponentPhysicalDisk:
			if p.Bytes > 0 {
				out.count(physicalDiskSize, p.attributes, p.Bytes)
			}
		case datagen.ComponentMemory:
			out.count(memorySize, p.attributes, p.Bytes)
		}
		if kind := errorTypes[p.Type]; kind != "" {
			out.errors(p, kind, past)
		}
	}
}

// own is the state of p itself, as one that its type can have.
func (p *part) own(s *condition.State) condition.Health {
	h, ok := s.Components[p.ID]
	switch {
	case !ok:
		return healthy
	case slices.Contains(p.states, h):
		return h
	default:
		return condition.HealthDegraded
	}
}

// health is the state of p with that of what it depends on.
func (n *node) health(p *part, s *condition.State) condition.Health {
	own := p.own(s)
	if own == condition.HealthFailed {
		return own
	}
	switch p.Type {
	case datagen.ComponentPowerSupply:
		// One without input is not broken, but it does not do its work either.
		if !n.hasInput(p, s) || slices.ContainsFunc(p.fans, func(f *part) bool { return f.own(s) != healthy }) {
			return condition.HealthDegraded
		}
	case datagen.ComponentFan:
		if supply := n.byID[p.Parent]; supply != nil && !n.delivers(supply, s) {
			return condition.HealthDegraded // it stands still, but is not broken
		}
	case datagen.ComponentVoltage:
		if !n.hasInput(n.byID[p.Parent], s) {
			return condition.HealthFailed
		}
	case datagen.ComponentLogicalDisk:
		lost := 0
		for _, d := range p.disks {
			if s.ComponentFailed(d.ID) {
				lost++
			}
		}
		switch {
		case s.ComponentFailed(p.Parent), lost > 0 && lost == len(p.disks):
			return condition.HealthFailed
		case lost > 0:
			return condition.HealthDegraded
		}
	}
	return own
}

// hasInput reports whether power reaches a supply, and delivers whether the
// machine gets any from it. A sensor can be in no supply that is known.
func (n *node) hasInput(supply *part, s *condition.State) bool {
	return !s.PowerLost && (supply == nil || supply.Feed == "" || !s.FeedFailed(supply.Feed))
}

func (n *node) delivers(supply *part, s *condition.State) bool {
	return n.hasInput(supply, s) && !s.ComponentFailed(supply.ID)
}

// turns is how fast a fan turns, as a share of the speed it should have.
func (n *node) turns(fan *part, s *condition.State) float64 {
	if supply := n.byID[fan.Parent]; supply != nil && !n.delivers(supply, s) {
		return 0
	}
	switch fan.own(s) {
	case healthy:
		return 1
	case condition.HealthFailed:
		return 0
	default:
		return wornFan
	}
}

// cool returns how fast the fans should turn, and the factor on how much warmer
// than its inlet the machine gets.
func (n *node) cool(s *condition.State, load float64) (speed, heat float64) {
	speed = fanIdle + float64(fanBusy*load)
	if len(n.cooling) == 0 {
		return speed, 1 // the vendor does not say what fans it has
	}
	left := 0.0
	for _, f := range n.cooling {
		left += n.turns(f, s)
	}
	if left == 0 {
		return speed, 2
	}
	share := left / float64(len(n.cooling))
	return min(1, speed/share), 1 + float64(lostFanHeat*(1-share))
}

// energy is what the machine has used since its counter began, in joules: the
// integral of its power.
func (n *node) energy(past []stretch) float64 {
	sum := 0.0
	for _, p := range past {
		sum += float64(n.MinWatts*p.to.Sub(p.from).Seconds()) + float64((n.MaxWatts-n.MinWatts)*n.load.Between(p.from, p.to, p.state))
	}
	return sum
}

// round keeps the digits that a sensor has.
func round(v float64, digits int) float64 {
	unit := math.Pow10(digits)
	return math.Round(v*unit) / unit
}

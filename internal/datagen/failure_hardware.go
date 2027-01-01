package datagen

import (
	"math/rand"
	"slices"
	"time"
)

// How often components fail in a year, in one machine with all it has of a type.
// Only a disk has a rate of its own, diskRate.
const (
	// Schroeder and Gibson, "Disk failures in the real world", FAST 2007, table 3:
	// for each 49.1 disks, data set COM2 replaced 10.1 power supplies, 2.2 fans and
	// 2.2 processors. Table 1 has 39,039 disks in its 9,232 servers. The study is
	// old, so its ratios go with the present rate of disks.
	replacements  = diskRate / 0.491 * 39039 / 9232
	supplyRate    = 0.101 * replacements
	fanRate       = 0.022 * replacements
	processorRate = 0.022 * replacements

	// Vishwanath and Nagappan, as for serverRate: 6% of the failures are the RAID
	// controller.
	controllerRate = 0.08 * 0.06

	// These have no source: that a battery fails as often as its controller, and
	// the ports of a machine together as often as the uplink of a rack.
	batteryRate = controllerRate
	portRate    = rackUplinkRate
)

const (
	// A part that wears out announces it for this share of the duration, but not
	// longer than a day. It is an assumption. It leaves time for a few errors.
	announcedShare  = 5
	announcedAtMost = oneDay
	// pairShare is one in how many failures that take away redundancy is followed
	// by the one that then stops the machine. By chance that would never be seen.
	pairShare = 3
)

// failingPart is how the components of a type fail.
type failingPart struct {
	of     ComponentType
	kind   FailureKind
	rate   float64
	each   bool // the rate is that of one component
	halts  bool // the machine goes down with it, even when there are others
	repair repairTime
}

var failingParts = []failingPart{
	{of: ComponentPhysicalDisk, kind: FailureDisk, rate: diskRate, each: true, repair: hardwareRepair},
	{of: ComponentMemory, kind: FailureMemory, rate: memoryRate, halts: true, repair: hardwareRepair},
	{of: ComponentCPU, kind: FailureProcessor, rate: processorRate, halts: true, repair: hardwareRepair},
	{of: ComponentDiskController, kind: FailureDiskController, rate: controllerRate, repair: hardwareRepair},
	{of: ComponentBattery, kind: FailureBattery, rate: batteryRate, repair: hardwareRepair},
	{of: ComponentPowerSupply, kind: FailurePowerSupply, rate: supplyRate, repair: hardwareRepair},
	{of: ComponentFan, kind: FailureFan, rate: fanRate, repair: hardwareRepair},
}

var failingPorts = failingPart{of: ComponentNetwork, kind: FailurePort, rate: portRate, repair: networkRepair}

// parts returns the failures of m's components of a type.
func (p *failurePlanner) parts(m Machine, how failingPart) []failureCandidate {
	var all []*Component
	for _, h := range m.Hardware() {
		all = append(all, h.OfType(how.of)...)
	}
	var out []failureCandidate
	for _, c := range all {
		f := Failure{Kind: how.kind, Component: c.ID, Targets: []Endpoint{{MachineID: m.ID}}, State: FailureDegraded}
		if how.halts {
			f.State = FailureDown
		}
		if how.of == ComponentPhysicalDisk && m.Kind == KindSystem {
			f.Latency = latencyOfRebuild
		}
		switch how.of {
		case ComponentPhysicalDisk, ComponentMemory, ComponentNetwork: // these count errors
			f.Lead = min(announcedAtMost, p.opts.Duration/announcedShare).Truncate(time.Millisecond)
		}
		rate := how.rate
		if !how.each {
			rate /= float64(len(all))
		}
		out = append(out, failureCandidate{rate, f, how.repair})
	}
	return out
}

// MachinesByFeed returns the Machine.IDs of the machines with a power supply on
// each power feed.
func (e *Environment) MachinesByFeed() map[string][]string {
	return machinesByFeed(e.Machines(), func(Machine) bool { return true })
}

func machinesByFeed(machines []Machine, which func(Machine) bool) map[string][]string {
	out := map[string][]string{}
	for _, m := range machines {
		if !which(m) {
			continue
		}
		var feeds []string
		for _, h := range m.Hardware() {
			for _, c := range h.OfType(ComponentPowerSupply) {
				if c.Feed != "" && !slices.Contains(feeds, c.Feed) {
					feeds = append(feeds, c.Feed)
					out[c.Feed] = append(out[c.Feed], m.ID)
				}
			}
		}
	}
	return out
}

// drawPartner plans a failure during old, the latest one, that stops a machine
// which survives either alone: the power feed of the supply that is left, or the
// other disk of a mirror.
func (p *failurePlanner) drawPartner(r *rand.Rand, old *Failure) bool {
	if old.spreads() || r.Intn(pairShare) != 0 { // #nosec G404
		return false
	}
	var partners []failureCandidate
	var classes []int
	for class, candidates := range p.classes {
		for _, c := range candidates {
			if c.spreads() || !shareTarget(old, &c.Failure) || !old.differs(&c.Failure) {
				continue
			}
			f := c.Failure
			f.ID, f.Time, f.Lead, f.Lasts = "new", old.Begin(), 0, old.Lasts
			if slices.ContainsFunc(cascade(p.graph, []*Failure{old, &f}), func(c Consequence) bool { return c.Combined && len(c.Parts) > 0 }) {
				partners, classes = append(partners, c), append(classes, class)
			}
		}
	}
	upTo := ratesUpTo(partners)
	for range min(attemptsPerFailure, len(partners)*attemptsInOwnStretch) {
		i := pickByRate(r, upTo)
		c := partners[i]
		at := old.Begin().Add(time.Duration(r.Float64()/2*float64(old.Lasts))).Sub(p.now) - c.Lead // #nosec G404
		c.Lasts = p.length(c.repair.draw(r))
		if at >= 0 && p.add(c.Failure, at) {
			p.classOf[p.planned[len(p.planned)-1]] = classes[i]
			return true
		}
	}
	return false
}

// spreads reports whether the failure itself stops its targets or makes them
// fail. The others only take a part or a power feed away.
func (f *Failure) spreads() bool { return f.State != FailureDegraded }

// takesParts reports whether machines have to do without something of theirs.
func (f *Failure) takesParts() bool { return f.Component != "" || len(f.Feeds) > 0 }

// differs reports whether f and o each take something else away, so that both can
// hold for one machine.
func (f *Failure) differs(o *Failure) bool {
	if f.spreads() || o.spreads() || !f.takesParts() || !o.takesParts() {
		return false // safety net: objection has refused what is about a silent machine
	}
	return f.Component != o.Component || !slices.Equal(f.Feeds, o.Feeds)
}

// stoppedMachine is a machine that lacks what it cannot run or be reached without.
type stoppedMachine struct {
	need
	state     FailureState
	parts     []string
	powerLost bool
}

// stoppedByParts returns the machines that the failed components and feeds stop or
// cut off, in the order of the targets, and of the machines whose nodes are in several
// racks.
func stoppedByParts(g *RelationshipGraph, failures []*Failure) []stoppedMachine {
	feeds, components := map[string]bool{}, map[Endpoint]bool{} // the component as Software
	silent := map[string]bool{}
	var touched []string
	touch := func(id string) {
		if !slices.Contains(touched, id) {
			touched = append(touched, id)
		}
	}
	for _, f := range failures {
		for _, e := range f.Targets {
			if f.takesParts() {
				touch(e.MachineID)
			}
			if f.Component != "" {
				components[Endpoint{e.MachineID, f.Component}] = true
			}
			silent[e.MachineID] = silent[e.MachineID] || e.Software == "" && f.State.Silent()
		}
		for _, id := range f.Feeds {
			feeds[id] = true
			for _, m := range g.nodesOnFeed[id] {
				touch(m)
			}
		}
	}
	var out []stoppedMachine
	for _, id := range touched {
		if silent[id] {
			continue // one cannot tell what else is missing
		}
		m, _ := g.Machine(id)
		if s, ok := stopOf(m, func(f string) bool { return feeds[f] }, func(c string) bool { return components[Endpoint{id, c}] }); ok {
			out = append(out, s)
		}
	}
	return out
}

// stopOf reports whether m stops or is cut off without the failed feeds and
// components. One with several nodes goes on while one of them runs and is reached.
// Each node counts for itself, and can miss something else than the others.
func stopOf(m Machine, feedFailed, componentFailed func(string) bool) (stoppedMachine, bool) {
	s := stoppedMachine{state: FailureDown, powerLost: true}
	s.on = Endpoint{MachineID: m.ID}
	missed := map[string]bool{} // requirements
	for _, h := range m.Hardware() {
		requirement, parts := h.missing(feedFailed, componentFailed)
		if requirement == "" || requirement == RequirementPort && m.hasOtherPorts() {
			return s, false
		}
		missed[requirement] = true
		s.parts = append(s.parts, parts...)
		s.powerLost = s.powerLost && !h.Powered(feedFailed, componentFailed)
	}
	switch {
	case missed[RequirementPort]: // a node still runs
		s.requirement, s.state, s.powerLost = RequirementPort, FailureUnreachable, false
	case missed[RequirementPower]:
		s.requirement = RequirementPower
	case missed[RequirementComponents]:
		s.requirement = RequirementComponents
	default:
		return s, false // safety net: only a machine with hardware can lose a part of it
	}
	slices.Sort(s.parts)
	s.parts = slices.Compact(s.parts) // nodes can share a feed
	return s, true
}

// hasOtherPorts reports whether m's data goes through ports that are not simulated, so
// that it stays online without those that are. The sources:
//   - Alletra MP X10000: 2 to 8 front-end host ports in each controller, HPE QuickSpecs
//     a50009215enw.
//   - HyperFlex: vmk0 is in the Management Network port group. The traffic of the datastores
//     goes through vmk1, and that of the virtual machines through a third switch, Cisco
//     HyperFlex Systems Network and External Storage Management Guide, table 4.
//   - Mainframe: the management port leads to the Support Elements. The partitions use
//     OSA-Express and FICON Express features, IBM z16 A02 and z16 AGZ Technical Guide
//     (SG24-8952), chapters 4 and 10.
//   - IR1101: the LTE uplink is a module of its own, next to the one Gigabit Ethernet port,
//     Cisco data sheet C78-741709, table 6.
//
// The one interface of a DXi carries everything: "All traffic types (management, data, and
// replication) travel over the single network interface", DXi4800 installation guide.
func (m Machine) hasOtherPorts() bool {
	switch id := m.Identity.(type) {
	case *HCINodeIdentity, *MainframeIdentity:
		return true
	case *StorageSystemIdentity:
		return id.Model == modelObjectMP
	case *EdgeGatewayIdentity:
		return id.Uplink == "lte"
	}
	return false
}

// missing returns the requirement for want of which the hardware stops or is cut off,
// and the failed components and feeds behind that. The requirement is empty when it
// goes on.
func (h *Hardware) missing(feedFailed, componentFailed func(string) bool) (requirement string, parts []string) {
	if working, _ := h.supplies(feedFailed, componentFailed); working < h.SuppliesNeeded {
		for _, c := range h.OfType(ComponentPowerSupply) {
			if c.Feed != "" && feedFailed(c.Feed) {
				parts = append(parts, c.Feed)
			}
			if componentFailed(c.ID) {
				parts = append(parts, c.ID)
			}
		}
		return RequirementPower, parts
	}
	for _, t := range essentialComponents {
		parts = append(parts, h.allFailed(t, componentFailed)...)
	}
	if len(parts) > 0 {
		return RequirementComponents, parts
	}
	if parts = h.allFailed(ComponentNetwork, componentFailed); len(parts) > 0 {
		return RequirementPort, parts
	}
	return "", nil
}

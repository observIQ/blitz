package datagen

import (
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
	"sync"
)

// RelationshipGraph answers questions about how an environment's machines
// relate. It holds what Environment.Relationships lists, what the rest of the
// environment tells, and a TalksTo for every other relationship that takes a
// conversation. It does not change, and is safe for concurrent use.
type RelationshipGraph struct {
	relationships []Relationship // by the machine they start at, in Machines order
	from, to      map[relationshipKey][]int32

	requirements []requirement
	needs        map[Endpoint][]int32  // requirements by each target that they have
	software     map[string][]Endpoint // the software in needs, by machine
	// same maps a service to the application it belongs to.
	same map[Endpoint]Endpoint

	machines map[string]Machine
	ids      map[any]string // by Machine.Identity
	// nodesOnFeed has the machines of several nodes by power feed. They can lose their
	// power to failures of which they are no target.
	nodesOnFeed map[string][]string
}

// sharedGraph holds a graph that is built once.
type sharedGraph struct {
	once  sync.Once
	graph *RelationshipGraph
	err   error
}

// RelationshipGraph returns the graph of the environment's machines. Every call
// returns the same one, built on the first, so call it when the environment is
// complete. It is safe for concurrent use.
func (e *Environment) RelationshipGraph() (*RelationshipGraph, error) {
	e.graph.once.Do(func() { e.graph.graph, e.graph.err = NewRelationshipGraph(e) })
	return e.graph.graph, e.graph.err
}

// Machine returns the machine with an ID.
func (g *RelationshipGraph) Machine(id string) (Machine, bool) {
	m, ok := g.machines[id]
	return m, ok
}

// MachineID returns the ID of the machine with an Identity, or "". That is one
// of the environment's own pointers.
func (g *RelationshipGraph) MachineID(identity any) string { return g.ids[identity] }

type relationshipKey struct {
	machineID string
	kind      RelationshipType
}

type requirement struct {
	Impact
	spare int // how many targets can fail
}

// Impact is a requirement that is not met.
type Impact struct {
	On          Endpoint // who has the requirement
	Requirement string
	Effect      FailureEffect
}

// applicationServices are the services that are the same program as an
// application.
var applicationServices = map[string]string{
	appSQLServer:  serviceSQLServer,
	AppPostgreSQL: "postgresql",
	appIIS:        "W3SVC",
}

// graphBuilder collects the relationships of env.
type graphBuilder struct {
	env      *Environment
	machines []Machine
	order    map[string]int // by Machine.ID, the position in machines
	systems  map[string]*SystemIdentity
	software softwareIndex
	same     map[Endpoint]Endpoint
	out      []Relationship
	known    map[Relationship]bool
	err      error
}

// NewRelationshipGraph returns the RelationshipGraph of env. It fails when a
// relationship names a machine or software that env does not have, or makes no
// sense, when checkClusters refuses a hyperconverged cluster, and when a rack has more
// switches than any real one. Later changes to env do not reach the graph.
func NewRelationshipGraph(env *Environment) (*RelationshipGraph, error) {
	b := &graphBuilder{
		env: env, machines: env.Machines(), order: map[string]int{}, systems: map[string]*SystemIdentity{}, software: softwareIndex{},
		same: map[Endpoint]Endpoint{}, known: map[Relationship]bool{},
	}
	if err := checkClusters(b.machines); err != nil {
		return nil, err
	}
	if err := checkFanOut(b.machines); err != nil {
		return nil, err
	}
	for i, m := range b.machines {
		b.order[m.ID] = i
		if s, ok := m.Identity.(*SystemIdentity); ok {
			b.systems[m.ID] = s
			for app, service := range applicationServices {
				if s.runs(app) && s.runsService(service) {
					b.same[Endpoint{m.ID, service}] = Endpoint{m.ID, app}
				}
			}
		}
	}
	for i, r := range env.Relationships {
		if r == nil {
			return nil, fmt.Errorf("relationships[%d] is nil", i)
		}
		if err := b.add(*r); err != nil {
			return nil, fmt.Errorf("relationships[%d] %w", i, err)
		}
	}
	b.derive()
	if b.err != nil {
		return nil, b.err
	}
	return b.graph()
}

// softwareIndex has the names of the applications and services of each system that was
// asked for, so that many lookups on one system do not each read its whole list.
type softwareIndex map[*SystemIdentity]map[string]bool

func (x softwareIndex) has(s *SystemIdentity, name string) bool {
	names := x[s]
	if names == nil {
		names = make(map[string]bool, len(s.Applications)+len(s.Services))
		for _, a := range s.Applications {
			names[a.Name] = true
		}
		for _, v := range s.Services {
			names[v.Name] = true
		}
		x[s] = names
	}
	return names[name]
}

// checkFanOut refuses a rack with more top-of-rack switches than there can be. The graph
// relates each machine in a rack to every switch there, so without a limit it would grow
// with the product of their numbers. checkClusters does the same for hyperconverged
// clusters. The number of racks and clusters has no limit.
func checkFanOut(machines []Machine) error {
	for rack, switches := range rackSwitches(machines) {
		if len(switches) > maxRackHeight { // no rack has room for more, not even with switches of one unit
			return fmt.Errorf("the rack %q has more than %d top-of-rack switches", rack, maxRackHeight)
		}
	}
	return nil
}

var errRelationshipTwice = errors.New("is there twice")

// add checks r and adds it, along with the conversation it takes.
func (b *graphBuilder) add(r Relationship) error {
	if r.Type == "" {
		return errors.New("has no type")
	}
	for _, e := range []*Endpoint{&r.From, &r.To} {
		if _, ok := b.order[e.MachineID]; !ok {
			return fmt.Errorf("names %q, which is no machine", e.MachineID)
		}
		if s := b.systems[e.MachineID]; e.Software != "" && (s == nil || !b.software.has(s, e.Software)) {
			return fmt.Errorf("names %q, which does not run on %q", e.Software, e.MachineID)
		}
		if app, ok := b.same[*e]; ok {
			*e = app
		}
	}
	switch {
	case r.From == r.To:
		return fmt.Errorf("relates %q to itself", r.From.MachineID)
	case r.Port < 0 || r.Port > 65535:
		return fmt.Errorf("has the port %d", r.Port)
	case r.Protocol == "" && (r.Port != 0 || r.Transport != ""):
		return errors.New("has a port or transport without a protocol")
	case r.Protocol != "" && r.Port == 0:
		return errors.New("has a protocol with the port 0")
	case r.Protocol != "" && r.Transport != "tcp" && r.Transport != "udp":
		return fmt.Errorf("has a protocol with the transport %q", r.Transport)
	case r.Type == DependsOn && r.Requirement == "":
		return errors.New("does not name its requirement")
	case r.Type == DependsOn && r.Effect != EffectDown && r.Effect != EffectDegraded:
		return fmt.Errorf("has the unknown effect %q", r.Effect)
	case r.Type != DependsOn && (r.Requirement != "" || r.Needed != 0 || r.Effect != "" || r.Standby):
		return fmt.Errorf("is a %s with a requirement, which only a depends_on has", r.Type)
	case r.Type == TalksTo && r.OpenedByTarget:
		return errors.New("is a talks_to opened by its target, but it starts at the client")
	case r.Type == TalksTo && r.Protocol == "ntp" && *b.machines[b.order[r.From.MachineID]].clock() == nil:
		return fmt.Errorf("lets %q ask for the time, but it has no clock", r.From.MachineID) // which tells when it asks
	case r.Type == TalksTo && b.known[r]:
		return nil // another relationship implies it
	case b.known[r]:
		return errRelationshipTwice
	}
	b.known[r] = true
	b.out = append(b.out, r)

	if r.Type != TalksTo && r.Protocol != "" && !r.Standby {
		talk := Relationship{Type: TalksTo, From: r.From, To: r.To, Protocol: r.Protocol, Transport: r.Transport, Port: r.Port}
		if r.OpenedByTarget {
			talk.From, talk.To = r.To, r.From
		}
		return b.add(talk)
	}
	return nil
}

// addDerived adds a relationship that the environment tells. It may tell one
// more than once.
func (b *graphBuilder) addDerived(r Relationship) {
	if err := b.add(r); err != nil && !errors.Is(err, errRelationshipTwice) && b.err == nil {
		b.err = fmt.Errorf("%s from %q to %q %w", r.Type, r.From.MachineID, r.To.MachineID, err)
	}
}

// on returns the named software on a machine, or the machine when it does not
// run that.
func (b *graphBuilder) on(id, software string) Endpoint {
	if s := b.systems[id]; s != nil && b.software.has(s, software) {
		return Endpoint{id, software}
	}
	return Endpoint{MachineID: id}
}

// onController returns the service of a domain controller that Windows calls service. On
// Samba, one unit provides them all, except for the time.
func (b *graphBuilder) onController(id, service string) Endpoint {
	if s := b.systems[id]; s != nil && s.Role == RoleDC {
		if rel, ok := SambaReleaseOf(s.OSInfo); ok {
			if service == serviceTime {
				return b.on(id, rel.TimeUnit)
			}
			service = rel.Unit
		}
	}
	return b.on(id, service)
}

// systemID returns the Machine.ID of the first system with a hostname.
func systemID(hostname string) string { return string(KindSystem) + "/" + hostname }

func (b *graphBuilder) derive() {
	b.deriveDirectory()
	b.deriveTime()
	b.deriveCertificates()
	b.deriveObjectStorage()
	b.deriveClusters()
	b.deriveRackSwitches()
}

// deriveDirectory adds what a host asks of the domain controller it uses, and
// the replication between the controllers. Active Directory connects those of a
// site in a ring, in the order of their DSA GUIDs, and one of each site to
// another site's. It adds shortcuts across a ring of more than seven, which are
// not here.
func (b *graphBuilder) deriveDirectory() {
	for _, r := range slices.Clone(b.out) {
		if r.Type != DependsOn || r.Requirement != RequirementDirectory || r.Standby || r.From.Software != "" {
			continue
		}
		ask := func(service, protocol, transport string, port int) {
			b.addDerived(Relationship{Type: TalksTo, From: r.From, To: b.onController(r.To.MachineID, service), Protocol: protocol, Transport: transport, Port: port})
		}
		ask("DNS", "dns", "udp", 53)
		ask(serviceKDC, "kerberos", "tcp", 88)
		ask("NTDS", "ldap", "tcp", 389)
		if s := b.systems[r.From.MachineID]; s != nil && s.OSInfo.Type == OSWindows {
			ask("", "smb", "tcp", 445) // group policy, from SYSVOL
		}
	}

	if b.env.Directory == nil {
		return
	}
	sites := map[string][]*DomainController{}
	var names []string
	for _, dc := range b.env.Directory.DomainControllers {
		if sites[dc.Site] == nil {
			names = append(names, dc.Site)
		}
		sites[dc.Site] = append(sites[dc.Site], dc)
	}
	replicate := func(x, y *DomainController) {
		if x.Hostname == y.Hostname {
			return
		}
		one, other := b.onController(systemID(x.Hostname), "NTDS"), b.onController(systemID(y.Hostname), "NTDS")
		for _, pair := range [][2]Endpoint{{one, other}, {other, one}} {
			b.addDerived(Relationship{
				Type: ReplicatesTo, From: pair[0], To: pair[1],
				Protocol: "msrpc", Transport: "tcp", Port: 135, OpenedByTarget: true,
			})
		}
	}
	for _, name := range names {
		ring := sites[name]
		slices.SortStableFunc(ring, func(x, y *DomainController) int { return strings.Compare(x.DSAGUID, y.DSAGUID) })
		for i, dc := range ring {
			replicate(dc, ring[(i+1)%len(ring)])
		}
		replicate(sites[names[0]][0], ring[0])
	}
}

// deriveTime adds the time synchronization between systems. A time server is
// not a machine of the environment, so nothing leads to one.
func (b *graphBuilder) deriveTime() {
	servers := map[string]bool{}
	for _, s := range b.env.TimeServers {
		servers[s.Hostname] = true
	}
	for _, m := range b.machines {
		if c := *m.clock(); c != nil && c.Upstream != "" && !servers[c.Upstream] {
			b.addDerived(Relationship{
				Type: TalksTo, From: Endpoint{MachineID: m.ID}, To: b.onController(systemID(c.Upstream), serviceTime),
				Protocol: "ntp", Transport: "udp", Port: 123,
			})
		}
	}
}

// deriveCertificates adds the enrollment of Windows machines with the domain's
// CA. They keep working without it, so none depends on it.
func (b *graphBuilder) deriveCertificates() {
	if b.env.Directory == nil || b.env.Directory.CAHost == "" {
		return
	}
	ca := systemID(b.env.Directory.CAHost)
	for _, m := range b.machines {
		if s := b.systems[m.ID]; s != nil && m.ID != ca && s.OSInfo.Type == OSWindows {
			b.addDerived(Relationship{
				Type: TalksTo, From: Endpoint{MachineID: m.ID}, To: b.on(ca, "CertSvc"),
				Protocol: "msrpc", Transport: "tcp", Port: 135,
			})
		}
	}
}

// deriveObjectStorage adds the use of object stores by the programs whose
// accounts have a grant there.
func (b *graphBuilder) deriveObjectStorage() {
	granted := map[[2]string]bool{}
	for _, p := range b.env.AccessPolicies {
		for _, g := range p.Grants {
			granted[[2]string{p.ObjectStore, g.Account}] = true
		}
	}
	for _, a := range b.env.ServiceAccounts {
		if a.Kind != ServiceAccountObjectStore || !granted[[2]string{a.ObjectStore, a.Name}] {
			continue
		}
		for _, host := range a.Hosts {
			for _, app := range a.Applications {
				b.addDerived(Relationship{
					Type: DependsOn, From: b.on(systemID(host), app), To: Endpoint{MachineID: string(KindObjectStore) + "/" + a.ObjectStore},
					Requirement: RequirementObjectStorage, Needed: 1, Effect: EffectDegraded,
					Protocol: "https", Transport: "tcp", Port: 443,
				})
			}
		}
	}
}

// deriveClusters adds the bonds between the nodes of a hyperconverged cluster. How many of
// them it can lose, and what happens after that, is in hciClusterRules. Cisco's list of the
// ports between the nodes is not at hand, so these have none.
func (b *graphBuilder) deriveClusters() {
	clusters := map[string][]string{}
	rules := map[string]hciClusterRule{}
	for _, m := range b.machines {
		if h, ok := m.Identity.(*HCINodeIdentity); ok && h.ClusterName != "" {
			clusters[h.ClusterName] = append(clusters[h.ClusterName], m.ID)
			rules[h.ClusterName] = hciClusterRules[h.clusterType()]
		}
	}
	for _, name := range slices.Sorted(maps.Keys(clusters)) {
		nodes, rule := clusters[name], rules[name]
		needed := len(nodes) - 1 - rule.canLose(len(nodes))
		for _, from := range nodes {
			for _, to := range nodes {
				if from == to {
					continue
				}
				b.addDerived(Relationship{Type: ReplicatesTo, From: Endpoint{MachineID: from}, To: Endpoint{MachineID: to}})
				if needed == 0 {
					continue // each node can go on alone
				}
				b.addDerived(Relationship{
					Type: DependsOn, From: Endpoint{MachineID: from}, To: Endpoint{MachineID: to},
					Requirement: RequirementCluster, Needed: needed, Effect: rule.beyond,
				})
			}
		}
	}
}

// deriveRackSwitches attaches machines to the top-of-rack switch above them.
func (b *graphBuilder) deriveRackSwitches() {
	switches := rackSwitches(b.machines)
	for _, m := range b.machines {
		at := m.Location()
		if at == nil {
			continue
		}
		above := switches[at.place()]
		if slices.Contains(above, m.ID) {
			continue // the switch itself
		}
		for _, id := range above {
			b.addDerived(attachment(m.ID, id))
		}
	}
}

// rackSwitches returns the top-of-rack switches by the rack they are in.
func rackSwitches(machines []Machine) map[PhysicalLocation][]string {
	out := map[PhysicalLocation][]string{}
	for _, m := range machines {
		n, ok := m.Identity.(*NetworkSystemIdentity)
		if ok && n.L2Switching != nil && modelMounts[n.Model].mount == topOfRack && n.Location != nil && n.Location.Rack != "" {
			out[n.Location.place()] = append(out[n.Location.place()], m.ID)
		}
	}
	return out
}

// attachment connects a machine to a switch. That is no conversation: the
// machine talks through the switch, not to it.
func attachment(id, switchID string) Relationship {
	return Relationship{
		Type: DependsOn, From: Endpoint{MachineID: id}, To: Endpoint{MachineID: switchID},
		Requirement: RequirementNetwork, Needed: 1, Effect: EffectDown,
	}
}

// graph indexes the relationships.
func (b *graphBuilder) graph() (*RelationshipGraph, error) {
	slices.SortStableFunc(b.out, func(x, y Relationship) int { return b.order[x.From.MachineID] - b.order[y.From.MachineID] })
	g := &RelationshipGraph{
		relationships: b.out, from: map[relationshipKey][]int32{}, to: map[relationshipKey][]int32{},
		needs: map[Endpoint][]int32{}, software: map[string][]Endpoint{}, same: b.same,
		machines: make(map[string]Machine, len(b.machines)), ids: make(map[any]string, len(b.machines)),
	}
	for _, m := range b.machines {
		g.machines[m.ID], g.ids[m.Identity] = m, m.ID
	}
	g.nodesOnFeed = machinesByFeed(b.machines, func(m Machine) bool { return len(m.Hardware()) > 1 })
	type group struct {
		on   Endpoint
		name string
	}
	first := map[group]int32{}                                          // the requirement's index
	needed, targets, active := []int{}, []map[Endpoint]bool{}, []bool{} // active: not only standbys
	for i, r := range g.relationships {
		from, to := relationshipKey{r.From.MachineID, r.Type}, relationshipKey{r.To.MachineID, r.Type}
		g.from[from] = append(g.from[from], int32(i)) // #nosec G115 -- far fewer than 2^31
		g.to[to] = append(g.to[to], int32(i))         // #nosec G115 -- as above
		if r.Type != DependsOn {
			continue
		}
		key := group{r.From, r.Requirement}
		n, ok := first[key]
		if !ok {
			n = int32(len(g.requirements)) // #nosec G115 -- as above
			first[key] = n
			g.requirements = append(g.requirements, requirement{Impact: Impact{r.From, r.Requirement, r.Effect}})
			needed, targets = append(needed, r.Needed), append(targets, map[Endpoint]bool{})
			active = append(active, false)
		}
		switch {
		case needed[n] != r.Needed || g.requirements[n].Effect != r.Effect:
			return nil, fmt.Errorf("the targets of requirement %q of %q disagree on how many are needed or the effect", r.Requirement, r.From.MachineID)
		case targets[n][r.To]:
			return nil, fmt.Errorf("requirement %q of %q has the target %q twice", r.Requirement, r.From.MachineID, r.To.MachineID)
		}
		targets[n][r.To] = true
		active[n] = active[n] || !r.Standby
		if g.needs[r.To] == nil && r.To.Software != "" {
			g.software[r.To.MachineID] = append(g.software[r.To.MachineID], r.To)
		}
		g.needs[r.To] = append(g.needs[r.To], n)
	}
	for n := range g.requirements {
		r := &g.requirements[n]
		r.spare = len(targets[n]) - needed[n]
		if needed[n] < 1 || r.spare < 0 {
			return nil, fmt.Errorf("requirement %q of %q needs %d of %d targets", r.Requirement, r.On.MachineID, needed[n], len(targets[n]))
		}
		if !active[n] {
			return nil, fmt.Errorf("requirement %q of %q has only standbys", r.Requirement, r.On.MachineID)
		}
	}
	return g, nil
}

func (g *RelationshipGraph) list(indexes []int32) iter.Seq[Relationship] {
	return func(yield func(Relationship) bool) {
		for _, i := range indexes {
			if !yield(g.relationships[i]) {
				return
			}
		}
	}
}

// All returns every relationship, in the order of Environment.Machines.
func (g *RelationshipGraph) All() iter.Seq[Relationship] { return slices.Values(g.relationships) }

// From returns the relationships of type t that start at a machine or its
// software. One end may be software on the same machine as the other.
func (g *RelationshipGraph) From(machineID string, t RelationshipType) iter.Seq[Relationship] {
	return g.list(g.from[relationshipKey{machineID, t}])
}

// To returns the relationships of type t that end at a machine or its software.
func (g *RelationshipGraph) To(machineID string, t RelationshipType) iter.Seq[Relationship] {
	return g.list(g.to[relationshipKey{machineID, t}])
}

// Affected returns the requirements that are not met while the given machines
// and software have failed, in the order of Environment.Machines. An unmet
// requirement with EffectDown fails the one that has it in turn. A failed
// machine takes its software along. The result leaves out what is on the given
// ones themselves. Names that the graph does not know affect nothing.
func (g *RelationshipGraph) Affected(failed ...Endpoint) []Impact {
	given := map[Endpoint]bool{}
	down := map[Endpoint]bool{}
	var queue []Endpoint
	fail := func(e Endpoint) {
		if !down[e] {
			down[e] = true
			queue = append(queue, e)
		}
	}
	for _, e := range failed {
		if app, ok := g.same[e]; ok {
			e = app
		}
		given[e] = true
		fail(e)
	}

	lost := map[int32]int{} // failed targets by requirement
	var unmet []int32
	for len(queue) > 0 {
		e := queue[0]
		queue = queue[1:]
		if e.Software == "" {
			for _, software := range g.software[e.MachineID] {
				fail(software)
			}
		}
		for _, n := range g.needs[e] {
			lost[n]++
			if r := &g.requirements[n]; lost[n] == r.spare+1 {
				unmet = append(unmet, n)
				if r.Effect == EffectDown {
					fail(r.On)
				}
			}
		}
	}

	slices.Sort(unmet)
	var out []Impact
	for _, n := range unmet {
		if on := g.requirements[n].On; !given[on] && !given[Endpoint{MachineID: on.MachineID}] {
			out = append(out, g.requirements[n].Impact)
		}
	}
	return out
}

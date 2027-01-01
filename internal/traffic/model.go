// Package traffic works out the connections between the machines of a simulated
// environment, so that the telemetry of both ends tells of the same ones.
//
// Nothing is sent between processes for a connection. Each one follows from the
// environment, the seed and start time in it, and the load of the generators. So
// every process that shares these gets the same connections, whichever end it
// speaks for. Time is cut into windows, and a window of a route can be worked out
// by itself, in any order.
package traffic

import (
	"cmp"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
)

const (
	// Window is the time that is worked out at once.
	Window = 10 * time.Second
	// longest is the most that a connection for one exchange takes.
	longest = time.Minute
	// reach is how many windows back a part that is not over can have begun.
	reach = int64(longest/Window) + 1
	// mostAtOnce is how many connections of one route can begin in a window. The
	// client then has a port of its own for each of them.
	mostAtOnce = 2340
	// mostAttempts is how often a pool tries in a window to reach a server that is gone.
	mostAttempts = 8
	// mostGenerations is how many connections of a slot, one after the other, have other
	// ports.
	mostGenerations = 64
)

// Model is the traffic of an environment. It is safe for concurrent use.
type Model struct {
	env   *datagen.Environment
	graph *datagen.RelationshipGraph
	start time.Time
	// launched is when the machines booted. Before that there is nothing.
	launched time.Time
	// booted is the same by the clock of this instance.
	booted time.Time
	seed   uint64
	hook   func(datagen.Endpoint) *condition.Hook
	rates  *Rates
	now    func() time.Time
	nodes  map[string]*node
	routes []*route
	// dynamic has the port of each RPC service, which it has taken when it started.
	dynamic map[datagen.Endpoint]uint16
	// addresses are all those of machines.
	addresses map[[4]byte]bool

	from, to map[string][]*route // by machine; a route can lead to several
}

// node is a machine as the network sees it.
type node struct {
	machine datagen.Machine
	ip      net.IP
	prefix  uint8 // of its subnet
	// ports are those that the machine opens connections from.
	firstPort, ports int64
	hook             *condition.Hook
	up               string // the switch it is attached to, or ""
	windows          bool
}

// route is who talks to whom about what: a client, the server it uses, and the
// ones it uses when that fails.
type route struct {
	key      uint64
	from     datagen.Endpoint
	targets  []datagen.Endpoint
	protocol string
	udp      bool
	port     uint16
	shape    shape

	client  *node
	servers []*node
	// The client opens the connections from its ports number firstPort to firstPort +
	// ports - 1. No other route has these to one of the servers. With peer it uses the
	// server's port instead.
	firstPort, ports int64
	peer             bool

	launched   time.Time
	clientHook *condition.Hook
	peers      condition.Peers

	// share is how many routes divide the exchanges of the client between them,
	// and crowd how many clients divide those that the server sees.
	share, crowd int64

	timeline atomic.Pointer[timeline]
}

// Options are what a Model depends on besides the environment.
type Options struct {
	// Hook tells what happens to a machine or software. Nil when nothing does.
	Hook func(datagen.Endpoint) *condition.Hook
	// Now is the clock. Nil means the real one.
	Now func() time.Time
	// Launched is when Blitz was launched, which is when every machine booted. No
	// connection is older. Zero means when the environment's traffic starts.
	Launched time.Time
	// Booted is when the machines booted by the clock of this instance, which can be
	// behind. The counters of a Host begin there. Zero means at Launched.
	Booted time.Time
	// Rates are the loads of the generators. Nil means that none is known.
	Rates *Rates
}

// New returns the traffic of env, which has to have its Traffic set.
func New(env *datagen.Environment, opts Options) (*Model, error) {
	if env.Traffic == nil {
		return nil, errors.New("the environment has its traffic turned off")
	}
	graph, err := env.RelationshipGraph()
	if err != nil {
		return nil, err
	}
	m := &Model{
		env: env, graph: graph, start: env.Traffic.Start, launched: opts.Launched, booted: opts.Booted, seed: uint64(env.Traffic.Seed), // #nosec G115 -- any 64 bits
		hook: opts.Hook, rates: opts.Rates, now: opts.Now,
		nodes: map[string]*node{}, dynamic: map[datagen.Endpoint]uint16{}, addresses: map[[4]byte]bool{}, from: map[string][]*route{}, to: map[string][]*route{},
	}
	if m.launched.IsZero() {
		m.launched = m.start
	}
	if m.booted.IsZero() {
		m.booted = m.launched
	}
	if m.hook == nil {
		m.hook = func(datagen.Endpoint) *condition.Hook { return nil }
	}
	if m.now == nil {
		m.now = time.Now
	}
	if m.rates == nil {
		m.rates = NewRates()
	}
	m.addNodes()
	m.addRoutes()
	return m, nil
}

// Now returns the time of the model's clock.
func (m *Model) Now() time.Time { return m.now() }

// WindowAt returns the number of the window that t is in. It is negative before
// the origin.
func (m *Model) WindowAt(t time.Time) int64 {
	d := t.Sub(m.start)
	w := int64(d / Window)
	if d%Window < 0 {
		w--
	}
	return w
}

func (m *Model) begin(window int64) time.Time { return m.start.Add(time.Duration(window) * Window) }

func (m *Model) addNodes() {
	prefixes := map[string]uint8{}
	for _, n := range m.env.Networks {
		if p, err := netip.ParsePrefix(n.CIDR); err == nil {
			prefixes[n.ID] = uint8(p.Bits()) // #nosec G115 -- at most 32
		}
	}
	for _, machine := range m.env.Machines() {
		at := machine.Address()
		n := &node{machine: machine, prefix: 24, hook: m.hook(datagen.Endpoint{MachineID: machine.ID})}
		if at != nil {
			n.ip = net.ParseIP(at.IPv4).To4()
			m.addresses[[4]byte(n.ip)] = true
			if p, ok := prefixes[at.SubnetID]; ok {
				n.prefix = p
			}
		}
		// The range of RFC 6335, which Windows has too. Linux has its own, the
		// default of net.ipv4.ip_local_port_range.
		n.firstPort, n.ports = dynamicPort, dynamicPorts
		if s, ok := machine.Identity.(*datagen.SystemIdentity); ok {
			switch s.OSInfo.Type.SemconvOSType() {
			case "linux":
				n.firstPort, n.ports = 32768, 60999-32768+1
			case "windows":
				n.windows = true
			}
		}
		for r := range m.graph.From(machine.ID, datagen.DependsOn) {
			if r.Requirement == datagen.RequirementNetwork {
				n.up = r.To.MachineID
			}
		}
		m.nodes[machine.ID] = n
	}
}

// end returns the end of a connection on n.
func (n *node) end(e datagen.Endpoint, port uint16) End {
	_, name, _ := strings.Cut(n.machine.ID, "/")
	osType := ""
	if s, ok := n.machine.Identity.(*datagen.SystemIdentity); ok {
		name, osType = s.Hostname, s.OSInfo.Type.SemconvOSType()
	}
	return End{Endpoint: e, Host: name, OS: osType, IP: n.ip, Port: port}
}

// The ports that software listens on when it takes any, as RPC services do, and
// that clients open connections from (RFC 6335, section 6).
const (
	dynamicPort  = 49152
	dynamicPorts = 65536 - dynamicPort
)

// text is a hash of s for keyed.
func text(s string) uint64 { return datagen.HashText(s) }

// addRoutes makes a route of every TalksTo. When a DependsOn between the same two
// has a standby, the route leads there as well.
func (m *Model) addRoutes() {
	type use struct {
		from datagen.Endpoint
		to   string // machine
	}
	type stand struct {
		datagen.Relationship
		requirement string
	}
	standbys := map[use][]stand{}
	type need struct {
		from        datagen.Endpoint
		requirement string
	}
	active, spare := map[need][]datagen.Relationship{}, map[need][]datagen.Relationship{}
	var needs []need
	for r := range m.graph.All() {
		if r.Type != datagen.DependsOn {
			continue
		}
		n := need{r.From, r.Requirement}
		if active[n] == nil && spare[n] == nil {
			needs = append(needs, n)
		}
		if r.Standby {
			spare[n] = append(spare[n], r)
		} else {
			active[n] = append(active[n], r)
		}
	}
	shares := map[use]int64{}
	for _, n := range needs {
		for _, r := range active[n] {
			u := use{r.From, r.To.MachineID}
			for _, s := range spare[n] {
				standbys[u] = append(standbys[u], stand{s, n.requirement})
			}
			shares[u] = max(shares[u], int64(len(active[n])))
		}
	}

	crowd := map[datagen.Endpoint]int64{}
	for r := range m.graph.All() {
		if r.Type != datagen.TalksTo || r.Protocol == "" {
			continue
		}
		server, _ := m.graph.Machine(r.To.MachineID)
		out := &route{
			from: r.From, targets: []datagen.Endpoint{r.To}, protocol: r.Protocol, udp: r.Transport == "udp",
			port: uint16(r.Port), shape: shapeOf(r, server), // #nosec G115 -- the graph checks the port
			client: m.nodes[r.From.MachineID], clientHook: m.hook(r.From), launched: m.launched,
			share: max(1, shares[use{r.From, r.To.MachineID}]),
		}
		for _, s := range standbys[use{r.From, r.To.MachineID}] {
			if to, ok := m.standby(r, s.Relationship); ok && !slices.Contains(out.targets, to) {
				out.targets = append(out.targets, to)
				out.peers.Link = m.hook(condition.Link(r.From, s.requirement))
			}
		}
		away := false
		for _, to := range out.targets {
			n := m.nodes[to.MachineID]
			away = away || out.reaches(n)
			out.servers = append(out.servers, n)
			out.peers.Servers = append(out.peers.Servers, m.hook(to))
		}
		out.key = keyed(m.seed, text(r.From.MachineID), text(r.From.Software), text(r.To.MachineID), text(r.To.Software), text(r.Protocol), uint64(out.port)).first()
		if out.shape.follows { // a client on the server's machine too, but no replica
			crowd[r.To]++
		}
		if !away {
			continue
		}
		m.routes = append(m.routes, out)
		m.from[r.From.MachineID] = append(m.from[r.From.MachineID], out)
		for i, n := range out.servers {
			if id := n.machine.ID; !slices.ContainsFunc(out.servers[:i], func(earlier *node) bool { return earlier.machine.ID == id }) {
				m.to[id] = append(m.to[id], out)
			}
		}
	}
	for _, r := range m.routes {
		r.crowd = crowd[r.targets[0]]
	}
	m.giveDynamicPorts()
	m.givePorts()
}

// giveDynamicPorts gives each RPC service the port that it has taken. When another service
// of the machine has the same one already, it is the next that is free. The order is that
// of the names, so everyone gets the same ones.
func (m *Model) giveDynamicPorts() {
	var services []datagen.Endpoint
	for _, r := range m.routes {
		if r.shape.mapped {
			services = append(services, r.targets...)
		}
	}
	slices.SortFunc(services, func(a, b datagen.Endpoint) int {
		return cmp.Or(cmp.Compare(a.MachineID, b.MachineID), cmp.Compare(a.Software, b.Software))
	})
	type socket struct {
		machineID string
		port      uint64
	}
	taken, used := map[socket]bool{}, map[string]int{}
	for _, e := range slices.Compact(services) {
		s := socket{e.MachineID, keyed(text(e.MachineID), text(e.Software)).first() % dynamicPorts}
		for taken[s] && used[s.machineID] < dynamicPorts { // else there is none left
			s.port = (s.port + 1) % dynamicPorts
		}
		taken[s] = true
		used[s.machineID]++
		m.dynamic[e] = uint16(dynamicPort + s.port) // #nosec G115 -- below 65536
	}
}

// givePorts divides the ports of each client among its routes. Two that can lead to the
// same address and port need ports of their own, since that is all that tells their
// connections apart. The ports depend only on the routes, so everyone gets the same ones.
func (m *Model) givePorts() {
	type listener struct {
		client *node
		ip     [4]byte
		port   uint16
		udp    bool
	}
	first := make(map[listener]int, len(m.routes))
	same := make([]int, len(m.routes)) // another route that i shares ports with, or i
	root := func(i int) int {
		for same[i] != i {
			same[i] = same[same[i]]
			i = same[i]
		}
		return i
	}
	for i, r := range m.routes {
		same[i] = i
		join := func(server int, port uint16) {
			to := listener{r.client, [4]byte(r.servers[server].ip), port, r.udp}
			if j, ok := first[to]; ok {
				same[root(j)] = root(i)
			} else {
				first[to] = i
			}
		}
		for j, n := range r.servers {
			if !r.reaches(n) {
				continue
			}
			join(j, r.port)
			if r.shape.mapped {
				join(j, m.dynamic[r.targets[j]])
			}
		}
	}
	groups := make([][]*route, len(m.routes)) // by root
	for i, r := range m.routes {
		groups[root(i)] = append(groups[root(i)], r)
	}
	for _, routes := range groups {
		if len(routes) == 0 {
			continue
		}
		slices.SortFunc(routes, func(a, b *route) int { return cmp.Compare(a.key, b.key) })
		for i, r := range routes { // the port of the server can only be the client's once
			r.peer = r.shape.peer && !slices.ContainsFunc(routes[:i], func(o *route) bool { return o.peer })
		}
		// Those that need the fewest come first, and the others share what is left.
		slices.SortStableFunc(routes, func(a, b *route) int { return cmp.Compare(a.portsNeeded(), b.portsNeeded()) })
		all := routes[0].client.ports
		next, left := int64(routes[0].key%uint64(all)), all // #nosec G115 -- in the port range
		for i, r := range routes {
			r.firstPort, r.ports = next%all, min(r.portsNeeded(), left/int64(len(routes)-i))
			next, left = next+r.ports, left-r.ports
		}
	}
}

// portsNeeded returns how many ports r uses when it has the server for itself.
func (r *route) portsNeeded() int64 {
	switch {
	case r.peer:
		return 0
	case r.shape.clock:
		return r.syncsAtOnce()
	case r.shape.lasting > 0:
		return int64(r.shape.lasting)*r.generations() + 2*mostAttempts
	default:
		return reach * mostAtOnce
	}
}

// generations is how many ports a slot uses, one after the other.
func (r *route) generations() int64 {
	if r.shape.life == always {
		return 1
	}
	return mostGenerations
}

// syncsAtOnce is how many questions for the time can be open: one, unless the client
// asks more than once in the time that the longest one takes.
func (r *route) syncsAtOnce() int64 {
	poll := max(1, int64(r.client.machine.Clock().PollSeconds))
	return (int64(longest/time.Second) + poll - 1) / poll
}

// reaches reports whether the way from the client to n goes over the network, and
// both have an address there.
func (r *route) reaches(n *node) bool {
	return r.client.machine.ID != n.machine.ID && r.client.ip != nil && n.ip != nil
}

// standby returns where the conversation r goes when s takes over. Another domain
// controller has the same services. ok is false when it lacks this one, as with
// the certificate authority.
func (m *Model) standby(r, s datagen.Relationship) (to datagen.Endpoint, ok bool) {
	if s.Protocol != "" {
		return s.To, s.Protocol == r.Protocol && s.Port == r.Port
	}
	to = datagen.Endpoint{MachineID: s.To.MachineID, Software: r.To.Software}
	if to.Software == "" {
		return to, true
	}
	machine, _ := m.graph.Machine(to.MachineID)
	system, ok := machine.Identity.(*datagen.SystemIdentity)
	return to, ok && system.Runs(to.Software)
}

// isWeb reports whether a server for the protocol writes an access log.
func isWeb(protocol string) bool { return strings.HasPrefix(protocol, "http") }

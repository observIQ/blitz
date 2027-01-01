package traffic

import (
	"cmp"
	"math"
	"net"
	"slices"
	"sync"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/datagen"
)

// activeWindows is after how many windows a device exports a connection that goes
// on, and counts again from zero. It makes a minute, the time that the scenarios of
// the flow generator have as well.
const activeWindows = 6

// farthest is the most switches between a machine and the core: a safety net that
// would end the way up if switches were attached in a circle.
const farthest = 5

// Exporter tells the flows that a network device sees.
type Exporter struct {
	model   *Model
	id      string
	numbers map[string]uint32 // of the interfaces, by the machine behind them
	rate    float64           // records a second
	share   int64             // how much of its credit a window adds

	mu     sync.Mutex // guards the fields below
	cursor cursor
	credit int64 // what it can still send, in millionths of a record
	queue  []embed.FlowRecord
}

// A record in the unit of the credit, and the most that a flow has: one for each
// direction.
const (
	oneRecord = 1_000_000
	oneFlow   = 2 * oneRecord
)

// flow is the records of a connection, one for each direction with packets.
type flow struct {
	id      uint64
	records []embed.FlowRecord
}

// Exporter returns the view of a network device that sends the given number of
// records a second.
func (m *Model) Exporter(d *datagen.NetworkSystemIdentity, perSecond float64) *Exporter {
	x := &Exporter{model: m, id: m.graph.MachineID(d), numbers: map[string]uint32{}, rate: perSecond, share: int64(math.Ceil(min(perSecond, 1e6) * Window.Seconds() * oneRecord))}
	x.cursor = cursor{model: m}

	below := map[string]bool{x.id: true}
	var isBelow func(n *node, depth int) bool
	isBelow = func(n *node, depth int) bool {
		id := n.machine.ID
		if known, ok := below[id]; ok || depth > farthest {
			return known
		}
		below[id] = n.up != "" && isBelow(m.nodes[n.up], depth+1)
		return below[id]
	}
	for _, r := range m.routes {
		if isBelow(r.client, 0) || slices.ContainsFunc(r.servers, func(n *node) bool { return isBelow(n, 0) }) {
			x.cursor.routes = append(x.cursor.routes, r)
		}
	}

	var neighbors []string
	if up := m.nodes[x.id].up; up != "" {
		neighbors = append(neighbors, up)
	}
	for r := range m.graph.To(x.id, datagen.DependsOn) {
		if r.Requirement == datagen.RequirementNetwork {
			neighbors = append(neighbors, r.From.MachineID)
		}
	}
	slices.Sort(neighbors)
	for i, id := range slices.Compact(neighbors) {
		x.numbers[id] = uint32(i) + 1 // #nosec G115 -- far fewer than 2^32
	}
	return x
}

// OnPath reports whether any connection can go through the device.
func (x *Exporter) OnPath() bool { return len(x.cursor.routes) > 0 }

// PerSecond returns how many records a second the device sends.
func (x *Exporter) PerSecond() float64 { return x.rate }

// Needed returns how many records a second the device needs for all connections:
// the most that it needs in one of the next few windows. The past would not tell,
// since there is none when Blitz starts.
func (x *Exporter) Needed() float64 {
	c := cursor{model: x.model, routes: x.cursor.routes}
	most := 0
	next := x.model.WindowAt(x.model.now())
	for w := next; w < next+2*activeWindows; w++ {
		n := 0
		for _, f := range x.flows(&c, w) {
			n += len(f.records)
		}
		most = max(most, n)
	}
	return float64(most) / Window.Seconds()
}

// Next returns the next record that the device sends, or false when it has none. A
// record comes in the window after the one in which its connection ended.
//
// When there are more connections than records, those with the lowest IDs go first.
// So the devices on the way of a connection tend to leave out the same ones.
func (x *Exporter) Next() (embed.FlowRecord, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	last := x.model.WindowAt(x.model.now()) - 1
	missed := max(0, last-reach-x.cursor.next) // windows that nobody has asked for
	switch {
	case !x.cursor.started, missed > 0 && missed >= oneFlow/max(1, x.share): // or it was down
		// It can send one flow right away, however slow it is.
		x.cursor.started, x.queue, x.credit = false, nil, max(0, oneFlow-x.share)
	default:
		x.credit += missed * x.share // less than a flow: this is just its pace
	}
	for w := max(x.cursor.next, last-reach); w <= last || !x.cursor.started; w++ {
		if !x.cursor.started {
			w = last
		}
		x.credit = min(x.credit, oneFlow) + x.share // what is left for a flow counts on
		x.export(x.flows(&x.cursor, w))
	}
	if len(x.queue) == 0 {
		return embed.FlowRecord{}, false
	}
	record := x.queue[0]
	x.queue = x.queue[1:]
	return record, true
}

// export puts the flows of a window in the queue, as far as the rate allows.
func (x *Exporter) export(flows []flow) {
	slices.SortFunc(flows, func(a, b flow) int { return cmp.Compare(a.id, b.id) })
	var out []embed.FlowRecord
	for _, f := range flows {
		cost := int64(len(f.records)) * oneRecord
		if cost > x.credit {
			break
		}
		x.credit -= cost
		out = append(out, f.records...)
	}
	slices.SortStableFunc(out, func(a, b embed.FlowRecord) int { return a.EndTime.Compare(b.EndTime) })
	// The generator can be a flow or a few behind, but not a window.
	if most := int(max(oneFlow, x.share) / oneRecord); len(x.queue) > most {
		x.queue = x.queue[len(x.queue)-most:]
	}
	x.queue = append(x.queue, out...)
}

// flows returns what the device exports at the end of a window: the connections
// that ended in it, and those that have gone on for a minute.
func (x *Exporter) flows(c *cursor, window int64) []flow {
	c.advance(window)
	over := x.model.begin(window + 1)
	var out []flow
	n := 0
	for n < len(c.parts) && !c.parts[n].end.After(over) {
		p := &c.parts[n]
		n++
		if !p.end.After(x.model.begin(window)) {
			continue // after a break, only the last windows count
		}
		whole := *p
		if p.route.shape.lasting > 0 && p.Outcome == Connected {
			// Its parts have to end in this window, and only the last one counts.
			offset := int64(p.route.key % activeWindows) // #nosec G115 -- below activeWindows
			age := modulo(window+offset, activeWindows)
			if !p.last && (age != activeWindows-1 || !p.end.Equal(over)) {
				continue
			}
			whole = x.model.sum(p, window, age)
		}
		if f := x.flow(&whole); len(f.records) > 0 {
			out = append(out, f)
		}
	}
	c.parts = slices.Delete(c.parts, 0, n)
	return out
}

// sum adds what the connection of p did in the windows before.
func (m *Model) sum(p *part, window, windows int64) part {
	whole := *p
	if p.first {
		return whole
	}
	var parts []part
	for w := window; w >= window-windows; w-- {
		parts = m.window(p.route, w, parts[:0])
		for _, q := range slices.Backward(parts) {
			if q.ID == p.ID && q.start.Before(whole.start) {
				whole.start, whole.first = q.start, q.first
				whole.sent, whole.received = whole.sent.plus(q.sent), whole.received.plus(q.received)
			}
		}
	}
	return whole
}

// The TCP flags that a flow record collects.
const (
	flagFIN = 0x01
	flagSYN = 0x02
	flagRST = 0x04
	flagPSH = 0x08
	flagACK = 0x10

	protocolTCP = 6
	protocolUDP = 17
)

// flow returns the records of p, or none when it does not go through the device.
func (x *Exporter) flow(p *part) flow {
	way := x.model.way(p)
	i := slices.Index(way, x.id)
	if i < 0 {
		return flow{}
	}
	before, after := "", ""
	if i > 0 {
		before = way[i-1]
	}
	if i < len(way)-1 {
		after = way[i+1]
	}
	f := flow{id: p.ID}
	add := func(from, to End, in, out string, c Count, refused bool) {
		if c.Packets == 0 {
			return
		}
		r := embed.FlowRecord{
			SrcIP: from.IP, DstIP: to.IP, SrcPort: from.Port, DstPort: to.Port, Protocol: protocolTCP,
			InputIface: x.number(in), OutputIface: x.number(out), NextHop: x.nextHop(out, to),
			SrcMask: x.model.nodes[from.MachineID].prefix, DstMask: x.model.nodes[to.MachineID].prefix,
			Packets: uint64(c.Packets), Bytes: uint64(c.Bytes), // #nosec G115 -- not negative
			StartTime: p.start, EndTime: p.end,
		}
		switch {
		case p.UDP:
			r.Protocol = protocolUDP
		case refused:
			r.TCPFlags = flagRST | flagACK
		case p.Outcome != Connected:
			r.TCPFlags = flagSYN
		default:
			r.TCPFlags = flagACK | flagPSH
			if p.first {
				r.TCPFlags |= flagSYN
			}
			if p.last && !p.cut {
				r.TCPFlags |= flagFIN
			}
		}
		f.records = append(f.records, r)
	}
	add(p.Client, p.Server, before, after, p.sent, false)
	add(p.Server, p.Client, after, before, p.received, p.Outcome == Refused)
	return f
}

// number returns the interface that leads to a machine. It is 0, the device
// itself, when there is none, and one more than the others for a machine that is
// not attached to it.
func (x *Exporter) number(id string) uint32 {
	if id == "" {
		return 0
	}
	if n, ok := x.numbers[id]; ok {
		return n
	}
	return uint32(len(x.numbers)) + 1 // #nosec G115 -- as in Exporter
}

// nextHop is the address of the next device, or nil when the destination is the
// next one itself.
func (x *Exporter) nextHop(id string, to End) net.IP {
	if id == "" || id == to.MachineID {
		return nil
	}
	return x.model.nodes[id].ip
}

// way returns the machines that a connection goes through, both ends included: up
// from each end to where the two meet.
func (m *Model) way(p *part) []string {
	there, back := m.climb(p.Client.MachineID), m.climb(p.Server.MachineID)
	for i, id := range there {
		if j := slices.Index(back, id); j >= 0 {
			there, back = there[:i+1], back[:j]
			break
		}
	}
	slices.Reverse(back)
	return append(there, back...)
}

// climb returns the way from a machine up to the core.
func (m *Model) climb(id string) []string {
	way := []string{id}
	for up := m.nodes[id].up; up != "" && len(way) <= farthest; up = m.nodes[up].up {
		way = append(way, up)
	}
	return way
}

// Simulated reports whether an address belongs to a machine of the environment.
func (x *Exporter) Simulated(ip net.IP) bool {
	to4 := ip.To4()
	return to4 != nil && x.model.addresses[[4]byte(to4)]
}

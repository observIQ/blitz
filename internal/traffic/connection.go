package traffic

import (
	"net"
	"time"

	"github.com/observiq/blitz/internal/datagen"
)

// Count is an amount of traffic, with the IP headers.
type Count struct{ Bytes, Packets int64 }

// mostCounted is where a sum ends instead of overflowing, so that a counter stands still
// there and never goes down. More than five clients at the highest rate get a server there
// within a year.
// The limit leaves room for what a reader adds, such as the Ethernet header of each packet.
var mostCounted = Count{Bytes: 1 << 62, Packets: 1 << 58}

// plus returns the sum of c and d, which are at most mostCounted.
func (c Count) plus(d Count) Count {
	return Count{d.Bytes + min(c.Bytes, mostCounted.Bytes-d.Bytes), d.Packets + min(c.Packets, mostCounted.Packets-d.Packets)}
}

// share returns the part of c that came until part of whole. Its bytes fit into its
// packets.
func (c Count) share(part, whole time.Duration) Count {
	w := max(1, whole.Microseconds())
	p := min(part.Microseconds(), w)
	packets := portion(c.Packets, p, w)
	return Count{min(portion(c.Bytes, p, w), packets*mtu), packets}
}

// End is one end of a connection.
type End struct {
	datagen.Endpoint
	Host string // the machine's hostname
	OS   string // its os.type, empty for a device
	IP   net.IP
	Port uint16
}

// Connection is a connection between two machines. A UDP exchange is one too.
type Connection struct {
	// ID is the same for every process that shares the environment.
	ID       uint64
	Client   End
	Server   End
	Protocol string
	UDP      bool
	Outcome  Outcome
	// Start is when it was opened.
	Start time.Time
}

// part is what a connection does in a stretch of time: all of it, or one window
// of a lasting one.
type part struct {
	*Connection
	route      *route
	start, end time.Time
	// first and last tell whether it opens and ends here. cut means that it ends
	// because one of the machines is gone.
	first, last, cut bool
	sent, received   Count // by the client
	response         int64 // payload of the server's answer, when it is complete
}

// The sizes of headers and of the packets that a handshake takes, without IP
// options: RFC 791, RFC 9293 and RFC 768. A SYN of today's systems has 20 bytes of
// TCP options.
const (
	tcpHeaders = 40
	synSize    = 60
	udpHeaders = 28
	mtu        = 1500
)

// synAttempts is how many SYNs a client sends before it gives up after giveUp: at
// 0, 1 and 3 seconds, with the timeout of RFC 6298 that starts at one second and
// doubles. That programs wait for 5 seconds is an assumption.
const (
	synAttempts = 3
	giveUp      = 5 * time.Second
)

// load returns how many exchanges of r begin in a window, in millionths.
func (m *Model) load(r *route, window int64) int64 {
	perSecond := r.shape.perHour * 1_000_000 / 3600
	if r.shape.follows {
		if rate, ok := m.rates.at(r.from, window); ok {
			perSecond = rate / r.share
		} else if rate, ok := m.rates.at(r.targets[0], window); ok {
			perSecond = rate / r.crowd
		}
	}
	return min(perSecond, mostMicros) * int64(Window/time.Second)
}

// exchanges draws how many exchanges there are, when the mean is n millionths.
func (d *draws) exchanges(n int64, p *phase, burst size) int64 {
	n = times(times(n, p.rate), d.size(burst))
	return (n + d.below(1_000_000)) / 1_000_000
}

// window appends what begins on r in a window to out.
func (m *Model) window(r *route, window int64, out []part) []part {
	d := keyed(r.key, uint64(window)) // #nosec G115 -- any 64 bits
	phases := r.phases()
	switch begin := m.begin(window); {
	case r.shape.clock:
		return m.synchronizations(r, phases, begin, d, out)
	case r.shape.lasting > 0:
		return m.lasting(r, phases, window, d, out)
	default:
		atOnce := r.ports / reach
		n := min(d.exchanges(m.load(r, window), phaseAt(phases, begin), r.shape.burst), atOnce)
		for i := range n {
			e := keyed(d.next())
			// The windows that a connection can overlap with have other ports.
			port := modulo(window, reach)*atOnce + i
			out = m.exchange(r, phases, begin.Add(time.Duration(e.below(int64(Window)))), port, e, out)
		}
		return out
	}
}

// synchronizations asks for the time when the client's clock needs it.
func (m *Model) synchronizations(r *route, phases []phase, begin time.Time, d draws, out []part) []part {
	clock := r.client.machine.Clock()
	for t := clock.SyncAfter(begin.Add(-1)); t.Before(begin.Add(Window)); t = clock.SyncAfter(t) {
		port := modulo(t.Unix()/int64(clock.PollSeconds), r.syncsAtOnce())
		if port >= r.ports {
			continue
		}
		out = m.exchange(r, phases, t, port, keyed(d.next()), out)
	}
	return out
}

// exchange appends the connection for a single exchange at t.
func (m *Model) exchange(r *route, phases []phase, t time.Time, port int64, d draws, out []part) []part {
	p := phaseAt(phases, t)
	if !p.up || !r.reaches(r.servers[p.server]) {
		return out
	}
	serverPort, most := r.port, longest
	if r.shape.mapped {
		most /= 2 // for each of the two
		ask := m.connect(r, p.mapper, t, port, r.port, d.next())
		if ask.Outcome == Connected {
			ask.answer(time.Duration(d.size(quick))*time.Microsecond, most, 200, 200, p.mapper)
		}
		out = append(out, ask)
		if ask.Outcome != Connected || ask.cut {
			return out
		}
		asked := p.server
		// It does not know a service that has stopped.
		if p = phaseAt(phases, ask.end); !p.up || p.outcome == Refused || p.server != asked {
			return out
		}
		t, serverPort = ask.end, m.dynamic[r.targets[p.server]]
	}
	c := m.connect(r, p, t, port, serverPort, d.next())
	if c.Outcome == Connected {
		response := int64(0)
		if r.shape.web {
			response = d.webObject()
		} else {
			response = d.size(r.shape.response)
		}
		took := time.Duration(d.size(r.shape.duration)) * time.Microsecond
		c.answer(took, most, d.size(r.shape.request), response, p)
	}
	return append(out, c)
}

// connect returns a new connection at t, from one of the ports of r. When the server does
// not take it, that is all there is to it.
func (m *Model) connect(r *route, p *phase, t time.Time, port int64, serverPort uint16, id uint64) part {
	server := r.servers[p.server]
	clientPort := uint16(r.client.firstPort + (r.firstPort+port)%r.client.ports) // #nosec G115 -- in the port range
	if r.peer {
		clientPort = serverPort
	}
	c := part{
		route: r, start: t, first: true, last: true,
		Connection: &Connection{
			ID: id, Protocol: r.protocol, UDP: r.udp, Outcome: p.outcome, Start: t,
			Client: r.client.end(r.from, clientPort), Server: server.end(r.targets[p.server], serverPort),
		},
	}
	switch {
	case c.Outcome == Refused && r.udp:
		// The port is unreachable, which an ICMP message says.
		c.end, c.sent = t.Add(time.Millisecond), Count{udpHeaders + r.shape.request.median, 1}
	case c.Outcome == Refused:
		c.end, c.sent, c.received = t.Add(time.Millisecond), Count{synSize, 1}, Count{tcpHeaders, 1}
	case c.Outcome == TimedOut && r.udp:
		c.end, c.sent = t.Add(giveUp), Count{udpHeaders + r.shape.request.median, 1}
	case c.Outcome == TimedOut:
		c.end, c.sent = t.Add(giveUp), Count{synAttempts * synSize, synAttempts}
	}
	return c
}

// answer completes a connection for one exchange, which takes no longer than most.
func (c *part) answer(took, most time.Duration, request, response int64, p *phase) {
	took = time.Duration(times(int64(min(took, most)), p.latency))
	took = min(max(took, time.Millisecond), most)
	c.end = c.start.Add(took)
	c.fill(1, request, response)
	if !p.until.IsZero() && c.end.After(p.until) {
		c.end, c.cut = p.until, true
		c.cutShort(p.until.Sub(c.start), took, request, response)
	}
}

// cutShort counts the packets of an exchange that ends after part of its time. Only whole
// ones have moved. The first one of the request got out at once.
func (c *part) cutShort(after, took time.Duration, request, response int64) {
	size := int64(mtu - tcpHeaders)
	if c.UDP {
		size = mtu - udpHeaders
	}
	moved := func(payload int64) int64 {
		packets := (payload + size - 1) / size
		return min(payload, packets*after.Microseconds()/max(1, took.Microseconds())*size)
	}
	back := moved(response)
	c.fill(1, max(moved(request), min(request, size)), back)
	if c.UDP && back == 0 {
		c.received = Count{} // With TCP it has the handshake, and an acknowledgment.
	}
	c.response = response
}

// fill counts the packets of n exchanges with these payloads in all, and those that
// open and end the connection.
func (c *part) fill(n, request, response int64) {
	c.response = response
	if c.UDP {
		size := int64(mtu - udpHeaders)
		there, back := max(n, (request+size-1)/size), max(n, (response+size-1)/size)
		c.sent, c.received = Count{request + there*udpHeaders, there}, Count{response + back*udpHeaders, back}
		return
	}
	const size = mtu - tcpHeaders
	there, back := max(n, (request+size-1)/size), max(n, (response+size-1)/size)
	// Every second packet is acknowledged by itself (RFC 9293, section 3.8.6.3).
	sent, received := there+back/2, back+there/2
	c.sent, c.received = Count{request + sent*tcpHeaders, sent}, Count{response + received*tcpHeaders, received}
	if c.first {
		c.sent, c.received = c.sent.plus(Count{synSize + tcpHeaders, 2}), c.received.plus(Count{synSize, 1})
	}
	if c.last && !c.cut {
		c.sent, c.received = c.sent.plus(Count{2 * tcpHeaders, 2}), c.received.plus(Count{tcpHeaders, 1})
	}
}

// lasting appends what the open connections of r do in a window.
func (m *Model) lasting(r *route, phases []phase, window int64, d draws, out []part) []part {
	begin := m.begin(window)
	over := begin.Add(Window)
	load := m.load(r, window) / int64(r.shape.lasting)
	each := min(max(1, (r.ports-2*mostAttempts)/int64(r.shape.lasting)), r.generations()) // ports of a slot
	attempts := int64(0)
	for slot := range r.shape.lasting {
		e := keyed(d.next())
		s := keyed(r.key, uint64(slot)) // #nosec G115 -- small
		for t := begin; t.Before(over); {
			p := phaseAt(phases, t)
			end := over
			if !p.until.IsZero() && p.until.Before(end) {
				end = p.until
			}
			switch {
			case !p.up || !r.reaches(r.servers[p.server]):
			case p.outcome != Connected:
				if slot == 0 { // the pool tries again
					// An attempt can go on into the next window, which has other ports.
					port := int64(r.shape.lasting)*each + modulo(window, 2)*mostAttempts + attempts
					if attempts < mostAttempts && (port < r.ports || r.peer) {
						c := m.connect(r, p, t, port, r.port, e.next())
						if r.peer && c.end.After(end) {
							c.end = end // the next one has the same port
						}
						out = append(out, c)
					}
					attempts++
				}
			default:
				generation, from, to := m.lifetime(r, s, t)
				start := from
				if p.since.After(start) {
					start = p.since
				}
				cut := !p.until.IsZero() && !p.until.After(end)
				if to.Before(end) {
					end, cut = to, false
				}
				// Two generations of a slot have other ports, and so do two slots.
				port := int64(slot)*each + modulo(generation, each)
				if port >= r.ports && !r.peer {
					break
				}
				id := keyed(r.key, uint64(slot), uint64(start.UnixNano()), uint64(p.server)).first() // #nosec G115 -- any 64 bits
				c := m.connect(r, p, start, port, r.port, id)
				c.start, c.end, c.first, c.last, c.cut = t, end, start.Equal(t), end.Equal(to) || cut, cut
				m.work(&c, p, load, end.Sub(t), &e)
				out = append(out, c)
			}
			t = end
		}
	}
	return out
}

// lifetime returns which connection of a slot is open at t, and from when to when.
func (m *Model) lifetime(r *route, slot draws, t time.Time) (generation int64, from, to time.Time) {
	life := r.shape.life
	if life == always {
		return 0, m.launched, m.launched.Add(always)
	}
	at := t.Sub(m.start) - time.Duration(slot.below(int64(life)))
	generation = int64(at / life)
	if at%life < 0 {
		generation--
	}
	from = t.Add(-(at - time.Duration(generation)*life))
	return generation, from, from.Add(life)
}

// mostDrawn is how many exchanges of a window are drawn one by one. They stand for
// the others.
const mostDrawn = 8

// work fills c with the exchanges of the given time.
func (m *Model) work(c *part, p *phase, load int64, d time.Duration, e *draws) {
	shape := &c.route.shape
	n := portion(e.exchanges(load, p, shape.burst), int64(d), int64(Window))
	var request, response int64
	drawn := min(n, mostDrawn)
	for range drawn {
		request, response = request+e.size(shape.request), response+e.size(shape.response)
	}
	if n > drawn {
		request, response = request*n/drawn, response*n/drawn
	}
	c.fill(n, request, response)
}

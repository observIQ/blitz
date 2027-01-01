package traffic

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
)

// Request is an exchange that a program has answered.
type Request struct {
	Connection
	// Response is how much the server answered, without the headers of the network.
	Response int64
	// Took is how long the connection was open for it.
	Took time.Duration
}

// Requests goes through the HTTP requests to a program. It is safe for concurrent
// use.
type Requests struct {
	model *Model
	to    datagen.Endpoint
	hook  *condition.Hook // of the program

	mu     sync.Mutex // guards the fields below
	cursor cursor
	last   *Request
	asked  [2]time.Time // the last two calls, the newer one first
}

// Requests returns the requests to a program, or nil when nothing sends it any.
func (m *Model) Requests(to datagen.Endpoint) *Requests {
	q := &Requests{model: m, to: to, hook: m.hook(to), cursor: cursor{model: m}}
	for _, r := range m.to[to.MachineID] {
		if isWeb(r.protocol) && slices.Contains(r.targets, to) {
			q.cursor.routes = append(q.cursor.routes, r)
		}
	}
	if len(q.cursor.routes) == 0 {
		return nil
	}
	return q
}

// Next returns the next request that is over. When there is none, again is true
// and it is one more on the last connection, which has transferred nothing. ok is
// false when there was none at all, as with a nil q. What was before the last restart
// of the program does not count.
func (q *Requests) Next() (request Request, again, ok bool) {
	if q == nil {
		return Request{}, false, false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.model.now()
	// A server can have more requests than its log has lines. Those that are too old
	// are left out, but a slow log takes longer to get to one.
	since := now.Add(-2 * Window)
	if q.asked[1].Before(since) && !q.asked[1].IsZero() {
		since = q.asked[1]
	}
	q.asked = [2]time.Time{now, q.asked[0]}
	started := restarted(q.hook, now)
	if q.last != nil && q.last.Start.Before(started) {
		q.last = nil
	}
	q.advance(now, since)
	for len(q.cursor.parts) > 0 {
		p := q.cursor.parts[0]
		if p.end.After(now) {
			break
		}
		q.cursor.parts = q.cursor.parts[1:]
		if !q.answered(&p) || p.start.Before(started) {
			continue
		}
		q.last = &Request{Connection: *p.Connection, Response: p.response, Took: p.end.Sub(p.start)}
		if !p.end.Before(since) {
			return *q.last, false, true
		}
	}
	if q.last == nil {
		return Request{}, false, false
	}
	return Request{Connection: q.last.Connection}, true, true
}

// restarted returns when a program last started again, or zero when it never has.
func restarted(program *condition.Hook, now time.Time) time.Time {
	return program.Booted(now, time.Time{})
}

// answered reports whether p is a request that the program has answered.
func (q *Requests) answered(p *part) bool {
	return p.Outcome == Connected && !p.cut && p.Server.Endpoint == q.to
}

// advance works out the windows up to now. After a break it looks back for the last
// requests since then, which is quick for a server that has many.
func (q *Requests) advance(now, since time.Time) {
	window := q.model.WindowAt(now)
	next, left := q.cursor.next, q.cursor.parts
	after := q.cursor.started && window-next > reach
	q.cursor.advance(window)
	if !after {
		return
	}
	usable := 0
	count := func(parts []part) {
		for _, p := range parts {
			if q.answered(&p) && !p.end.Before(since) && !p.end.After(now) {
				usable++
			}
		}
	}
	count(q.cursor.parts)
	for w := window - reach - 1; w >= next && usable < 2; w-- { // the second for when there is none next time
		var earlier []part
		for _, r := range q.cursor.routes {
			earlier = q.model.window(r, w, earlier)
		}
		count(earlier)
		q.cursor.parts = append(earlier, q.cursor.parts...)
	}
	if usable < 2 {
		q.cursor.parts = append(left, q.cursor.parts...)
	}
	slices.SortStableFunc(q.cursor.parts, func(a, b part) int { return a.end.Compare(b.end) })
}

// Lasted returns how long a closed connection was open.
func (s *Session) Lasted() time.Duration { return s.end.Sub(s.Start) }

// loopback is the address of a client on the server's own machine.
const loopback = "127.0.0.1"

// Listens returns the protocol and port that a program answers HTTP requests on, also
// when all its clients are on its own machine. They are empty for one without any.
func (m *Model) Listens(to datagen.Endpoint) (protocol string, port int) {
	for r := range m.graph.To(to.MachineID, datagen.TalksTo) {
		if r.To == to && isWeb(r.Protocol) {
			return r.Protocol, r.Port
		}
	}
	return "", 0
}

// Fill puts the next request into the fields of a line in an access log, and returns
// the os.type of its client and how long it took. The line is the request line, such as
// "GET / HTTP/1.1".
//
// When nothing in the environment has sent one yet, or none since the server started
// again, it returns false and only names a client on the server's own machine. Nobody
// else has a connection. With a nil q it changes nothing.
//
// More lines than requests mean that a client has asked again and gets the answer
// that nothing has changed (304), or the error it drew, on the connection that it has. Only GET
// and HEAD can get a 304 (RFC 9110, 15.4.5). The rest get no content (204).
//
// The size is that of the connection. So an answer that has one is not to a HEAD, and
// not a 204 or 304, which have no content (RFC 9110, 6.4.1).
func (q *Requests) Fill(line, client *string, status *int, severity *string, size *int) (osType string, took time.Duration, ok bool) {
	request, again, ok := q.Next()
	if !ok {
		if q != nil {
			*client = loopback
			osType = q.model.nodes[q.to.MachineID].end(q.to, 0).OS
		}
		return osType, 0, false
	}
	*client, *size = request.Client.IP.String(), int(request.Response)
	rest, head := strings.CutPrefix(*line, "HEAD ")
	switch {
	case again && *status >= 400:
	case again && (head || strings.HasPrefix(*line, "GET ")):
		*status, *severity = 304, "INFO"
	case again:
		*status, *severity = 204, "INFO"
	case *size > 0:
		if head {
			*line = "GET " + rest
		}
		if *status == 204 || *status == 304 {
			*status = 200
		}
	}
	return request.Client.OS, request.Took, true
}

// Session is a connection to a database, and whether it has just begun or ended.
type Session struct {
	Connection
	Opened, Closed bool
	// Replication means that the client is a standby, which copies the data, and
	// Authorized that it has just logged in, right after Opened.
	Replication, Authorized bool
	end                     time.Time // of a closed one
}

// Sessions goes through the lasting connections of a program: those to a server, or
// those that a client has. It is safe for concurrent use.
type Sessions struct {
	model   *Model
	program *condition.Hook
	routes  []*route
	has     func(*Connection) bool
	local   *Connection // what one to a server on the same machine would be

	mu      sync.Mutex // guards the fields below
	started bool
	window  int64  // the last one that has been worked out
	parts   []part // of that window
	events  []Session
}

// Sessions returns the connections to a database. When no other machine uses it, there
// are none, but it is not nil: that would mean that there is no traffic to know of.
func (m *Model) Sessions(to datagen.Endpoint) *Sessions {
	return m.sessions(to, m.to[to.MachineID], func(r *route) bool { return slices.Contains(r.targets, to) },
		func(c *Connection) bool { return c.Server.Endpoint == to })
}

// Calls returns the connections that a program has to the servers that meet one of
// its requirements, such as its database, or nil when it has no such server. There is no
// connection to one on its own machine, but Open names it.
func (m *Model) Calls(from datagen.Endpoint, requirement string) *Sessions {
	servers := map[datagen.Endpoint]bool{}
	var local *Connection
	for r := range m.graph.From(from.MachineID, datagen.DependsOn) {
		if r.From == from && r.Requirement == requirement && !r.Standby {
			servers[r.To] = true
			if r.To.MachineID == from.MachineID && r.Protocol != "" && local == nil {
				n := m.nodes[from.MachineID]
				local = &Connection{
					Protocol: r.Protocol, UDP: r.Transport == "udp",
					Client: n.end(from, 0), Server: n.end(r.To, uint16(r.Port)), // #nosec G115 -- the graph checks the port
				}
			}
		}
	}
	s := m.sessions(from, m.from[from.MachineID], func(r *route) bool { return r.from == from && servers[r.targets[0]] },
		func(*Connection) bool { return true })
	if s.local = local; len(s.routes) == 0 && local == nil {
		return nil
	}
	return s
}

func (m *Model) sessions(program datagen.Endpoint, routes []*route, uses func(*route) bool, has func(*Connection) bool) *Sessions {
	s := &Sessions{model: m, program: m.hook(program), has: has}
	for _, r := range routes {
		if r.shape.lasting > 0 && uses(r) {
			s.routes = append(s.routes, r)
		}
	}
	return s
}

// Open returns a connection that is open, chosen by pick. When there is none, it is
// an attempt to open one, without the client's port. ok is false when the server is
// on the same machine, since nothing goes over the network then, and when there is
// nothing to connect.
func (s *Sessions) Open(pick uint64) (c Connection, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.model.now()
	s.advance(now)
	if c, ok := s.open(now, pick); ok {
		return c, true
	}
	if len(s.routes) == 0 {
		if s.local != nil {
			return *s.local, false
		}
		return Connection{}, false
	}
	r := s.routes[pick%uint64(len(s.routes))]
	p := phaseAt(r.phases(), now)
	server := r.servers[p.server]
	return Connection{
		Protocol: r.protocol, UDP: r.udp, Outcome: p.outcome,
		Client: r.client.end(r.from, 0), Server: server.end(r.targets[p.server], r.port),
	}, r.reaches(server)
}

// Next returns a connection that has opened or closed since the last call, or else
// any that is open, chosen by pick. The ones that a standby copies the data on only
// open, log in and close: they carry no queries. What was before the last restart of the
// program is left out. ok is false when there is none.
func (s *Sessions) Next(pick uint64) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.model.now()
	s.advance(now)
	started := restarted(s.program, now)
	s.events = slices.DeleteFunc(s.events, func(e Session) bool { return e.at().Before(started) })
	if len(s.events) > 0 && !s.events[0].at().After(now) {
		e := s.events[0]
		s.events = s.events[1:]
		return e, true
	}
	c, ok := s.open(now, pick)
	return Session{Connection: c}, ok
}

// advance works out the windows up to now, and what opens and closes in them.
func (s *Sessions) advance(now time.Time) {
	window := s.model.WindowAt(now)
	if !s.started || window-s.window > reach {
		from := window
		// The launch is a moment before the origin of the time, so in another window. Much
		// opens then, which a log that starts with Blitz tells of.
		if launch := s.model.WindowAt(s.model.launched); !s.started && window-launch <= reach {
			from = min(window, launch)
		}
		s.started, s.window, s.events = true, from-1, nil
	}
	for s.window < window {
		s.window++
		s.parts = s.parts[:0]
		for _, r := range s.routes {
			s.parts = s.model.window(r, s.window, s.parts)
		}
		s.parts = slices.DeleteFunc(s.parts, func(p part) bool { return p.Outcome != Connected || !s.has(p.Connection) })
		for _, p := range s.parts {
			replication := p.Client.Software == p.Server.Software
			if p.first {
				s.events = append(s.events, Session{Connection: *p.Connection, Replication: replication, Opened: true})
				if replication {
					s.events = append(s.events, Session{Connection: *p.Connection, Replication: true, Authorized: true})
				}
			}
			if p.last && !p.serverGone() {
				s.events = append(s.events, Session{Connection: *p.Connection, Replication: replication, Closed: true, end: p.end})
			}
		}
		// The database has more to tell than its log has lines.
		tooOld := s.model.begin(s.window - reach)
		s.events = slices.DeleteFunc(s.events, func(e Session) bool { return e.at().Before(tooOld) })
		slices.SortStableFunc(s.events, func(a, b Session) int { return a.at().Compare(b.at()) })
	}
}

func (s *Sessions) open(now time.Time, pick uint64) (Connection, bool) {
	var open []*Connection
	for _, p := range s.parts {
		if p.route.shape.life != always && !p.start.After(now) && p.end.After(now) {
			open = append(open, p.Connection)
		}
	}
	if len(open) == 0 {
		return Connection{}, false
	}
	return *open[pick%uint64(len(open))], true
}

func (s *Session) at() time.Time {
	if s.Closed {
		return s.end
	}
	return s.Start
}

// serverGone reports whether p ends because the server has stopped, which then
// tells nobody about it.
func (p *part) serverGone() bool {
	i := slices.Index(p.route.targets, p.Server.Endpoint)
	return p.route.peers.Servers[i].At(p.end).Absent
}

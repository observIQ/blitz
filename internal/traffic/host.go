package traffic

import (
	"slices"
	"sync"
	"time"
)

// timeWait is how long the end that closes a connection keeps it afterwards. It is
// Linux's TCP_TIMEWAIT_LEN. That other systems have the same is an assumption.
const timeWait = time.Minute

// Traffic is what a machine has sent and received since it booted.
type Traffic struct{ Sent, Received Count }

// States counts the TCP connections of a machine by state, as netstat does.
type States struct{ Established, SynSent, TimeWait, Listen int64 }

// Reading is what a machine has counted at one time.
type Reading struct {
	Traffic
	States
	// Boot is when it last booted. The counters begin there.
	Boot time.Time
}

// Host tells what a machine's network interface counts. It is safe for concurrent
// use.
type Host struct {
	model  *Model
	id     string
	listen int64

	mu     sync.Mutex // guards the fields below
	cursor cursor
	last   time.Time // of the calls
	boot   time.Time
	done   Traffic // of the parts that are over
	closed []time.Time
}

// Now returns the time of the model's clock.
func (h *Host) Now() time.Time { return h.model.now() }

// Host returns the view of a machine.
func (m *Model) Host(identity any) *Host {
	h := &Host{model: m, id: m.graph.MachineID(identity)}
	h.cursor = cursor{model: m, routes: slices.Clone(m.from[h.id])}
	for _, r := range m.to[h.id] {
		if r.from.MachineID != h.id { // else it is in from as well, and would count twice
			h.cursor.routes = append(h.cursor.routes, r)
		}
	}
	ports := map[uint16]bool{}
	for _, r := range m.to[h.id] {
		if r.udp {
			continue
		}
		ports[r.port] = true
		if r.shape.mapped {
			for i, n := range r.servers {
				if n.machine.ID == h.id {
					ports[m.dynamic[r.targets[i]]] = true
				}
			}
		}
	}
	h.listen = int64(len(ports))
	return h
}

// At returns what the machine has counted at a time. After a reboot it counts from zero
// again. A time before that of an earlier call, as when the clock is set back, is taken as
// that one, since counters never go down.
func (h *Host) At(t time.Time) Reading {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t.Before(h.last) {
		t = h.last
	}
	h.last = t
	if boot := h.model.nodes[h.id].hook.Booted(t, h.model.booted); !boot.Equal(h.boot) {
		h.boot, h.done, h.closed = boot, Traffic{}, nil
		h.cursor.started, h.cursor.next, h.cursor.parts = true, h.model.WindowAt(boot), nil
	}
	window := h.model.WindowAt(t)
	// One window after the other, since the machine can have started weeks ago.
	for h.cursor.next < window {
		h.cursor.advance(h.cursor.next)
		h.settle(t)
	}
	h.cursor.advance(window)
	h.settle(t)

	total := Traffic{}
	states := States{Listen: h.listen}
	for _, p := range h.cursor.parts {
		if p.start.After(t) {
			continue
		}
		client := p.Client.MachineID == h.id
		whole := p.end.Sub(p.start)
		total.add(p.sent.share(t.Sub(p.start), whole), p.received.share(t.Sub(p.start), whole), client)
		switch {
		case p.UDP:
		case p.Outcome == Connected:
			states.Established++
		case p.Outcome == TimedOut && client:
			states.SynSent++
		}
	}
	total.add(h.done.Sent, h.done.Received, true)
	h.closed = slices.DeleteFunc(h.closed, func(end time.Time) bool { return !end.Add(timeWait).After(t) })
	states.TimeWait = int64(len(h.closed))
	return Reading{Traffic: total, States: states, Boot: h.boot}
}

// settle counts the parts that are over at t, and keeps the others.
func (h *Host) settle(t time.Time) {
	kept := h.cursor.parts[:0]
	for _, p := range h.cursor.parts {
		if p.start.Before(h.boot) || p.Client.MachineID != h.id && p.Server.MachineID != h.id {
			continue // before the reboot, or with the standby
		}
		if p.end.After(t) {
			kept = append(kept, p)
			continue
		}
		client := p.Client.MachineID == h.id
		h.done.add(p.sent, p.received, client)
		if client && p.last && !p.cut && !p.UDP && p.Outcome == Connected && p.end.Add(timeWait).After(t) {
			h.closed = append(h.closed, p.end)
		}
	}
	clear(h.cursor.parts[len(kept):])
	h.cursor.parts = kept
}

// add counts what the client of a connection has sent and received.
func (t *Traffic) add(sent, received Count, client bool) {
	if !client {
		sent, received = received, sent
	}
	t.Sent, t.Received = t.Sent.plus(sent), t.Received.plus(received)
}

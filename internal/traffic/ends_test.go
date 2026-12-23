package traffic

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// clocked returns opts with a fake clock.
func clocked(opts Options) (Options, *clockwork.FakeClock) {
	clock := clockwork.NewFakeClockAt(start)
	opts.Now = clock.Now
	return opts, clock
}

func device(t testing.TB, env *datagen.Environment, id string) *datagen.NetworkSystemIdentity {
	t.Helper()
	for _, m := range env.Machines() {
		if m.ID == id {
			return m.Identity.(*datagen.NetworkSystemIdentity)
		}
	}
	t.Fatalf("no %s", id)
	return nil
}

const (
	access = "network_system/arista-sw-01"
	core   = "network_system/cisco-sw-01"
	router = "network_system/jnpr-rtr-01"
)

// drain takes all records that x has now.
func drain(x *Exporter) (out []embed.FlowRecord) {
	for r, ok := x.Next(); ok; r, ok = x.Next() {
		out = append(out, r)
	}
	return out
}

func tuple(r embed.FlowRecord) string {
	return fmt.Sprint(r.SrcIP, r.SrcPort, r.DstIP, r.DstPort, r.Protocol)
}

func TestEveryDeviceOnTheWayReportsTheSame(t *testing.T) {
	env := environment(t, 0)
	opts, clock := clocked(Options{})
	m, other := newModel(t, env, opts), newModel(t, env, opts)
	a, b := m.Exporter(device(t, env, access), 1000), other.Exporter(device(t, env, core), 1000)
	require.True(t, a.OnPath())
	require.False(t, m.Exporter(device(t, env, router), 1).OnPath(), "nothing goes through it")

	what := func(r embed.FlowRecord) string {
		return fmt.Sprint(tuple(r), r.Bytes, r.Packets, r.StartTime.UnixNano(), r.EndTime.UnixNano(), r.TCPFlags, r.SrcMask, r.DstMask)
	}
	atCore := map[string]embed.FlowRecord{}
	var atAccess []embed.FlowRecord
	for range 30 {
		clock.Advance(Window)
		for _, r := range drain(b) {
			require.NotContains(t, atCore, what(r), "each connection once")
			atCore[what(r)] = r
		}
		atAccess = append(atAccess, drain(a)...)
	}
	require.Greater(t, len(atAccess), 100)
	require.Greater(t, len(atCore), len(atAccess))
	both, records := 0, map[string]embed.FlowRecord{}
	for _, r := range atAccess {
		if same, ok := atCore[what(r)]; ok {
			both++
			require.NotEqual(t, r.InputIface, r.OutputIface)
			require.NotZero(t, same.InputIface)
		}
		require.False(t, r.EndTime.After(clock.Now()))
		require.LessOrEqual(t, r.EndTime.Sub(r.StartTime), activeWindows*Window)
		require.Zero(t, r.SamplingRate)
		records[fmt.Sprint(tuple(r), r.StartTime.UnixNano())] = r
	}
	require.Greater(t, both, len(atAccess)/2, "the rest stays below the access switch")
	paired := 0
	for _, r := range atAccess {
		if back, ok := records[fmt.Sprint(tuple(embed.FlowRecord{SrcIP: r.DstIP, SrcPort: r.DstPort, DstIP: r.SrcIP, DstPort: r.SrcPort, Protocol: r.Protocol}), r.StartTime.UnixNano())]; ok {
			paired++
			require.Equal(t, r.InputIface, back.OutputIface)
			require.Equal(t, r.EndTime, back.EndTime)
		}
	}
	require.Equal(t, len(atAccess), paired, "each has one the other way")
}

func TestASlowDeviceLeavesOutTheSameConnections(t *testing.T) {
	env := environment(t, 0)
	opts, clock := clocked(Options{})
	m := newModel(t, env, opts)
	a, b := m.Exporter(device(t, env, core), 1), m.Exporter(device(t, env, core), 1000)
	require.Greater(t, b.Needed(), 1.0)
	clock.Advance(Window)
	drain(a)
	drain(b)
	n, all := 0, 0
	const windows = 100
	for range windows {
		clock.Advance(Window)
		whole := map[string]bool{}
		for _, r := range drain(b) {
			whole[tuple(r)] = true
			all++
		}
		for _, r := range drain(a) {
			require.True(t, whole[tuple(r)])
			n++
		}
	}
	require.InDelta(t, windows*Window.Seconds(), n, 20, "one a second")
	require.InDelta(t, b.Needed(), float64(all)/windows/Window.Seconds(), b.Needed()*0.5)
}

// However slow a flow generator is, all that it sends are flows of the simulation.
func TestASlowDeviceSendsAtItsRate(t *testing.T) {
	env := environment(t, 60)
	for _, rate := range []time.Duration{
		3 * time.Second, 9 * time.Second, 11 * time.Second, 25 * time.Second, 65 * time.Second, 90 * time.Second, 10 * time.Minute, 3 * time.Hour, 30 * time.Hour,
	} {
		opts, clock := clocked(Options{})
		x := newModel(t, env, opts).Exporter(device(t, env, core), 1/rate.Seconds())
		clock.Advance(Window) // a record comes in the window after its connection
		sent := 0
		for range 60 {
			if _, ok := x.Next(); ok {
				sent++
			}
			clock.Advance(rate)
		}
		assert.GreaterOrEqual(t, sent, 57, "one record every %v", rate)
	}
}

func TestAnExporterSkipsWhatItMissed(t *testing.T) {
	env := environment(t, 0)
	opts, clock := clocked(Options{})
	x := newModel(t, env, opts).Exporter(device(t, env, core), 1000)
	clock.Advance(Window)
	require.NotEmpty(t, drain(x))
	require.Empty(t, drain(x), "until the window is over")
	clock.Advance(24 * time.Hour)
	for _, r := range drain(x) {
		require.False(t, r.EndTime.Before(clock.Now().Add(-2*Window)), "%v", r.EndTime)
	}
	// A device that is held up for a while drops the oldest records.
	slow := newModel(t, env, opts).Exporter(device(t, env, core), 2)
	for range 5 {
		clock.Advance(Window)
		slow.Next()
	}
	records := drain(slow)
	require.LessOrEqual(t, len(records), 41)
	for _, r := range records {
		require.True(t, r.EndTime.After(clock.Now().Add(-3*Window)))
	}
}

func TestHostsCountWhatTheConnectionsMove(t *testing.T) {
	env := environment(t, 0)
	m := newModel(t, env, Options{})
	var sum Traffic
	hosts := map[string]*Host{}
	for _, machine := range env.Machines() {
		h := m.Host(machine.Identity)
		hosts[machine.ID] = h
		last := Traffic{}
		for at := start; at.Before(start.Add(10 * time.Minute)); at = at.Add(17 * time.Second) {
			now := h.At(at)
			for _, pair := range [][2]int64{{last.Sent.Bytes, now.Sent.Bytes}, {last.Sent.Packets, now.Sent.Packets}, {last.Received.Bytes, now.Received.Bytes}, {last.Received.Packets, now.Received.Packets}} {
				require.LessOrEqual(t, pair[0], pair[1], "%s at %v", machine.ID, at)
			}
			require.GreaterOrEqual(t, now.Established, int64(0))
			last = now.Traffic
		}
		end := h.At(start.Add(10 * time.Minute))
		sum.add(end.Sent, end.Received, true)
	}
	require.NotZero(t, sum.Sent.Bytes)
	require.Equal(t, sum.Sent.Packets, sum.Received.Packets, "what one sends, another receives")
	require.Equal(t, sum.Sent.Bytes, sum.Received.Bytes)

	// The flows of one connection are part of that.
	var c *part
	for _, p := range m.all(6, 7) {
		if p.route.shape.lasting == 0 && p.sent.Bytes > 1000 {
			c = &p
			break
		}
	}
	before := m.Host(c.route.client.machine.Identity).At(c.start)
	after := m.Host(c.route.client.machine.Identity).At(c.end)
	require.GreaterOrEqual(t, after.Sent.Bytes-before.Sent.Bytes, c.sent.Bytes)
}

// The highest rate is that of a generator, and a surge can multiply it.
func TestCountersNeverGoDownAtTheHighestRate(t *testing.T) {
	env := environment(t, 60)
	r := newModel(t, env, Options{}).find(t, func(r *route) bool {
		return r.shape.follows && r.shape.lasting > 0 && r.from.Software != ""
	})
	moved := func(surge float64) int64 {
		opts, _ := under(condition.Effect{Target: r.targets[0], From: start, Rate: surge})
		opts.Rates = NewRates()
		opts.Rates.Set("a", Always, []Rate{{r.from.MachineID, r.from.Software, mostMicros}})
		m := newModel(t, env, opts)
		client, server := m.Host(r.client.machine.Identity), m.Host(r.servers[0].machine.Identity)
		var last [2]Traffic
		for at := start; at.Before(start.Add(4 * time.Hour)); at = at.Add(time.Second) {
			for i, h := range []*Host{client, server} {
				now := h.At(at).Traffic
				for _, pair := range [][2]Count{{last[i].Sent, now.Sent}, {last[i].Received, now.Received}} {
					if pair[1].Bytes < pair[0].Bytes || pair[1].Packets < pair[0].Packets {
						require.FailNow(t, "a counter goes down", "%v after %v: %+v, then %+v", h.id, at.Sub(start), pair[0], pair[1])
					}
				}
				last[i] = now
			}
		}
		return last[0].Received.Bytes
	}
	usual := moved(1)
	require.Greater(t, usual, int64(4*3600)*1_000_000*1000, "a million answers a second, with a median of 1000 bytes")
	require.InEpsilon(t, 1000, float64(moved(1000))/float64(usual), 0.01, "each window is drawn alike")
}

// When the database of a program on the same machine fails, its connections go to the
// standby on another one. They still belong to one client, so they count once.
func TestAClientOnTheMachineOfItsServerCountsOnce(t *testing.T) {
	env := environment(t, 0)
	routes := newModel(t, env, Options{}).routes
	i := slices.IndexFunc(routes, func(r *route) bool { return r.shape.lasting > 0 && r.servers[0] == r.client })
	require.GreaterOrEqual(t, i, 0, "no such route")
	id := routes[i].client.machine.ID
	opts, _ := under(condition.Effect{Target: routes[i].targets[0], From: start, Until: start.Add(time.Hour), Absent: true})
	m := newModel(t, env, opts)

	at := start.Add(10 * time.Minute)
	var sum Traffic
	var got int64
	for _, machine := range env.Machines() {
		now := m.Host(machine.Identity).At(at)
		sum.add(now.Sent, now.Received, true)
		if machine.ID == id {
			got = now.Established
		}
	}
	require.NotZero(t, sum.Sent.Bytes)
	require.Equal(t, sum.Sent, sum.Received, "what one sends, another receives")

	var want int64
	for _, p := range m.all(0, m.WindowAt(at)+1) {
		if (p.Client.MachineID == id || p.Server.MachineID == id) && !p.UDP && p.Outcome == Connected && !p.start.After(at) && p.end.After(at) {
			want++
		}
	}
	require.NotZero(t, want)
	require.Equal(t, want, got)
}

func TestAHostCountsAgainAfterAReboot(t *testing.T) {
	env := environment(t, 0)
	id := env.Machines()[1].ID
	down, up := start.Add(5*time.Minute), start.Add(6*time.Minute)
	opts, _ := under(condition.Effect{Target: datagen.Endpoint{MachineID: id}, From: down, Until: up, Absent: true})
	h := newModel(t, env, opts).Host(env.Machines()[1].Identity)
	before := h.At(down.Add(-time.Second))
	require.NotZero(t, before.Listen)
	require.NotZero(t, before.Established)
	after := h.At(up.Add(20 * time.Second))
	require.NotZero(t, after.Sent.Bytes)
	require.Less(t, after.Sent.Bytes, before.Sent.Bytes)
	h.At(up.Add(time.Hour))
	final := h.At(up.Add(2 * time.Hour))
	require.Greater(t, final.Sent.Bytes, before.Sent.Bytes, "nothing is left out of a long break")
}

func TestCountersStandStillWhenTheClockIsSetBack(t *testing.T) {
	env := environment(t, 60)
	m := newModel(t, env, Options{})
	counted := 0
	for _, s := range env.Systems {
		h := m.Host(s)
		before := h.At(start.Add(time.Hour))
		if before.Sent.Bytes > 0 {
			counted++
		}
		for _, back := range []time.Duration{time.Second, 3 * time.Second, time.Minute, 30 * time.Minute} {
			require.Equal(t, before, h.At(start.Add(time.Hour-back)), "%v back", back)
		}
		require.GreaterOrEqual(t, h.At(start.Add(2*time.Hour)).Sent.Bytes, before.Sent.Bytes)
	}
	require.NotZero(t, counted)
}

// A machine can be up for weeks before anybody asks. What it has counted since is
// the same as when somebody asks all the time, and takes no more memory.
func TestAFirstLookLongAfterTheBoot(t *testing.T) {
	env := environment(t, 0)
	id := env.Machines()[1].ID
	boot := start.Add(time.Minute)
	host := func() *Host {
		opts, _ := under(condition.Effect{Target: datagen.Endpoint{MachineID: id}, From: start, Until: boot, Absent: true})
		return newModel(t, env, opts).Host(env.Machines()[1].Identity)
	}
	often := host()
	for at := boot; at.Before(boot.Add(6 * time.Hour)); at = at.Add(13 * time.Second) {
		often.At(at)
	}
	want, usual := often.At(boot.Add(6*time.Hour)), cap(often.cursor.parts)
	late := host()
	require.Equal(t, want, late.At(boot.Add(6*time.Hour)))
	require.NotZero(t, want.TimeWait)
	require.LessOrEqual(t, cap(late.cursor.parts), 4*usual)
	require.LessOrEqual(t, cap(late.closed), 4*cap(often.closed))
}

func TestStatesOfConnections(t *testing.T) {
	env := environment(t, 60)
	r := newModel(t, env, Options{}).find(t, func(r *route) bool { return r.shape.lasting > 1 && len(r.targets) == 1 })
	opts, _ := under(condition.Effect{Target: datagen.Endpoint{MachineID: r.targets[0].MachineID}, From: start.Add(time.Minute), Until: start.Add(time.Hour), Absent: true})
	h := newModel(t, env, opts).Host(r.client.machine.Identity)
	before := h.At(start.Add(59 * time.Second))
	require.GreaterOrEqual(t, before.Established, int64(r.shape.lasting))
	require.NotZero(t, before.TimeWait)
	after := h.At(start.Add(62 * time.Second))
	require.NotZero(t, after.SynSent)
	require.LessOrEqual(t, after.Established, before.Established-int64(r.shape.lasting)+5)
}

func TestAWebServerSeesItsRequests(t *testing.T) {
	env := environment(t, 60)
	opts, clock := clocked(Options{})
	m := newModel(t, env, opts)
	r := m.find(t, webRoute)
	q := m.Requests(r.targets[0])
	require.Nil(t, m.Requests(datagen.Endpoint{MachineID: r.targets[0].MachineID, Software: "none"}))
	want := map[uint64]int64{}
	for _, p := range m.all(-reach, 60) {
		if p.Server.Endpoint == r.targets[0] && p.Server.Port == r.port {
			want[p.ID] = p.response
		}
	}
	seen, repeats := map[uint64]bool{}, 0
	for clock.Now().Before(start.Add(9 * time.Minute)) {
		clock.Advance(time.Second)
		c, again, ok := q.Next()
		if !ok {
			continue
		}
		require.Contains(t, want, c.ID)
		if again {
			require.True(t, seen[c.ID])
			require.Zero(t, c.Response)
			repeats++
			continue
		}
		require.Equal(t, want[c.ID], c.Response)
		require.False(t, seen[c.ID], "each request once")
		seen[c.ID] = true
	}
	require.NotEmpty(t, seen)
	require.NotZero(t, repeats)

	silent, _ := under(condition.Effect{Target: r.targets[0], From: start.Add(-time.Hour), Absent: true})
	silent.Now = clock.Now
	unasked := newModel(t, env, silent).Requests(r.targets[0])
	_, _, ok := unasked.Next()
	require.False(t, ok, "it has answered nothing")
	for from, q := range map[string]*Requests{"127.0.0.1": unasked, "192.0.2.1": nil} {
		line, client, status, severity, size := "GET / HTTP/1.1", "192.0.2.1", 200, "INFO", 100
		_, _, ok = q.Fill(&line, &client, &status, &severity, &size)
		require.False(t, ok)
		require.Equal(t, from, client, "with traffic, no client that nobody else knows")
		require.Equal(t, []any{"GET / HTTP/1.1", 200, "INFO", 100}, []any{line, status, severity, size})
	}

	clock.Advance(24 * time.Hour)
	c, _, ok := q.Next()
	require.True(t, ok)
	require.True(t, c.Start.After(clock.Now().Add(-2*time.Minute)))
}

// A line of an access log fits together: the size is that of the connection, and a
// client that asks again gets no body.
func TestStatusMethodAndSizeFit(t *testing.T) {
	env := environment(t, 60)
	opts, clock := clocked(Options{})
	m := newModel(t, env, opts)
	for _, tc := range []struct {
		again      bool
		line       string
		status     int
		wantLine   string
		wantStatus int
	}{
		{true, "GET /status HTTP/1.1", 200, "GET /status HTTP/1.1", 304},
		{true, "HEAD /status HTTP/1.1", 200, "HEAD /status HTTP/1.1", 304},
		{true, "GET /status HTTP/1.1", 404, "GET /status HTTP/1.1", 404},
		{true, "GET /status HTTP/1.1", 301, "GET /status HTTP/1.1", 304},
		{true, "POST /status HTTP/1.1", 201, "POST /status HTTP/1.1", 204},
		{true, "PATCH /status HTTP/1.1", 400, "PATCH /status HTTP/1.1", 400},
		{true, "DELETE /status HTTP/1.1", 200, "DELETE /status HTTP/1.1", 204},
		{true, "GET /status HTTP/1.1", 503, "GET /status HTTP/1.1", 503},
		{false, "GET /status HTTP/1.1", 304, "GET /status HTTP/1.1", 200},
		{false, "POST /status HTTP/1.1", 204, "POST /status HTTP/1.1", 200},
		{false, "HEAD /status HTTP/1.1", 404, "GET /status HTTP/1.1", 404},
		{false, "POST /status HTTP/1.1", 201, "POST /status HTTP/1.1", 201},
	} {
		to := m.find(t, webRoute).targets[0]
		require.Eventually(t, func() bool {
			clock.Advance(Window)
			_, again, ok := m.Requests(to).Next()
			return ok && !again
		}, 10*time.Second, time.Microsecond)
		q := m.Requests(to)
		for again := false; again != tc.again; {
			_, again, _ = q.Next()
		}
		client, severity, size := "", "INFO", 100
		_, _, ok := q.Fill(&tc.line, &client, &tc.status, &severity, &size)
		require.True(t, ok)
		require.Equal(t, tc.wantLine, tc.line)
		require.Equal(t, tc.wantStatus, tc.status, tc.line)
		require.Equal(t, tc.again, size == 0)
		require.NotEmpty(t, client)
	}
}

// A slow access log has the requests of its server like any other, each once.
func TestASlowAccessLogHasRequests(t *testing.T) {
	env := environment(t, 60)
	to := newModel(t, env, Options{}).find(t, webRoute).targets[0]
	for _, rate := range []time.Duration{time.Second, 20 * time.Second, time.Minute, 5 * time.Minute, time.Hour} {
		rates := NewRates()
		rates.Set("a", 0, []Rate{{to.MachineID, to.Software, int64(1e6 / rate.Seconds())}})
		opts, clock := clocked(Options{Rates: rates})
		q := newModel(t, env, opts).Requests(to)
		seen := map[uint64]bool{}
		for range 500 {
			clock.Advance(rate)
			if request, again, ok := q.Next(); ok && !again {
				require.NotContains(t, seen, request.ID)
				seen[request.ID] = true
			}
		}
		require.InDelta(t, 400, len(seen), 60, "a line every %v", rate)
	}
}

// A log that is much slower than the requests looks back for them. It has them in the
// order in which they ended, also those of one window.
func TestALogThatLooksBackKeepsTheOrder(t *testing.T) {
	env := environment(t, 60)
	busy, seen := 0, map[datagen.Endpoint]bool{}
	for _, r := range newModel(t, env, Options{}).routes {
		to := r.targets[0]
		if !webRoute(r) || seen[to] {
			continue
		}
		seen[to] = true
		rates := NewRates()
		rates.Set("a", 0, []Rate{{to.MachineID, to.Software, 1_000_000 / 60}})
		opts, clock := clocked(Options{Rates: rates})
		q := newModel(t, env, opts).Requests(to)
		last := time.Time{}
		for range 10_000 {
			clock.Advance(5 * time.Minute)
			request, again, ok := q.Next()
			for i := 1; i < len(q.cursor.parts); i++ {
				a, b := q.cursor.parts[i-1], q.cursor.parts[i]
				require.False(t, b.end.Before(a.end))
				if b.end.Before(clock.Now().Add(-Window*time.Duration(reach+1))) && q.model.WindowAt(a.start) == q.model.WindowAt(b.start) {
					busy++
				}
			}
			if ok && !again {
				end := request.Start.Add(request.Took)
				require.False(t, end.Before(last))
				last = end
			}
		}
	}
	require.NotZero(t, busy, "no window that it looked back at has two")
}

func TestADatabaseSeesItsConnections(t *testing.T) {
	env := environment(t, 60)
	r := newModel(t, env, Options{}).find(t, func(r *route) bool { return r.shape.lasting > 1 && len(r.targets) == 1 })
	down, up := start.Add(20*time.Minute), start.Add(21*time.Minute)
	opts, _ := under(condition.Effect{Target: r.targets[0], From: down, Until: up, Absent: true})
	opts, clock := clocked(opts)
	m := newModel(t, env, opts)
	s := m.Sessions(r.targets[0])
	open, opened, closed := map[uint64]bool{}, 0, 0
	for clock.Now().Before(start.Add(90 * time.Minute)) {
		clock.Advance(time.Second)
		if now := clock.Now(); !now.Before(down) && now.Before(up) {
			clear(open)
			continue // a server that is down says nothing
		}
		for {
			c, ok := s.Next(uint64(clock.Now().Unix())) // #nosec G115 -- positive
			if !ok {
				break
			}
			require.Equal(t, r.targets[0], c.Server.Endpoint)
			if c.Opened {
				require.False(t, open[c.ID])
				open[c.ID] = true
				opened++
				continue
			}
			if c.Closed {
				if closed++; c.Lasted() != 30*time.Minute {
					require.Contains(t, []time.Time{start, up}, c.Start, "the first ones after a start are shorter")
				}
				require.False(t, c.Start.Add(c.Lasted()).After(clock.Now()))
				delete(open, c.ID)
				continue
			}
			break
		}
	}
	require.Greater(t, opened, r.shape.lasting)
	require.Greater(t, closed, r.shape.lasting)
}

// Blitz is launched a moment before the traffic begins, and the connections that stay open
// begin at the launch. A log that starts with Blitz tells of them.
func TestADatabaseSeesWhatOpenedAtTheLaunch(t *testing.T) {
	env := environment(t, 60)
	r := newModel(t, env, Options{}).find(t, func(r *route) bool { return r.shape.lasting > 1 && len(r.targets) == 1 })
	for _, before := range []time.Duration{0, 20 * time.Millisecond, 12 * time.Second} {
		launched := start.Add(-before)
		for after, sees := range map[time.Duration]bool{time.Millisecond: true, 15 * time.Second: true, 5 * time.Minute: false} {
			opts, clock := clocked(Options{Launched: launched})
			clock.Advance(after)
			s := newModel(t, env, opts).Sessions(r.targets[0])
			opened := 0
			for i := range uint64(200) {
				if c, _ := s.Next(i); c.Opened && c.Start.Equal(launched) {
					opened++
				}
			}
			if sees {
				require.GreaterOrEqual(t, opened, r.shape.lasting, "launched %v before, a log from %v on", before, after)
			} else {
				require.Zero(t, opened, "too long ago")
			}
		}
	}
}

// It has no connection, which is not the same as traffic that is turned off.
func TestADatabaseThatNobodyUses(t *testing.T) {
	env := environment(t, 60)
	opts, clock := clocked(Options{})
	m := newModel(t, env, opts)
	s := m.Sessions(datagen.Endpoint{MachineID: env.Machines()[0].ID, Software: "unused"})
	require.NotNil(t, s)
	for i := range uint64(10) {
		clock.Advance(time.Minute)
		_, ok := s.Next(i)
		require.False(t, ok)
		c, ok := s.Open(i)
		require.False(t, ok)
		require.Zero(t, c)
	}
}

// A log with fewer lines than there are connections leaves some out, instead of
// falling behind more and more.
func TestASlowDatabaseLogDoesNotFallBehind(t *testing.T) {
	opts, clock := clocked(Options{})
	m := newModel(t, environment(t, 200), opts)
	var s *Sessions
	for _, r := range m.routes {
		if q := m.Sessions(r.targets[0]); r.shape.life != always && (s == nil || len(q.routes) > len(s.routes)) {
			s = q
		}
	}
	require.Greater(t, len(s.routes), 2)
	events := 0
	for range 1000 {
		clock.Advance(time.Minute)
		if session, _ := s.Next(0); session.Opened || session.Closed {
			events++
			require.Less(t, clock.Now().Sub(session.at()), 2*longest)
		}
	}
	require.Greater(t, events, 500)
	require.Less(t, len(s.events), 100)
}

func TestCallsNameTheServer(t *testing.T) {
	env := environment(t, 60)
	r := newModel(t, env, Options{}).find(t, func(r *route) bool { return r.protocol == "mysql" && r.shape.lasting > 1 && len(r.targets) == 1 })
	down := start.Add(time.Minute)
	opts, _ := under(condition.Effect{Target: r.targets[0], From: down, Absent: true})
	opts, clock := clocked(opts)
	m := newModel(t, env, opts)
	s := m.Calls(r.from, datagen.RequirementDatabase)
	require.Nil(t, m.Calls(r.from, "none"))
	seen := map[uint16]bool{}
	for i := range uint64(50) {
		c, ok := s.Open(i)
		require.True(t, ok)
		require.Equal(t, r.targets[0], c.Server.Endpoint)
		require.Equal(t, r.port, c.Server.Port)
		seen[c.Client.Port] = true
	}
	require.Len(t, seen, r.shape.lasting)
	clock.Advance(time.Minute)
	c, ok := s.Open(1)
	require.True(t, ok)
	require.Equal(t, Refused, c.Outcome)
	require.Equal(t, r.targets[0], c.Server.Endpoint)
	require.Zero(t, c.Client.Port)

	// On one machine there is no connection to speak of.
	i := slices.IndexFunc(m.routes, func(r *route) bool {
		return r.protocol == "postgresql" && r.shape.lasting > 1 && !r.reaches(r.servers[0])
	})
	local := m.routes[i]
	_, ok = m.Calls(local.from, datagen.RequirementDatabase).Open(0)
	require.False(t, ok)
}

func TestADeviceKnowsTheSimulatedAddresses(t *testing.T) {
	env := environment(t, 0)
	m := newModel(t, env, Options{})
	x := m.Exporter(device(t, env, core), 1)
	require.True(t, x.Simulated(m.routes[0].client.ip))
	require.False(t, x.Simulated(nil))
	require.False(t, x.Simulated([]byte{192, 0, 2, 1}))
}

func BenchmarkExporter(b *testing.B) {
	env := environment(b, 1000)
	opts, clock := clocked(Options{})
	m := newModel(b, env, opts)
	var x *Exporter
	for _, machine := range env.Machines() {
		if d, ok := machine.Identity.(*datagen.NetworkSystemIdentity); ok {
			if y := m.Exporter(d, 1e6); x == nil || len(y.cursor.routes) > len(x.cursor.routes) {
				x = y
			}
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	n := 0
	for range b.N {
		clock.Advance(Window)
		n += len(drain(x))
	}
	b.ReportMetric(float64(n)/float64(b.N), "records")
}

func TestFlowsOfAttempts(t *testing.T) {
	env := environment(t, 60)
	r := newModel(t, env, Options{}).find(t, webRoute)
	for _, tc := range []struct {
		target datagen.Endpoint
		flags  []uint8
	}{
		{r.targets[0], []uint8{flagSYN, flagRST | flagACK}},
		{datagen.Endpoint{MachineID: r.targets[0].MachineID}, []uint8{flagSYN}},
	} {
		opts, _ := under(condition.Effect{Target: tc.target, From: start, Absent: true})
		m := newModel(t, env, opts)
		same := m.find(t, func(q *route) bool { return q.key == r.key })
		var attempts []part
		for w := int64(0); len(attempts) == 0; w++ {
			attempts = m.window(same, w, nil)
		}
		x := m.Exporter(device(t, env, m.way(&attempts[0])[1]), 1)
		var flags []uint8
		for _, f := range x.flow(&attempts[0]).records {
			flags = append(flags, f.TCPFlags)
		}
		require.Equal(t, tc.flags, flags)
	}
}

// opening returns when the first connection of a route after ten minutes opens.
func opening(m *Model, r *route) time.Time {
	for w := m.WindowAt(start.Add(10 * time.Minute)); ; w++ {
		for _, p := range m.window(r, w, nil) {
			if p.first && p.Outcome == Connected && p.Start.After(start.Add(10*time.Minute)) {
				return p.Start
			}
		}
	}
}

// After a restart, the log of a server has nothing from before it: not what it had not
// written yet, and no more requests of a client that was connected then.
func TestALogStartsAnewWithItsServer(t *testing.T) {
	env := environment(t, 200)
	for name, what := range map[string]func(datagen.Endpoint) datagen.Endpoint{
		"machine": func(e datagen.Endpoint) datagen.Endpoint { return datagen.Endpoint{MachineID: e.MachineID} },
		"program": func(e datagen.Endpoint) datagen.Endpoint { return e },
	} {
		t.Run(name, func(t *testing.T) {
			down := start.Add(30*time.Minute + 5*time.Second)
			up := down.Add(3 * time.Second)
			at := func(server datagen.Endpoint, isolated bool) (*Model, *clockwork.FakeClock) {
				opts, _ := under(condition.Effect{Target: what(server), From: down, Until: up, Absent: true, Isolated: isolated})
				opts, clock := clocked(opts)
				clock.Advance(down.Sub(start) - time.Second)
				return newModel(t, env, opts), clock
			}
			plain := newModel(t, env, Options{})

			for _, isolated := range []bool{false, true} {
				web := plain.find(t, webRoute).targets[0]
				m, clock := at(web, isolated)
				q := m.Requests(web)
				_, _, ok := q.Next()
				require.True(t, ok)
				clock.Advance(5 * time.Second)
				earlier := 0
				for range 100 {
					if c, _, ok := q.Next(); ok && c.Start.Before(up) {
						earlier++
					}
				}
				require.Equal(t, isolated, earlier > 0, "requests, isolated: %v", isolated)
				clock.Advance(10 * time.Minute)
				c, _, ok := q.Next()
				require.True(t, ok)
				require.True(t, c.Start.After(up))
			}

			// Each database goes down right after a connection to it has opened.
			earlier := map[bool]int{}
			for _, r := range plain.routes {
				if r.shape.lasting < 2 || len(r.targets) > 1 || !r.reaches(r.servers[0]) {
					continue
				}
				down, up = opening(plain, r).Add(100*time.Millisecond), opening(plain, r).Add(3*time.Second)
				for _, isolated := range []bool{false, true} {
					m, clock := at(r.targets[0], isolated)
					s := m.Sessions(r.targets[0])
					_, _ = s.Next(0)
					clock.Advance(5 * time.Second)
					for range 100 {
						if c, _ := s.Next(0); (c.Opened || c.Closed) && c.at().Before(up) {
							earlier[isolated]++
						}
					}
				}
			}
			require.Zero(t, earlier[false])
			require.NotZero(t, earlier[true], "it goes on when it was only cut off")
		})
	}
}

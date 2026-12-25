package traffic

import (
	"fmt"
	"maps"
	"math"
	"math/big"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

var start = time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

func environment(t testing.TB, systems int) *datagen.Environment {
	t.Helper()
	seeds := datagen.NewSeedConfig()
	seeds.Shared = 1
	env, err := datagen.GenerateEnvironment(seeds, &datagen.EnvironmentOpts{DomainType: datagen.DomainWindows, SystemCount: systems, Now: start, Traffic: true})
	require.NoError(t, err)
	return env
}

func newModel(t testing.TB, env *datagen.Environment, opts Options) *Model {
	t.Helper()
	m, err := New(env, opts)
	require.NoError(t, err)
	return m
}

// all returns what every route does from one window to another.
func (m *Model) all(from, to int64) []part {
	var out []part
	for w := from; w < to; w++ {
		for _, r := range m.routes {
			out = m.window(r, w, out)
		}
	}
	return out
}

// under returns options in which the effects happen.
func under(effects ...condition.Effect) (Options, *condition.Set) {
	set := condition.NewSet(zap.NewNop(), clockwork.NewFakeClockAt(start), effects)
	return Options{Hook: set.Hook}, set
}

// find returns the first route that ok accepts and that goes over the network.
func (m *Model) find(t testing.TB, ok func(*route) bool) *route {
	t.Helper()
	i := slices.IndexFunc(m.routes, func(r *route) bool { return r.reaches(r.servers[0]) && ok(r) })
	require.GreaterOrEqual(t, i, 0, "no such route")
	return m.routes[i]
}

func protocol(name string) func(*route) bool {
	return func(r *route) bool { return r.protocol == name }
}

func TestTrafficHasToBeOn(t *testing.T) {
	env := environment(t, 0)
	env.Traffic = nil
	_, err := New(env, Options{})
	require.ErrorContains(t, err, "turned off")
}

func TestEveryProcessGetsTheSameConnections(t *testing.T) {
	a, b := newModel(t, environment(t, 0), Options{}), newModel(t, environment(t, 0), Options{})
	const windows = 60
	want := map[string]int{}
	describe := func(p part) string {
		return fmt.Sprint(*p.Connection, p.start, p.end, p.first, p.last, p.cut, p.sent, p.received, p.response)
	}
	for _, p := range a.all(-3, windows) {
		want[describe(p)]++
	}
	got := map[string]int{}
	for w := int64(windows - 1); w >= -3; w-- { // the order makes no difference
		for _, p := range b.all(w, w+1) {
			got[describe(p)]++
		}
	}
	require.Greater(t, len(want), 1000)
	require.Equal(t, want, got)

	env := environment(t, 0)
	env.Traffic.Seed++
	other := 0
	for _, p := range newModel(t, env, Options{}).all(-3, windows) {
		other += want[describe(p)]
	}
	require.Zero(t, other, "another seed gives other traffic")
}

func TestConversationsBecomeRoutes(t *testing.T) {
	env := environment(t, 60)
	m := newModel(t, env, Options{})
	protocols := map[string]int{}
	for _, r := range m.routes {
		protocols[r.protocol]++
		require.True(t, slices.ContainsFunc(r.servers, r.reaches), "nothing goes over the network on one machine")
		require.NotEmpty(t, r.protocol)
	}
	for _, p := range []string{"dns", "ntp", "kerberos", "ldap", "smb", "msrpc", "iscsi", "https"} {
		require.NotZero(t, protocols[p], "%s in %v", p, protocols)
	}
}

// gateways returns an environment with tunnels between its sites.
func gateways(t testing.TB) *datagen.Environment {
	t.Helper()
	seeds := datagen.NewSeedConfig()
	seeds.Shared = 1
	env, err := datagen.GenerateEnvironment(seeds, &datagen.EnvironmentOpts{SystemCount: 200, NetworkSystemCount: 30, EdgeGatewayCount: 12, Now: start, Traffic: true})
	require.NoError(t, err)
	return env
}

// fleet returns an environment of 800 systems.
func fleet(t testing.TB, seed int64) *datagen.Environment {
	t.Helper()
	seeds := datagen.NewSeedConfig()
	seeds.Shared = seed
	env, err := datagen.GenerateEnvironment(seeds, &datagen.EnvironmentOpts{SystemCount: 800, Now: start, Traffic: true})
	require.NoError(t, err)
	return env
}

// socket is what a machine can use for one connection at a time.
type socket struct {
	client, server netip.AddrPort
	udp            bool
}

func at(ip net.IP, port uint16) netip.AddrPort {
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte(ip.To4())), port)
}

// ownPorts checks that no two connections have the same ports at the same time, and
// returns how many there are.
func ownPorts(t testing.TB, m *Model, routes []*route, from, to int64) int {
	t.Helper()
	last, ids := map[socket][]part{}, map[uint64]bool{}
	var parts []part
	for w := from; w < to; w++ {
		parts = parts[:0]
		for _, r := range routes {
			parts = m.window(r, w, parts)
		}
		for _, p := range parts {
			ids[p.ID] = true
			k := socket{at(p.Client.IP, p.Client.Port), at(p.Server.IP, p.Server.Port), p.UDP}
			kept := last[k][:0]
			for _, q := range last[k] {
				if p.ID != q.ID && p.start.Before(q.end) && q.start.Before(p.end) {
					require.Fail(t, "the same ports at the same time", "%+v from %v to %v, and %+v from %v to %v", p.Connection, p.start, p.end, q.Connection, q.start, q.end)
				}
				if q.end.After(m.begin(w)) {
					kept = append(kept, q)
				}
			}
			last[k] = append(kept, p)
		}
	}
	return len(ids)
}

func TestNoTwoConnectionsShareTheirPorts(t *testing.T) {
	small := newModel(t, environment(t, 60), Options{})
	require.NotZero(t, ownPorts(t, small, small.routes, 0, 200))
	for seed := range int64(6) {
		t.Run(fmt.Sprint("seed ", seed+1), func(t *testing.T) {
			t.Parallel()
			m := newModel(t, fleet(t, seed+1), Options{})
			require.Greater(t, ownPorts(t, m, m.contended(math.MaxInt), 0, 60), 10_000)
		})
	}
}

// contended returns routes that share the ports of their client with another route: they
// can go to the same address and port. It takes most of them for each protocol.
func (m *Model) contended(most int) []*route {
	byServer := map[socket][]*route{}
	for _, r := range m.routes {
		for _, n := range r.servers {
			if r.reaches(n) {
				k := socket{at(r.client.ip, 0), at(n.ip, r.port), r.udp}
				byServer[k] = append(byServer[k], r)
			}
		}
	}
	n, some := map[string]int{}, map[*route]bool{}
	for _, r := range m.routes {
		for _, s := range r.servers {
			if !r.reaches(s) {
				continue
			}
			others := byServer[socket{at(r.client.ip, 0), at(s.ip, r.port), r.udp}]
			if len(others) > 1 && n[r.protocol] < most {
				n[r.protocol]++
				for _, o := range others {
					some[o] = true
				}
			}
		}
	}
	return slices.DeleteFunc(slices.Clone(m.routes), func(r *route) bool { return !some[r] })
}

// Programs on one machine that use the same server share the ports of the machine, also
// when each of them would take all of them.
func TestBusyProgramsShareTheirPorts(t *testing.T) {
	env := fleet(t, 6)
	for _, perSecond := range []int64{20, 200, 1_000_000} {
		t.Run(fmt.Sprint(perSecond, " a second"), func(t *testing.T) {
			t.Parallel()
			loads := map[Rate]bool{}
			for _, r := range newModel(t, env, Options{}).contended(6) {
				loads[Rate{r.from.MachineID, r.from.Software, perSecond * 1_000_000}] = true
			}
			rates := NewRates()
			rates.Set("a", Always, slices.SortedFunc(maps.Keys(loads), func(a, b Rate) int {
				return compareRate(a, datagen.Endpoint{MachineID: b.MachineID, Software: b.Software})
			}))
			m := newModel(t, env, Options{Rates: rates})
			routes := m.contended(6)
			ownPorts(t, m, routes, 0, 20)
			for _, r := range routes {
				if !r.shape.follows || !r.reaches(r.servers[0]) {
					continue // it has a rate of its own, or its server is on the same machine
				}
				require.NotEmpty(t, m.window(r, 5, m.window(r, 4, m.window(r, 3, nil))), "%s of %v opens nothing", r.protocol, r.from)
			}
		})
	}
}

// A pool whose server comes and goes has attempts, old connections and new ones close
// together.
func TestAPoolThatFillsAgainHasOtherPorts(t *testing.T) {
	env := gateways(t)
	plain := newModel(t, env, Options{})
	for name, ok := range map[string]func(*route) bool{
		"pool":   func(r *route) bool { return r.shape.life == 30*time.Minute },
		"stream": func(r *route) bool { return r.shape.life == always && !r.shape.peer },
		"tunnel": func(r *route) bool { return r.shape.peer },
	} {
		t.Run(name, func(t *testing.T) {
			r := plain.find(t, ok)
			const hours = 5 // the tenth connection of a slot
			var effects []condition.Effect
			for at := start.Add(hours * time.Hour); at.Before(start.Add(hours*time.Hour + 10*time.Minute)); at = at.Add(3700 * time.Millisecond) {
				for _, to := range r.targets {
					effects = append(effects, condition.Effect{Target: datagen.Endpoint{MachineID: to.MachineID}, From: at, Until: at.Add(1700 * time.Millisecond), Absent: true})
				}
			}
			opts, _ := under(effects...)
			m := newModel(t, env, opts)
			same := m.find(t, func(q *route) bool { return q.key == r.key })
			require.Greater(t, ownPorts(t, m, []*route{same}, hours*360-1, hours*360+70), 300)
		})
	}
}

// Asking for the port and the call itself take no longer than one exchange, however slow
// the server is. So nothing goes on for longer than its ports are its own.
func TestASlowCallEndsInTime(t *testing.T) {
	env := environment(t, 200)
	opts, _ := under(condition.Effect{Target: datagen.Endpoint{MachineID: "none"}})
	plain := newModel(t, env, opts)
	var effects []condition.Effect
	for _, r := range plain.routes {
		if r.shape.mapped {
			effects = append(effects, condition.Effect{Target: r.targets[0], From: start.Add(-time.Hour), Rate: datagen.MaxFactor, Latency: datagen.MaxFactor})
		}
	}
	require.NotEmpty(t, effects)
	opts, _ = under(effects...)
	m := newModel(t, env, opts)
	calls := 0
	for w := range int64(200) {
		for _, r := range m.routes {
			if !r.shape.mapped {
				continue
			}
			var asked part
			for _, p := range m.window(r, w, nil) {
				if p.Server.Port == r.port {
					asked = p
					continue
				}
				calls++
				require.LessOrEqual(t, p.end.Sub(asked.start), longest)
			}
		}
	}
	require.Greater(t, calls, 100_000)
}

// A machine that has fewer ports than its programs need gives each some of them, and
// opens no connection without one.
func TestTooFewPorts(t *testing.T) {
	env := fleet(t, 6)
	plain := newModel(t, env, Options{}).contended(6)
	for _, ports := range []int64{16_384, 1000, 100, 20, 1} {
		var loads []Rate
		for _, r := range plain {
			loads = append(loads, Rate{r.from.MachineID, r.from.Software, 100_000_000})
		}
		order := func(a, b Rate) int {
			return compareRate(a, datagen.Endpoint{MachineID: b.MachineID, Software: b.Software})
		}
		slices.SortFunc(loads, order)
		rates := NewRates()
		rates.Set("a", Always, slices.Compact(loads))
		m := newModel(t, env, Options{Rates: rates})
		for _, n := range m.nodes {
			n.ports = ports
		}
		m.givePorts()
		n := ownPorts(t, m, m.contended(6), 0, 20)
		if ports >= 20 {
			require.NotZero(t, n)
		}
		for _, r := range m.contended(6) {
			used := map[uint16]bool{}
			for w := range int64(20) {
				for _, p := range m.window(r, w, nil) {
					if !r.peer {
						used[p.Client.Port] = true
					}
				}
			}
			require.LessOrEqual(t, int64(len(used)), r.ports)
		}
	}
}

// Everyone gives the same ports, in whatever order the routes come.
func TestPortsDoNotDependOnTheOrder(t *testing.T) {
	m := newModel(t, fleet(t, 3), Options{})
	want := map[*route][2]int64{}
	for _, r := range m.routes {
		want[r] = [2]int64{r.firstPort, r.ports}
	}
	slices.Reverse(m.routes)
	m.givePorts()
	for _, r := range m.routes {
		require.Equal(t, want[r], [2]int64{r.firstPort, r.ports})
	}
}

// Two tunnels to one gateway cannot both have its port on both ends.
func TestOnlyOneTunnelHasThePortOfTheServer(t *testing.T) {
	m := newModel(t, gateways(t), Options{})
	r := m.find(t, func(r *route) bool { return r.shape.peer })
	second := &route{
		key: r.key + 1, from: r.from, targets: r.targets, protocol: r.protocol, udp: r.udp, port: r.port, shape: r.shape,
		client: r.client, servers: r.servers, launched: r.launched, clientHook: r.clientHook, peers: r.peers, share: 1, crowd: 1,
	}
	m.routes = []*route{second, r}
	m.givePorts()
	require.Equal(t, 2, ownPorts(t, m, m.routes, 0, 20))
	require.Equal(t, r.port, m.window(r, 0, nil)[0].Client.Port)
}

// A clock that asks more often than an answer can take has more than one port.
func TestAClockThatAsksOften(t *testing.T) {
	env := environment(t, 0)
	r := newModel(t, env, Options{}).find(t, protocol("ntp"))
	r.client.machine.Clock().PollSeconds = 1
	opts, _ := under(condition.Effect{Target: r.targets[0], From: start, Absent: true, Isolated: true})
	m := newModel(t, env, opts)
	same := m.find(t, func(q *route) bool { return q.key == r.key })
	require.Equal(t, 300, ownPorts(t, m, []*route{same}, 0, 30))
	require.EqualValues(t, 60, same.ports)
	same.ports = 0
	require.Empty(t, m.window(same, 0, nil))
}

func TestConnectionsAreWellFormed(t *testing.T) {
	m := newModel(t, environment(t, 60), Options{})
	for _, p := range m.all(-10, 100) {
		require.Equal(t, Connected, p.Outcome)
		require.False(t, p.end.Before(p.start))
		require.LessOrEqual(t, p.end.Sub(p.start), longest)
		require.False(t, p.Start.After(p.start))
		for _, c := range []Count{p.sent, p.received} {
			require.LessOrEqual(t, c.Bytes, c.Packets*mtu, "%+v", p)
			require.GreaterOrEqual(t, c.Bytes, c.Packets*udpHeaders, "%+v", p)
		}
		low := int64(p.route.client.firstPort)
		if !p.route.shape.peer {
			require.GreaterOrEqual(t, int64(p.Client.Port), low)
			require.Less(t, int64(p.Client.Port), low+p.route.client.ports)
		}
	}
}

// A connection that is cut short has moved whole packets.
func TestTheSizesOfACutConnection(t *testing.T) {
	const took = time.Second
	exchange := func(udp bool, request, response int64, after time.Duration) *part {
		p := &part{Connection: &Connection{UDP: udp}, start: start, first: true, last: true}
		p.answer(took, longest, request, response, &phase{latency: one, until: start.Add(after)})
		return p
	}
	ntp := exchange(true, 48, 48, took/2)
	require.True(t, ntp.cut)
	require.Equal(t, [2]Count{{76, 1}, {}}, [2]Count{ntp.sent, ntp.received}, "the answer is one packet, and has not come")
	web := exchange(false, 300, 12_000, 270*time.Millisecond)
	require.Equal(t, Count{60 + 40 + 340 + 40, 4}, web.sent, "with one acknowledgment")
	require.Equal(t, Count{60 + 2*1500, 3}, web.received)
	require.EqualValues(t, 12_000, web.response, "that is what the server had to say")

	for _, udp := range []bool{false, true} {
		header := int64(tcpHeaders)
		if udp {
			header = udpHeaders
		}
		full := mtu - header
		// possible checks c, whose handshake has so many packets, and returns the payload.
		possible := func(c Count, handshake, whole int64) int64 {
			payload := c.Bytes - c.Packets*header
			if !udp {
				payload -= synSize - tcpHeaders
			} else {
				handshake = 0
			}
			require.LessOrEqual(t, payload, (c.Packets-handshake)*full, "%+v", c)
			require.True(t, payload == whole || payload >= 0 && payload%full == 0, "nobody sends half a packet: %d of %d", payload, whole)
			return payload
		}
		for _, request := range []int64{1, 48, full, full + 1, 10 * full} {
			for _, response := range []int64{1, full - 1, 12_000, 1_000_000} {
				uncut := exchange(udp, request, response, 2*took)
				require.False(t, uncut.cut)
				before := &part{}
				for _, after := range []time.Duration{time.Microsecond, took / 100, took / 3, took / 2, took - time.Millisecond, took - time.Microsecond} {
					p := exchange(udp, request, response, after)
					require.True(t, p.cut)
					require.Positive(t, possible(p.sent, 2, request), "the first packet got out")
					require.Less(t, possible(p.received, 1, response), response)
					for _, c := range [][3]Count{{before.sent, p.sent, uncut.sent}, {before.received, p.received, uncut.received}} {
						for i := range 2 {
							require.LessOrEqual(t, c[i].Packets, c[i+1].Packets)
							require.LessOrEqual(t, c[i].Bytes, c[i+1].Bytes)
						}
					}
					before = p
				}
			}
		}
	}
}

// What the counters of a machine have of a connection that goes on fits into its packets.
func TestTheSizesOfAPartOfAConnection(t *testing.T) {
	whole := Count{12_000 + 9*tcpHeaders, 9}
	for ms := range time.Duration(1001) {
		c := whole.share(ms*time.Millisecond, time.Second)
		require.LessOrEqual(t, c.Bytes, c.Packets*mtu, ms)
		require.GreaterOrEqual(t, c.Bytes, c.Packets*tcpHeaders, ms)
	}
	require.Equal(t, whole, whole.share(time.Second, time.Second))
}

// The product of an amount and a time can need more than 64 bits, and the result has to be
// rounded as always.
func TestAPortionDoesNotOverflow(t *testing.T) {
	d := keyed(3)
	for range 10_000 {
		whole := 1 + d.below(int64(time.Minute))
		v, part := d.below(1<<26), d.below(whole+1)
		require.Equal(t, v*part/whole, portion(v, part, whole))

		v = d.below(math.MaxInt64)
		want := new(big.Int).Mul(big.NewInt(v), big.NewInt(part))
		require.Equal(t, want.Div(want, big.NewInt(whole)).Int64(), portion(v, part, whole))
	}
	require.Equal(t, int64(math.MaxInt64), portion(math.MaxInt64, int64(Window), int64(Window)))
}

func TestASumEndsAtItsLimit(t *testing.T) {
	sum := Count{}
	for range 5 {
		before := sum
		sum = sum.plus(Count{1 << 60, 1 << 57})
		require.GreaterOrEqual(t, sum.Bytes, before.Bytes)
		require.GreaterOrEqual(t, sum.Packets, before.Packets)
	}
	require.Equal(t, mostCounted, sum)
	require.Equal(t, mostCounted, mostCounted.plus(mostCounted))
	require.Equal(t, Count{12, 5}, Count{10, 2}.plus(Count{2, 3}))
}

func TestSizesFollowThePublishedOnes(t *testing.T) {
	d := keyed(1)
	const n = 100_000
	at := func(s size, limit int64) float64 {
		below := 0
		for range n {
			if d.size(s) < limit {
				below++
			}
		}
		return float64(below) / n
	}
	require.InDelta(t, 0.5, at(flowSize, 1000), 0.01)
	require.InDelta(t, 0.8, at(flowSize, 10_000), 0.01)
	require.InDelta(t, 0.5, at(flowDuration, 500_000), 0.01)
	require.InDelta(t, 0.8, at(flowDuration, 11_000_000), 0.01)

	mean := func(s size) float64 {
		sum := 0.0
		for range n {
			sum += float64(d.size(s)) / one
		}
		return sum / n
	}
	require.InDelta(t, 1, mean(uneven), 0.05)
	require.InDelta(t, 1, mean(bulk), 0.12)

	body, tail, largest := 0, 0, int64(0)
	for range n {
		o := d.webObject()
		require.Positive(t, o)
		largest = max(largest, o)
		if o < 11_580 {
			body++
		}
		if o > 1_000_000 {
			tail++
		}
	}
	require.InDelta(t, 0.465, float64(body)/n, 0.01)
	require.InDelta(t, 0.07*0.1087, float64(tail)/n, 0.0015, "(133 KB / 1 MB)^1.1 of the tail")
	require.LessOrEqual(t, largest, int64(maxObject))
}

func TestTablesAreTheSameEverywhere(t *testing.T) {
	sum := func(table [257]int64) uint64 {
		var parts []uint64
		for _, v := range table {
			parts = append(parts, uint64(v)) // #nosec G115 -- any bits
		}
		return uint64(keyed(parts...))
	}
	require.Equal(t, [2]uint64{17954833002915793865, 5214227560785177589}, [2]uint64{sum(quantiles), sum(powers)})
}

func TestTheMeanLoadIsTheRate(t *testing.T) {
	m := newModel(t, environment(t, 0), Options{})
	r := m.find(t, protocol("dns"))
	n := 0
	const hours = 200
	for w := range int64(hours * 360) {
		n += len(m.window(r, w, nil))
	}
	require.InEpsilon(t, r.shape.perHour*hours, n, 0.05)
}

func TestTheLoadOfGeneratorsCounts(t *testing.T) {
	env := environment(t, 60)
	plain := newModel(t, env, Options{})
	r := plain.find(t, func(r *route) bool {
		return r.shape.follows && r.from.Software != "" && r.targets[0].Software != "" && r.shape.lasting == 0
	})
	count := func(rate Rate, r *route) int {
		rates := NewRates()
		rates.Set("a", Always, []Rate{rate})
		m := newModel(t, env, Options{Rates: rates})
		n := 0
		same := m.find(t, func(q *route) bool { return q.key == r.key })
		for w := range int64(360) {
			n += len(m.window(same, w, nil))
		}
		return n
	}
	of := func(e datagen.Endpoint, perSecond int64) Rate {
		return Rate{e.MachineID, e.Software, perSecond * 1_000_000}
	}
	require.InEpsilon(t, 5*3600/r.share, count(of(r.from, 5), r), 0.2, "of the client")
	require.InEpsilon(t, 50*3600/r.crowd, count(of(r.targets[0], 50), r), 0.2, "of the server, for one of its clients")
	require.LessOrEqual(t, count(of(r.from, 1e5), r), 360*mostAtOnce, "as many as there are ports")
}

// The rate of a database is divided among its clients. Its replica is none, since the
// changes that it fetches are no requests that a log has.
func TestAReplicaTakesNoPartOfTheRate(t *testing.T) {
	env := environment(t, 200)
	clients, replicas := map[datagen.Endpoint]int64{}, map[datagen.Endpoint]bool{}
	m := newModel(t, env, Options{})
	for r := range m.graph.All() {
		switch {
		case r.Type != datagen.TalksTo || r.Protocol == "":
		case r.From.Software == r.To.Software && r.From.Software != "" && !isWeb(r.Protocol):
			replicas[r.To] = true
		default:
			clients[r.To]++
		}
	}
	replicated := 0
	for _, r := range m.routes {
		if r.shape.follows {
			require.Equal(t, clients[r.targets[0]], r.crowd, r.targets[0])
			if replicas[r.targets[0]] {
				replicated++
			}
		}
	}
	require.NotZero(t, replicated)
}

func TestAClientThatIsDownOpensNothing(t *testing.T) {
	env := environment(t, 60)
	r := newModel(t, env, Options{}).find(t, protocol("dns"))
	from, until := start.Add(5*time.Minute), start.Add(10*time.Minute)
	opts, _ := under(condition.Effect{Target: datagen.Endpoint{MachineID: r.from.MachineID}, From: from, Until: until, Absent: true})
	m := newModel(t, env, opts)
	before := 0
	for _, p := range m.all(0, 100) {
		if p.Client.MachineID == r.from.MachineID {
			require.False(t, p.start.Before(until) && p.end.After(from), "%+v", p.Connection)
			before++
		}
	}
	require.NotZero(t, before)
}

func TestAServerThatIsDownIsMissed(t *testing.T) {
	env := environment(t, 60)
	r := newModel(t, env, Options{}).find(t, func(r *route) bool { return r.shape.lasting > 1 && len(r.targets) == 1 })
	from, until := start.Add(5*time.Minute+3*time.Second), start.Add(10*time.Minute)
	machine := datagen.Endpoint{MachineID: r.targets[0].MachineID}
	for name, tc := range map[string]struct {
		effect condition.Effect
		want   Outcome
	}{
		"stopped software": {condition.Effect{Target: r.targets[0], Absent: true}, Refused},
		"hung software":    {condition.Effect{Target: r.targets[0], Absent: true, Isolated: true}, TimedOut},
		"machine off":      {condition.Effect{Target: machine, Absent: true}, TimedOut},
		"machine cut off":  {condition.Effect{Target: machine, Absent: true, Isolated: true}, TimedOut},
		"without power":    {condition.Effect{Target: machine, PowerLost: true}, TimedOut},
	} {
		t.Run(name, func(t *testing.T) {
			tc.effect.From, tc.effect.Until = from, until
			opts, _ := under(tc.effect)
			m := newModel(t, env, opts)
			same := m.find(t, func(q *route) bool { return q.key == r.key })
			missed, cut, opened := 0, 0, 0
			for w := range int64(100) {
				for _, p := range m.window(same, w, nil) {
					during := !p.start.Before(from) && p.start.Before(until)
					require.Equal(t, during, p.Outcome != Connected, "at %v", p.start)
					switch {
					case during:
						require.Equal(t, tc.want, p.Outcome)
						missed++
					case p.cut:
						require.Equal(t, from, p.end)
						cut++
					case p.first && p.start.Equal(until):
						opened++
					}
				}
			}
			require.Equal(t, 30, missed, "one try in each window")
			require.Equal(t, r.shape.lasting, cut)
			require.Equal(t, r.shape.lasting, opened, "the pool fills again")
		})
	}
}

func TestAfterAFailoverTheStandbyServes(t *testing.T) {
	env := environment(t, 60)
	r := newModel(t, env, Options{}).find(t, func(r *route) bool { return len(r.targets) > 1 && r.shape.lasting > 1 })
	from, until := start.Add(5*time.Minute), start.Add(10*time.Minute)
	opts, set := under(condition.Effect{Target: datagen.Endpoint{MachineID: r.targets[0].MachineID}, From: from, Until: until, Absent: true})
	m := newModel(t, env, opts)
	same := m.find(t, func(q *route) bool { return q.key == r.key })
	check := func(broken bool) {
		seen := map[string]bool{}
		for w := range int64(100) {
			for _, p := range m.window(same, w, nil) {
				require.Equal(t, Connected, p.Outcome)
				want := r.targets[0]
				if broken && !p.start.Before(from) && p.start.Before(until) {
					want = r.targets[1]
				}
				require.Equal(t, want, p.Server.Endpoint, "at %v", p.start)
				seen[want.MachineID] = true
			}
		}
		require.Equal(t, broken, len(seen) == 2)
	}
	check(true)
	set.Replace(nil)
	check(false)
}

// requirement returns what the client needs the first server of r for.
func (m *Model) requirement(t testing.TB, r *route) string {
	t.Helper()
	for d := range m.graph.From(r.from.MachineID, datagen.DependsOn) {
		if d.From == r.from && d.To.MachineID == r.targets[0].MachineID && !d.Standby {
			return d.Requirement
		}
	}
	t.Fatal("no requirement")
	return ""
}

func TestUntilItTurnsAClientDoesNotReachTheStandby(t *testing.T) {
	env := environment(t, 60)
	plain := newModel(t, env, Options{})
	r := plain.find(t, func(r *route) bool { return len(r.targets) > 1 && r.shape.lasting > 1 && r.targets[0].Software != "" })
	link := condition.Link(r.from, plain.requirement(t, r))
	from, turned := start.Add(5*time.Minute), start.Add(5*time.Minute+25*time.Second)
	machine := datagen.Endpoint{MachineID: r.targets[0].MachineID}
	for name, tc := range map[string]struct {
		effect condition.Effect
		want   Outcome
	}{
		"stopped software": {condition.Effect{Target: r.targets[0], Absent: true}, Refused},
		"machine off":      {condition.Effect{Target: machine, Absent: true}, TimedOut},
		"nothing lost":     {condition.Effect{Target: machine, Rate: 1}, Connected}, // another of several servers is
	} {
		t.Run(name, func(t *testing.T) {
			tc.effect.From = from
			opts, _ := under(tc.effect, condition.Effect{Target: link, From: from, Until: turned, Absent: true, Isolated: true})
			m := newModel(t, env, opts)
			same := m.find(t, func(q *route) bool { return q.key == r.key })
			outcomes := map[Outcome]int{}
			for _, p := range m.window(same, 29, m.window(same, 31, m.window(same, 34, nil))) {
				want, outcome := r.targets[0], Connected
				switch {
				case tc.want == Connected || p.start.Before(from):
				case p.start.Before(turned):
					outcome = tc.want
				default:
					want = r.targets[1]
				}
				require.Equal(t, want, p.Server.Endpoint, "at %v", p.start)
				require.Equal(t, outcome, p.Outcome, "at %v", p.start)
				outcomes[p.Outcome]++
			}
			require.NotZero(t, outcomes[Connected])
			require.NotZero(t, outcomes[tc.want])
		})
	}
}

// A program that hangs does next to nothing, but its clients try as often as ever.
func TestClientsKeepTryingAServerThatHangs(t *testing.T) {
	env := environment(t, 60)
	r := newModel(t, env, Options{}).find(t, func(r *route) bool {
		return r.shape.lasting == 0 && !r.shape.clock && len(r.targets) == 1 && r.targets[0].Software != "" && r.shape.follows
	})
	rates := NewRates()
	rates.Set("a", Always, []Rate{{r.from.MachineID, r.from.Software, 5_000_000 * r.share}})
	tries := func(effects ...condition.Effect) (n int) {
		opts, _ := under(append(effects, condition.Effect{})...)
		opts.Rates = rates
		m := newModel(t, env, opts)
		same := m.find(t, func(q *route) bool { return q.key == r.key })
		for w := range int64(100) {
			for _, p := range m.window(same, w, nil) {
				require.Equal(t, len(effects) > 0, p.Outcome == TimedOut)
				n++
			}
		}
		return n
	}
	usual := tries()
	require.NotZero(t, usual)
	require.Equal(t, usual, tries(condition.Effect{Target: r.targets[0], Absent: true, Isolated: true, Rate: 0.001}))
}

// A failed component is no business of the connections, while the machine goes on.
func TestConnectionsOutliveAComponent(t *testing.T) {
	env := environment(t, 60)
	r := newModel(t, env, Options{}).find(t, func(r *route) bool { return r.shape.life == 30*time.Minute })
	from, until := start.Add(5*time.Minute+3*time.Second), start.Add(10*time.Minute)
	var effects []condition.Effect
	for _, id := range []string{r.from.MachineID, r.targets[0].MachineID} {
		on := datagen.Endpoint{MachineID: id}
		effects = append(effects, condition.Effect{Target: on, From: from, Until: until, Component: "eth0", Health: condition.HealthFailed},
			condition.Effect{Target: on, From: from.Add(time.Second), Until: until, Feed: "pdu-a"})
	}
	connections := func(opts Options) (out []string) {
		m := newModel(t, env, opts)
		same := m.find(t, func(q *route) bool { return q.key == r.key })
		for w := range int64(100) {
			for _, p := range m.window(same, w, nil) {
				out = append(out, fmt.Sprint(*p.Connection, p.start, p.end, p.first, p.last, p.cut, p.sent, p.received))
			}
		}
		return out
	}
	opts, _ := under(effects...)
	require.Len(t, newModel(t, env, opts).find(t, func(q *route) bool { return q.key == r.key }).phases(), 5, "with the launch")
	require.Equal(t, connections(Options{}), connections(opts))
}

func TestLastingConnectionsLast(t *testing.T) {
	m := newModel(t, environment(t, 60), Options{})
	r := m.find(t, func(r *route) bool { return r.shape.life == 30*time.Minute })
	begun, ended := map[uint64]time.Time{}, 0
	last := map[uint64]time.Time{}
	for w := range int64(3 * 360) {
		now := map[uint64]bool{}
		for _, p := range m.window(r, w, nil) {
			now[p.ID] = true
			if p.first {
				begun[p.ID] = p.start
				require.Equal(t, p.Start, p.start)
			} else if end, ok := last[p.ID]; ok {
				require.Equal(t, end, p.start, "no gaps")
			}
			if b, ok := begun[p.ID]; ok && p.last && !b.Equal(start) { // those of the launch are shorter
				require.Equal(t, 30*time.Minute, p.end.Sub(b))
				ended++
			}
			last[p.ID] = p.end
		}
		require.GreaterOrEqual(t, len(now), r.shape.lasting)
	}
	require.Greater(t, ended, 30)
	require.NotEmpty(t, slices.Collect(maps.Keys(begun)))
}

// Even a connection that never ends has begun: at the launch, when its ends booted.
// After a failure there is a new one.
func TestAConnectionThatHasAlwaysBeenOpenHasAStart(t *testing.T) {
	env := environment(t, 60)
	usual := newModel(t, env, Options{})
	n := 0
	for _, r := range usual.routes {
		if r.shape.life != always {
			continue
		}
		n++
		require.Empty(t, usual.window(r, -1, nil))
		first, last := usual.window(r, 0, nil)[0], usual.window(r, 1_000_000, nil)[0]
		require.True(t, first.first)
		require.Equal(t, start, first.Start)
		require.Equal(t, first.ID, last.ID, "it is one and the same")
		require.Equal(t, start, last.Start)

		down, up := start.Add(20*time.Minute), start.Add(21*time.Minute)
		opts, _ := under(condition.Effect{Target: r.from, From: down, Until: up, Absent: true})
		m := newModel(t, env, opts)
		same := m.find(t, func(q *route) bool { return q.key == r.key })
		cut := m.window(same, 119, nil)[0]
		require.True(t, cut.cut)
		require.Equal(t, down, cut.end)
		require.Equal(t, start, cut.Start)
		require.Equal(t, up, m.window(same, 126, nil)[0].Start)
	}
	require.Greater(t, n, 5)
}

// An instance whose clock is behind the launch counts from when it joined, and the
// connections are still those that the others see.
func TestAHostCountsFromWhenAClockThatIsBehindJoined(t *testing.T) {
	env := environment(t, 20)
	launched, joined := start.Add(-3*time.Second), start.Add(-8*time.Second)
	behind := newModel(t, env, Options{Launched: launched, Booted: joined})
	right := newModel(t, env, Options{Launched: launched})
	moved := false
	for _, s := range env.Systems {
		h, same := behind.Host(s), right.Host(s)
		for _, d := range []time.Duration{0, time.Second, 4 * time.Second, 5 * time.Second, 6 * time.Second, 2 * time.Minute} {
			got, want := h.At(joined.Add(d)), same.At(joined.Add(d))
			require.Equal(t, joined, got.Boot, "after %s", d)
			require.Equal(t, want.Traffic, got.Traffic, "after %s", d)
			require.Equal(t, want.States, got.States, "after %s", d)
			moved = moved || got.Sent.Packets > 0
		}
	}
	require.True(t, moved)
}

// Nothing has happened before the machines booted, whether that was before or after
// the origin of the windows.
func TestNoConnectionIsOlderThanTheLaunch(t *testing.T) {
	env := environment(t, 20)
	for _, launched := range []time.Time{{}, start.Add(-3 * time.Second), start.Add(42 * time.Second)} {
		m := newModel(t, env, Options{Launched: launched, Now: func() time.Time { return start.Add(2 * time.Minute) }})
		if launched.IsZero() {
			launched = start
		}
		atOnce := 0
		for _, p := range m.all(-20, 20) {
			require.False(t, p.start.Before(launched), "%+v", p.Connection)
			require.False(t, p.Start.Before(launched), "%+v", p.Connection)
			if p.first && p.start.Equal(launched) {
				atOnce++
			}
		}
		require.NotZero(t, atOnce, "the pools fill")
		h := m.Host(env.Systems[0])
		require.Zero(t, h.At(launched.Add(-time.Second)).Traffic)
		require.Equal(t, launched, h.At(launched.Add(time.Minute)).Boot)
	}
}

func TestRPCAsksForThePort(t *testing.T) {
	m := newModel(t, environment(t, 60), Options{})
	var asked *part
	n := 0
	for _, p := range m.all(0, 200) {
		if p.Protocol != "msrpc" {
			continue
		}
		if p.Server.Port == 135 {
			asked = &p
			continue
		}
		require.GreaterOrEqual(t, p.Server.Port, uint16(dynamicPort))
		require.Equal(t, asked.end, p.start)
		require.Equal(t, asked.Server.MachineID, p.Server.MachineID)
		n++
	}
	require.NotZero(t, n)
}

// Two RPC services of a machine have ports of their own, also when the numbers that they
// draw are the same.
func TestRPCServicesHavePortsOfTheirOwn(t *testing.T) {
	const directory, certificates = "NTDS", "CertSvc"
	drawn := func(host, service string) uint64 {
		return keyed(text("system/"+host), text(service)).first() % dynamicPorts
	}
	host := ""
	for i := 0; host == ""; i++ {
		if name := fmt.Sprintf("dc-%d", i); drawn(name, directory) == drawn(name, certificates) {
			host = name
		}
	}
	system := func(name, ip string, services ...string) *datagen.SystemIdentity {
		s := &datagen.SystemIdentity{Hostname: name, Interfaces: []datagen.NetworkInterface{{Name: "eth0", IPv4: ip}}}
		for _, service := range services {
			s.Services = append(s.Services, &datagen.ServiceIdentity{Name: service})
		}
		return s
	}
	env := environment(t, 0)
	env = &datagen.Environment{
		Traffic: env.Traffic,
		Systems: []*datagen.SystemIdentity{system(host, "10.10.1.10", directory, certificates), system("one", "10.10.1.11"), system("two", "10.10.1.12")},
	}
	for _, client := range []string{"system/one", "system/two"} {
		for _, service := range []string{directory, certificates} {
			env.Relationships = append(env.Relationships, &datagen.Relationship{
				Type: datagen.TalksTo, From: datagen.Endpoint{MachineID: client}, To: datagen.Endpoint{MachineID: "system/" + host, Software: service},
				Protocol: "msrpc", Transport: "tcp", Port: 135,
			})
		}
	}
	m := newModel(t, env, Options{})
	ports := map[string]map[uint16]bool{directory: {}, certificates: {}}
	for _, p := range m.all(0, 500) {
		if p.Server.Port != 135 {
			ports[p.Server.Software][p.Server.Port] = true
		}
	}
	require.Len(t, ports[directory], 1, "the same for all clients")
	require.Len(t, ports[certificates], 1, "the same for all clients")
	require.NotEqual(t, ports[directory], ports[certificates])
	require.Equal(t, int64(3), m.Host(env.Systems[0]).At(start.Add(time.Minute)).Listen, "these two, and the one that tells the clients which")
}

// The connections of a fleet lead to one program for each address and port.
func TestNoTwoProgramsListenOnOnePort(t *testing.T) {
	type socket struct {
		to  netip.AddrPort
		udp bool
	}
	moved := 0
	for _, env := range []*datagen.Environment{environment(t, 0), environment(t, 200), gateways(t), fleet(t, 3)} {
		programs := map[socket]datagen.Endpoint{}
		for _, p := range newModel(t, env, Options{}).all(0, 10) {
			if p.Protocol == "msrpc" && p.Server.Port == 135 {
				continue // one service has this port and tells the ports of all the others
			}
			s := socket{at(p.Server.IP, p.Server.Port), p.UDP}
			if other, taken := programs[s]; taken {
				require.Equal(t, other, p.Server.Endpoint, "%v", s)
				continue
			}
			programs[s] = p.Server.Endpoint
			if s.to.Port() == 8443 || s.to.Port() == 8081 {
				moved++
			}
		}
	}
	require.Greater(t, moved, 10)
}

func TestTheClockDecidesWhenAMachineAsksForTheTime(t *testing.T) {
	m := newModel(t, environment(t, 0), Options{})
	r := m.find(t, protocol("ntp"))
	clock := r.client.machine.Clock()
	var got []time.Time
	for w := range int64(6 * 360) {
		for _, p := range m.window(r, w, nil) {
			got = append(got, p.start)
		}
	}
	require.NotEmpty(t, got)
	next := start.Add(-1)
	for _, at := range got {
		next = clock.SyncAfter(next)
		require.True(t, next.Equal(at))
	}
}

func BenchmarkWindow(b *testing.B) {
	m := newModel(b, environment(b, 1000), Options{})
	b.ResetTimer()
	b.ReportMetric(float64(len(m.routes)), "routes")
	var out []part
	for i := range b.N {
		out = out[:0]
		for _, r := range m.routes {
			out = m.window(r, int64(i), out)
		}
	}
	b.ReportMetric(float64(len(out)), "connections")
}

func BenchmarkNew(b *testing.B) {
	env := environment(b, 1000)
	for range b.N {
		newModel(b, env, Options{})
	}
}

// The endpoint mapper is a service of its own. It still answers when another one is down:
// that nobody has registered the service, or the port of one that hangs.
func TestTheEndpointMapperAnswersForAServiceThatIsDown(t *testing.T) {
	env := environment(t, 60)
	r := newModel(t, env, Options{}).find(t, protocol("msrpc"))
	for name, hangs := range map[string]bool{"stopped": false, "hangs": true} {
		t.Run(name, func(t *testing.T) {
			var gone []condition.Effect
			for _, to := range r.targets {
				gone = append(gone, condition.Effect{Target: to, From: start, Absent: true, Isolated: hangs})
			}
			opts, _ := under(gone...)
			m := newModel(t, env, opts)
			same := m.find(t, func(q *route) bool { return q.key == r.key })
			asked, tried := 0, 0
			for w := range int64(720) {
				for _, p := range m.window(same, w, nil) {
					if p.Server.Port == r.port {
						asked++
						require.Equal(t, Connected, p.Outcome)
						require.NotZero(t, p.response)
						continue
					}
					tried++
					require.Equal(t, TimedOut, p.Outcome)
					require.Equal(t, m.dynamic[p.Server.Endpoint], p.Server.Port)
				}
			}
			require.NotZero(t, asked)
			require.Equal(t, map[bool]int{false: 0, true: asked}[hangs], tried)
		})
	}
}

// What happens to the service while a client asks for its port does nothing to that
// connection, which ends only with the machine. The next one meets the new state.
func TestTheEndpointMapperHasItsOwnState(t *testing.T) {
	env := environment(t, 60)
	plain := newModel(t, env, Options{})
	r := plain.find(t, protocol("msrpc"))
	var ask, call part
	for w := int64(0); ask.Connection == nil; w++ {
		if parts := plain.window(r, w, nil); len(parts) > 0 {
			ask, call = parts[0], parts[1]
		}
	}
	during := ask.start.Add(ask.end.Sub(ask.start) / 2)
	hung := condition.Effect{Target: r.targets[0], From: start, Until: during, Absent: true, Isolated: true}
	machine := datagen.Endpoint{MachineID: r.targets[0].MachineID}
	for name, tc := range map[string]struct {
		effects []condition.Effect
		cut     bool
		then    []Outcome
	}{
		"the service stops":            {[]condition.Effect{{Target: r.targets[0], From: during, Absent: true}}, false, nil},
		"the service hangs":            {[]condition.Effect{{Target: r.targets[0], From: during, Absent: true, Isolated: true}}, false, []Outcome{TimedOut}},
		"the service comes back":       {[]condition.Effect{hung}, false, []Outcome{Connected}},
		"the service is slow":          {[]condition.Effect{{Target: r.targets[0], From: start, Latency: 8}}, false, []Outcome{Connected}},
		"the client goes off after it": {[]condition.Effect{{Target: datagen.Endpoint{MachineID: r.from.MachineID}, From: ask.end, Absent: true}}, false, nil},
		"the machine goes off":         {[]condition.Effect{{Target: machine, From: during, Absent: true}}, true, nil},
		"the machine of one that hung": {[]condition.Effect{hung, {Target: machine, From: during, Absent: true}}, true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			opts, _ := under(tc.effects...)
			m := newModel(t, env, opts)
			same := m.find(t, func(q *route) bool { return q.key == r.key })
			parts := m.window(same, m.WindowAt(ask.start), nil)
			require.Equal(t, ask.ID, parts[0].ID)
			require.Equal(t, Connected, parts[0].Outcome)
			require.Equal(t, tc.cut, parts[0].cut)
			end := ask.end
			if tc.cut {
				end = during
			}
			require.Equal(t, end, parts[0].end)
			var then []Outcome
			for _, p := range parts[1:min(2, len(parts))] {
				if p.start.Equal(ask.end) {
					require.Equal(t, call.Server.Port, p.Server.Port)
					then = append(then, p.Outcome)
				}
			}
			require.Equal(t, tc.then, then)
		})
	}
}

// A Samba domain controller has no service of its own for port 135.
func TestSambaIsItsOwnEndpointMapper(t *testing.T) {
	env := environment(t, 60)
	r := newModel(t, env, Options{}).find(t, protocol("msrpc"))
	for _, s := range env.Systems {
		s.OSInfo.Type = datagen.OSLinux
	}
	for name, tc := range map[string]struct {
		hangs bool
		want  Outcome
	}{"stopped": {false, Refused}, "hangs": {true, TimedOut}} {
		t.Run(name, func(t *testing.T) {
			opts, _ := under(condition.Effect{Target: r.targets[0], From: start, Absent: true, Isolated: tc.hangs})
			m := newModel(t, env, opts)
			same := m.find(t, func(q *route) bool { return q.key == r.key })
			n := 0
			for w := range int64(720) {
				for _, p := range m.window(same, w, nil) {
					n++
					require.Equal(t, r.port, p.Server.Port)
					require.Equal(t, tc.want, p.Outcome)
				}
			}
			require.NotZero(t, n)
		})
	}
}

func TestWhatAnAttemptSends(t *testing.T) {
	env := environment(t, 60)
	for name, udp := range map[string]bool{"dns": true, "kerberos": false, "msrpc": false} {
		r := newModel(t, env, Options{}).find(t, protocol(name))
		for _, whole := range []bool{false, true} {
			if name == "msrpc" && !whole {
				continue // see TestTheEndpointMapperAnswersForAServiceThatIsDown
			}
			var gone []condition.Effect
			for _, to := range r.targets {
				if whole {
					to.Software = ""
				}
				gone = append(gone, condition.Effect{Target: to, From: start, Absent: true})
			}
			opts, _ := under(gone...)
			m := newModel(t, env, opts)
			same := m.find(t, func(q *route) bool { return q.key == r.key })
			n := 0
			for w := range int64(720) {
				for _, p := range m.window(same, w, nil) {
					n++
					require.Equal(t, udp, p.UDP)
					require.Equal(t, r.port, p.Server.Port, "nobody tells the port that comes after")
					switch {
					case whole:
						require.Equal(t, TimedOut, p.Outcome)
						require.Equal(t, giveUp, p.end.Sub(p.start))
						require.EqualValues(t, map[bool]int64{true: 1, false: 3}[udp], p.sent.Packets)
						require.Zero(t, p.received)
					case udp:
						require.Equal(t, Refused, p.Outcome)
						require.EqualValues(t, 1, p.sent.Packets)
						require.Zero(t, p.received, "but an ICMP message, which is no part of the flow")
					default:
						require.Equal(t, Refused, p.Outcome)
						require.Equal(t, [2]Count{{60, 1}, {40, 1}}, [2]Count{p.sent, p.received})
					}
				}
			}
			require.NotZero(t, n)
		}
	}
}

func webRoute(r *route) bool { return r.protocol == "https" && r.targets[0].Software != "" }

func TestAConnectionEndsWithItsServer(t *testing.T) {
	env := environment(t, 60)
	plain := newModel(t, env, Options{})
	r := plain.find(t, webRoute)
	var whole *part
	for w := int64(0); whole == nil; w++ {
		for _, p := range plain.window(r, w, nil) {
			if p.end.Sub(p.start) > 10*time.Second && p.sent.Packets > 3 {
				whole = &p
			}
		}
	}
	for _, after := range []time.Duration{time.Microsecond, 5 * time.Second} {
		down := whole.start.Add(after)
		opts, _ := under(condition.Effect{Target: r.targets[0], From: down, Absent: true})
		m := newModel(t, env, opts)
		same := m.find(t, func(q *route) bool { return q.key == r.key })
		found := false
		for _, p := range m.window(same, m.WindowAt(whole.start), nil) {
			if p.ID != whole.ID {
				continue
			}
			found = true
			require.True(t, p.cut)
			require.Equal(t, down, p.end)
			require.NotZero(t, p.sent.Packets, "it did begin")
			require.LessOrEqual(t, p.sent.Bytes, whole.sent.Bytes)
			require.Less(t, p.received.Bytes, whole.received.Bytes)
			flags := uint8(0)
			for _, d := range env.NetworkSystems {
				for _, f := range m.Exporter(d, 1).flow(&p).records {
					flags |= f.TCPFlags
				}
			}
			require.NotZero(t, flags)
			require.Zero(t, flags&flagFIN, "nobody closed it")
		}
		require.True(t, found)
	}
}

func TestASlowAndBusyServer(t *testing.T) {
	env := environment(t, 60)
	r := newModel(t, env, Options{}).find(t, webRoute)
	sum := func(opts Options) (n int, took time.Duration) {
		m := newModel(t, env, opts)
		same := m.find(t, func(q *route) bool { return q.key == r.key })
		for w := range int64(720) {
			for _, p := range m.window(same, w, nil) {
				n, took = n+1, took+p.end.Sub(p.start)
			}
		}
		return n, took / time.Duration(n)
	}
	n, took := sum(Options{})
	opts, _ := under(condition.Effect{Target: r.targets[0], From: start.Add(-time.Hour), Rate: 3, Latency: 2})
	busy, slow := sum(opts)
	require.InEpsilon(t, 3, float64(busy)/float64(n), 0.2)
	require.Greater(t, slow, took*5/4)
}

func TestNewNeedsASoundEnvironment(t *testing.T) {
	require.WithinDuration(t, time.Now(), newModel(t, environment(t, 0), Options{}).Now(), time.Minute)
	env := environment(t, 0)
	nobody := datagen.Endpoint{MachineID: "none"}
	env.Relationships = append(env.Relationships, &datagen.Relationship{Type: datagen.TalksTo, From: nobody, To: nobody})
	_, err := New(env, Options{})
	require.Error(t, err)

	env = environment(t, 0)
	env.Systems[0].Clock = nil
	env.Relationships = append(env.Relationships, &datagen.Relationship{
		Type: datagen.TalksTo, From: datagen.Endpoint{MachineID: "system/" + env.Systems[0].Hostname},
		To: datagen.Endpoint{MachineID: "system/" + env.Systems[1].Hostname}, Protocol: "ntp", Transport: "udp", Port: 123,
	})
	_, err = New(env, Options{})
	require.ErrorContains(t, err, "it has no clock")
}

func TestALargeFleet(t *testing.T) {
	env, err := datagen.GenerateEnvironment(datagen.NewSeedConfig(), &datagen.EnvironmentOpts{
		DomainType: datagen.DomainWindows, SystemCount: 1000, Now: start, Traffic: true, RequiredVendors: []datagen.ApplianceVendor{datagen.VendorPaloAlto},
	})
	require.NoError(t, err)
	m := newModel(t, env, Options{})
	require.Greater(t, len(env.Networks), 4, "this many need more subnets")
	extra := map[string]bool{} // machines in the subnets that were added
	for _, machine := range env.Machines() {
		if i := machine.Address(); i != nil {
			extra[machine.ID] = slices.ContainsFunc(env.Networks[4:], func(n *datagen.NetworkIdentity) bool { return n.ID == i.SubnetID })
		}
	}
	protocols, between := map[string]bool{}, 0
	owner := map[string]string{} // machine by address
	parts := m.all(0, 3)
	for _, p := range parts {
		protocols[p.Protocol] = true
		if extra[p.Client.MachineID] && extra[p.Server.MachineID] {
			between++
		}
		for _, e := range []End{p.Client, p.Server} {
			if id, ok := owner[e.IP.String()]; ok {
				require.Equal(t, id, e.MachineID)
			}
			owner[e.IP.String()] = e.MachineID
		}
		if p.Protocol == "ipsec" {
			require.Equal(t, uint16(4500), p.Client.Port, "both gateways use the same port")
			require.Equal(t, p.Client.Port, p.Server.Port)
		}
	}
	require.True(t, protocols["ipsec"], "%v", protocols)
	tunnel := parts[slices.IndexFunc(parts, func(p part) bool { return p.Protocol == "ipsec" })]
	firewall := m.Exporter(device(t, env, tunnel.Server.MachineID), 1)
	ends := firewall.flow(&tunnel).records
	require.Len(t, ends, 2)
	require.Zero(t, ends[0].OutputIface, "it ends there")
	require.Zero(t, ends[1].InputIface)
	require.NotZero(t, between)
	// Every way leads from the client to the server over switches.
	for _, p := range parts[:2000] {
		way := m.way(&p)
		require.Equal(t, p.Client.MachineID, way[0])
		require.Equal(t, p.Server.MachineID, way[len(way)-1])
		for _, id := range way[1 : len(way)-1] {
			require.Equal(t, datagen.KindNetworkSystem, m.nodes[id].machine.Kind)
		}
		require.Len(t, slices.Compact(slices.Sorted(slices.Values(way))), len(way), "nothing twice")
	}
}

func TestWindowsAreCountedFromTheOrigin(t *testing.T) {
	m := newModel(t, environment(t, 0), Options{})
	for d, want := range map[time.Duration]int64{0: 0, Window - 1: 0, Window: 1, -1: -1, -Window: -1, -Window - 1: -2} {
		require.Equal(t, want, m.WindowAt(start.Add(d)), d)
	}
}

// What a program listens on does not depend on where its clients are.
func TestAProgramListensForClientsOnItsOwnMachine(t *testing.T) {
	m := newModel(t, environment(t, 200), Options{})
	local, remote := 0, 0
	for r := range m.graph.All() {
		if r.Type != datagen.TalksTo || !isWeb(r.Protocol) {
			continue
		}
		protocol, port := m.Listens(r.To)
		require.Equal(t, r.Protocol, protocol, r.To)
		require.EqualValues(t, r.Port, port)
		if m.Requests(r.To) == nil {
			local++
		} else {
			remote++
		}
	}
	require.NotZero(t, local)
	require.NotZero(t, remote)
	protocol, port := m.Listens(datagen.Endpoint{MachineID: "none"})
	require.Empty(t, protocol)
	require.Zero(t, port)
}

func TestAProtocolWithoutAShapeOfItsOwn(t *testing.T) {
	require.Equal(t, other, shapeOf(datagen.Relationship{Protocol: "gopher"}, datagen.Machine{Kind: datagen.KindSystem}))
}

func TestAProgramDividesItsRequestsAmongItsServers(t *testing.T) {
	env := environment(t, 60)
	rates := NewRates()
	m := newModel(t, env, Options{Rates: rates})
	r := m.find(t, func(r *route) bool { return r.shape.follows && r.from.Software != "" })
	rates.Set("a", 0, []Rate{{MachineID: r.from.MachineID, Software: r.from.Software, Micros: 6_000_000}})
	require.EqualValues(t, 60_000_000/r.share, m.load(r, 0))
	r.share = 3
	require.EqualValues(t, 20_000_000, m.load(r, 0))
}

func TestALastingConnectionThatFollowsAnotherHasANewPort(t *testing.T) {
	m := newModel(t, environment(t, 60), Options{})
	r := m.find(t, func(r *route) bool { return r.shape.life == 30*time.Minute && r.reaches(r.servers[0]) })
	ports := map[uint16]uint64{}
	for w := range int64(3 * 360) {
		for _, p := range m.window(r, w, nil) {
			if id, ok := ports[p.Client.Port]; ok {
				require.Equal(t, id, p.ID)
			}
			ports[p.Client.Port] = p.ID
		}
	}
	require.Greater(t, len(ports), 5*r.shape.lasting)
}

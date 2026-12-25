package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envshare"
	"github.com/observiq/blitz/internal/traffic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// recorder keeps every record.
type recorder struct {
	mu      sync.Mutex
	lines   []string
	flows   []embed.FlowRecord
	metrics []embed.MetricPoint
	spans   []embed.Span
}

func (r *recorder) ConsumeLogs(_ context.Context, rs []embed.LogRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range rs {
		r.lines = append(r.lines, l.Message)
	}
	return nil
}

func (r *recorder) ConsumeFlows(_ context.Context, fs []embed.FlowRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flows = append(r.flows, fs...)
	return nil
}

func (r *recorder) ConsumeMetrics(_ context.Context, ps []embed.MetricPoint) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.metrics = append(r.metrics, ps...)
	return nil
}

func (r *recorder) ConsumeTraces(_ context.Context, ss []embed.Span) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spans = append(r.spans, ss...)
	return nil
}

// taken returns what has come so far. The generator goes on.
func (r *recorder) taken() *recorder {
	r.mu.Lock()
	defer r.mu.Unlock()
	return &recorder{lines: slices.Clone(r.lines), flows: slices.Clone(r.flows), metrics: slices.Clone(r.metrics), spans: slices.Clone(r.spans)}
}

// size is how many records there are of any kind.
func (r *recorder) size() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.lines) + len(r.flows) + len(r.metrics) + len(r.spans)
}

// trafficEnvironment has traffic, and suits gens.
func trafficEnvironment(t *testing.T, gens []config.Generator) *datagen.Environment {
	t.Helper()
	seed := int64(39) // whose postgres, traces and nginx have clients elsewhere
	env, err := buildSharedEnvironment(zap.NewNop(), config.EnvironmentConfig{
		DomainName: "corp.example.com",
		SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}, Traffic: config.EnvironmentTraffic{Enabled: true},
	}, gens)
	require.NoError(t, err)
	return overTheWire(t, env) // which has no bindings yet
}

// start runs a generator until the test ends.
func start(t *testing.T, g config.Generator, ordinal int, env *datagen.Environment, conds *Conditions) *recorder {
	t.Helper()
	r := &recorder{}
	mod, err := ForEmbedAt(zap.NewNop(), g, ordinal, EmbedConsumers{LogConsumer: r, MetricConsumer: r, TraceConsumer: r, FlowConsumer: r}, nil, env, conds, embed.TelemetrySettings{})
	require.NoError(t, err)
	require.NoError(t, mod.Start(context.Background()))
	t.Cleanup(func() { require.NoError(t, mod.Stop(context.Background())) })
	return r
}

var (
	accessLine = regexp.MustCompile(`^(\S+) - \S+ \[[^]]+\] "[^"]*" (\d+) (\d+) `)
	loginLine  = regexp.MustCompile(`connection received: host=(\S+) port=(\d+)$`)
)

func TestInstancesTellOfTheSameConnections(t *testing.T) {
	const rate = 2 * time.Millisecond
	flow := config.Generator{Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{Workers: 4, Rate: rate, Seed: 1}}
	nginx := config.Generator{Type: config.GeneratorTypeNginx, Machine: "web", Nginx: config.NginxGeneratorConfig{Workers: 1, Rate: 50 * time.Millisecond}}
	host := config.Generator{Type: config.GeneratorTypeHostMetrics, Machine: "web", HostMetrics: config.HostMetricsGeneratorConfig{Rate: rate, OS: "linux", Scrapers: []string{"network"}, Seed: 1}}
	postgres := config.Generator{Type: config.GeneratorTypePostgres, Postgres: config.PostgresGeneratorConfig{Workers: 1, Rate: rate}}
	traces := config.Generator{Type: config.GeneratorTypeTraces, Traces: config.TracesGeneratorConfig{Workers: 1, Rate: 10 * time.Millisecond, Seed: 1}}
	gens := map[string][]config.Generator{"a": {flow}, "b": {nginx, host, postgres, traces}}
	sent := trafficEnvironment(t, append(gens["a"], gens["b"]...))

	clock := clockwork.NewFakeClockAt(sent.Traffic.Start.Add(time.Hour))
	envs, conds := map[string]*datagen.Environment{}, map[string]*Conditions{}
	for instance, own := range gens {
		env := overTheWire(t, sent)
		require.NoError(t, BindGenerators(env, own))
		c, err := NewConditions(zap.NewNop(), clock, env, nil)
		require.NoError(t, err)
		envs[instance], conds[instance] = env, c
	}
	// Each knows the rates of the other's generators.
	fromB, err := conds["b"].rates.Marshal(0)
	require.NoError(t, err)
	conds["a"].rates.Drop("")
	_, err = conds["a"].rates.Merge(fromB)
	require.NoError(t, err)

	at := map[config.GeneratorType]*recorder{}
	for _, g := range gens["b"] {
		at[g.Type] = start(t, g, 0, envs["b"], conds["b"])
	}
	flows := start(t, flow, 0, envs["a"], conds["a"])
	// What the other devices would send. No single one sees everything.
	var devices []*traffic.Exporter
	for _, d := range envs["a"].NetworkSystems {
		devices = append(devices, conds["a"].traffic.Exporter(d, 1000))
	}
	var seen []embed.FlowRecord
	for range 40 { // two minutes
		clock.Advance(3 * time.Second)
		for _, d := range devices {
			for f, ok := d.Next(); ok; f, ok = d.Next() {
				seen = append(seen, f)
			}
		}
		// The generators send at their rate in real time.
		before := flows.size()
		require.Eventually(t, func() bool { return flows.size() > before+100 }, 10*time.Second, time.Millisecond)
	}

	// Every connection between two machines of the environment, with what its
	// server sent back.
	type tuple struct {
		client, server         string
		clientPort, serverPort uint16
	}
	simulated := map[string]bool{}
	for _, m := range sent.Machines() {
		if i := m.Address(); i != nil {
			simulated[i.IPv4] = true
		}
	}
	answers := map[tuple]uint64{}
	tupleOf := func(f embed.FlowRecord) tuple {
		return tuple{f.DstIP.String(), f.SrcIP.String(), f.DstPort, f.SrcPort}
	}
	for _, f := range seen {
		answers[tupleOf(f)] = max(answers[tupleOf(f)], f.Bytes)
	}
	connections := 0
	for _, f := range flows.taken().flows {
		from, to := f.SrcIP.String(), f.DstIP.String()
		require.Zero(t, f.SamplingRate)
		require.Equal(t, simulated[from], simulated[to], "a made-up flow is with nobody here")
		if simulated[from] {
			require.NotZero(t, answers[tupleOf(f)])
			connections++
		}
	}
	require.NotZero(t, connections)
	address := func(g config.Generator) string { return hostIdentity(envs["b"], g, 0).Interfaces[0].IPv4 }
	number := func(s string) uint64 {
		n, err := strconv.ParseUint(s, 10, 64)
		require.NoError(t, err)
		return n
	}

	t.Run("nginx", func(t *testing.T) {
		sizes := map[string][]uint64{}
		for k, bytes := range answers {
			if k.server == address(nginx) && k.serverPort == 443 {
				sizes[k.client] = append(sizes[k.client], bytes)
			}
		}
		matched, all := 0, 0
		for _, l := range at[config.GeneratorTypeNginx].taken().lines {
			m := accessLine.FindStringSubmatch(l)
			require.NotNil(t, m, l)
			if m[2] == "304" {
				require.Equal(t, "0", m[3])
				continue
			}
			all++
			body := number(m[3])
			if slices.ContainsFunc(sizes[m[1]], func(bytes uint64) bool { return bytes > body && bytes < body*21/20+1000 }) {
				matched++
			}
		}
		require.Greater(t, all, 20)
		require.Greater(t, matched, all*3/4, "the last ones have no flow yet")
	})
	t.Run("postgres", func(t *testing.T) {
		lines := at[config.GeneratorTypePostgres].taken().lines
		clients := map[string]bool{"[local]": true}
		for k := range answers {
			if k.server == address(postgres) && k.serverPort == 5432 {
				clients[k.client] = true
			}
		}
		require.Greater(t, len(clients), 1)
		for _, l := range lines {
			_, rest, _ := strings.Cut(l, "client=")
			client, _, _ := strings.Cut(rest, ",")
			require.True(t, clients[client], l)
			if m := loginLine.FindStringSubmatch(l); m != nil && strings.Contains(l, "[unknown]") {
				require.NotZero(t, answers[tuple{m[1], address(postgres), uint16(number(m[2])), 5432}])
			}
		}
	})
	t.Run("traces", func(t *testing.T) {
		calls, roots := 0, 0
		for _, s := range at[config.GeneratorTypeTraces].taken().spans {
			a := s.Metadata.Attributes
			if port, ok := a["net.sock.host.port"]; ok {
				calls++
				require.NotZero(t, answers[tuple{address(traces), a["net.sock.peer.addr"].(string), uint16(port.(int)), uint16(a["net.peer.port"].(int))}])
			}
			if _, ok := a["net.sock.peer.port"]; ok {
				roots++
				require.True(t, simulated[a["net.sock.peer.addr"].(string)])
			}
		}
		require.NotZero(t, calls)
		require.NotZero(t, roots)
	})
	t.Run("host", func(t *testing.T) {
		points := at[config.GeneratorTypeHostMetrics].taken().metrics
		last := map[string]int64{}
		for _, p := range points {
			if p.Type != embed.MetricTypeCounter {
				require.Equal(t, "system.network.connections", p.Name)
				continue
			}
			k := p.Name + p.Metadata.Attributes["direction"]
			require.GreaterOrEqual(t, *p.IntValue, last[k], k)
			last[k] = *p.IntValue
		}
		var sent int64
		for k, bytes := range answers {
			if k.server == address(host) {
				sent += int64(bytes) // #nosec G115 -- far below 2^63
			}
		}
		require.Greater(t, last["system.network.iotransmit"], sent)
	})
}

// Made-up clients would be unknown to the rest of the environment.
func TestADatabaseThatNobodyUsesHasNoClients(t *testing.T) {
	gens := []config.Generator{{Type: config.GeneratorTypePostgres, Postgres: config.PostgresGeneratorConfig{Workers: 1, Rate: time.Millisecond}}}
	env := overTheWire(t, trafficEnvironment(t, gens)) // which has not worked out its graph yet
	type requirement struct {
		from datagen.Endpoint
		name string
	}
	remote := map[requirement]bool{}
	for _, r := range env.Relationships {
		if r.Protocol == "postgresql" && r.From.MachineID != r.To.MachineID {
			remote[requirement{r.From, r.Requirement}] = true
		}
	}
	env.Relationships = slices.DeleteFunc(env.Relationships, func(r *datagen.Relationship) bool {
		return r.Protocol == "postgresql" && remote[requirement{r.From, r.Requirement}]
	})
	require.NoError(t, BindGenerators(env, gens))
	conds, err := NewConditions(zap.NewNop(), clockwork.NewFakeClockAt(env.Traffic.Start.Add(time.Hour)), env, nil)
	require.NoError(t, err)
	database, ok := conds.speaker(gens[0], 0)
	require.True(t, ok)
	for r := range conds.graph.To(database.MachineID, datagen.TalksTo) {
		require.False(t, r.To == database && r.From.MachineID != database.MachineID, "nobody else uses it")
	}

	log := start(t, gens[0], 0, env, conds)
	require.Eventually(t, func() bool { return log.size() >= 300 }, 10*time.Second, time.Millisecond)
	for _, l := range log.taken().lines {
		require.Contains(t, l, ",client=[local],")
		require.NotRegexp(t, `connection|host[= ]|\d+\.\d+\.\d+\.\d+`, l)
	}
}

func TestWithoutTrafficNothingChanges(t *testing.T) {
	env := hookEnv(t, hookedGenerators(t)["nginx"])
	conds, err := NewConditions(zap.NewNop(), clockwork.NewFakeClock(), env, nil)
	require.NoError(t, err)
	require.Nil(t, conds)
	for _, c := range []*Conditions{nil, {env: env}} {
		for _, g := range hookedGenerators(t) {
			require.Nil(t, c.flows(g, 0))
			require.Nil(t, c.requests(g, 0))
			require.Nil(t, c.sessions(g, 0))
			require.Nil(t, c.hostTraffic(g, 0))
			require.Zero(t, c.programTraffic(g, 0))
		}
		c.ShareRates(context.Background(), zap.NewNop(), nil, "a")
	}
}

// The rates of two entries on one host add up, so each connection is in one of the logs.
func TestEntriesOnOneHostShareItsConnections(t *testing.T) {
	gens := []config.Generator{
		{Type: config.GeneratorTypeNginx, Machine: "web", Nginx: config.NginxGeneratorConfig{Workers: 1, Rate: time.Second}},
		{Type: config.GeneratorTypeNginx, Machine: "web", Nginx: config.NginxGeneratorConfig{Workers: 1, Rate: time.Second}},
		{Type: config.GeneratorTypePostgres, Machine: "db", Postgres: config.PostgresGeneratorConfig{Workers: 1, Rate: time.Second}},
		{Type: config.GeneratorTypePostgres, Machine: "db", Postgres: config.PostgresGeneratorConfig{Workers: 1, Rate: time.Second}},
	}
	env := trafficEnvironment(t, gens)
	require.NoError(t, BindGenerators(env, gens))
	clock := clockwork.NewFakeClockAt(env.Traffic.Start)
	conds, err := NewConditions(zap.NewNop(), clock, env, nil)
	require.NoError(t, err)
	first, second := conds.requests(gens[0], 0), conds.requests(gens[1], 1)
	require.NotNil(t, first)
	seen := map[uint64]bool{}
	for range 600 {
		clock.Advance(time.Second)
		for _, q := range []*traffic.Requests{first, second} {
			if r, again, ok := q.Next(); ok && !again {
				require.False(t, seen[r.ID], "a request is in both")
				seen[r.ID] = true
			}
		}
	}
	require.Greater(t, len(seen), 700, "as many as both logs have lines for, but for what the load varies")
	require.NotNil(t, conds.sessions(gens[2], 0))
	require.Same(t, conds.sessions(gens[2], 0), conds.sessions(gens[3], 1), "nor is a login in both")

	// So do entries that speak for one device, each with its part of the records.
	flows := make([]config.Generator, len(env.NetworkSystems)+1)
	for i := range flows {
		flows[i] = config.Generator{Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{Workers: 1, Rate: time.Second}}
	}
	require.NoError(t, BindGenerators(env, flows))
	entries := map[*datagen.NetworkSystemIdentity][]*traffic.Exporter{}
	for i, g := range flows {
		d := flowExporter(env, g, i)
		entries[d] = append(entries[d], conds.flows(g, i))
	}
	most := 0
	for _, same := range entries {
		for _, x := range same {
			require.Same(t, same[0], x)
			require.InDelta(t, len(same), x.PerSecond(), 1e-9)
		}
		most = max(most, len(same))
	}
	require.Greater(t, most, 1)
	require.Same(t, conds.programTraffic(gens[0], 0).Requests, conds.programTraffic(gens[1], 1).Requests)
}

func TestRatesAreThoseOfThePrograms(t *testing.T) {
	gens := []config.Generator{
		{Type: config.GeneratorTypeNginx, Nginx: config.NginxGeneratorConfig{Workers: 2, Rate: time.Second}},
		{Type: config.GeneratorTypeJSON, JSON: config.JSONGeneratorConfig{Workers: 1, Rate: 100 * time.Millisecond}},
		{Type: config.GeneratorTypeOkta, Okta: config.OktaGeneratorConfig{Workers: 1, Rate: time.Second}},
	}
	env := trafficEnvironment(t, gens)
	require.NoError(t, BindGenerators(env, gens))
	want := map[string]int64{"nginx": 2_000_000, hostIdentity(env, gens[1], 0).Program(): 10_000_000}
	got := map[string]int64{}
	for _, r := range traffic.RatesOf(env) {
		got[r.Software] = r.Micros
	}
	require.Equal(t, want, got)
}

func natsURL(t *testing.T) string {
	t.Helper()
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true})
	require.NoError(t, err)
	srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	require.True(t, srv.ReadyForConnections(10*time.Second))
	return srv.ClientURL()
}

// shareRates loads conds for node, and takes over.
func shareRates(ctx context.Context, conds *Conditions, logger *zap.Logger, node *coordination.Node, instance string) error {
	load := envshare.NewLoad(node)
	conds.ShareRates(ctx, logger, load, instance)
	return load.TakeOver()
}

func TestInstancesShareTheirRates(t *testing.T) {
	url := natsURL(t)
	nginx := func(rate time.Duration) config.Generator {
		return config.Generator{Type: config.GeneratorTypeNginx, Nginx: config.NginxGeneratorConfig{Workers: 1, Rate: rate}}
	}
	sent := trafficEnvironment(t, []config.Generator{nginx(time.Second)})
	clock := clockwork.NewFakeClockAt(sent.Traffic.Start)
	share := func(node *coordination.Node, name string, gens ...config.Generator) (*Conditions, *observer.ObservedLogs) {
		env := overTheWire(t, sent)
		require.NoError(t, BindGenerators(env, gens))
		conds, err := NewConditions(zap.NewNop(), clock, env, nil)
		require.NoError(t, err)
		core, logs := observer.New(zap.WarnLevel)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- shareRates(ctx, conds, zap.New(core), node, name) }()
		if name == "a" && len(node.Snapshot()) == 1 { // the first one waits for others in vain
			require.NoError(t, clock.BlockUntilContext(ctx, 1))
			clock.Advance(ratesSettle)
		}
		require.NoError(t, <-done)
		require.NoError(t, ctx.Err())
		return conds, logs
	}
	join := func(name string, gens ...config.Generator) (*Conditions, *coordination.Node, *observer.ObservedLogs) {
		cfg := config.Coordination{
			Servers: []string{url}, Simulation: "rates", Instance: name, EnvironmentProvider: "a",
			HeartbeatInterval: time.Second, MemberTimeout: 5 * time.Second, StartTimeout: 10 * time.Second,
		}
		nodeCfg, err := cfg.NodeConfig()
		require.NoError(t, err)
		node, err := coordination.New(nodeCfg, coordination.Options{})
		require.NoError(t, err)
		require.NoError(t, node.Start(context.Background()))
		t.Cleanup(func() { require.NoError(t, node.Stop(context.Background())) })
		conds, logs := share(node, name, gens...)
		return conds, node, logs
	}
	known := func(c *Conditions) string {
		data, err := c.rates.Marshal(traffic.Always)
		require.NoError(t, err)
		return string(data)
	}
	same := func(a, b *Conditions) {
		t.Helper()
		if !assert.Eventually(t, func() bool { return known(a) == known(b) }, 10*time.Second, 5*time.Millisecond) {
			t.Fatalf("they differ:\n%s\n%s", known(a), known(b))
		}
	}

	a, nodeA, _ := join("a")
	b, nodeB, _ := join("b", nginx(time.Second))
	same(a, b)
	require.Contains(t, known(a), `"micros_per_second":1000000`)

	// c joins after b has left, and learns b's rates from a.
	require.NoError(t, nodeB.Stop(context.Background()))
	c, nodeC, _ := join("c")
	same(a, c)
	require.Contains(t, known(c), `"b"`)

	// b comes back with the same rates, and then with others.
	clock.Advance(time.Hour)
	b, nodeB, _ = join("b", nginx(time.Second))
	same(b, c)
	require.NotContains(t, known(b), `"micros_per_second":4000000`)
	require.Equal(t, 1, strings.Count(known(b), "nginx"))
	require.NoError(t, nodeB.Stop(context.Background()))
	b, _, _ = join("b", nginx(250*time.Millisecond))
	same(a, b)
	same(b, c)
	require.Contains(t, known(a), `{"from":362,"rates":[{"machine_id":`)
	require.Contains(t, known(a), `"micros_per_second":4000000`)
	require.Contains(t, known(a), `"micros_per_second":1000000`, "the old ones hold until then")

	// One that cannot be read changes nothing, and is reported once.
	require.NoError(t, nodeC.SetState(context.Background(), ratesState, coordination.Payload{Type: ratesType, Version: 9, Data: []byte("{}")}))
	d, _, logs := join("d")
	eventually(t, func() bool { return logs.FilterMessageSnippet("cannot use the generator rates").Len() > 0 })
	same(a, d)
	require.Equal(t, 1, logs.FilterMessageSnippet("cannot use the generator rates").Len())
	require.Equal(t, "c", logs.All()[0].ContextMap()["instance"])

	// An embedding host can load modules again with the node it has.
	before := known(a)
	again, _ := share(nodeA, "a", nginx(125*time.Millisecond))
	same(again, b)
	require.Contains(t, known(b), `"micros_per_second":8000000`)
	require.Contains(t, known(b), `"micros_per_second":4000000`)
	e, _, _ := join("e", nginx(100*time.Millisecond))
	same(again, e)
	same(b, e)
	require.Equal(t, before, known(a), "the earlier load is over")
}

// What others publish while a load takes over from another gets through, and only the
// latest load passes it on.
func TestALaterLoadTakesOverTheRates(t *testing.T) {
	url := natsURL(t)
	gens := func(rate time.Duration) []config.Generator {
		return []config.Generator{{Type: config.GeneratorTypeNginx, Nginx: config.NginxGeneratorConfig{Workers: 1, Rate: rate}}}
	}
	sent := trafficEnvironment(t, gens(time.Second))
	clock := clockwork.NewFakeClockAt(sent.Traffic.Start)
	join := func(instance string) *coordination.Node {
		node, err := coordination.New(coordination.Config{
			Servers: []string{url}, Simulation: "again", Instance: instance,
			HeartbeatInterval: time.Second, MemberTimeout: time.Minute, StartTimeout: 10 * time.Second,
		}, coordination.Options{})
		require.NoError(t, err)
		require.NoError(t, node.Start(context.Background()))
		t.Cleanup(func() { _ = node.Stop(context.Background()) })
		return node
	}
	a, b := join("a"), join("b")
	number := 0
	publish := func(name string) string {
		number++
		instance := fmt.Sprintf("%s%d", name, number)
		require.NoError(t, b.SetState(context.Background(), ratesState, coordination.Payload{
			Type: ratesType, Version: ratesVersion, Data: fmt.Appendf(nil, `{%q:[{"from":3,"rates":[]}]}`, instance)}))
		return instance
	}
	passedOn := func() string {
		for _, s := range a.Snapshot()[0].States {
			if s.Name == ratesState {
				return string(s.Payload.Data)
			}
		}
		return ""
	}
	knows := func(instance string) {
		t.Helper()
		require.Eventually(t, func() bool { return strings.Contains(passedOn(), `"`+instance+`"`) }, 10*time.Second, time.Millisecond)
	}
	publish("before")
	require.Eventually(t, func() bool { return len(a.Snapshot()) == 2 && len(a.Snapshot()[1].States) == 1 }, 10*time.Second, time.Millisecond)

	load := func(rate time.Duration, failure error) *envshare.Load {
		env := overTheWire(t, sent)
		require.NoError(t, BindGenerators(env, gens(rate)))
		conds, err := NewConditions(zap.NewNop(), clock, env, nil)
		require.NoError(t, err)
		l := envshare.NewLoad(a)
		l.Prepare(func() error { return failure })
		conds.ShareRates(context.Background(), zap.NewNop(), l, "a")
		return l
	}
	require.NoError(t, load(time.Second, nil).TakeOver())
	for i := range 20 {
		// One before the rates of the next load are ready, one while it waits, and one
		// while it takes over.
		var failure error
		if i%2 == 1 {
			failure = errors.New("no luck")
		}
		publish("loading")
		next := load(time.Duration(i+2)*time.Second, failure)
		// b forgets the first of these, so only the earlier load has passed it on.
		waiting := publish("waiting")
		knows(waiting)
		knows(publish("waiting"))
		done := make(chan error, 1)
		go func() { done <- next.TakeOver() }()
		// b has only its latest state, so just this one has to arrive.
		latest := publish("taking")
		require.ErrorIs(t, <-done, failure)
		knows(latest)
		require.Contains(t, passedOn(), `"`+waiting+`"`)
		mine := fmt.Sprintf(`"micros_per_second":%d}`, int64(math.Round(1e6/float64(i+2))))
		require.Equal(t, failure == nil, strings.Contains(passedOn(), mine), "%d: %s", i, passedOn())
	}
}

// An instance can come back with another Blitz version while this one runs.
func TestRatesThatCanNoLongerBeReadAreReported(t *testing.T) {
	url := natsURL(t)
	gens := []config.Generator{{Type: config.GeneratorTypeNginx, Nginx: config.NginxGeneratorConfig{Workers: 1, Rate: time.Second}}}
	env := trafficEnvironment(t, gens)
	require.NoError(t, BindGenerators(env, gens))
	node := func(instance string) *coordination.Node {
		n, err := coordination.New(coordination.Config{
			Servers: []string{url}, Simulation: "unreadable", Instance: instance,
			HeartbeatInterval: time.Second, MemberTimeout: time.Minute, StartTimeout: 10 * time.Second,
		}, coordination.Options{})
		require.NoError(t, err)
		require.NoError(t, n.Start(context.Background()))
		t.Cleanup(func() { require.NoError(t, n.Stop(context.Background())) })
		return n
	}
	other := node("b")
	say := func(version uint32, instance string) {
		t.Helper()
		require.NoError(t, other.SetState(context.Background(), ratesState, coordination.Payload{
			Type: ratesType, Version: version, Data: fmt.Appendf(nil, `{%q:[{"from":3,"rates":[]}]}`, instance)}))
	}
	say(ratesVersion, "good0")
	a := node("a")
	require.Eventually(t, func() bool { return len(a.Snapshot()) == 2 && len(a.Snapshot()[1].States) == 1 }, 10*time.Second, time.Millisecond)
	conds, err := NewConditions(zap.NewNop(), clockwork.NewFakeClockAt(env.Traffic.Start), env, nil)
	require.NoError(t, err)
	core, logs := observer.New(zap.WarnLevel)
	require.NoError(t, shareRates(context.Background(), conds, zap.New(core), a, "a"))
	for i := range 3 {
		require.Eventually(t, func() bool {
			data, err := conds.rates.Marshal(traffic.Always)
			return err == nil && strings.Contains(string(data), fmt.Sprintf(`"good%d"`, i))
		}, 10*time.Second, time.Millisecond)
		require.Equal(t, i, logs.Len(), "it can be read")
		say(9, "bad")
		require.Eventually(t, func() bool { return logs.Len() == i+1 }, 10*time.Second, time.Millisecond)
		say(ratesVersion, fmt.Sprintf("good%d", i+1))
	}
}

// An instance waits for the rates that the others know, since its own begin after those
// of its earlier run. It does not wait for ever.
func TestShareRatesWaitsForTheOthers(t *testing.T) {
	gens := []config.Generator{{Type: config.GeneratorTypeNginx, Nginx: config.NginxGeneratorConfig{Workers: 1, Rate: time.Second}}}
	const quiet = 50 * time.Millisecond
	for name, tc := range map[string]struct {
		// end ends the wait of a. c has not told its rates yet, and b has.
		end func(t *testing.T, a, c *coordination.Node, clock *clockwork.FakeClock, stillWaiting, cancel func())
		// all means that a knows the rates of c when it goes on.
		all bool
		err error
	}{
		"heard later": {end: func(t *testing.T, _, c *coordination.Node, _ *clockwork.FakeClock, _, _ func()) {
			require.NoError(t, c.SetState(context.Background(), ratesState, coordination.Payload{
				Type: ratesType, Version: ratesVersion, Data: []byte(`{"c":[{"from":3,"rates":[]}]}`)}))
		}, all: true},
		"never heard": {end: func(_ *testing.T, _, _ *coordination.Node, clock *clockwork.FakeClock, stillWaiting, _ func()) {
			clock.Advance(ratesSettle - 1)
			stillWaiting()
			clock.Advance(1)
		}},
		"canceled": {end: func(_ *testing.T, _, _ *coordination.Node, _ *clockwork.FakeClock, _, cancel func()) { cancel() }},
		"node stopped": {end: func(t *testing.T, a, _ *coordination.Node, _ *clockwork.FakeClock, _, _ func()) {
			require.NoError(t, a.Stop(context.Background()))
		}, err: coordination.ErrNotRunning},
	} {
		t.Run(name, func(t *testing.T) {
			url := natsURL(t)
			join := func(instance string) *coordination.Node {
				node, err := coordination.New(coordination.Config{
					Servers: []string{url}, Simulation: "wait", Instance: instance,
					HeartbeatInterval: time.Second, MemberTimeout: time.Minute, StartTimeout: 10 * time.Second,
				}, coordination.Options{})
				require.NoError(t, err)
				require.NoError(t, node.Start(context.Background()))
				t.Cleanup(func() { _ = node.Stop(context.Background()) })
				return node
			}
			a, b, c := join("a"), join("b"), join("c")
			require.NoError(t, b.SetState(context.Background(), ratesState, coordination.Payload{
				Type: ratesType, Version: ratesVersion, Data: []byte(`{"b":[{"from":3,"rates":[]}]}`)}))
			require.NoError(t, c.SetState(context.Background(), "other", coordination.Payload{Type: ratesType, Version: ratesVersion, Data: []byte("{}")}))
			require.Eventually(t, func() bool {
				members := a.Snapshot()
				return len(members) == 3 && len(members[1].States) == 1 && len(members[2].States) == 1
			}, 10*time.Second, time.Millisecond)

			env := trafficEnvironment(t, gens)
			require.NoError(t, BindGenerators(env, gens))
			clock := clockwork.NewFakeClockAt(env.Traffic.Start)
			conds, err := NewConditions(zap.NewNop(), clock, env, nil)
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- shareRates(ctx, conds, zap.NewNop(), a, "a") }()
			waitCtx, stopWaiting := context.WithTimeout(context.Background(), 20*time.Second)
			defer stopWaiting()
			require.NoError(t, clock.BlockUntilContext(waitCtx, 1), "it has to wait before the clock moves on")
			stillWaiting := func() {
				t.Helper()
				require.Never(t, func() bool { return len(done) > 0 }, quiet, time.Millisecond, "it does not wait for c")
			}
			stillWaiting()
			tc.end(t, a, c, clock, stillWaiting, cancel)
			select {
			case err = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("it still waits")
			}
			require.ErrorIs(t, err, tc.err)
			data, err := conds.rates.Marshal(traffic.Always)
			require.NoError(t, err)
			known := map[string]any{}
			require.NoError(t, json.Unmarshal(data, &known))
			require.Contains(t, known, "a")
			require.Contains(t, known, "b")
			require.Equal(t, tc.all, known["c"] != nil)
		})
	}
}

// The rates of an earlier run of an instance can arrive after it has set its own. They
// hold until its own begin again, and every instance ends up with the same.
func TestRatesOfAnEarlierRunThatComeLate(t *testing.T) {
	type load struct {
		from      int64
		perSecond float64
	}
	// One late load arrives in each window from 361 on. The instance itself has a rate of 1.
	for name, tc := range map[string]struct{ late, want []load }{
		"larger":           {late: []load{{traffic.Always, 9}}, want: []load{{traffic.Always, 9}, {363, 1}}},
		"smaller":          {late: []load{{traffic.Always, 0.5}}, want: []load{{traffic.Always, 1}}},
		"the same":         {late: []load{{traffic.Always, 1}}, want: []load{{traffic.Always, 1}}},
		"from a window on": {late: []load{{358, 0.5}}, want: []load{{traffic.Always, 1}, {358, 0.5}, {363, 1}}},
		"the same at last": {late: []load{{358, 1}, {traffic.Always, 9}}, want: []load{{traffic.Always, 9}, {358, 1}}},
		"one after the other": {
			late: []load{{traffic.Always, 9}, {358, 4}, {363, 5}, {370, 0.5}},
			want: []load{{traffic.Always, 9}, {358, 4}, {363, 5}, {365, 1}, {370, 0.5}, {371, 1}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			url := natsURL(t)
			gens := func(perSecond int) []config.Generator {
				return []config.Generator{{Type: config.GeneratorTypeNginx, Nginx: config.NginxGeneratorConfig{Workers: perSecond, Rate: time.Second}}}
			}
			sent := trafficEnvironment(t, gens(1))
			clock := clockwork.NewFakeClockAt(sent.Traffic.Start.Add(time.Hour)) // window 360
			nodes := map[string]*coordination.Node{}
			tell := func(instance string, rates map[string][]traffic.Load) {
				data, err := json.Marshal(rates)
				require.NoError(t, err)
				require.NoError(t, nodes[instance].SetState(context.Background(), ratesState, coordination.Payload{Type: ratesType, Version: ratesVersion, Data: data}))
			}
			for _, instance := range []string{"a", "b", "c"} {
				node, err := coordination.New(coordination.Config{
					Servers: []string{url}, Simulation: "late", Instance: instance,
					HeartbeatInterval: time.Second, MemberTimeout: time.Minute, StartTimeout: 10 * time.Second,
				}, coordination.Options{})
				require.NoError(t, err)
				require.NoError(t, node.Start(context.Background()))
				t.Cleanup(func() { _ = node.Stop(context.Background()) })
				nodes[instance] = node
				tell(instance, nil) // so that nobody waits for it
			}
			for _, node := range nodes {
				require.Eventually(t, func() bool {
					states := 0
					for _, m := range node.Snapshot() {
						states += len(m.States)
					}
					return states == len(nodes)
				}, 10*time.Second, time.Millisecond)
			}
			start := func(instance string, own []config.Generator) (*Conditions, []traffic.Rate) {
				env := overTheWire(t, sent)
				require.NoError(t, BindGenerators(env, own))
				conds, err := NewConditions(zap.NewNop(), clock, env, nil)
				require.NoError(t, err)
				require.NoError(t, shareRates(context.Background(), conds, zap.NewNop(), nodes[instance], instance))
				return conds, traffic.RatesOf(env)
			}
			c, _ := start("c", nil)
			a, own := start("a", gens(1))
			require.Len(t, own, 1)

			known := func(conds *Conditions) (out map[string][]traffic.Load) {
				data, err := conds.rates.Marshal(traffic.Always)
				require.NoError(t, err)
				require.NoError(t, json.Unmarshal(data, &out))
				return out
			}
			loadsOf := func(loads []load) (out []traffic.Load) {
				for _, l := range loads {
					out = append(out, traffic.Load{From: l.from, Rates: []traffic.Rate{{
						MachineID: own[0].MachineID, Software: own[0].Software, Micros: int64(l.perSecond * 1e6)}}})
				}
				return out
			}
			// timeline is the rate in each window that still matters.
			timeline := func(loads []traffic.Load) (out []int64) {
				for window := int64(355); window < 510; window++ {
					micros := int64(-1)
					for _, l := range loads {
						if l.From <= window {
							micros = l.Rates[0].Micros
						}
					}
					out = append(out, micros)
				}
				return out
			}
			// late has b pass on a load of an earlier run of a. It waits until a and c know
			// it, agree, and have a's own rate at last.
			told := int64(0)
			late := func(l load, a *Conditions, own int64) []int64 {
				t.Helper()
				told++
				tell("b", map[string][]traffic.Load{"a": loadsOf([]load{l}), "b": {{From: told, Rates: []traffic.Rate{}}}})
				var atA, atC []int64
				agree := func() bool {
					knownA, knownC := known(a), known(c)
					for _, k := range []map[string][]traffic.Load{knownA, knownC} {
						if !slices.ContainsFunc(k["b"], func(l traffic.Load) bool { return l.From == told }) {
							return false
						}
					}
					atA, atC = timeline(knownA["a"]), timeline(knownC["a"])
					return slices.Equal(atA, atC) && atA[len(atA)-1] == own
				}
				if !assert.Eventually(t, agree, 5*time.Second, time.Millisecond) {
					t.Fatalf("a: %v\nc: %v", known(a)["a"], known(c)["a"])
				}
				return atA
			}
			quiet := func(conds ...*Conditions) {
				t.Helper()
				var before []map[string][]traffic.Load
				for _, conds := range conds {
					before = append(before, known(conds))
				}
				require.Never(t, func() bool {
					return slices.ContainsFunc(conds, func(c *Conditions) bool {
						return !assert.ObjectsAreEqual(before[slices.Index(conds, c)], known(c))
					})
				}, 50*time.Millisecond, 5*time.Millisecond, "they go on")
			}

			var got []int64
			for _, l := range tc.late {
				clock.Advance(traffic.Window)
				got = late(l, a, 1_000_000)
			}
			require.Equal(t, timeline(loadsOf(tc.want)), got)
			quiet(a, c)
			require.Len(t, known(a)["c"], 1, "c has always had the same rates")

			// Only the last load of the instance does so.
			again, _ := start("a", gens(4))
			before := known(a)
			from := max(362+int64(len(tc.late)), tc.want[len(tc.want)-1].from+1)
			got = late(load{500, 7}, again, 4_000_000)
			require.Equal(t, timeline(loadsOf(append(tc.want, load{from, 4}, load{500, 7}, load{501, 4}))), got)
			quiet(again, c)
			require.Equal(t, before, known(a))
		})
	}
}

// callsDatabase is an environment with a traces generator whose program has its
// database on another machine, and a standby for that when standby is set. It
// returns the servers, the preferred one first.
func callsDatabase(t *testing.T, standby bool) (*datagen.Environment, config.Generator, []datagen.Endpoint) {
	t.Helper()
	g := config.Generator{Type: config.GeneratorTypeTraces, Traces: config.TracesGeneratorConfig{Workers: 1, Rate: time.Second, Seed: 1}}
	for seed := range int64(100) {
		env, err := buildSharedEnvironment(zap.NewNop(), config.EnvironmentConfig{
			SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}, Traffic: config.EnvironmentTraffic{Enabled: true}, Counts: config.EnvironmentCounts{Systems: 40},
		}, []config.Generator{g})
		require.NoError(t, err)
		conds, err := NewConditions(zap.NewNop(), clockwork.NewFakeClockAt(env.Traffic.Start), env, nil)
		require.NoError(t, err)
		e, _ := conds.speaker(g, 0)
		var servers, standbys []datagen.Endpoint
		for r := range conds.graph.From(e.MachineID, datagen.DependsOn) {
			switch {
			case r.From != e || r.Requirement != datagen.RequirementDatabase || r.To.MachineID == e.MachineID:
			case r.Standby:
				standbys = append(standbys, r.To)
			default:
				servers = append(servers, r.To)
			}
		}
		if len(servers) == 1 && len(standbys) > 0 == standby {
			return env, g, append(servers, standbys...)
		}
	}
	t.Fatal("no such environment")
	return nil, g, nil
}

// What stops a server or cuts it off leaves its clients without an answer.
func TestClientsOfAMachineThatLostItsParts(t *testing.T) {
	part := func(id string) *datagen.Failure { return &datagen.Failure{ID: id, Component: id} }
	for name, tc := range map[string]struct {
		failures    []*datagen.Failure
		requirement string // that the machine misses then
	}{
		"both feeds":     {[]*datagen.Failure{{ID: "f", Feeds: []string{"pdu-a", "pdu-b"}}}, datagen.RequirementPower},
		"both supplies":  {[]*datagen.Failure{part("psu-1"), part("psu-2")}, datagen.RequirementPower},
		"both disks":     {[]*datagen.Failure{part("disk-1"), part("disk-2")}, datagen.RequirementComponents},
		"both ports":     {[]*datagen.Failure{part("eth0"), part("eth1")}, datagen.RequirementPort},
		"one of 2 ports": {[]*datagen.Failure{part("eth0")}, ""},
		"one of 2 feeds": {[]*datagen.Failure{{ID: "f", Feeds: []string{"pdu-a"}}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			env, g, servers := callsDatabase(t, false)
			machine := datagen.Endpoint{MachineID: servers[0].MachineID}
			begin := env.Traffic.Start.Add(20 * time.Minute)
			for _, m := range env.Machines() {
				if m.ID == machine.MachineID {
					m.Identity.(*datagen.SystemIdentity).Hardware = &datagen.Hardware{SuppliesNeeded: 1, Components: []datagen.Component{
						{ID: "psu-1", Type: datagen.ComponentPowerSupply, Feed: "pdu-a"}, {ID: "psu-2", Type: datagen.ComponentPowerSupply, Feed: "pdu-b"},
						{ID: "eth0", Type: datagen.ComponentNetwork}, {ID: "eth1", Type: datagen.ComponentNetwork},
						{ID: "disk-1", Type: datagen.ComponentPhysicalDisk}, {ID: "disk-2", Type: datagen.ComponentPhysicalDisk},
					}}
				}
			}
			for _, f := range tc.failures {
				f.Kind, f.State, f.Targets, f.Time, f.Lasts = "part", datagen.FailureDegraded, []datagen.Endpoint{machine}, begin, 10*time.Minute
			}
			env.Failures = tc.failures
			require.NoError(t, datagen.ValidateFailures(env))
			consequences, err := datagen.Consequences(env)
			require.NoError(t, err)
			got := ""
			for _, c := range consequences {
				if c.On == machine {
					got = c.Requirement
				}
			}
			require.Equal(t, tc.requirement, got)

			clock := clockwork.NewFakeClockAt(begin.Add(-time.Minute))
			conds, err := NewConditions(zap.NewNop(), clock, env, EffectsOf(env))
			require.NoError(t, err)
			calls := conds.programTraffic(g, 0).Database
			for _, failing := range []bool{false, true, false} {
				want := traffic.Connected
				if failing && tc.requirement != "" {
					want = traffic.TimedOut
				}
				c, ok := calls.Open(1)
				require.True(t, ok)
				require.Equal(t, want, c.Outcome)
				require.Equal(t, servers[0], c.Server.Endpoint)
				clock.Advance(6 * time.Minute)
			}
		})
	}
}

// The span that fails names the server that failed, and the first that succeeds
// again names the standby.
func TestSpansAndConnectionsAgreeInAFailover(t *testing.T) {
	for name, failure := range map[string]datagen.Failure{
		"crash":   {Kind: datagen.FailureCrash, State: datagen.FailureDown},
		"hang":    {Kind: datagen.FailureHang, State: datagen.FailureUnreachable},
		"machine": {Kind: datagen.FailureMachine, State: datagen.FailureDown},
	} {
		t.Run(name, func(t *testing.T) {
			env, g, servers := callsDatabase(t, true)
			begin := env.Traffic.Start.Add(10 * time.Minute)
			failure.ID, failure.Time, failure.Lasts, failure.Failover = "f", begin, 5*time.Minute, 30*time.Second
			failure.Targets = servers[:1:1]
			if name == "machine" {
				failure.Targets = []datagen.Endpoint{{MachineID: servers[0].MachineID}}
			}
			env.Failures = []*datagen.Failure{&failure}
			clock := clockwork.NewFakeClockAt(begin.Add(-10 * time.Second))
			conds, err := NewConditions(zap.NewNop(), clock, env, EffectsOf(env))
			require.NoError(t, err)
			calls, peers := conds.programTraffic(g, 0).Database, conds.peers(g, 0, datagen.RequirementDatabase)
			seen := map[datagen.Endpoint]map[bool]int{servers[0]: {}, servers[1]: {}}
			for clock.Now().Before(begin.Add(6 * time.Minute)) {
				i, state := peers.At(clock.Now())
				require.Equal(t, state.Absent, peers.StateAt(clock.Now()).Absent)
				c, ok := calls.Open(uint64(clock.Now().Second()))
				require.True(t, ok)
				require.Equal(t, servers[i], c.Server.Endpoint, "at %v", clock.Now())
				require.Equal(t, state.Absent, c.Outcome != traffic.Connected, "at %v", clock.Now())
				seen[servers[i]][state.Absent]++
				clock.Advance(time.Second)
			}
			require.Equal(t, 30, seen[servers[0]][true], "until it has turned")
			require.NotZero(t, seen[servers[0]][false])
			require.NotZero(t, seen[servers[1]][false])
			require.Zero(t, seen[servers[1]][true])
		})
	}
}

// The hardware generator speaks for a machine and not for a program on it.
func TestHardwareReportsAreNoTraffic(t *testing.T) {
	gens := []config.Generator{{Type: config.GeneratorTypeHardware, Hardware: config.HardwareGeneratorConfig{Rate: time.Second}}}
	env := trafficEnvironment(t, gens)
	require.NoError(t, BindGenerators(env, gens))
	require.Empty(t, traffic.RatesOf(env))
}

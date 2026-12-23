package traces

import (
	"context"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/traffic"
	"github.com/observiq/blitz/internal/traffic/traffictest"
	"github.com/stretchr/testify/require"
)

// spansWith runs a generator until it has sent n calls to databases and caches, and
// returns all spans.
func spansWith(t *testing.T, conf Traffic, n int) []embed.Span {
	t.Helper()
	cons := &mockTraceConsumer{}
	cfg := baseCfg(t, cons)
	cfg.Rate, cfg.Seed, cfg.Traffic = time.Millisecond, 1, conf
	g, err := New(cfg)
	require.NoError(t, err)
	require.NoError(t, g.Start(context.Background()))
	t.Cleanup(func() { _ = g.Stop(context.Background()) })
	require.Eventually(t, func() bool { return len(calls(cons.Snapshot())) >= n }, 20*time.Second, 5*time.Millisecond)
	return cons.Snapshot()
}

func calls(spans []embed.Span) (out []map[string]any) {
	for _, s := range spans {
		if a := s.Metadata.Attributes; a["db.system"] != nil {
			out = append(out, a)
		}
	}
	return out
}

func TestCallsGoToServersOfTheEnvironment(t *testing.T) {
	env, model, _, _ := traffictest.New(t, 60)
	graph, err := env.RelationshipGraph()
	require.NoError(t, err)
	systems := map[string]*datagen.SystemIdentity{}
	for _, m := range env.Machines() {
		if s, ok := m.Identity.(*datagen.SystemIdentity); ok {
			systems[m.ID] = s
		}
	}
	standby := map[datagen.Endpoint]bool{}
	for r := range graph.All() {
		standby[r.From] = standby[r.From] || r.Type == datagen.DependsOn && r.Requirement == datagen.RequirementDatabase && r.Standby
	}
	local, remote, alone := false, false, false
	for r := range graph.All() {
		if r.Type != datagen.DependsOn || r.Requirement != datagen.RequirementDatabase || r.Standby {
			continue
		}
		same := r.From.MachineID == r.To.MachineID
		lone := same && !standby[r.From] // then none of its connections goes over the network
		if same && local && (alone || !lone) || !same && remote {
			continue
		}
		local, remote, alone = local || same, remote || !same, alone || lone
		system := map[string]string{"tds": "mssql", "mysql": "mysql", "postgresql": "postgresql"}[r.Protocol]
		for _, a := range calls(spansWith(t, Traffic{Database: model.Calls(r.From, datagen.RequirementDatabase)}, 20)) {
			if a["db.system"] == "redis" {
				require.Equal(t, "cache.internal", a["net.peer.name"], "it has no cache")
				continue
			}
			require.Equal(t, system, a["db.system"])
			require.Equal(t, systems[r.To.MachineID].Hostname, a["net.peer.name"])
			require.Equal(t, r.Port, a["net.peer.port"])
			if same {
				require.NotContains(t, a, "net.sock.peer.addr", "nothing goes over the network")
				continue
			}
			require.Equal(t, systems[r.To.MachineID].Interfaces[0].IPv4, a["net.sock.peer.addr"])
			require.Equal(t, systems[r.From.MachineID].Interfaces[0].IPv4, a["net.sock.host.addr"])
			require.NotZero(t, a["net.sock.host.port"])
		}
	}
	require.True(t, local && remote && alone)
}

func TestACallToAServerThatIsDownHasNoPort(t *testing.T) {
	env, _, _, _ := traffictest.New(t, 60)
	server := traffictest.Server(t, env, "resp")
	graph, err := env.RelationshipGraph()
	require.NoError(t, err)
	var from datagen.Endpoint
	for r := range graph.To(server.MachineID, datagen.DependsOn) {
		if r.To == server && r.From.MachineID != server.MachineID && r.From.Software != server.Software {
			from = r.From
		}
	}
	model, _, _ := traffictest.Of(t, env, condition.Effect{Target: server, From: traffictest.Start.Add(-time.Hour), Absent: true})
	found := 0
	for _, a := range calls(spansWith(t, Traffic{Cache: model.Calls(from, datagen.RequirementCache)}, 20)) {
		if a["db.system"] == "redis" {
			found++
			require.NotContains(t, a, "net.sock.host.port")
		}
	}
	require.NotZero(t, found)
}

func TestARequestComesFromAClientOfTheEnvironment(t *testing.T) {
	env, model, _, clock := traffictest.New(t, 60)
	clock.Advance(time.Minute) // nobody has asked for anything at the launch
	var requests *traffic.Requests
	server := traffictest.Server(t, env, "https")
	requests = model.Requests(server)
	found := 0
	for _, s := range spansWith(t, Traffic{Requests: requests}, 20) {
		if a := s.Metadata.Attributes; s.Kind == embed.SpanKindServer {
			require.Equal(t, "https", a["http.scheme"])
			require.Equal(t, 443, a["net.host.port"])
			require.NotZero(t, a["net.sock.peer.port"])
			require.NotEmpty(t, a["net.sock.peer.addr"])
			found++
		}
	}
	require.NotZero(t, found)
}

// Before anybody has asked, a span has no client. It still names what the program
// listens on.
func TestARequestGoesToTheProgramsOwnPort(t *testing.T) {
	env, model, _, _ := traffictest.New(t, 60)
	server := traffictest.Server(t, env, "http")
	protocol, port := model.Listens(server)
	found := 0
	for _, s := range spansWith(t, Traffic{Requests: model.Requests(server), Protocol: protocol, Port: port}, 20) {
		if a := s.Metadata.Attributes; s.Kind == embed.SpanKindServer {
			require.Equal(t, "http", a["http.scheme"])
			require.Equal(t, 8080, a["net.host.port"])
			require.NotContains(t, a, "net.sock.peer.addr")
			found++
		}
	}
	require.NotZero(t, found)
}

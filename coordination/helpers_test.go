package coordination

import (
	"context"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	coordinationv1 "github.com/observiq/blitz/proto/blitz/coordination/v1"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/protobuf/proto"
)

const (
	waitFor = 10 * time.Second
	tick    = 5 * time.Millisecond
	// quiet is how long a test watches for something that must not happen.
	quiet = 150 * time.Millisecond
)

// startServer runs a real NATS server on a loopback port. A nil edit takes the
// defaults.
func startServer(t *testing.T, edit func(*server.Options)) *server.Server {
	t.Helper()
	opts := &server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true}
	if edit != nil {
		edit(opts)
	}
	srv, err := server.NewServer(opts)
	require.NoError(t, err)
	srv.Start()
	require.True(t, srv.ReadyForConnections(waitFor), "NATS server ready")
	t.Cleanup(func() { stopServer(srv) })
	return srv
}

func stopServer(srv *server.Server) {
	srv.Shutdown()
	srv.WaitForShutdown()
}

// gate is an address that a test keeps while servers behind it come and go. A port that
// a server gives back could go to another program before the next one starts. Without a
// server, the gate hangs up.
type gate struct {
	url    string
	server atomic.Pointer[string] // the address behind the gate
}

func startGate(t *testing.T) *gate {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	g := &gate{url: "nats://" + l.Addr().String()}
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			go g.pass(client)
		}
	}()
	return g
}

func (g *gate) pass(client net.Conn) {
	defer func() { _ = client.Close() }()
	address := g.server.Load()
	if address == nil {
		return
	}
	srv, err := net.Dial("tcp", *address)
	if err != nil {
		return
	}
	defer func() { _ = srv.Close() }()
	go func() {
		_, _ = io.Copy(srv, client)
		_ = srv.Close()
	}()
	_, _ = io.Copy(client, srv)
}

// open starts a server behind the gate, as startServer does.
func (g *gate) open(t *testing.T, edit func(*server.Options)) *server.Server {
	t.Helper()
	srv := startServer(t, edit)
	address := srv.Addr().String()
	g.server.Store(&address)
	return srv
}

// stop ends the server behind the gate.
func (g *gate) stop(srv *server.Server) {
	g.server.Store(nil)
	stopServer(srv)
}

// testConfig has a heartbeat too slow to matter, so a test sees only what the
// protocol sends on its own, or what a fake clock triggers.
func testConfig(url, instance string) Config {
	return Config{
		Servers:           []string{url},
		Simulation:        "sim",
		Instance:          instance,
		HeartbeatInterval: time.Minute,
		MemberTimeout:     3 * time.Minute,
		StartTimeout:      waitFor,
	}
}

// startNode starts a node and stops it when the test ends.
func startNode(t *testing.T, cfg Config, opts Options) *Node {
	t.Helper()
	n, err := New(cfg, opts)
	require.NoError(t, err)
	require.NoError(t, n.Start(context.Background()))
	t.Cleanup(func() { stopNode(t, n) })
	return n
}

func stopNode(t *testing.T, n *Node) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	require.NoError(t, n.Stop(ctx))
}

func observedLogger() (*zap.Logger, *observer.ObservedLogs) {
	core, logs := observer.New(zap.DebugLevel)
	return zap.New(core), logs
}

func instances(n *Node) []string {
	var out []string
	for _, m := range n.Snapshot() {
		out = append(out, m.Instance)
	}
	return out
}

func requireInstances(t *testing.T, n *Node, want ...string) {
	t.Helper()
	require.Eventually(t, func() bool {
		got := instances(n)
		if len(got) != len(want) {
			return false
		}
		for i := range got {
			if got[i] != want[i] {
				return false
			}
		}
		return true
	}, waitFor, tick, "instances %v", want)
}

// member returns the named member, or a zero Member.
func member(n *Node, instance string) Member {
	for _, m := range n.Snapshot() {
		if m.Instance == instance {
			return m
		}
	}
	return Member{}
}

// stateValues maps a member's state names to their data.
func stateValues(m Member) map[string]string {
	out := map[string]string{}
	for _, s := range m.States {
		out[s.Name] = string(s.Payload.Data)
	}
	return out
}

func text(s string) Payload { return Payload{Type: "test.Text", Version: 1, Data: []byte(s)} }

func requireState(t *testing.T, n *Node, instance string, want map[string]string) {
	t.Helper()
	require.Eventually(t, func() bool {
		m := member(n, instance)
		got := stateValues(m)
		if !m.Synced || len(got) != len(want) {
			return false
		}
		for k, v := range want {
			if got[k] != v {
				return false
			}
		}
		return true
	}, waitFor, tick, "%s holds %v of %s", n.cfg.Instance, want, instance)
}

func spanContext(t *testing.T) trace.SpanContext {
	t.Helper()
	ts, err := trace.ParseTraceState("vendor=value")
	require.NoError(t, err)
	return trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{1, 2, 3},
		SpanID:     trace.SpanID{4, 5, 6},
		TraceFlags: trace.FlagsSampled,
		TraceState: ts,
	})
}

// rawPeer speaks the documented wire format through a plain NATS client, so
// the tests pin the format itself and can send what a Node never would.
type rawPeer struct {
	t           *testing.T
	nc          *nats.Conn
	instance    string
	incarnation uint64
}

func newRawPeer(t *testing.T, url, instance string, incarnation uint64) *rawPeer {
	t.Helper()
	nc, err := nats.Connect(url)
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	return &rawPeer{t: t, nc: nc, instance: instance, incarnation: incarnation}
}

func (p *rawPeer) sendRaw(subject string, data []byte) {
	p.t.Helper()
	require.NoError(p.t, p.nc.Publish(subject, data))
	require.NoError(p.t, p.nc.Flush())
}

// encode fills in the peer's identity.
func (p *rawPeer) encode(e *coordinationv1.Envelope) []byte {
	e.ProtocolVersion, e.Instance, e.Incarnation = 1, p.instance, p.incarnation
	b, err := proto.Marshal(e)
	if err != nil {
		panic(err)
	}
	return b
}

func (p *rawPeer) send(subject string, e *coordinationv1.Envelope) {
	p.t.Helper()
	p.sendRaw(subject, p.encode(e))
}

// serve answers requests on a subject. Its callback may still run as the test
// ends, so it does not check for errors.
func (p *rawPeer) serve(subject string, answer func(*coordinationv1.Envelope) []byte) {
	p.t.Helper()
	_, err := p.nc.Subscribe(subject, func(m *nats.Msg) {
		request := &coordinationv1.Envelope{}
		_ = proto.Unmarshal(m.Data, request)
		_ = m.Respond(answer(request))
	})
	require.NoError(p.t, err)
	require.NoError(p.t, p.nc.Flush())
}

func (p *rawPeer) join(revision uint64) {
	p.t.Helper()
	p.send("blitz.sim.member", &coordinationv1.Envelope{Body: &coordinationv1.Envelope_Join{Join: &coordinationv1.Join{Revision: revision}}})
}

func (p *rawPeer) heartbeat(revision uint64) {
	p.t.Helper()
	p.send("blitz.sim.member", &coordinationv1.Envelope{Body: &coordinationv1.Envelope_Heartbeat{Heartbeat: &coordinationv1.Heartbeat{Revision: revision}}})
}

func (p *rawPeer) leave() {
	p.t.Helper()
	p.send("blitz.sim.member", &coordinationv1.Envelope{Body: &coordinationv1.Envelope_Leave{Leave: &coordinationv1.Leave{}}})
}

func wireText(value string) *coordinationv1.Payload {
	return &coordinationv1.Payload{Type: "test.Text", Version: 1, Data: []byte(value)}
}

func (p *rawPeer) state(revision uint64, name, value string) {
	p.t.Helper()
	p.send("blitz.sim.state", &coordinationv1.Envelope{Body: &coordinationv1.Envelope_State{
		State: &coordinationv1.State{Name: name, Revision: revision, Payload: wireText(value)}}})
}

func (p *rawPeer) syncState(to string, revision uint64, name, value string) {
	p.t.Helper()
	p.send("blitz.sim.direct."+to, &coordinationv1.Envelope{Body: &coordinationv1.Envelope_SyncState{SyncState: &coordinationv1.SyncState{
		State: &coordinationv1.State{Name: name, Revision: revision, Payload: wireText(value)}}}})
}

func (p *rawPeer) syncEnd(to string, revision, sum uint64) {
	p.t.Helper()
	p.send("blitz.sim.direct."+to, &coordinationv1.Envelope{Body: &coordinationv1.Envelope_SyncEnd{SyncEnd: &coordinationv1.SyncEnd{Revision: revision, RevisionSum: sum}}})
}

func (p *rawPeer) event(topic string, sequence uint64, value string) {
	p.t.Helper()
	p.send("blitz.sim.event."+topic, &coordinationv1.Envelope{Body: &coordinationv1.Envelope_Event{
		Event: &coordinationv1.Event{Topic: topic, Sequence: sequence, Payload: wireText(value)}}})
}

// wire parses a message a Node sent.
func wire(t *testing.T, m *nats.Msg) *coordinationv1.Envelope {
	t.Helper()
	e := &coordinationv1.Envelope{}
	require.NoError(t, proto.Unmarshal(m.Data, e))
	return e
}

func fakeClock() *clockwork.FakeClock { return clockwork.NewFakeClock() }

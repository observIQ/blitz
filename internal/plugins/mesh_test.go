package plugins

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/pluginhost"
	"github.com/observiq/blitz/internal/plugintest"
	"github.com/observiq/blitz/internal/recordwire"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	patience = 30 * time.Second // how long a test waits for something that must happen
	tick     = 5 * time.Millisecond
)

// fakeMesh is a simulation whose instances the test chooses.
type fakeMesh struct {
	mu       sync.Mutex
	members  []coordination.Member
	watchers []chan struct{}
}

// instance returns a member with the environment that all have, unless digest is
// another one.
func instance(name string, incarnation uint64, digest string) coordination.Member {
	return coordination.Member{Instance: name, Incarnation: incarnation, States: []coordination.State{
		{Name: "environment", Payload: coordination.Payload{Type: "blitz.environment.digest", Version: 1, Data: []byte(digest)}},
	}}
}

func newMesh(others ...coordination.Member) *fakeMesh {
	m := &fakeMesh{}
	m.set(others...)
	return m
}

func (m *fakeMesh) set(others ...coordination.Member) {
	self := instance("self", 1, "same")
	self.Self = true
	m.mu.Lock()
	defer m.mu.Unlock()
	m.members = append(slices.Clone(others), self)
	slices.SortFunc(m.members, func(a, b coordination.Member) int { return strings.Compare(a.Instance, b.Instance) })
	for _, w := range m.watchers {
		select {
		case w <- struct{}{}:
		default:
		}
	}
}

func (m *fakeMesh) Snapshot() []coordination.Member {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.members)
}

func (m *fakeMesh) Watch() (<-chan struct{}, func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w := make(chan struct{}, 1)
	m.watchers = append(m.watchers, w)
	return w, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.watchers = slices.DeleteFunc(m.watchers, func(other chan struct{}) bool { return other == w })
	}
}

// member returns a running instance that has the environment of all.
func member(name string) coordination.Member { return instance(name, 1, "same") }

// journaled is a plugin of a test and its journal.
type journaled struct {
	config.Plugin
	path string
}

func withJournal(t *testing.T, name string, p plugintest.Plugin) journaled {
	t.Helper()
	p.Journal = filepath.Join(t.TempDir(), "journal")
	return journaled{entry(t, name, p), p.Journal}
}

// changes returns what the plugin was told about the environment.
func (j journaled) changes(t *testing.T) []string {
	t.Helper()
	var got []string
	for _, line := range plugintest.Journal(t, j.path) {
		if strings.HasPrefix(line, "initialize") || strings.HasPrefix(line, "environment") {
			got = append(got, line)
		}
	}
	return got
}

func (j journaled) eventually(t *testing.T, want ...string) {
	t.Helper()
	require.Eventually(t, func() bool { return slices.Equal(j.changes(t), want) }, patience, tick, "want %q", want)
}

func first(peers string) string {
	return "initialize seed=7 revision=1 systems=2 config=none instance=self peers=" + peers
}

func change(revision int, peers string) string {
	return fmt.Sprintf("environment revision=%d systems=2 instance=self peers=%s", revision, peers)
}

func runIn(t *testing.T, mesh Mesh, opts Options, entries ...journaled) *Set {
	t.Helper()
	seed := int64(7)
	configs := make([]config.Plugin, len(entries))
	for i, e := range entries {
		configs[i] = e.Plugin
		configs[i].Seed = &seed
	}
	set := launch(t, opts, configs...)
	require.NoError(t, set.Run(t.Context(), environment(), mesh))
	return set
}

func observed() (*zap.Logger, *observer.ObservedLogs) {
	core, logs := observer.New(zapcore.DebugLevel)
	return zap.New(core), logs
}

func TestPluginsLearnOfEveryChange(t *testing.T) {
	mesh := newMesh(member("b"))
	acme, other := withJournal(t, "acme", plugintest.Plugin{}), withJournal(t, "other", plugintest.Plugin{})
	set := runIn(t, mesh, Options{}, acme, other)
	want := []string{first("b")}
	for i, step := range []struct {
		others []coordination.Member
		peers  string
	}{
		{[]coordination.Member{member("b"), member("z"), member("a")}, "a,b,z"},
		{[]coordination.Member{member("a"), member("z")}, "a,z"},
		// It came back before anyone noticed that it was gone.
		{[]coordination.Member{instance("a", 2, "same"), member("z")}, "a,z"},
		{nil, ""},
		{[]coordination.Member{member("b")}, "b"},
	} {
		mesh.set(step.others...)
		want = append(want, change(i+2, step.peers))
		acme.eventually(t, want...)
		other.eventually(t, want...)
	}
	require.NoError(t, set.Stop(t.Context()))
	require.Empty(t, mesh.watchers)
	mesh.set(member("c"))
	require.Never(t, func() bool { return len(acme.changes(t)) != len(want) }, 100*time.Millisecond, tick)
}

// The other instances share states all the time, and some have no environment yet or
// another one.
func TestOnlyWhoSharesTheEnvironmentCounts(t *testing.T) {
	mesh := newMesh()
	acme := withJournal(t, "acme", plugintest.Plugin{})
	runIn(t, mesh, Options{}, acme)
	stranger, waiting := instance("stranger", 1, "another"), coordination.Member{Instance: "waiting", Incarnation: 1}
	mesh.set(stranger)
	mesh.set(stranger, waiting)
	busy := member("b")
	busy.States = append(busy.States, coordination.State{Name: "traffic"})
	mesh.set(busy, stranger)
	acme.eventually(t, first(""), change(2, "b"))
	busy.States = slices.Clone(busy.States)
	busy.States[1].Payload.Data = []byte("more")
	mesh.set(busy, stranger, waiting)
	require.Never(t, func() bool { return len(acme.changes(t)) != 2 }, 200*time.Millisecond, tick)
}

func TestPluginsOfASingleInstance(t *testing.T) {
	acme := withJournal(t, "acme", plugintest.Plugin{})
	runIn(t, nil, Options{}, acme)
	require.Equal(t, []string{"initialize seed=7 revision=1 systems=2 config=none"}, acme.changes(t))
}

// A change during Initialize or Start is not lost.
func TestAChangeWhilePluginsStart(t *testing.T) {
	mesh := &joining{fakeMesh: newMesh()}
	acme := withJournal(t, "acme", plugintest.Plugin{})
	runIn(t, mesh, Options{}, acme)
	// The plugin hears of it when it starts or right after that.
	require.Eventually(t, func() bool {
		got := acme.changes(t)
		return slices.Equal(got, []string{first(""), change(2, "late")}) ||
			slices.Equal(got, []string{strings.Replace(first("late"), "revision=1", "revision=2", 1)})
	}, patience, tick)
}

// joining is a mesh that an instance joins right after the first look at it.
type joining struct {
	*fakeMesh
	once sync.Once
}

func (j *joining) Snapshot() []coordination.Member {
	members := j.fakeMesh.Snapshot()
	j.once.Do(func() { j.set(member("late")) })
	return members
}

func TestAPluginThatHangsHoldsUpNobody(t *testing.T) {
	mesh := newMesh()
	gate := filepath.Join(t.TempDir(), "gate")
	stuck, acme := withJournal(t, "stuck", plugintest.Plugin{Gate: gate}), withJournal(t, "acme", plugintest.Plugin{})
	runIn(t, mesh, Options{}, stuck, acme)
	mesh.set(member("a"))
	stuck.eventually(t, first(""), change(2, "a"))
	mesh.set(member("a"), member("b"))
	acme.eventually(t, first(""), change(2, "a"), change(3, "a,b"))
	mesh.set(member("b"))
	acme.eventually(t, first(""), change(2, "a"), change(3, "a,b"), change(4, "b"))
	require.Len(t, stuck.changes(t), 2)

	require.NoError(t, os.WriteFile(gate, nil, 0o600))
	stuck.eventually(t, first(""), change(2, "a"), change(4, "b"))
}

func TestStopWhileAPluginHangsInAChange(t *testing.T) {
	mesh := newMesh()
	stuck := withJournal(t, "stuck", plugintest.Plugin{Gate: "never"})
	logger, logs := observed()
	set := runIn(t, mesh, Options{Logger: logger}, stuck)
	mesh.set(member("a"))
	stuck.eventually(t, first(""), change(2, "a"))
	began := time.Now()
	require.NoError(t, set.Stop(t.Context()))
	require.Less(t, time.Since(began), 10*time.Second, "it waited for the deadline of the call")
	require.Empty(t, logs.FilterMessage(changeFailed).All())
}

func TestARestartedPluginGetsTheNewest(t *testing.T) {
	clock := clockwork.NewFakeClock()
	logger, logs := observed()
	mesh := newMesh()
	acme := withJournal(t, "acme", plugintest.Plugin{})
	set := runIn(t, mesh, Options{Clock: clock, Logger: logger}, acme)
	p := set.Plugins()[0]
	process, err := os.FindProcess(p.Status().PID)
	require.NoError(t, err)
	require.NoError(t, process.Kill())
	require.Eventually(t, func() bool { return p.Status().State == pluginhost.StateRestarting }, patience, tick)

	mesh.set(member("a"))
	mesh.set(member("a"), member("b"))
	// Both changes may have become one.
	var newest uint64
	require.Eventually(t, func() bool {
		both := logs.FilterMessage(changeDelivered).FilterField(zap.Strings("peer_instances", []string{"a", "b"})).All()
		if len(both) == 1 {
			newest = both[0].ContextMap()["revision"].(uint64)
		}
		return newest != 0
	}, patience, tick)
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	require.NoError(t, clock.BlockUntilContext(ctx, 1))
	clock.Advance(time.Second)
	require.Eventually(t, func() bool { return p.Status().State == pluginhost.StateRunning }, patience, tick)
	again := strings.Replace(first("a,b"), "revision=1", fmt.Sprintf("revision=%d", newest), 1)
	acme.eventually(t, first(""), again)
	mesh.set()
	acme.eventually(t, first(""), again, change(int(newest)+1, ""))
}

func TestAPluginThatFailedForGoodGetsNothing(t *testing.T) {
	logger, logs := observed()
	mesh := newMesh()
	broken, acme := withJournal(t, "broken", plugintest.Plugin{}), withJournal(t, "acme", plugintest.Plugin{})
	set := runIn(t, mesh, Options{Logger: logger, Restart: pluginhost.RestartPolicy{MaxRestarts: -1}}, broken, acme)
	p := set.Plugins()[0]
	process, err := os.FindProcess(p.Status().PID)
	require.NoError(t, err)
	require.NoError(t, process.Kill())
	require.Eventually(t, func() bool { return p.Status().State == pluginhost.StateFailed }, patience, tick)
	mesh.set(member("a"))
	acme.eventually(t, first(""), change(2, "a"))
	require.Len(t, broken.changes(t), 1)
	require.Empty(t, logs.FilterMessage(changeFailed).All())
}

// The last state has to arrive, also when there is no further change after the one
// that failed.
func TestAFailedChangeIsRepeated(t *testing.T) {
	clock := clockwork.NewFakeClock()
	logger, logs := observed()
	mesh := newMesh()
	acme := withJournal(t, "acme", plugintest.Plugin{Stumble: true})
	runIn(t, mesh, Options{Clock: clock, Logger: logger}, acme)
	mesh.set(member("a"))
	require.Eventually(t, func() bool { return logs.FilterMessage(changeFailed).Len() == 1 }, patience, tick)
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	require.NoError(t, clock.BlockUntilContext(ctx, 2)) // the health check and the pause
	clock.Advance(firstPause - 1)
	require.Never(t, func() bool { return len(acme.changes(t)) != 2 }, 50*time.Millisecond, tick)
	clock.Advance(1)
	acme.eventually(t, first(""), change(2, "a"), change(2, "a"))
	require.Eventually(t, func() bool { return logs.FilterMessage(changeDelivered).Len() == 1 }, patience, tick)
	require.Equal(t, 1, logs.FilterMessage(changeFailed).Len())
}

func TestARefusedChangeIsNotRepeated(t *testing.T) {
	clock := clockwork.NewFakeClock()
	logger, logs := observed()
	mesh := newMesh()
	acme := withJournal(t, "acme", plugintest.Plugin{Refuse: map[string]string{"environment": "too many instances"}})
	set := runIn(t, mesh, Options{Clock: clock, Logger: logger}, acme)
	mesh.set(member("a"))
	require.Eventually(t, func() bool { return logs.FilterMessage(changeFailed).Len() == 1 }, patience, tick)
	require.Contains(t, logs.FilterMessage(changeFailed).All()[0].ContextMap()["error"], "too many instances")
	require.Never(t, func() bool { clock.Advance(time.Second); return len(acme.changes(t)) != 2 }, 100*time.Millisecond, tick)
	mesh.set()
	acme.eventually(t, first(""), change(2, "a"), change(3, ""))
	require.Equal(t, pluginhost.StateRunning, set.Plugins()[0].Status().State)
}

func TestIsFinal(t *testing.T) {
	require.True(t, isFinal(fmt.Errorf("x: %w", pluginhost.ErrTooLarge)))
	require.True(t, isFinal(fmt.Errorf("x: %w", status.Error(codes.ResourceExhausted, "over the limit of the plugin"))))
	require.False(t, isFinal(context.DeadlineExceeded))
}

// environments counts the messages with an environment that this process encodes
// for a plugin, by type.
var environments = struct {
	sync.Mutex
	sent map[protoreflect.FullName]int
	all  int
}{sent: map[protoreflect.FullName]int{}}

// countingCodec is the codec of gRPC, and counts.
type countingCodec struct{ encoding.CodecV2 }

func init() { encoding.RegisterCodecV2(countingCodec{encoding.GetCodecV2("proto")}) }

func (c countingCodec) Marshal(v any) (mem.BufferSlice, error) {
	environments.Lock()
	environments.all++
	if m, ok := v.(proto.Message); ok && holdsEnvironment(m.ProtoReflect().Descriptor(), map[protoreflect.FullName]bool{}) {
		environments.sent[m.ProtoReflect().Descriptor().FullName()]++
	}
	environments.Unlock()
	return c.CodecV2.Marshal(v)
}

// holdsEnvironment reports whether a message of this type can have an environment in
// it.
func holdsEnvironment(d protoreflect.MessageDescriptor, seen map[protoreflect.FullName]bool) bool {
	if d.FullName() == (&environmentv1.Environment{}).ProtoReflect().Descriptor().FullName() {
		return true
	}
	if seen[d.FullName()] {
		return false
	}
	seen[d.FullName()] = true
	for i := range d.Fields().Len() {
		if m := d.Fields().Get(i).Message(); m != nil && holdsEnvironment(m, seen) {
			return true
		}
	}
	return false
}

func environmentsSent() (sent map[protoreflect.FullName]int, all int) {
	environments.Lock()
	defer environments.Unlock()
	sent = map[protoreflect.FullName]int{}
	for name, n := range environments.sent {
		sent[name] = n
	}
	return sent, environments.all
}

// The cost of the environment follows from how often it changes, and not from the
// number of records.
func TestEnvironmentIsNotSentWithRecords(t *testing.T) {
	const calls = 300
	thing, log := "type.googleapis.com/acme.v1.Thing", recordwire.LogsURL
	mesh := newMesh()
	acme := withJournal(t, "acme", plugintest.Plugin{
		Records: plugintest.Records{PerTick: 1, TypeURL: thing},
		Sink:    plugintest.Sink{File: filepath.Join(t.TempDir(), "sink")},
		Description: &pluginv1.DescribeResponse{
			Name: "acme", InterfaceVersions: []uint32{1},
			Producer:   &pluginv1.ProducerCapability{TypeUrls: []string{thing}},
			Output:     &pluginv1.OutputCapability{TypeUrls: []string{thing}},
			Translator: &pluginv1.TranslatorCapability{Translations: []*pluginv1.Translation{{FromTypeUrl: thing, ToTypeUrl: log}}},
		},
	})
	before, allBefore := environmentsSent()
	p := runIn(t, mesh, Options{}, acme).Plugins()[0]
	pair := &pluginv1.Translation{FromTypeUrl: thing, ToTypeUrl: log}
	var made []*pluginv1.Record
	keep := func(records []*pluginv1.Record) error { made = records; return nil }
	for i := range calls {
		if i%100 == 50 {
			mesh.set(member(fmt.Sprint("b", i)))
			require.Eventually(t, func() bool { return len(acme.changes(t)) == i/100+2 }, patience, tick)
		}
		require.NoError(t, p.Generate(t.Context(), &pluginv1.GenerateRequest{Purpose: &pluginv1.GenerateRequest_Tick{Tick: &pluginv1.Tick{Index: uint64(i)}}}, keep)) // #nosec G115 -- small
		_, err := p.Consume(t.Context(), &pluginv1.ConsumeRequest{Records: made})
		require.NoError(t, err)
		_, err = p.Consume(t.Context(), &pluginv1.ConsumeRequest{Records: made, Translation: pair})
		require.NoError(t, err)
		require.NoError(t, p.Generate(t.Context(), &pluginv1.GenerateRequest{Purpose: &pluginv1.GenerateRequest_Translation{Translation: pair}}, keep))
	}
	after, all := environmentsSent()
	for name, n := range before {
		if after[name] -= n; after[name] == 0 {
			delete(after, name)
		}
	}
	require.Equal(t, 1, after["blitz.plugin.v1.InitializeRequest"])
	require.Equal(t, 3, after["blitz.plugin.v1.OnEnvironmentChangeRequest"], "one for each change")
	require.Len(t, after, 2, "%v", after)
	require.GreaterOrEqual(t, all-allBefore, 4*calls, "the calls themselves were counted")
}

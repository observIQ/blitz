package bridge

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/pluginhost"
	"github.com/observiq/blitz/internal/push"
	"github.com/observiq/blitz/internal/push/pushtest"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
)

const (
	patience = 20 * time.Second
	tick     = 5 * time.Millisecond
	// envPlugin makes the test binary run as the plugin of this name.
	envPlugin = "TEST_PUSH_PLUGIN"
)

func TestMain(m *testing.M) {
	switch os.Getenv(envPlugin) {
	case "":
		os.Exit(m.Run())
	case "plain":
		blitzplugin.Serve(blitzplugin.Plugin{Name: "plain", Effector: &blitzplugin.Effector{
			Start: func(context.Context) error { return nil }, Stop: func(context.Context) error { return nil },
		}})
	default:
		blitzplugin.Serve(new(framesPlugin).plugin())
	}
}

// framesPlugin speaks the protocol of pushtest.LengthPrefixed. It is written with the SDK
// alone, as somebody else's plugin would be.
type framesPlugin struct {
	config struct {
		// AddressFile is where it writes the address to connect to.
		AddressFile string `json:"address_file"`
		Policy      string `json:"policy"`
	}
	listener net.Listener
	running  sync.WaitGroup
}

func (p *framesPlugin) plugin() blitzplugin.Plugin {
	return blitzplugin.Plugin{
		Name:        "frames",
		Initialize:  func(_ context.Context, req *blitzplugin.InitializeRequest) error { return req.Config.Decode(&p.config) },
		PushAdapter: &blitzplugin.PushAdapter{Encode: p.encode, Start: p.start, Stop: p.stop},
	}
}

func (p *framesPlugin) encode(_ context.Context, record *blitzplugin.Record) ([]byte, error) {
	logs, err := blitzplugin.Unpack[*logspb.ResourceLogs](record)
	if err != nil {
		return nil, err
	}
	body := logs.GetScopeLogs()[0].GetLogRecords()[0].GetBody()
	if body.GetStringValue() == "crash" {
		os.Exit(3)
	}
	return pushtest.PrefixLength(body.GetStringValue()), nil
}

func (p *framesPlugin) start(_ context.Context, clients *blitzplugin.PushClients) error {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	p.listener = l
	p.running.Go(func() {
		for {
			socket, err := l.Accept()
			if err != nil {
				return
			}
			go p.serve(clients, socket)
		}
	})
	// The test must not see half of it.
	if err := os.WriteFile(p.config.AddressFile+".new", []byte(l.Addr().String()), 0o600); err != nil {
		return err
	}
	return os.Rename(p.config.AddressFile+".new", p.config.AddressFile)
}

func (p *framesPlugin) serve(clients *blitzplugin.PushClients, socket net.Conn) {
	defer func() { _ = socket.Close() }()
	greeting := make([]byte, len("frames\n"))
	if _, err := io.ReadFull(socket, greeting); err != nil {
		return
	}
	if _, err := socket.Write(greeting); err != nil {
		return
	}
	ctx, left := context.WithCancel(context.Background())
	go func() {
		defer left()
		_, _ = io.Copy(io.Discard, socket)
	}()
	policy := map[string]blitzplugin.PushPolicy{"drop": blitzplugin.PushDrop(2)}[p.config.Policy]
	_ = clients.Serve(ctx, policy, func(ctx context.Context, frame []byte) error {
		defer context.AfterFunc(ctx, func() { _ = socket.Close() })()
		_, err := socket.Write(frame)
		return err
	})
}

func (p *framesPlugin) stop(context.Context) error {
	err := p.listener.Close()
	p.running.Wait()
	return err
}

// launch runs the test binary as a plugin, under the host of Blitz itself.
func launch(t *testing.T, name string, config map[string]any) *pluginhost.Plugin {
	t.Helper()
	host, err := pluginhost.New(pluginhost.Options{
		Logger: zap.NewNop(), HealthInterval: 10 * time.Millisecond,
		Restart: pluginhost.RestartPolicy{InitialDelay: time.Millisecond},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = host.Stop(context.Background()) })
	self, err := os.Executable()
	require.NoError(t, err)
	// Under -race a process otherwise takes a second longer to exit.
	p, err := host.Launch(t.Context(), pluginhost.Spec{Path: self, Env: []string{envPlugin + "=" + name, "GORACE=atexit_sleep_ms=0"}})
	require.NoError(t, err)
	values, err := structpb.NewStruct(config)
	require.NoError(t, err)
	require.NoError(t, p.Run(t.Context(), &pluginv1.InitializeRequest{
		Config: values, EnvironmentContext: &pluginv1.EnvironmentContext{Environment: plugintest.Environment(), Revision: 1},
	}))
	return p
}

// frames returns an adapter for a frames plugin, which is not started.
func frames(t *testing.T, policy string, logger *zap.Logger) (pushtest.Subject, *pluginhost.Plugin) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "address")
	p := launch(t, "frames", map[string]any{"address_file": file, "policy": policy})
	return pushtest.Subject{
		Adapter: New(Options{Name: p.Name(), Connect: p.Connection, Logger: logger, RetryInterval: tick}),
		Dial: func(ctx context.Context) (pushtest.Client, error) {
			address, err := os.ReadFile(file)
			if err != nil {
				return nil, err
			}
			return pushtest.DialLengthPrefixed(ctx, string(address))
		},
	}, p
}

// TestAPluginKeepsTheContract is the test of every native adapter, for a plugin in a
// process of its own.
func TestAPluginKeepsTheContract(t *testing.T) {
	pushtest.Contract(t, func(t *testing.T) pushtest.Subject {
		s, _ := frames(t, "", nil)
		return s
	})
}

// states follows the connections of a hub.
type states struct {
	mu  sync.Mutex
	all map[*push.Conn]push.State
}

func (s *states) hooks() push.Hooks {
	s.all = map[*push.Conn]push.State{}
	return push.Hooks{OnTransition: func(c *push.Conn, _, to push.State) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.all[c] = to
	}}
}

func (s *states) await(t *testing.T, want ...push.State) {
	t.Helper()
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		left := map[push.State]int{}
		for _, state := range s.all {
			left[state]++
		}
		for _, state := range want {
			left[state]--
		}
		for _, n := range left {
			if n != 0 {
				return false
			}
		}
		return true
	}, patience, tick, "waiting for %v", want)
}

func start(t *testing.T, a push.Adapter, tel embed.TelemetrySettings) (*push.Hub, *states) {
	t.Helper()
	s := &states{}
	hub, err := push.Start(t.Context(), a, push.HubOptions{Hooks: s.hooks(), Telemetry: tel})
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = a.Stop(ctx)
	})
	return hub, s
}

func dial(t *testing.T, s pushtest.Subject) pushtest.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	c, err := s.Dial(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func logs(message string) []embed.LogRecord { return []embed.LogRecord{{Message: message}} }

// TestAPluginThatDiesLosesItsClients has the plugin crash. Its connections and their
// records end, and clients can come again once it is back.
func TestAPluginThatDiesLosesItsClients(t *testing.T) {
	core, seen := observer.New(zapcore.WarnLevel)
	s, p := frames(t, "", zap.New(core))
	hub, conns := start(t, s.Adapter, embed.NopTelemetry())
	c := dial(t, s)
	conns.await(t, push.StateActive)
	require.Error(t, hub.ConsumeLogs(t.Context(), logs("crash")))
	_, err := c.Next()
	require.Error(t, err)
	conns.await(t, push.StateClosed)
	require.Eventually(t, func() bool { return p.Status().Restarts == 1 && p.Status().State == pluginhost.StateRunning }, patience, tick)

	var again pushtest.Client
	require.Eventually(t, func() bool {
		var err error
		again, err = s.Dial(t.Context())
		return err == nil
	}, patience, tick, "the plugin takes no clients after its restart")
	defer func() { _ = again.Close() }()
	conns.await(t, push.StateClosed, push.StateActive)
	require.NoError(t, hub.ConsumeLogs(t.Context(), logs("hello")))
	frame, err := again.Next()
	require.NoError(t, err)
	require.Equal(t, pushtest.PrefixLength("hello"), frame)
	require.NotZero(t, seen.FilterMessage("the push adapter is gone, and its clients with it").Len())
}

// TestAPluginThatIsGoneForGood ends the search for it.
func TestAPluginThatIsGoneForGood(t *testing.T) {
	core, seen := observer.New(zapcore.WarnLevel)
	s, p := frames(t, "", zap.New(core))
	_, conns := start(t, s.Adapter, embed.NopTelemetry())
	dial(t, s)
	conns.await(t, push.StateActive)
	require.NoError(t, p.Stop(t.Context()))
	conns.await(t, push.StateClosed)
	require.Eventually(t, func() bool { return seen.FilterMessage("the push adapter does not come back").Len() == 1 }, patience, tick)
}

// TestThePolicyIsThatOfThePlugin has a client that does not read, and a policy that drops.
func TestThePolicyIsThatOfThePlugin(t *testing.T) {
	core, seen := observer.New(zapcore.WarnLevel)
	s, _ := frames(t, "drop", nil)
	hub, conns := start(t, s.Adapter, embed.TelemetrySettings{Logger: zap.New(core)})
	dial(t, s)
	conns.await(t, push.StateActive)
	large := strings.Repeat("x", 1<<20)
	for range 100 {
		ctx, cancel := context.WithTimeout(t.Context(), patience)
		require.NoError(t, hub.ConsumeLogs(ctx, logs(large)), "the publisher waits")
		cancel()
	}
	dropped := seen.FilterMessage("a push connection missed a record").All()
	require.NotEmpty(t, dropped)
	require.Equal(t, "full", dropped[0].ContextMap()["drop_reason"])
}

// TestARecordWithoutAFrameIsAnError leaves the connection alone.
func TestARecordWithoutAFrameIsAnError(t *testing.T) {
	s, _ := frames(t, "", nil)
	hub, conns := start(t, s.Adapter, embed.NopTelemetry())
	c := dial(t, s)
	conns.await(t, push.StateActive)
	now := time.Now()
	require.ErrorContains(t, hub.ConsumeTraces(t.Context(), []embed.Span{{
		TraceID: strings.Repeat("ab", 16), SpanID: strings.Repeat("cd", 8), Name: "x", StartTime: now, EndTime: now,
	}}), "ResourceSpans")
	require.ErrorContains(t, hub.ConsumeTraces(t.Context(), []embed.Span{{}}), "the trace ID", "it cannot travel to the plugin")
	require.ErrorContains(t, hub.ConsumeFlows(t.Context(), []embed.FlowRecord{{}}), "encode a record")
	require.ErrorContains(t, hub.ConsumeMetrics(t.Context(), []embed.MetricPoint{{Name: "x", Type: embed.MetricTypeGauge, DoubleValue: new(float64)}}), "encode a record")
	require.NoError(t, hub.ConsumeLogs(t.Context(), logs("fine")))
	frame, err := c.Next()
	require.NoError(t, err)
	require.Equal(t, uint32(4), binary.BigEndian.Uint32(frame))
	conns.await(t, push.StateActive)
}

func TestAPluginThatIsNoAdapter(t *testing.T) {
	p := launch(t, "plain", nil)
	_, err := push.Start(t.Context(), New(Options{Name: p.Name(), Connect: p.Connection}), push.HubOptions{})
	require.ErrorIs(t, err, ErrNotAdapter)
}

func TestAPluginThatDoesNotRun(t *testing.T) {
	gone := errors.New("gone")
	_, err := push.Start(t.Context(), New(Options{Connect: func() (grpc.ClientConnInterface, error) { return nil, gone }}), push.HubOptions{})
	require.ErrorIs(t, err, gone)
}

// TestAFailedStart has a plugin that cannot listen, because it cannot say where.
func TestAFailedStart(t *testing.T) {
	p := launch(t, "frames", map[string]any{"address_file": filepath.Join(t.TempDir(), "none", "address")})
	_, err := push.Start(t.Context(), New(Options{Name: p.Name(), Connect: p.Connection}), push.HubOptions{})
	require.ErrorContains(t, err, `start the push adapter "frames"`)
	require.NotErrorIs(t, err, ErrNotAdapter)
}

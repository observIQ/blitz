package blitzplugin_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"github.com/observiq/blitz/internal/pluginhost/handshake"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/protobuf/types/known/emptypb"
)

// The test binary runs itself again as a plugin. This variable tells the copy
// which one to be.
const envTestPlugin = "TEST_PLUGIN"

// Under -race a process otherwise takes a second longer to exit.
const promptExit = "GORACE=atexit_sleep_ms=0"

func TestMain(m *testing.M) {
	switch kind := os.Getenv(envTestPlugin); kind {
	case "":
		os.Exit(m.Run())
	case "child":
		fmt.Println("from a child")
	case "wrong":
		blitzplugin.Serve(blitzplugin.Plugin{Name: "wrong"})
	case "own-logger":
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
		blitzplugin.Serve(processPlugin())
	case "own-log-output":
		log.SetOutput(prefixer{})
		blitzplugin.Serve(processPlugin())
	default:
		blitzplugin.Serve(processPlugin())
		fmt.Println(longLine("after serving"))
	}
}

// prefixer is a destination that an author has chosen for package log.
type prefixer struct{}

func (prefixer) Write(data []byte) (int, error) {
	return fmt.Fprintf(os.Stderr, "mine: %s", data)
}

func longLine(start string) string { return start + strings.Repeat("x", 200_000) }

// processPlugin has every capability. Its configuration has a directory where it
// leaves files, and what should happen in a tick.
func processPlugin() blitzplugin.Plugin {
	var config struct {
		Directory string `json:"directory"`
		Mode      string `json:"mode"`
	}
	path := func(name string) string { return filepath.Join(config.Directory, name) }
	return blitzplugin.Plugin{
		Name: "process",
		Initialize: func(_ context.Context, req *blitzplugin.InitializeRequest) error {
			return req.Config.Decode(&config)
		},
		Producer: &blitzplugin.Producer{
			Produces: []string{stringType},
			Produce: func(ctx context.Context, tick *blitzplugin.Tick, emit blitzplugin.Emit) error {
				switch config.Mode {
				case "print":
					if err := printEverywhere(); err != nil {
						return err
					}
				case "panic":
					if tick.Index == 0 {
						panic("no such door")
					}
				case "crash": // Once, at the second tick.
					if _, err := os.Stat(path("crashed")); err != nil && tick.Index == 1 {
						_ = os.WriteFile(path("crashed"), nil, 0o600)
						fmt.Fprintln(rawStderr, "boom")
						os.Exit(3)
					}
				case "wait":
					if err := os.WriteFile(path("entered"), nil, 0o600); err != nil {
						return err
					}
					<-ctx.Done()
					return os.WriteFile(path("canceled"), nil, 0o600)
				case "hang":
					if err := os.WriteFile(path("entered"), nil, 0o600); err != nil {
						return err
					}
					select {}
				}
				return emit(stringRecord(blitzplugin.Choice(tick.Random, tick.Snapshot.Systems()).GetHostname()), nil)
			},
		},
		Output: output(func(_ context.Context, batch *blitzplugin.Batch) error {
			var all []byte
			for _, record := range batch.Records {
				all = append(all, record.GetPayload().GetValue()...)
			}
			return os.WriteFile(path("delivered"), all, 0o600)
		}),
		Translator: &blitzplugin.Translator{
			Translates: []blitzplugin.Translation{{From: int64Type, To: stringType}},
			Translate: func(_ context.Context, batch *blitzplugin.Batch, emit blitzplugin.Emit) error {
				return emit(stringRecord(fmt.Sprint(len(batch.Records))), nil)
			},
		},
		Effector: &blitzplugin.Effector{
			Start: func(context.Context) error { return os.WriteFile(path("running"), nil, 0o600) },
			Stop: func(context.Context) error {
				slog.Info("stopping")
				return os.Remove(path("running"))
			},
		},
		DatagenProvider: &blitzplugin.DatagenProvider{
			Contributes: []blitzplugin.Claim{blitzplugin.AddClaim("environment.users")},
			Contribute: func(context.Context, *blitzplugin.ContributeRequest) (*blitzplugin.Contribution, error) {
				return &blitzplugin.Contribution{Environment: &environmentv1.Environment{
					Users: []*environmentv1.User{{Username: "svc-pump"}},
				}}, nil
			},
		},
	}
}

func printEverywhere() error {
	fmt.Println("from fmt")
	fmt.Println(longLine("long "))
	fmt.Fprintln(os.Stderr, "from stderr")
	slog.Warn("from slog", "door", 7)
	slog.Debug("too much detail")
	log.Print("from log")
	for _, line := range []string{"from the descriptor", longLine("long descriptor ")} {
		if _, err := fmt.Fprintln(rawStdout, line); err != nil {
			return err
		}
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	for _, stdout := range []*os.File{os.Stdout, rawStdout} {
		child := exec.Command(self)
		child.Env = append(os.Environ(), envTestPlugin+"=child")
		child.Stdout = stdout
		if err := child.Run(); err != nil {
			return err
		}
	}
	return nil
}

// buffer is a bytes.Buffer for several goroutines.
type buffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *buffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(data)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}

// spawned is a plugin in a process of its own, under go-plugin's client.
type spawned struct {
	*plugintest.Host
	cmd       *exec.Cmd
	client    *goplugin.Client
	conn      *grpc.ClientConn
	directory string
	log       buffer // go-plugin's own, with the level of each line

	stdout, syncedStderr buffer // what comes over gRPC
	stderr               buffer // what the process writes itself
}

// spawn starts a plugin. When the test ends, neither the process, a goroutine nor
// the socket may be left.
func spawn(t *testing.T, kind string) *spawned {
	t.Helper()
	before := runtime.NumGoroutine()
	p := start(t, kind)
	protocol, err := p.client.Client()
	require.NoError(t, err)
	require.NoError(t, protocol.Ping())
	p.conn = protocol.(*goplugin.GRPCClient).Conn
	p.Host = plugintest.NewHost(t, p.conn)
	t.Cleanup(func() {
		p.client.Kill()
		assert.True(t, p.client.Exited())
		// The condition itself runs in one more.
		assert.Eventually(t, func() bool { return runtime.NumGoroutine() <= before+1 }, patience, tick, "goroutines are left")
		if t.Failed() {
			stacks := make([]byte, 1<<20)
			t.Logf("%s\nlog of the plugin:\n%.20000s", stacks[:runtime.Stack(stacks, true)], p.log.String())
		}
	})
	return p
}

// start prepares a plugin that go-plugin has not started yet.
func start(t *testing.T, kind string) *spawned {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	// Not t.TempDir, whose long name may not fit in the address of a socket.
	sockets, err := os.MkdirTemp("", "blitz")
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, os.Remove(sockets), "the socket is left")
	})
	p := &spawned{cmd: exec.Command(self), directory: t.TempDir()}
	p.cmd.Env = append(os.Environ(), envTestPlugin+"="+kind, promptExit, goplugin.EnvUnixSocketDir+"="+sockets)
	p.client = goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig:  handshake.Config(),
		Plugins:          goplugin.PluginSet{},
		Cmd:              p.cmd,
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		SyncStdout:       &p.stdout,
		SyncStderr:       &p.syncedStderr,
		Stderr:           &p.stderr,
		Logger:           hclog.New(&hclog.LoggerOptions{Level: hclog.Debug, Output: &p.log, JSONFormat: true}),
		StartTimeout:     patience,
	})
	return p
}

func (p *spawned) initialize(t *testing.T, mode string) {
	t.Helper()
	require.NoError(t, p.Initialize(map[string]any{"directory": p.directory, "mode": mode}))
}

func (p *spawned) has(name string) bool {
	_, err := os.Stat(filepath.Join(p.directory, name))
	return err == nil
}

// assertExit checks that the process ends by itself and without an error. An
// error would also be a data race, which gives another exit status.
func (p *spawned) assertExit(t *testing.T) {
	t.Helper()
	require.Eventually(t, p.client.Exited, patience, tick)
	assert.Zerof(t, p.cmd.ProcessState.ExitCode(), "%.20000s", p.stderr.String())
}

// levelOf returns the level of a line in the log.
func (p *spawned) levelOf(message string) string {
	for _, line := range strings.Split(p.log.String(), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["@message"] == message {
			return fmt.Sprint(entry["@level"])
		}
	}
	return ""
}

func TestProcessServesEveryCapability(t *testing.T) {
	p := spawn(t, "serve")
	description, err := p.Client.Describe(t.Context(), &pluginv1.DescribeRequest{})
	require.NoError(t, err)
	assert.Equal(t, "process", description.GetName())
	assert.Equal(t, []uint32{1}, description.GetInterfaceVersions())

	contribution, err := p.Contribute(&pluginv1.ContributeRequest{Grants: []*pluginv1.SurfaceGrant{
		{Surface: "environment.users", Mode: blitzplugin.ModeAdd},
	}})
	require.NoError(t, err)
	assert.Equal(t, "svc-pump", contribution.GetEnvironment().GetUsers()[0].GetUsername())

	p.Context.Environment.Domain.Name = strings.Repeat("a", 5<<20) // More than gRPC takes by default.
	p.initialize(t, "")
	require.NoError(t, p.Start())
	assert.True(t, p.has("running"))
	records, err := p.Produce(3)
	require.NoError(t, err)
	want := blitzplugin.Choice(blitzplugin.DeriveRandom(p.Seed, 3), p.Context.GetEnvironment().GetSystems()).GetHostname()
	assert.Equal(t, []string{want}, values(t, records))
	p.Context.Environment.Systems = p.Context.Environment.Systems[2:]
	require.NoError(t, p.ChangeEnvironment())
	records, err = p.Produce(4)
	require.NoError(t, err)
	assert.Equal(t, []string{"ws-01"}, values(t, records))

	record := stringRecord("a")
	rejected, err := p.Deliver(record, record)
	require.NoError(t, err)
	assert.Empty(t, rejected)
	delivered, err := os.ReadFile(filepath.Join(p.directory, "delivered"))
	require.NoError(t, err)
	assert.Equal(t, bytes.Repeat(record.GetPayload().GetValue(), 2), delivered)
	results, err := p.Translate(blitzplugin.Translation{From: int64Type, To: stringType}, record, record, record)
	require.NoError(t, err)
	assert.Equal(t, []string{"3"}, values(t, results))

	require.NoError(t, p.Stop())
	assert.False(t, p.has("running"))
	p.client.Kill()
	p.assertExit(t)
}

func TestProcessSurvivesAPanic(t *testing.T) {
	p := spawn(t, "serve")
	p.initialize(t, "panic")
	_, err := p.Produce(0)
	assertStatus(t, err, codes.Internal, "no such door")
	_, err = p.Produce(1)
	assert.NoError(t, err)
	assert.Eventually(t, func() bool { return p.levelOf("the plugin panicked") == "error" }, patience, tick)
	assert.Contains(t, p.log.String(), "serve_test.go", "the stack says where")
	p.client.Kill()
	p.assertExit(t)
}

func TestProcessMayWriteAnywhere(t *testing.T) {
	p := spawn(t, "serve")
	p.initialize(t, "print")
	records, err := p.Produce(0)
	require.NoError(t, err)
	assert.Len(t, records, 1)
	wantStdout := "from fmt\n" + longLine("long ") + "\nfrom a child\n"
	assert.Eventually(t, func() bool { return p.stdout.String() == wantStdout }, patience, tick)
	assert.Eventually(t, func() bool {
		stderr := p.stderr.String()
		return strings.Contains(stderr, "from the descriptor\n"+longLine("long descriptor ")+"\nfrom a child\n")
	}, patience, tick)
	assert.Eventually(t, func() bool { return p.levelOf("from slog") == "warn" && p.levelOf("from log") == "info" }, patience, tick)
	assert.Eventually(t, func() bool { return p.syncedStderr.String() == "from stderr\n" }, patience, tick)
	assert.Contains(t, p.log.String(), `"door":7`)
	assert.NotContains(t, p.log.String(), "too much detail")
	p.client.Kill()
	p.assertExit(t)
	// The last log lines of go-plugin may land inside of such a long line.
	_, after, found := strings.Cut(p.stderr.String(), "after serving")
	assert.True(t, found)
	assert.GreaterOrEqual(t, strings.Count(after, "x"), 200_000)
}

func TestProcessKeepsTheAuthorsLogger(t *testing.T) {
	for kind, want := range map[string]string{
		"own-logger":     `level=WARN msg="from slog" door=7`,
		"own-log-output": "mine: ",
	} {
		p := spawn(t, kind)
		p.initialize(t, "print")
		_, err := p.Produce(0)
		require.NoError(t, err)
		assert.Eventually(t, func() bool { return strings.Contains(p.stderr.String()+p.syncedStderr.String(), want) }, patience, tick)
		p.client.Kill()
		p.assertExit(t)
	}
}

func TestShutdownWhileACallRuns(t *testing.T) {
	for _, mode := range []string{"wait", "hang"} {
		t.Run(mode, func(t *testing.T) {
			// A busy computer can take longer than go-plugin waits.
			for attempt := 1; !shutdownWhileACallRuns(t, mode); attempt++ {
				require.Less(t, attempt, 5, "go-plugin had to kill it each time")
			}
		})
	}
}

// shutdownWhileACallRuns returns false when it took so long that go-plugin has killed the
// plugin, so that its end shows nothing.
func shutdownWhileACallRuns(t *testing.T, mode string) bool {
	t.Helper()
	p := spawn(t, "serve")
	p.initialize(t, mode)
	require.NoError(t, p.Start())
	ended := make(chan error, 1)
	go func() {
		_, err := p.Produce(0)
		ended <- err
	}()
	require.Eventually(t, func() bool { return p.has("entered") }, patience, tick)
	health, err := healthpb.NewHealthClient(p.conn).Check(t.Context(), &healthpb.HealthCheckRequest{Service: "plugin"})
	require.NoError(t, err, "Blitz checks during calls too")
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, health.GetStatus())
	began := time.Now()
	p.client.Kill()
	inTime := time.Since(began) < 2*time.Second
	assert.Error(t, <-ended)
	if !inTime {
		return false
	}
	if mode == "wait" {
		p.assertExit(t)
	} else {
		assert.Equal(t, 1, p.cmd.ProcessState.ExitCode(), "it ended by itself")
	}
	assert.Equal(t, mode == "wait", p.has("canceled"))
	assert.False(t, p.has("running"), "the side effects have ended too")
	return true
}

func TestProcessExitsWhenBlitzIsGone(t *testing.T) {
	p := spawn(t, "serve")
	p.initialize(t, "")
	require.NoError(t, p.Start())
	require.NoError(t, p.conn.Close())
	p.assertExit(t)
	assert.False(t, p.has("running"))
}

// bare is a plugin process with side effects running, and without go-plugin's
// client, which would clean up after itself.
type bare struct {
	cmd            *exec.Cmd
	stdin          io.WriteCloser
	stdout, stderr io.ReadCloser
	conn           *grpc.ClientConn
	running        string // the file that exists while side effects run
}

func spawnBare(t *testing.T) *bare {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	sockets, err := os.MkdirTemp("", "blitz")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, os.Remove(sockets), "the socket is left") })
	cookie := handshake.Config()
	p := &bare{cmd: exec.Command(self)}
	p.cmd.Env = append(os.Environ(), envTestPlugin+"=serve", promptExit, cookie.MagicCookieKey+"="+cookie.MagicCookieValue,
		handshake.StdinVariable+"="+handshake.StdinHeld, goplugin.EnvUnixSocketDir+"="+sockets)
	p.stdin, err = p.cmd.StdinPipe()
	require.NoError(t, err)
	p.stdout, err = p.cmd.StdoutPipe()
	require.NoError(t, err)
	p.stderr, err = p.cmd.StderrPipe()
	require.NoError(t, err)
	require.NoError(t, p.cmd.Start())
	go func() { _, _ = io.Copy(io.Discard, p.stderr) }()
	line, err := bufio.NewReader(p.stdout).ReadString('\n')
	require.NoError(t, err)
	parts := strings.Split(line, "|")
	require.Greater(t, len(parts), 3, line)
	p.conn, err = grpc.NewClient("passthrough:///"+parts[3], grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, address string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, parts[2], address)
		}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = p.conn.Close() })

	host, directory := plugintest.NewHost(t, p.conn), t.TempDir()
	require.NoError(t, host.Initialize(map[string]any{"directory": directory}))
	require.NoError(t, host.Start())
	p.running = filepath.Join(directory, "running")
	require.FileExists(t, p.running)
	return p
}

// A Blitz that crashed no longer reads what its plugins log.
func TestSideEffectsEndWhenBlitzCrashes(t *testing.T) {
	p := spawnBare(t)
	output, err := p.conn.NewStream(t.Context(), &grpc.StreamDesc{ServerStreams: true}, "/plugin.GRPCStdio/StreamStdio")
	require.NoError(t, err)
	require.NoError(t, output.SendMsg(&emptypb.Empty{}))
	require.NoError(t, output.CloseSend())
	require.NoError(t, plugintest.NewHost(t, p.conn).ChangeEnvironment(), "a later call has arrived, so the stream has too")
	require.NoError(t, p.stdout.Close())
	require.NoError(t, p.stderr.Close())
	require.NoError(t, p.conn.Close())
	require.NoError(t, p.cmd.Wait())
	assert.NoFileExists(t, p.running)
}

// Nothing else tells it, because the test keeps the connection.
func TestProcessExitsWhenHeldStdinEnds(t *testing.T) {
	p := spawnBare(t)
	require.NoError(t, p.stdin.Close())
	exited := make(chan error, 1)
	go func() { exited <- p.cmd.Wait() }()
	select {
	case err := <-exited:
		require.NoError(t, err)
	case <-time.After(patience):
		_ = p.cmd.Process.Kill()
		t.Fatal("the plugin goes on")
	}
	assert.NoFileExists(t, p.running)
}

// Other clients of go-plugin pass on their own standard input.
func TestProcessIgnoresStdinThatIsNotHeld(t *testing.T) {
	empty, err := os.Open(os.DevNull)
	require.NoError(t, err)
	stdin := os.Stdin
	os.Stdin = empty
	defer func() {
		os.Stdin = stdin
		assert.NoError(t, empty.Close())
	}()
	t.Setenv(handshake.StdinVariable, "")
	p := spawn(t, "serve")
	p.initialize(t, "")
	assert.Never(t, p.client.Exited, 300*time.Millisecond, tick)
	_, err = p.Produce(0)
	assert.NoError(t, err)
}

func TestProcessThatCannotServe(t *testing.T) {
	for _, test := range []struct {
		kind, message string
		env           []string
	}{
		{"serve", "This program is a Blitz plugin", nil},
		{"wrong", "no capability", []string{"BLITZ_PLUGIN=" + handshake.Config().MagicCookieValue}},
		{"serve", "nowhere", []string{
			"BLITZ_PLUGIN=" + handshake.Config().MagicCookieValue, goplugin.EnvUnixSocketDir + "=" + filepath.Join(t.TempDir(), "nowhere"),
		}},
	} {
		self, err := os.Executable()
		require.NoError(t, err)
		cmd := exec.Command(self)
		cmd.Env = append(append(os.Environ(), envTestPlugin+"="+test.kind), test.env...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		var exit *exec.ExitError
		require.True(t, errors.As(cmd.Run(), &exit), "%s", test.message)
		assert.Equal(t, 1, exit.ExitCode())
		assert.Contains(t, stderr.String(), test.message)
		assert.Empty(t, stdout.String())
	}
}

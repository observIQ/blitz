// Package plugintest turns a test binary into a plugin, so that tests can load a
// real one. Call Main from TestMain, and Install to put a plugin into a directory.
package plugintest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/observiq/blitz/internal/pluginhost/handshake"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	marker = "blitz-test-plugin"
	// StrayMark ends the name of the file that a plugin leaves next to itself when
	// it runs without the arguments of Args.
	StrayMark = ".ran"
	// Hello is a line that the server of Plugin.Listen sends back.
	Hello = "hello"
)

// Plugin says how a test plugin behaves.
type Plugin struct {
	// Description is its answer to Describe.
	Description *pluginv1.DescribeResponse
	// Restarted, if set, is its answer in every process but the first. It needs a
	// Journal.
	Restarted *pluginv1.DescribeResponse
	// Journal is a file to which it adds a line for each call.
	Journal string
	// Refuse maps a step ("describe", "initialize", "contribute", "environment",
	// "start", "stop") to the message of the error it answers with.
	Refuse map[string]string
	// Hang names a step at which it never answers.
	Hang string
	// Environment is a file to which it writes the environment that it gets.
	Environment string
	// Seen is a file to which it adds all that Blitz tells it apart from records: its
	// arguments, its environment variables and each EnvironmentContext.
	Seen string
	// Gate is a file without which it does not answer OnEnvironmentChange.
	Gate string
	// Stumble has it answer the first OnEnvironmentChange of each process with an error
	// that says nothing about the next one.
	Stumble bool
	// Records is what it makes, if its Description has a Producer.
	Records Records
	// Sink is what it does with the records it gets, if its Description has an Output.
	Sink Sink
	// Turn is how it translates, if its Description has a Translator.
	Turn Turn
	// Contributions is what it adds to the environment, if its Description has a
	// DatagenProvider.
	Contributions Contributions
	// Listen is a TCP address at which it runs a server from start to stop. The
	// address that it gets, which has a port also if Listen has port 0, follows "start"
	// in the Journal. The server writes "received" there for each line it gets. The
	// line "crash" ends the process, and Hello gets the same line as an answer.
	Listen string
}

type wire struct {
	Description   json.RawMessage
	Restarted     json.RawMessage
	Journal       string
	Refuse        map[string]string
	Hang          string
	Environment   string
	Seen          string
	Gate          string
	Stumble       bool
	Records       Records
	Sink          Sink
	Turn          Turn
	Contributions contributionsWire
	Listen        string
}

// Main runs the tests, or a plugin when Blitz has started the test binary as one.
func Main(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == marker {
		serve(os.Args[2])
		return
	}
	if cookie := handshake.Config(); os.Getenv(cookie.MagicCookieKey) == cookie.MagicCookieValue {
		self, err := os.Executable()
		must(err)
		must(os.WriteFile(self+StrayMark, nil, 0o600))
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// Args returns the arguments that make an installed test binary behave like p.
func Args(t *testing.T, p Plugin) []string {
	t.Helper()
	description, err := protojson.Marshal(p.Description)
	require.NoError(t, err)
	restarted := description
	if p.Restarted != nil {
		restarted, err = protojson.Marshal(p.Restarted)
		require.NoError(t, err)
	}
	arg, err := json.Marshal(wire{description, restarted, p.Journal, p.Refuse, p.Hang, p.Environment, p.Seen, p.Gate, p.Stumble, p.Records, p.Sink, p.Turn, p.Contributions.wire(t), p.Listen})
	require.NoError(t, err)
	return []string{marker, string(arg)}
}

// Install puts the test binary into dir as the plugin name, and returns its path.
func Install(t *testing.T, dir, name string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	self, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, name)
	if os.Link(self, path) == nil {
		return path
	}
	binary, err := os.ReadFile(self) // #nosec G304 -- the test binary itself
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, binary, 0o700)) // #nosec G306 G703 -- a program, in a directory of the test
	return path
}

// Journal returns the lines that a plugin has written.
func Journal(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- a file of the test
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "test plugin:", err)
		os.Exit(9)
	}
}

type server struct {
	pluginv1.UnimplementedPluginServiceServer
	goplugin.NetRPCUnsupportedPlugin

	wire
	description *pluginv1.DescribeResponse
	first       bool            // whether this is the first process
	delivered   int             // records that Consume has written
	turn        time.Time       // when Sink.PerSecond lets the next record in
	calls       uint64          // of Contribute, which never overlap
	stumbled    bool            // only for OnEnvironmentChange, which never overlaps
	asked       map[string]bool // the surfaces and modes that Contribute has seen

	translating sync.Mutex
	batches     map[string][]*pluginv1.Record // the last one for each type to translate
	turned      int                           // records that were translated

	mu         sync.Mutex
	stopServer func()
}

func serve(arg string) {
	s := &server{description: &pluginv1.DescribeResponse{}, first: true}
	must(json.Unmarshal([]byte(arg), &s.wire))
	description := s.Description
	if _, err := os.Stat(s.Journal); err == nil {
		description, s.first = s.Restarted, false
	}
	must(protojson.Unmarshal(description, s.description))
	s.see([]byte(strings.Join(append(os.Args, os.Environ()...), "\n")))
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}()
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: handshake.Config(),
		Plugins:         goplugin.PluginSet{"blitz": s},
		GRPCServer: func(opts []grpc.ServerOption) *grpc.Server {
			return grpc.NewServer(append(opts, grpc.MaxRecvMsgSize(handshake.MaxMessageSize))...)
		},
	})
}

func (s *server) GRPCServer(_ *goplugin.GRPCBroker, g *grpc.Server) error {
	pluginv1.RegisterPluginServiceServer(g, s)
	return nil
}

func (s *server) GRPCClient(context.Context, *goplugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, errors.New("not used")
}

// step writes a line to the journal and does what the test asked for.
func (s *server) step(name, details string) error {
	if s.Journal != "" {
		f, err := os.OpenFile(s.Journal, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		must(err)
		_, err = fmt.Fprintln(f, strings.TrimSpace(name+" "+details))
		must(err)
		must(f.Close())
	}
	if s.Hang == name {
		select {}
	}
	if message, ok := s.Refuse[name]; ok {
		return status.Error(codes.InvalidArgument, message)
	}
	return nil
}

func (s *server) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return s.description, s.step("describe", "")
}

func (s *server) Initialize(_ context.Context, req *pluginv1.InitializeRequest) (*pluginv1.InitializeResponse, error) {
	config := "none"
	if req.GetConfig() != nil {
		// Go's own encoder has a fixed format, unlike protojson.
		plain, err := json.Marshal(req.GetConfig().AsMap())
		must(err)
		config = string(plain)
	}
	env := req.GetEnvironmentContext()
	extra := s.keep(env)
	return &pluginv1.InitializeResponse{}, s.step("initialize", fmt.Sprintf("seed=%d revision=%d systems=%d config=%s%s",
		req.GetSeed(), env.GetRevision(), len(env.GetEnvironment().GetSystems()), config, extra))
}

// OnEnvironmentChange writes "environment", the revision, the number of systems, and
// what keep returns.
func (s *server) OnEnvironmentChange(ctx context.Context, req *pluginv1.OnEnvironmentChangeRequest) (*pluginv1.OnEnvironmentChangeResponse, error) {
	env := req.GetEnvironmentContext()
	err := s.step("environment", fmt.Sprintf("revision=%d systems=%d%s", env.GetRevision(), len(env.GetEnvironment().GetSystems()), s.keep(env)))
	if err != nil {
		return nil, err
	}
	if s.Stumble && !s.stumbled {
		s.stumbled = true
		return nil, status.Error(codes.Internal, "stumbled")
	}
	for s.Gate != "" {
		if _, err := os.Stat(s.Gate); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return nil, status.FromContextError(ctx.Err()).Err()
		case <-time.After(time.Millisecond):
		}
	}
	return &pluginv1.OnEnvironmentChangeResponse{}, nil
}

// keep writes a snapshot to the files that the test asked for, and returns the parts
// of it that not every one has.
func (s *server) keep(env *pluginv1.EnvironmentContext) string {
	extra := ""
	if n := len(env.GetExtraIdentities()); n > 0 {
		extra += fmt.Sprintf(" extra=%d", n)
	}
	if env.GetInstance() != "" {
		extra += fmt.Sprintf(" instance=%s peers=%s", env.GetInstance(), strings.Join(env.GetPeerInstances(), ","))
	}
	if s.Environment != "" {
		data, err := proto.Marshal(env.GetEnvironment())
		must(err)
		must(os.WriteFile(s.Environment, data, 0o600))
	}
	if s.Seen != "" {
		data, err := proto.Marshal(env)
		must(err)
		s.see(data)
	}
	return extra
}

func (s *server) see(data []byte) {
	if s.Seen == "" {
		return
	}
	f, err := os.OpenFile(s.Seen, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	must(err)
	_, err = f.Write(append(data, '\n'))
	must(err)
	must(f.Close())
}

func (s *server) Start(context.Context, *pluginv1.StartRequest) (*pluginv1.StartResponse, error) {
	address := ""
	if s.Listen != "" {
		listener, err := net.Listen("tcp", s.Listen)
		if err != nil {
			return nil, status.Error(codes.Unavailable, err.Error())
		}
		address = listener.Addr().String()
		s.mu.Lock()
		s.stopServer = s.receive(listener.(*net.TCPListener))
		s.mu.Unlock()
	}
	return &pluginv1.StartResponse{}, s.step("start", address)
}

func (s *server) Stop(context.Context, *pluginv1.StopRequest) (*pluginv1.StopResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopServer != nil {
		s.stopServer()
		s.stopServer = nil
	}
	return &pluginv1.StopResponse{}, s.step("stop", "")
}

// receive serves listener. The function it returns takes the connections that
// already wait, reads all to their end, and closes the listener.
func (s *server) receive(listener *net.TCPListener) (stop func()) {
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer func() { _ = conn.Close() }()
				for lines := bufio.NewScanner(conn); lines.Scan(); {
					switch lines.Text() {
					case "crash":
						os.Exit(3)
					case Hello:
						_, _ = fmt.Fprintln(conn, Hello)
						continue
					}
					must(s.step("received", ""))
				}
			})
		}
	})
	return func() {
		must(listener.SetDeadline(time.Now().Add(100 * time.Millisecond)))
		wg.Wait()
		must(listener.Close())
	}
}

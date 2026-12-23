package pluginhost

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/observiq/blitz/internal/pluginhost/handshake"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

// The test binary runs itself again as a plugin. These variables tell the copy
// what to be.
const (
	envPluginDir  = "TEST_PLUGIN_DIR" // set: be a plugin, and keep records here
	envFaults     = "TEST_FAULTS"     // what goes wrong, see faultAt
	envHostDir    = "TEST_HOST_DIR"   // set: be a host that runs a plugin
	testRecordURL = "type.googleapis.com/acme.test.v1.Tick"
	testOutputURL = "type.googleapis.com/acme.test.v1.Reading"
)

func TestMain(m *testing.M) {
	switch {
	case os.Getenv(envPluginDir) != "":
		pluginMain(os.Getenv(envPluginDir))
	case os.Getenv(envHostDir) != "":
		hostMain(os.Getenv(envHostDir))
	default:
		os.Exit(m.Run())
	}
}

// testPlugin writes down every call and fails where it is told to.
type testPlugin struct {
	pluginv1.UnimplementedPluginServiceServer

	dir    string
	launch int // 1 for the first process started with this directory
	health *health.Server
}

func pluginMain(dir string) {
	p := &testPlugin{dir: dir}
	for p.launch = 1; ; p.launch++ {
		f, err := os.OpenFile(filepath.Join(dir, "pid-"+strconv.Itoa(p.launch)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		must(err)
		_, err = fmt.Fprint(f, os.Getpid())
		must(err)
		must(f.Close())
		break
	}
	must(os.WriteFile(filepath.Join(dir, "env"), []byte(strings.Join(os.Environ(), "\n")), 0o600))

	p.act("spawn")
	socket := filepath.Join(os.Getenv(goplugin.EnvUnixSocketDir), "s")
	switch p.faultAt("handshake") {
	case "garbage":
		fmt.Println("Hello, I am a plugin")
		blockForever()
	case "exit":
		fmt.Fprintln(os.Stderr, "libfoo.so not found")
		os.Exit(4)
	case "cert": // A certificate nobody asked for.
		fmt.Printf("1|1|unix|%s|grpc|%s\n", socket, certificate())
		blockForever()
	case "netrpc":
		fmt.Printf("1|1|unix|%s|netrpc\n", socket)
		blockForever()
	case "version2":
		fmt.Printf("1|2|unix|%s|grpc\n", socket)
		blockForever()
	case "deaf": // A socket that takes connections and never answers.
		_, err := net.Listen("unix", socket)
		must(err)
		fmt.Printf("1|1|unix|%s|grpc\n", socket)
		blockForever()
	case "unfinished": // Nobody connects, so there is no connection to lose.
		ignoreParentDeath()
		p.watchStdin()
		p.note("still loading")
		blockForever()
	case "borrowed": // The test listens on the socket, so it outlives the plugin.
		p.note("socket %s", socket)
		for tick := time.Tick(time.Millisecond); !exists(socket); {
			<-tick
		}
		fmt.Printf("1|1|unix|%s|grpc\n", socket)
		blockForever()
	case "tcp":
		p.serveWithoutGoPlugin("tcp", "127.0.0.1:0")
	case "tcp-remote":
		fmt.Println("1|1|tcp|192.0.2.1:80|grpc")
		blockForever()
	case "elsewhere":
		p.serveWithoutGoPlugin("unix", filepath.Join(dir, "s"))
	case "plain":
		p.serveWithoutGoPlugin("unix", socket)
	}

	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: handshake.Config(),
		Plugins:         goplugin.PluginSet{"blitz": &goPlugin{impl: p}},
		GRPCServer: func(opts []grpc.ServerOption) *grpc.Server {
			return grpc.NewServer(append(opts, grpc.MaxRecvMsgSize(handshake.MaxMessageSize))...)
		},
	})
	p.act("exit")
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "test plugin:", err)
		os.Exit(9)
	}
}

type goPlugin struct {
	goplugin.NetRPCUnsupportedPlugin
	impl *testPlugin
}

func (g *goPlugin) GRPCServer(_ *goplugin.GRPCBroker, s *grpc.Server) error {
	pluginv1.RegisterPluginServiceServer(s, g.impl)
	return nil
}

func (g *goPlugin) GRPCClient(context.Context, *goplugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, errors.New("not used")
}

// serveWithoutGoPlugin does what a plugin in another language does: the
// handshake line, the health service and PluginService, and nothing else that
// go-plugin has. It exits when its standard input closes.
func (p *testPlugin) serveWithoutGoPlugin(network, address string) {
	listener, err := net.Listen(network, address)
	must(err)
	server := grpc.NewServer(grpc.MaxRecvMsgSize(handshake.MaxMessageSize), grpc.UnaryInterceptor(
		func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			if info.FullMethod == grpc_health_v1.Health_Check_FullMethodName && p.faultAt("health") == "noted" {
				p.note("health check")
			}
			return handler(ctx, req)
		}))
	p.health = health.NewServer()
	if p.faultAt("health") != "never" {
		p.health.SetServingStatus(goplugin.GRPCServiceName, grpc_health_v1.HealthCheckResponse_SERVING)
	}
	grpc_health_v1.RegisterHealthServer(server, p.health)
	pluginv1.RegisterPluginServiceServer(server, p)
	fmt.Printf("1|1|%s|%s|grpc\n", listener.Addr().Network(), listener.Addr())

	p.watchStdin()
	must(server.Serve(listener))
}

// watchStdin follows the rule of the contract about standard input.
func (p *testPlugin) watchStdin() {
	if os.Getenv(handshake.StdinVariable) != handshake.StdinHeld {
		return
	}
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		p.note("stdin closed")
		p.act("exit")
		os.Exit(0)
	}()
}

// ignoreParentDeath makes the system leave the process alone when its parent
// dies, as macOS always does.
var ignoreParentDeath = func() {}

// note adds a line to the journal that the test reads.
func (p *testPlugin) note(format string, args ...any) {
	f, err := os.OpenFile(filepath.Join(p.dir, "journal"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	must(err)
	_, err = fmt.Fprintf(f, "%d %s\n", p.launch, fmt.Sprintf(format, args...))
	must(err)
	must(f.Close())
}

// faultAt returns what goes wrong at a point, or "". The faults are written
// "point=fault", with "@2" for the second process only or "@2+" for the second
// and all later ones, separated by commas.
func (p *testPlugin) faultAt(point string) string {
	for _, fault := range strings.Split(os.Getenv(envFaults), ",") {
		name, what, _ := strings.Cut(fault, "=")
		what, when, limited := strings.Cut(what, "@")
		if name != point {
			continue
		}
		if limited {
			from, err := strconv.Atoi(strings.TrimSuffix(when, "+"))
			must(err)
			if p.launch < from || p.launch > from && !strings.HasSuffix(when, "+") {
				continue
			}
		}
		return what
	}
	return ""
}

func (p *testPlugin) act(point string) error {
	switch p.faultAt(point) {
	case "crash":
		// The real standard error, as a runtime panic would use.
		fmt.Fprintf(os.NewFile(2, "stderr"), "boom in %s\n", point)
		os.Exit(3)
	case "hang":
		blockForever()
	case "refuse":
		return status.Error(codes.InvalidArgument, "site is missing")
	case "wait":
		p.note("%s waits", point)
		for tick := time.Tick(time.Millisecond); !exists(filepath.Join(p.dir, "release")); {
			<-tick
		}
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (p *testPlugin) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	p.note("describe")
	if err := p.act("describe"); err != nil {
		return nil, err
	}
	desc := &pluginv1.DescribeResponse{
		InterfaceVersions: []uint32{1},
		Name:              "test-plugin",
		Version:           strconv.Itoa(p.launch),
		Producer:          &pluginv1.ProducerCapability{TypeUrls: []string{testRecordURL, testOutputURL}},
		Output:            &pluginv1.OutputCapability{TypeUrls: []string{testOutputURL}},
		Translator: &pluginv1.TranslatorCapability{Translations: []*pluginv1.Translation{
			{FromTypeUrl: testRecordURL, ToTypeUrl: testOutputURL},
		}},
		Effector: &pluginv1.EffectorCapability{},
		DatagenProvider: &pluginv1.DatagenProviderCapability{Claims: []*pluginv1.SurfaceClaim{
			{Surface: "seed.users", Mode: pluginv1.ContributionMode_CONTRIBUTION_MODE_OVERRIDE},
		}},
	}
	switch p.faultAt("description") {
	case "reordered":
		desc.Producer.TypeUrls = []string{testOutputURL, testRecordURL}
	case "changed":
		desc.Output = nil
	case "producer":
		desc = &pluginv1.DescribeResponse{InterfaceVersions: []uint32{1}, Name: "producer-only", Producer: desc.Producer}
	case "effector":
		desc = &pluginv1.DescribeResponse{InterfaceVersions: []uint32{1}, Effector: desc.Effector}
	}
	return desc, nil
}

func (p *testPlugin) Contribute(_ context.Context, req *pluginv1.ContributeRequest) (*pluginv1.ContributeResponse, error) {
	p.note("contribute")
	if err := p.act("contribute"); err != nil {
		return nil, err
	}
	resp := &pluginv1.ContributeResponse{Seeds: []*pluginv1.SeedContribution{{Surface: "seed.users", Seed: -req.GetSeed()}}}
	if p.faultAt("contribute") == "big" {
		resp.Environment = bigEnvironment(5 << 20)
	}
	return resp, nil
}

func (p *testPlugin) Initialize(_ context.Context, req *pluginv1.InitializeRequest) (*pluginv1.InitializeResponse, error) {
	p.note("initialize revision=%d seed=%d size=%d", req.GetEnvironmentContext().GetRevision(), req.GetSeed(), proto.Size(req)>>20)
	return &pluginv1.InitializeResponse{}, p.act("initialize")
}

func (p *testPlugin) OnEnvironmentChange(_ context.Context, req *pluginv1.OnEnvironmentChangeRequest) (*pluginv1.OnEnvironmentChangeResponse, error) {
	p.note("environment revision=%d size=%d", req.GetEnvironmentContext().GetRevision(), proto.Size(req)>>20)
	defer p.note("environment done")
	return &pluginv1.OnEnvironmentChangeResponse{}, p.act("environment")
}

func (p *testPlugin) Start(context.Context, *pluginv1.StartRequest) (*pluginv1.StartResponse, error) {
	p.note("start")
	return &pluginv1.StartResponse{}, p.act("start")
}

func (p *testPlugin) Stop(context.Context, *pluginv1.StopRequest) (*pluginv1.StopResponse, error) {
	p.note("stop")
	return &pluginv1.StopResponse{}, p.act("stop")
}

func (p *testPlugin) Generate(req *pluginv1.GenerateRequest, stream grpc.ServerStreamingServer[pluginv1.GenerateResponse]) error {
	p.note("generate tick=%d", req.GetTick().GetIndex())
	part := &pluginv1.GenerateResponse{Records: []*pluginv1.Record{
		{Payload: &anypb.Any{TypeUrl: testRecordURL, Value: []byte(strconv.Itoa(p.launch))}},
	}}
	for {
		if err := stream.Send(part); err != nil {
			return err
		}
		if p.faultAt("generate") != "endless" {
			break
		}
	}
	return p.act("generate")
}

func (p *testPlugin) Consume(_ context.Context, req *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
	// The payload of a record can hold orders of its own.
	switch order := string(req.GetRecords()[0].GetPayload().GetValue()); order {
	case "die":
		os.Exit(3)
	case "sicken":
		p.health.SetServingStatus(goplugin.GRPCServiceName, grpc_health_v1.HealthCheckResponse_NOT_SERVING)
	case "print":
		fmt.Println("printed to stdout")
		fmt.Fprintln(os.Stderr, "printed to stderr")
		raw := bufio.NewWriter(os.NewFile(1, "stdout"))
		must2(fmt.Fprintln(raw, "written to file descriptor 1"))
		must2(fmt.Fprintln(raw, strings.Repeat("x", 300<<10)))
		must2(fmt.Fprintln(raw, "written after the long line"))
		must(raw.Flush())
	}
	p.note("consume begins")
	err := p.act("consume")
	p.note("consume ends")
	return &pluginv1.ConsumeResponse{}, err
}

func certificate() string {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	must(err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	must(err)
	return base64.RawStdEncoding.EncodeToString(der)
}

func must2(_ int, err error) { must(err) }

func bigEnvironment(size int) *environmentv1.Environment {
	return &environmentv1.Environment{
		SchemaVersion: 1,
		Users:         []*environmentv1.User{{Username: "jsmith", DisplayName: strings.Repeat("a", size)}},
	}
}

// hostMain runs a plugin until it is killed, for the tests of what happens to
// plugins then.
func hostMain(dir string) {
	host, err := New(Options{})
	must(err)
	self, err := os.Executable()
	must(err)
	p, err := host.Launch(context.Background(), Spec{Path: self, Env: []string{
		envPluginDir + "=" + dir, envFaults + "=" + os.Getenv(envFaults),
	}})
	must(err)
	must(p.Run(context.Background(), &pluginv1.InitializeRequest{}))
	blockForever()
}

// blockForever keeps the plugin alive. An empty select does not in a build without cgo:
// when nothing else runs, the Go runtime ends the process because of the deadlock.
func blockForever() { <-time.After(math.MaxInt64) }

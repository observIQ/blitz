// Package plugintest runs a Blitz plugin inside of a test, without a process or
// a network. The calls go through gRPC and the SDK as they do under Blitz, so the
// checks of both apply.
package plugintest

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/pluginhost/handshake"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	pushv1 "github.com/observiq/blitz/proto/blitz/push/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	callTimeout  = 30 * time.Second
	closeTimeout = 5 * time.Second
)

// Epoch is the time of tick 0. Each further tick is one second later.
var Epoch = time.Date(2024, time.January, 15, 9, 30, 0, 0, time.UTC)

// Host plays the part of Blitz for one plugin. The errors of its methods are the
// gRPC errors that Blitz gets, so status.Code tells which one it is.
//
// Its fields are not safe for concurrent use. Its calls are, as long as no field
// changes.
type Host struct {
	// Client makes calls that the methods have no form for.
	Client pluginv1.PluginServiceClient
	// Push makes calls to the PushAdapter of the plugin, if it has one.
	Push pushv1.PushAdapterServiceClient
	// Seed is what Initialize sends. It starts as 1.
	Seed int64
	// Context is what Initialize and ChangeEnvironment send. It starts with
	// Environment.
	Context *pluginv1.EnvironmentContext

	t testing.TB
}

// New runs a plugin until the end of the test, and stops it then if the test did
// not. It fails the test if the plugin declares something wrong.
func New(t testing.TB, p blitzplugin.Plugin) *Host {
	t.Helper()
	service, err := blitzplugin.NewService(p)
	if err != nil {
		t.Fatalf("the plugin declares something wrong: %v", err)
	}
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer(grpc.MaxRecvMsgSize(handshake.MaxMessageSize))
	service.Register(server)
	serving := make(chan error, 1)
	go func() { serving <- server.Serve(listener) }()

	conn, err := grpc.NewClient("passthrough:plugin",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(handshake.MaxMessageSize), grpc.MaxCallSendMsgSize(handshake.MaxMessageSize)))
	if err != nil {
		t.Fatalf("connect to the plugin: %v", err) // Safety net: the options above are valid.
	}
	t.Cleanup(func() {
		server.Stop()
		<-serving
		_ = conn.Close()
		ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		if err := service.Close(ctx); err != nil {
			t.Errorf("the plugin did not stop: %v", err)
		}
	})
	return NewHost(t, conn)
}

// NewHost returns a Host for a plugin that already runs, such as one in a process
// of its own. The test has to end the plugin.
func NewHost(t testing.TB, conn grpc.ClientConnInterface) *Host {
	return &Host{
		Client:  pluginv1.NewPluginServiceClient(conn),
		Push:    pushv1.NewPushAdapterServiceClient(conn),
		Seed:    1,
		Context: &pluginv1.EnvironmentContext{Environment: Environment(), Revision: 1},
		t:       t,
	}
}

func (h *Host) call() (context.Context, context.CancelFunc) {
	return context.WithTimeout(h.t.Context(), callTimeout)
}

// Initialize hands the plugin its configuration, Seed and Context.
func (h *Host) Initialize(config map[string]any) error {
	h.t.Helper()
	values, err := structpb.NewStruct(config)
	if err != nil {
		h.t.Fatalf("the configuration cannot be sent: %v", err)
	}
	ctx, cancel := h.call()
	defer cancel()
	_, err = h.Client.Initialize(ctx, &pluginv1.InitializeRequest{EnvironmentContext: h.Context, Config: values, Seed: h.Seed})
	return err
}

// ChangeEnvironment raises the revision in Context and sends it.
func (h *Host) ChangeEnvironment() error {
	h.Context.Revision++
	ctx, cancel := h.call()
	defer cancel()
	_, err := h.Client.OnEnvironmentChange(ctx, &pluginv1.OnEnvironmentChangeRequest{EnvironmentContext: h.Context})
	return err
}

// Produce returns the records of a tick. With an error, they are those from
// before it.
func (h *Host) Produce(index uint64) ([]*blitzplugin.Record, error) {
	at := Epoch.Add(time.Duration(index) * time.Second) // #nosec G115 -- a test has no tick that late
	return h.generate(&pluginv1.GenerateRequest{
		Purpose: &pluginv1.GenerateRequest_Tick{Tick: &pluginv1.Tick{Index: index, Time: timestamppb.New(at)}},
	})
}

func (h *Host) generate(req *pluginv1.GenerateRequest) ([]*blitzplugin.Record, error) {
	ctx, cancel := h.call()
	defer cancel()
	stream, err := h.Client.Generate(ctx, req)
	if err != nil {
		return nil, err // Safety net: gRPC reports errors with the first answer.
	}
	var records []*blitzplugin.Record
	for {
		part, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return records, nil
		}
		if err != nil {
			return records, err
		}
		records = append(records, part.GetRecords()...)
	}
}

// Deliver sends a batch to an Output and returns the records it rejected.
func (h *Host) Deliver(records ...*blitzplugin.Record) ([]*pluginv1.RejectedRecord, error) {
	return h.consume(&pluginv1.ConsumeRequest{Records: records})
}

func (h *Host) consume(req *pluginv1.ConsumeRequest) ([]*pluginv1.RejectedRecord, error) {
	ctx, cancel := h.call()
	defer cancel()
	resp, err := h.Client.Consume(ctx, req)
	return resp.GetRejected(), err
}

// Translate sends a batch to a Translator and returns the results.
func (h *Host) Translate(pair blitzplugin.Translation, records ...*blitzplugin.Record) ([]*blitzplugin.Record, error) {
	translation := &pluginv1.Translation{FromTypeUrl: pair.From, ToTypeUrl: pair.To}
	if _, err := h.consume(&pluginv1.ConsumeRequest{Records: records, Translation: translation}); err != nil {
		return nil, err
	}
	return h.generate(&pluginv1.GenerateRequest{Purpose: &pluginv1.GenerateRequest_Translation{Translation: translation}})
}

// Start starts an Effector.
func (h *Host) Start() error {
	ctx, cancel := h.call()
	defer cancel()
	_, err := h.Client.Start(ctx, &pluginv1.StartRequest{})
	return err
}

// Stop stops an Effector.
func (h *Host) Stop() error {
	ctx, cancel := h.call()
	defer cancel()
	_, err := h.Client.Stop(ctx, &pluginv1.StopRequest{})
	return err
}

// Contribute asks a DatagenProvider for a contribution.
func (h *Host) Contribute(req *pluginv1.ContributeRequest) (*pluginv1.ContributeResponse, error) {
	ctx, cancel := h.call()
	defer cancel()
	return h.Client.Contribute(ctx, req)
}

// Environment returns a small environment: two subnets, three users, two servers
// and a workstation. It is always the same, so the expected output of a test can
// be written down. It has a domain, which an environment of Blitz has only when somebody
// asks for one. EnvironmentWithoutDomain is the other kind.
func Environment() *environmentv1.Environment {
	return &environmentv1.Environment{
		SchemaVersion: 1,
		Domain:        &environmentv1.Domain{Name: "example.com", NetbiosName: "EXAMPLE", ForestName: "example.com", Type: "windows"},
		DnsSuffix:     "example.com",
		Networks: []*environmentv1.Network{
			{Id: "net-01", Name: "Servers", Cidr: "192.0.2.0/24", Gateway: "192.0.2.1", Vlan: 10, Zone: "trust"},
			{Id: "net-02", Name: "Workstations", Cidr: "198.51.100.0/24", Gateway: "198.51.100.1", Vlan: 20, Zone: "trust"},
		},
		Users: []*environmentv1.User{
			user("James", "Smith", "jsmith", "Engineering"),
			user("Maria", "Garcia", "mgarcia", "Finance"),
			user("Wei", "Chen", "wchen", "Engineering"),
		},
		Systems: []*environmentv1.System{
			system("web-01", "server", "net-01", "192.0.2.10"),
			system("db-01", "server", "net-01", "192.0.2.20"),
			system("ws-01", "workstation", "net-02", "198.51.100.10"),
		},
	}
}

// EnvironmentWithoutDomain returns Environment as it is when nobody asks for a domain:
// the machines keep their names, and nothing comes from a directory.
func EnvironmentWithoutDomain() *environmentv1.Environment {
	env := Environment()
	env.Domain = nil
	for _, u := range env.Users {
		u.Upn = ""
	}
	for _, s := range env.Systems {
		s.Domain = ""
	}
	return env
}

func user(first, last, name, department string) *environmentv1.User {
	return &environmentv1.User{
		FirstName: first, LastName: last, Username: name, DisplayName: first + " " + last,
		Upn: name + "@example.com", Email: name + "@example.com", Department: department,
	}
}

func system(name, role, subnet, address string) *environmentv1.System {
	return &environmentv1.System{
		Hostname: name, Fqdn: name + ".example.com", Role: role, Tier: "production", Arch: "amd64", Domain: "example.com",
		OsInfo:     &environmentv1.OsInfo{Type: "linux", Name: "Ubuntu", Version: "22.04.5", Description: "Ubuntu 22.04.5 LTS"},
		Interfaces: []*environmentv1.NetworkInterface{{Name: "eth0", Ipv4: address, SubnetId: subnet}},
	}
}

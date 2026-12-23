package pluginv1_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	flowv1 "github.com/observiq/blitz/proto/blitz/flow/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	logsURL    = "type.googleapis.com/opentelemetry.proto.logs.v1.ResourceLogs"
	metricsURL = "type.googleapis.com/opentelemetry.proto.metrics.v1.ResourceMetrics"
	spansURL   = "type.googleapis.com/opentelemetry.proto.trace.v1.ResourceSpans"
	flowsURL   = "type.googleapis.com/blitz.flow.v1.FlowRecord"
	// pumpURL is a type that no code in this process knows.
	pumpURL = "type.googleapis.com/acme.medical.v1.InfusionPump"

	grpcDefaultLimit = 4 << 20
	contractLimit    = 64 << 20
)

// opaque is a payload that does not even parse as protobuf: field number 0 is
// not allowed. It proves that nothing on the way looked inside.
var opaque = []byte{0x00, 0xff, 0x01, 0x80}

func pack(t *testing.T, m proto.Message) *pluginv1.Record {
	t.Helper()
	payload, err := anypb.New(m)
	require.NoError(t, err)
	return &pluginv1.Record{Payload: payload}
}

func text(key, value string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: key, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: value}}}
}

func logOf(host, body string, at time.Time) *logspb.ResourceLogs {
	return &logspb.ResourceLogs{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{text("host.name", host)}},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			TimeUnixNano: uint64(at.UnixNano()),
			Body:         &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: body}},
		}}}},
	}
}

// splitMix64 is a random number algorithm that is simple to repeat in any
// language.
func splitMix64(state uint64) uint64 {
	state += 0x9e3779b97f4a7c15
	state = (state ^ state>>30) * 0xbf58476d1ce4e5b9
	state = (state ^ state>>27) * 0x94d049bb133111eb
	return state ^ state>>31
}

// fullPlugin has every capability and is written against docs/plugin-interface.md
// alone, as an outside author would.
type fullPlugin struct {
	pluginv1.UnimplementedPluginServiceServer

	mu          sync.Mutex
	initialized bool
	seed        int64
	config      *structpb.Struct
	environment *pluginv1.EnvironmentContext
	running     bool
	delivered   []*pluginv1.Record
	translated  []*pluginv1.Record
}

func (p *fullPlugin) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{
		InterfaceVersions: []uint32{1},
		Name:              "full",
		Version:           "1.4.0",
		Producer:          &pluginv1.ProducerCapability{TypeUrls: []string{logsURL, pumpURL}},
		Output:            &pluginv1.OutputCapability{TypeUrls: []string{logsURL, pumpURL}},
		Translator: &pluginv1.TranslatorCapability{Translations: []*pluginv1.Translation{
			{FromTypeUrl: pumpURL, ToTypeUrl: logsURL},
		}},
		Effector: &pluginv1.EffectorCapability{},
		DatagenProvider: &pluginv1.DatagenProviderCapability{Claims: []*pluginv1.SurfaceClaim{
			{Surface: "naming.hostname", Mode: pluginv1.ContributionMode_CONTRIBUTION_MODE_OVERRIDE, Priority: 10},
			{Surface: "environment.users", Mode: pluginv1.ContributionMode_CONTRIBUTION_MODE_ADD},
		}},
	}, nil
}

func (p *fullPlugin) Contribute(_ context.Context, req *pluginv1.ContributeRequest) (*pluginv1.ContributeResponse, error) {
	resp := &pluginv1.ContributeResponse{}
	add := pluginv1.ContributionMode_CONTRIBUTION_MODE_ADD
	for _, grant := range req.GetGrants() {
		family, member, _ := strings.Cut(grant.GetSurface(), ".")
		switch family {
		case "seed":
			resp.Seeds = append(resp.Seeds, &pluginv1.SeedContribution{Surface: grant.GetSurface(), Seed: -req.GetSeed()})
		case "value":
			resp.Values = append(resp.Values, &pluginv1.ValueContribution{
				Surface: grant.GetSurface(),
				Values:  []*pluginv1.WeightedValue{{Value: "Radiology", Weight: 3}, {Value: "Pharmacy"}},
			})
		case "naming":
			for _, subject := range req.GetNameSubjects() {
				name := ""
				if system := subject.GetSystem(); system != nil {
					site := req.GetConfig().GetFields()["site"].GetStringValue()
					// The tag is the seed's, the number the subject's, so names
					// are unique and do not depend on how calls are split.
					tag := splitMix64(uint64(req.GetSeed())) % 1000
					name = fmt.Sprintf("%s-%s-%03d-%04d", site, system.GetOsInfo().GetType(), tag, subject.GetIndex())
				}
				resp.Names = append(resp.Names, name)
			}
		case "environment":
			resp.Environment = &environmentv1.Environment{SchemaVersion: 1}
			if grant.GetMode() == add && member == "users" {
				resp.Environment.Users = []*environmentv1.User{{
					Username: "svc-pump",
					Upn:      "svc-pump@" + req.GetBase().GetDomain().GetName(),
				}}
			}
		case "identity":
			resp.Identities = append(resp.Identities, &anypb.Any{TypeUrl: "type.googleapis.com/" + member, Value: opaque})
		case "profile":
			resp.Profiles = append(resp.Profiles, &pluginv1.ProfileContribution{
				Surface: grant.GetSurface(),
				Name:    "night-shift",
				Settings: &structpb.Struct{Fields: map[string]*structpb.Value{
					"peak_hour": structpb.NewNumberValue(2),
				}},
			})
		default:
			return nil, status.Errorf(codes.InvalidArgument, "surface %q was not claimed", grant.GetSurface())
		}
	}
	return resp, nil
}

func (p *fullPlugin) Initialize(_ context.Context, req *pluginv1.InitializeRequest) (*pluginv1.InitializeResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.initialized, p.seed, p.config, p.environment = true, req.GetSeed(), req.GetConfig(), req.GetEnvironmentContext()
	return &pluginv1.InitializeResponse{}, nil
}

func (p *fullPlugin) OnEnvironmentChange(_ context.Context, req *pluginv1.OnEnvironmentChangeRequest) (*pluginv1.OnEnvironmentChangeResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.environment = req.GetEnvironmentContext()
	return &pluginv1.OnEnvironmentChangeResponse{}, nil
}

func (p *fullPlugin) Generate(req *pluginv1.GenerateRequest, stream grpc.ServerStreamingServer[pluginv1.GenerateResponse]) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.initialized {
		return status.Error(codes.FailedPrecondition, "Generate before Initialize")
	}
	if req.GetTranslation() != nil {
		records := p.translated
		p.translated = nil
		return stream.Send(&pluginv1.GenerateResponse{Records: records})
	}
	tick := req.GetTick()
	systems := p.environment.GetEnvironment().GetSystems()
	draw := splitMix64(uint64(p.seed) ^ tick.GetIndex())
	host := systems[draw%uint64(len(systems))].GetHostname()
	payload, err := anypb.New(logOf(host, fmt.Sprintf("draw %016x", draw), tick.GetTime().AsTime()))
	if err != nil {
		return err
	}
	// Two messages, which the host reads as one sequence.
	if err := stream.Send(&pluginv1.GenerateResponse{Records: []*pluginv1.Record{{Payload: payload}}}); err != nil {
		return err
	}
	return stream.Send(&pluginv1.GenerateResponse{Records: []*pluginv1.Record{
		{Payload: &anypb.Any{TypeUrl: pumpURL, Value: opaque}},
	}})
}

func (p *fullPlugin) Consume(_ context.Context, req *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	resp := &pluginv1.ConsumeResponse{}
	for i, record := range req.GetRecords() {
		switch {
		case len(record.GetPayload().GetValue()) == 0:
			resp.Rejected = append(resp.Rejected, &pluginv1.RejectedRecord{Index: uint32(i), Reason: "empty payload"})
		case req.GetTranslation() != nil:
			payload, err := anypb.New(logOf("pump", fmt.Sprintf("%x", record.GetPayload().GetValue()), time.Unix(0, 0)))
			if err != nil {
				return nil, err
			}
			p.translated = append(p.translated, &pluginv1.Record{Payload: payload})
		default:
			p.delivered = append(p.delivered, record)
		}
	}
	return resp, nil
}

func (p *fullPlugin) Start(context.Context, *pluginv1.StartRequest) (*pluginv1.StartResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.running = true
	return &pluginv1.StartResponse{}, nil
}

func (p *fullPlugin) Stop(context.Context, *pluginv1.StopRequest) (*pluginv1.StopResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.running = false
	return &pluginv1.StopResponse{}, nil
}

// connect serves plugin in memory and returns the host's client for it.
func connect(t *testing.T, plugin pluginv1.PluginServiceServer, opts ...grpc.ServerOption) pluginv1.PluginServiceClient {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer(opts...)
	pluginv1.RegisterPluginServiceServer(server, plugin)
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	conn, err := grpc.NewClient("passthrough:///plugin",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, conn.Close())
		server.Stop()
		assert.NoError(t, <-served)
	})
	return pluginv1.NewPluginServiceClient(conn)
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// generate reads a Generate stream to its end. It returns the records that
// arrived even when the stream fails.
func generate(ctx context.Context, client pluginv1.PluginServiceClient, req *pluginv1.GenerateRequest) ([]*pluginv1.Record, error) {
	stream, err := client.Generate(ctx, req)
	if err != nil {
		return nil, err
	}
	var records []*pluginv1.Record
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return records, nil
		}
		if err != nil {
			return records, err
		}
		records = append(records, resp.GetRecords()...)
	}
}

func tick(index uint64) *pluginv1.GenerateRequest {
	at := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC).Add(time.Duration(index) * time.Second)
	return &pluginv1.GenerateRequest{Purpose: &pluginv1.GenerateRequest_Tick{Tick: &pluginv1.Tick{
		Index: index, Time: timestamppb.New(at),
	}}}
}

func initializeRequest(seed int64) *pluginv1.InitializeRequest {
	return &pluginv1.InitializeRequest{
		Seed: seed,
		EnvironmentContext: &pluginv1.EnvironmentContext{
			Revision: 1,
			Environment: &environmentv1.Environment{
				SchemaVersion: 1,
				Systems:       []*environmentv1.System{{Hostname: "thor-web-01"}, {Hostname: "odin-db-02"}, {Hostname: "frey-app-03"}},
			},
		},
	}
}

func assertProtoEqual(t *testing.T, want, got proto.Message) {
	t.Helper()
	assert.True(t, proto.Equal(want, got), "want %v\ngot  %v", want, got)
}

func assertRecordsEqual(t *testing.T, want, got []*pluginv1.Record) {
	t.Helper()
	require.Len(t, got, len(want))
	for i := range want {
		assertProtoEqual(t, want[i], got[i])
	}
}

// TestLifecycle takes one plugin with every capability through the whole call
// order.
func TestLifecycle(t *testing.T) {
	ctx := testContext(t)
	plugin := &fullPlugin{}
	client := connect(t, plugin)

	described, err := client.Describe(ctx, &pluginv1.DescribeRequest{})
	require.NoError(t, err)
	assert.Equal(t, []uint32{1}, described.GetInterfaceVersions())
	assert.Equal(t, "full", described.GetName())

	contributed, err := client.Contribute(ctx, &pluginv1.ContributeRequest{
		Seed: 7,
		Grants: []*pluginv1.SurfaceGrant{
			{Surface: "environment.users", Mode: pluginv1.ContributionMode_CONTRIBUTION_MODE_ADD},
		},
		Base: &environmentv1.Environment{SchemaVersion: 1, Domain: &environmentv1.Domain{Name: "contoso.com"}},
	})
	require.NoError(t, err)
	require.Len(t, contributed.GetEnvironment().GetUsers(), 1)
	assert.Equal(t, "svc-pump@contoso.com", contributed.GetEnvironment().GetUsers()[0].GetUpn())

	_, err = generate(ctx, client, tick(0))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	first := initializeRequest(7)
	first.Config, err = structpb.NewStruct(map[string]any{"site": "det", "racks": []any{1, "two", map[string]any{"three": true}}})
	require.NoError(t, err)
	first.EnvironmentContext.ExtraIdentities = []*anypb.Any{{TypeUrl: pumpURL, Value: opaque}}
	first.EnvironmentContext.Instance = "blitz-1"
	first.EnvironmentContext.PeerInstances = []string{"blitz-0", "blitz-2"}
	_, err = client.Initialize(ctx, first)
	require.NoError(t, err)
	assertProtoEqual(t, first.GetConfig(), plugin.config)
	assertProtoEqual(t, first.GetEnvironmentContext(), plugin.environment)

	_, err = client.Start(ctx, &pluginv1.StartRequest{})
	require.NoError(t, err)
	assert.True(t, plugin.running)

	records, err := generate(ctx, client, tick(0))
	require.NoError(t, err)
	require.Len(t, records, 2)
	assert.Equal(t, logsURL, records[0].GetPayload().GetTypeUrl())
	assert.Equal(t, pumpURL, records[1].GetPayload().GetTypeUrl())

	consumed, err := client.Consume(ctx, &pluginv1.ConsumeRequest{
		Records: []*pluginv1.Record{records[0], {Payload: &anypb.Any{TypeUrl: logsURL}}, records[1]},
	})
	require.NoError(t, err)
	require.Len(t, consumed.GetRejected(), 1)
	assert.Equal(t, uint32(1), consumed.GetRejected()[0].GetIndex())
	assertRecordsEqual(t, records, plugin.delivered)

	translation := described.GetTranslator().GetTranslations()[0]
	_, err = client.Consume(ctx, &pluginv1.ConsumeRequest{Records: records[1:], Translation: translation})
	require.NoError(t, err)
	assert.Len(t, plugin.delivered, 2, "records sent for translation are not delivered")
	translated, err := generate(ctx, client, &pluginv1.GenerateRequest{
		Purpose: &pluginv1.GenerateRequest_Translation{Translation: translation},
	})
	require.NoError(t, err)
	require.Len(t, translated, 1)
	assert.Equal(t, translation.GetToTypeUrl(), translated[0].GetPayload().GetTypeUrl())

	changed := &pluginv1.EnvironmentContext{
		Revision:    2,
		Environment: &environmentv1.Environment{SchemaVersion: 1, Systems: []*environmentv1.System{{Hostname: "loki-new-04"}}},
	}
	_, err = client.OnEnvironmentChange(ctx, &pluginv1.OnEnvironmentChangeRequest{EnvironmentContext: changed})
	require.NoError(t, err)
	records, err = generate(ctx, client, tick(1))
	require.NoError(t, err)
	var generated logspb.ResourceLogs
	require.NoError(t, records[0].GetPayload().UnmarshalTo(&generated))
	assert.Equal(t, "loki-new-04", generated.GetResource().GetAttributes()[0].GetValue().GetStringValue())

	for range 2 { // Stop succeeds when nothing is running
		_, err = client.Stop(ctx, &pluginv1.StopRequest{})
		require.NoError(t, err)
	}
	assert.False(t, plugin.running)
}

// describer answers Describe with a fixed message.
type describer struct {
	pluginv1.UnimplementedPluginServiceServer
	response *pluginv1.DescribeResponse
}

func (d *describer) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return d.response, nil
}

func TestEachCapabilityAlone(t *testing.T) {
	override := pluginv1.ContributionMode_CONTRIBUTION_MODE_OVERRIDE
	tests := map[string]*pluginv1.DescribeResponse{
		"producer":   {Producer: &pluginv1.ProducerCapability{TypeUrls: []string{metricsURL}}},
		"output":     {Output: &pluginv1.OutputCapability{TypeUrls: []string{spansURL, flowsURL}}},
		"translator": {Translator: &pluginv1.TranslatorCapability{Translations: []*pluginv1.Translation{{FromTypeUrl: pumpURL, ToTypeUrl: logsURL}}}},
		"effector":   {Effector: &pluginv1.EffectorCapability{}},
		"datagen_provider": {DatagenProvider: &pluginv1.DatagenProviderCapability{Claims: []*pluginv1.SurfaceClaim{
			{Surface: "naming.hostname", Mode: override, Priority: -5},
		}}},
	}
	for name, want := range tests {
		t.Run(name, func(t *testing.T) {
			want.InterfaceVersions, want.Name = []uint32{1}, "single"
			client := connect(t, &describer{response: want})
			got, err := client.Describe(testContext(t), &pluginv1.DescribeRequest{})
			require.NoError(t, err)
			assertProtoEqual(t, want, got)

			declared := map[string]bool{
				"producer":         got.GetProducer() != nil,
				"output":           got.GetOutput() != nil,
				"translator":       got.GetTranslator() != nil,
				"effector":         got.GetEffector() != nil,
				"datagen_provider": got.GetDatagenProvider() != nil,
			}
			for capability, is := range declared {
				assert.Equal(t, capability == name, is, capability)
			}
		})
	}
}

// A plugin built only for a later interface still answers this version's
// Describe, and fields this version does not know do no harm.
func TestDescribeFromALaterVersion(t *testing.T) {
	response := &pluginv1.DescribeResponse{InterfaceVersions: []uint32{2, 3}, Name: "later"}
	unknown := protowire.AppendString(protowire.AppendTag(nil, 1000, protowire.BytesType), "new")
	response.ProtoReflect().SetUnknown(unknown)
	client := connect(t, &describer{response: response})

	got, err := client.Describe(testContext(t), &pluginv1.DescribeRequest{})
	require.NoError(t, err)
	assert.Equal(t, []uint32{2, 3}, got.GetInterfaceVersions())
	assert.Equal(t, "later", got.GetName())
	assert.Equal(t, unknown, []byte(got.ProtoReflect().GetUnknown()))

	_, err = client.Initialize(testContext(t), &pluginv1.InitializeRequest{})
	assert.Equal(t, codes.Unimplemented, status.Code(err))
}

func TestContributeToEachFamily(t *testing.T) {
	ctx := testContext(t)
	client := connect(t, &fullPlugin{})
	add, override := pluginv1.ContributionMode_CONTRIBUTION_MODE_ADD, pluginv1.ContributionMode_CONTRIBUTION_MODE_OVERRIDE
	resp, err := client.Contribute(ctx, &pluginv1.ContributeRequest{
		Seed: 42,
		Now:  timestamppb.New(time.Unix(1, 0)),
		Grants: []*pluginv1.SurfaceGrant{
			{Surface: "seed.users", Mode: override},
			{Surface: "value.department", Mode: add},
			{Surface: "identity.acme.medical.v1.InfusionPump", Mode: add},
			{Surface: "profile.time", Mode: add},
		},
	})
	require.NoError(t, err)
	assertProtoEqual(t, &pluginv1.ContributeResponse{
		Seeds: []*pluginv1.SeedContribution{{Surface: "seed.users", Seed: -42}},
		Values: []*pluginv1.ValueContribution{{Surface: "value.department", Values: []*pluginv1.WeightedValue{
			{Value: "Radiology", Weight: 3}, {Value: "Pharmacy"},
		}}},
		Identities: []*anypb.Any{{TypeUrl: pumpURL, Value: opaque}},
		Profiles: []*pluginv1.ProfileContribution{{
			Surface: "profile.time", Name: "night-shift",
			Settings: &structpb.Struct{Fields: map[string]*structpb.Value{"peak_hour": structpb.NewNumberValue(2)}},
		}},
	}, resp)

	_, err = client.Contribute(ctx, &pluginv1.ContributeRequest{Grants: []*pluginv1.SurfaceGrant{{Surface: "weather.rain", Mode: add}}})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

// names asks a fresh plugin to name count machines and one storage array, in
// calls of batch subjects.
func names(t *testing.T, seed int64, count, batch int) []string {
	t.Helper()
	client := connect(t, &fullPlugin{})
	config, err := structpb.NewStruct(map[string]any{"site": "det"})
	require.NoError(t, err)
	var subjects []*pluginv1.NameSubject
	for i := range count {
		subjects = append(subjects, &pluginv1.NameSubject{
			Surface: "naming.hostname", Index: uint64(i), DefaultName: fmt.Sprintf("thor-%d", i),
			Subject: &pluginv1.NameSubject_System{System: &environmentv1.System{OsInfo: &environmentv1.OsInfo{Type: "linux"}}},
		})
	}
	subjects = append(subjects, &pluginv1.NameSubject{
		Surface: "naming.hostname", Index: uint64(count), DefaultName: "nimble-01",
		Subject: &pluginv1.NameSubject_StorageSystem{StorageSystem: &environmentv1.StorageSystem{}},
	})
	var got []string
	for start := 0; start < len(subjects); start += batch {
		asked := subjects[start:min(start+batch, len(subjects))]
		resp, err := client.Contribute(testContext(t), &pluginv1.ContributeRequest{
			Seed: seed, Config: config, NameSubjects: asked,
			Grants: []*pluginv1.SurfaceGrant{{Surface: "naming.hostname", Mode: pluginv1.ContributionMode_CONTRIBUTION_MODE_OVERRIDE}},
		})
		require.NoError(t, err)
		require.Len(t, resp.GetNames(), len(asked))
		got = append(got, resp.GetNames()...)
	}
	return got
}

func TestNamingIsReproducible(t *testing.T) {
	want := names(t, 42, 20, 21)
	assert.Equal(t, want, names(t, 42, 20, 1), "the split over calls must not matter")
	assert.NotEqual(t, want, names(t, 43, 20, 21))
	assert.Regexp(t, `^det-linux-\d{3}-0000$`, want[0])
	assert.Empty(t, want[20], "a subject left to Blitz has an empty name")
}

func TestProducerIsReproducible(t *testing.T) {
	run := func(seed int64, ticks ...uint64) map[uint64][]*pluginv1.Record {
		ctx := testContext(t)
		client := connect(t, &fullPlugin{})
		_, err := client.Initialize(ctx, initializeRequest(seed))
		require.NoError(t, err)
		got := map[uint64][]*pluginv1.Record{}
		for _, index := range ticks {
			got[index], err = generate(ctx, client, tick(index))
			require.NoError(t, err)
		}
		return got
	}
	want := run(math.MinInt64, 0, 1, 2)
	// The second plugin starts at tick 1, as after a crash.
	resumed := run(math.MinInt64, 1, 2)
	assertRecordsEqual(t, want[1], resumed[1])
	assertRecordsEqual(t, want[2], resumed[2])
	assert.False(t, proto.Equal(want[0][0], want[1][0]), "ticks differ")
	assert.False(t, proto.Equal(want[0][0], run(5, 0)[0][0]), "seeds differ")

	var generated logspb.ResourceLogs
	require.NoError(t, want[1][0].GetPayload().UnmarshalTo(&generated))
	assert.Equal(t, uint64(tick(1).GetTick().GetTime().AsTime().UnixNano()), generated.GetScopeLogs()[0].GetLogRecords()[0].GetTimeUnixNano())
}

// TestUnknownPayloadsPassThrough routes records from one plugin to another by
// type URL, as the host does, with payloads the host cannot decode.
func TestUnknownPayloadsPassThrough(t *testing.T) {
	ctx := testContext(t)
	producer := connect(t, &fullPlugin{})
	_, err := producer.Initialize(ctx, initializeRequest(1))
	require.NoError(t, err)
	records, err := generate(ctx, producer, tick(0))
	require.NoError(t, err)

	// A known type whose bytes are not what a re-encode gives: a field that the
	// type does not have comes first.
	known, err := proto.Marshal(logOf("thor-web-01", "hello", time.Unix(1, 0)))
	require.NoError(t, err)
	fromNewer := append(protowire.AppendString(protowire.AppendTag(nil, 1000, protowire.BytesType), "new"), known...)
	records = append(records, &pluginv1.Record{Payload: &anypb.Any{TypeUrl: logsURL, Value: fromNewer}})

	routed := map[string][]*pluginv1.Record{}
	for _, record := range records {
		url := record.GetPayload().GetTypeUrl()
		routed[url] = append(routed[url], record)
	}
	require.Len(t, routed[pumpURL], 1)
	_, err = routed[pumpURL][0].GetPayload().UnmarshalNew()
	require.Error(t, err, "this process must not know the type")

	output := &fullPlugin{}
	client := connect(t, output)
	for _, url := range []string{pumpURL, logsURL} {
		_, err = client.Consume(ctx, &pluginv1.ConsumeRequest{Records: routed[url]})
		require.NoError(t, err)
	}
	require.Len(t, output.delivered, 3)
	assert.Equal(t, pumpURL, output.delivered[0].GetPayload().GetTypeUrl())
	assert.Equal(t, opaque, output.delivered[0].GetPayload().GetValue())
	assert.Equal(t, fromNewer, output.delivered[2].GetPayload().GetValue())
}

// TestNativeSignalsArriveWhole sends one record of each native signal through an
// Output and reads it back with its published type.
func TestNativeSignalsArriveWhole(t *testing.T) {
	log := logOf("fw-01", "<134>1 2026-01-02T03:04:05Z fw-01 - - - - deny", time.Unix(5, 6))
	log.ScopeLogs[0].LogRecords[0].Attributes = []*commonpb.KeyValue{
		{Key: "blitz.log.syslog_framed", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}},
	}
	payloads := []proto.Message{
		log,
		&metricspb.ResourceMetrics{ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
			Name: "system.cpu.time", Unit: "s",
			Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
				IsMonotonic: true,
				DataPoints:  []*metricspb.NumberDataPoint{{Value: &metricspb.NumberDataPoint_AsInt{AsInt: math.MaxInt64}}},
			}},
		}}}}},
		&tracepb.ResourceSpans{ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{TraceId: make([]byte, 16), Name: "GET /"}}}}},
		&flowv1.FlowRecord{
			SrcIp: net.IPv4(10, 0, 0, 1).To4(), DstIp: net.ParseIP("2001:db8::1"), Bytes: math.MaxUint64,
			StartTime: timestamppb.New(time.Unix(1, 1)),
			Resource: []*flowv1.Attribute{{Key: "host.ip", Value: &flowv1.Attribute_StringList{
				StringList: &flowv1.StringList{Values: []string{"10.0.0.1", "fe80::1"}},
			}}},
		},
	}
	output := &fullPlugin{}
	client := connect(t, output)
	req := &pluginv1.ConsumeRequest{}
	for _, payload := range payloads {
		req.Records = append(req.Records, pack(t, payload))
	}
	_, err := client.Consume(testContext(t), req)
	require.NoError(t, err)
	require.Len(t, output.delivered, len(payloads))
	for i, want := range payloads {
		got, err := output.delivered[i].GetPayload().UnmarshalNew()
		require.NoError(t, err)
		assertProtoEqual(t, want, got)
	}
}

func TestLargeEnvironmentNeedsARaisedLimit(t *testing.T) {
	req := initializeRequest(1)
	req.EnvironmentContext.Environment.Domain = &environmentv1.Domain{Name: strings.Repeat("x", grpcDefaultLimit)}

	_, err := connect(t, &fullPlugin{}).Initialize(testContext(t), req)
	assert.Equal(t, codes.ResourceExhausted, status.Code(err))

	_, err = connect(t, &fullPlugin{}, grpc.MaxRecvMsgSize(contractLimit)).Initialize(testContext(t), req)
	assert.NoError(t, err)
}

// flood sends 1 MiB messages: count of them and then failure, or without end
// when count is 0.
type flood struct {
	pluginv1.UnimplementedPluginServiceServer
	count   int
	failure error
	stopped chan error
}

func (f *flood) Generate(_ *pluginv1.GenerateRequest, stream grpc.ServerStreamingServer[pluginv1.GenerateResponse]) error {
	resp := &pluginv1.GenerateResponse{Records: []*pluginv1.Record{
		{Payload: &anypb.Any{TypeUrl: pumpURL, Value: make([]byte, 1<<20)}},
	}}
	for sent := 0; f.count == 0 || sent < f.count; sent++ {
		if err := stream.Send(resp); err != nil {
			if f.stopped != nil {
				f.stopped <- err
			}
			return err
		}
	}
	return f.failure
}

func TestATickMayExceedTheMessageLimit(t *testing.T) {
	records, err := generate(testContext(t), connect(t, &flood{count: 6}), tick(0))
	require.NoError(t, err)
	assert.Len(t, records, 6)
}

func TestRecordsBeforeAnErrorArrive(t *testing.T) {
	plugin := &flood{count: 2, failure: status.Error(codes.Unavailable, "broker is down")}
	records, err := generate(testContext(t), connect(t, plugin), tick(0))
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Equal(t, "broker is down", status.Convert(err).Message())
	assert.Len(t, records, 2)
}

func TestTheHostCanEndATickEarly(t *testing.T) {
	plugin := &flood{stopped: make(chan error, 1)}
	client := connect(t, plugin)
	ctx, cancel := context.WithCancel(testContext(t))
	defer cancel()
	stream, err := client.Generate(ctx, tick(0))
	require.NoError(t, err)
	_, err = stream.Recv()
	require.NoError(t, err)
	cancel()
	select {
	case err := <-plugin.stopped:
		assert.Error(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the plugin was not told to stop")
	}
}

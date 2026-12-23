package blitzplugin_test

import (
	"context"
	"testing"

	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const stringIdentity = "identity.google.protobuf.StringValue"

var surfaces = map[string]blitzplugin.Mode{
	"seed.users":        blitzplugin.ModeOverride,
	"seed.dns":          blitzplugin.ModeOverride,
	"value.department":  blitzplugin.ModeAdd,
	"value.title":       blitzplugin.ModeAdd,
	"naming.hostname":   blitzplugin.ModeOverride,
	"environment.users": blitzplugin.ModeAdd,
	stringIdentity:      blitzplugin.ModeAdd,
}

func provider(contribute func(context.Context, *blitzplugin.ContributeRequest) (*blitzplugin.Contribution, error)) blitzplugin.Plugin {
	var claims []blitzplugin.Claim
	for surface, mode := range surfaces {
		claims = append(claims, blitzplugin.Claim{Surface: surface, Mode: mode})
	}
	return blitzplugin.Plugin{Name: "provider", DatagenProvider: &blitzplugin.DatagenProvider{Contributes: claims, Contribute: contribute}}
}

func ask(subjects uint64, granted ...string) *pluginv1.ContributeRequest {
	req := &pluginv1.ContributeRequest{
		Seed: -9, Now: timestamppb.New(noon), Base: &environmentv1.Environment{SchemaVersion: 1},
		Config: &structpb.Struct{Fields: map[string]*structpb.Value{"site": structpb.NewStringValue("north")}},
	}
	for _, surface := range granted {
		req.Grants = append(req.Grants, &pluginv1.SurfaceGrant{Surface: surface, Mode: surfaces[surface]})
	}
	for i := range subjects {
		req.NameSubjects = append(req.NameSubjects, &pluginv1.NameSubject{Surface: "naming.hostname", Index: i})
	}
	return req
}

func TestContributeToEachFamily(t *testing.T) {
	users := &environmentv1.Environment{Users: []*environmentv1.User{{Username: "svc-pump"}}}
	packed, err := anypb.New(wrapperspb.String("pump-8"))
	require.NoError(t, err)
	var got *blitzplugin.ContributeRequest
	host := plugintest.New(t, provider(func(_ context.Context, req *blitzplugin.ContributeRequest) (*blitzplugin.Contribution, error) {
		got = req
		return &blitzplugin.Contribution{
			Seeds: map[string]int64{"seed.users": -4, "seed.dns": 0},
			Values: map[string][]blitzplugin.WeightedValue{
				"value.title":      {{Value: "Nurse"}},
				"value.department": {{Value: "Radiology"}, {Value: "Pharmacy", Weight: 3}},
			},
			Names:       []string{"n-0", ""},
			Environment: users,
			Identities:  []proto.Message{wrapperspb.String("pump-7"), packed},
		}, nil
	}))
	resp, err := host.Contribute(ask(2, "seed.users", "seed.dns", "value.department", "value.title", "naming.hostname",
		"environment.users", stringIdentity))
	require.NoError(t, err)
	identity, err := anypb.New(wrapperspb.String("pump-7"))
	require.NoError(t, err)
	want := &pluginv1.ContributeResponse{
		Seeds: []*pluginv1.SeedContribution{{Surface: "seed.dns"}, {Surface: "seed.users", Seed: -4}},
		Values: []*pluginv1.ValueContribution{
			{Surface: "value.department", Values: []*pluginv1.WeightedValue{{Value: "Radiology"}, {Value: "Pharmacy", Weight: 3}}},
			{Surface: "value.title", Values: []*pluginv1.WeightedValue{{Value: "Nurse"}}},
		},
		Names:       []string{"n-0", ""},
		Environment: &environmentv1.Environment{SchemaVersion: 1, Users: []*environmentv1.User{{Username: "svc-pump"}}},
		Identities:  []*anypb.Any{identity, packed},
	}
	assert.Truef(t, proto.Equal(want, resp), "%v", resp)
	assert.Zero(t, users.GetSchemaVersion(), "the plugin's own message stays as it was")

	assert.Equal(t, surfaces, got.Grants)
	assert.True(t, got.Granted("seed.users"))
	assert.False(t, got.Granted("seed.networks"))
	assert.Equal(t, int64(-9), got.Seed)
	assert.Equal(t, noon, got.Now)
	assert.Equal(t, map[string]any{"site": "north"}, got.Config.Map())
	assert.Equal(t, uint32(1), got.Base.GetSchemaVersion())
	require.Len(t, got.NameSubjects, 2)
	assert.Equal(t, uint64(1), got.NameSubjects[1].GetIndex())
	assert.Equal(t, blitzplugin.DeriveRandom(-9, 3).Uint64(), got.Random(3).Uint64())
}

func TestWrongContributions(t *testing.T) {
	type contribution = blitzplugin.Contribution
	users := &environmentv1.Environment{Users: []*environmentv1.User{{Username: "a"}}}
	traced := &environmentv1.Environment{TraceContext: &environmentv1.TraceContext{}}
	for _, test := range []struct {
		message  string
		subjects uint64
		granted  string
		answer   *contribution
	}{
		{"seeds for [seed.users]", 0, "seed.users", &contribution{}},
		{"seeds for [seed.users]", 0, "seed.users", &contribution{Seeds: map[string]int64{"seed.users": 1, "seed.dns": 1}}},
		{"values for [value.title]", 0, "value.title", nil},
		{"2 names, but it gave 1", 2, "naming.hostname", &contribution{Names: []string{"a"}}},
		{"0 names, but it gave 2", 2, "environment.users", &contribution{Names: []string{"a", "b"}}},
		{"environment.users", 0, stringIdentity, &contribution{Environment: users}},
		{"environment.trace_context", 0, "environment.users", &contribution{Environment: traced}},
		{stringIdentity, 0, "environment.users", &contribution{Identities: []proto.Message{wrapperspb.String("")}}},
		{"identity", 0, stringIdentity, &contribution{Identities: []proto.Message{wrapperspb.String("\xff")}}},
	} {
		host := plugintest.New(t, provider(func(context.Context, *blitzplugin.ContributeRequest) (*contribution, error) {
			return test.answer, nil
		}))
		_, err := host.Contribute(ask(test.subjects, test.granted))
		assertStatus(t, err, codes.Internal, test.message)
	}
}

func TestWrongRequestsToContribute(t *testing.T) {
	host := plugintest.New(t, provider(contributeNothing))
	req := ask(0)
	req.Grants = []*pluginv1.SurfaceGrant{{Surface: "environment.users", Mode: blitzplugin.ModeOverride}}
	_, err := host.Contribute(req)
	assertStatus(t, err, codes.InvalidArgument, "environment.users")
	_, err = host.Contribute(ask(0, "environment.users", "environment.users"))
	assertStatus(t, err, codes.InvalidArgument, "twice")
	req = ask(0, "environment.users")
	req.Base.SchemaVersion = 9
	_, err = host.Contribute(req)
	assertStatus(t, err, codes.FailedPrecondition, "schema version 9")
	req.Base = nil
	_, err = host.Contribute(req)
	assert.NoError(t, err)

	host = plugintest.New(t, provider(func(context.Context, *blitzplugin.ContributeRequest) (*blitzplugin.Contribution, error) {
		return nil, blitzplugin.ConfigErrorf("site is missing")
	}))
	_, err = host.Contribute(req)
	assertStatus(t, err, codes.InvalidArgument, "site is missing")
}

// Blitz asks twice and compares the bytes, since it does not know the type.
func TestIdentitiesAreReproducible(t *testing.T) {
	const surface = "identity.google.protobuf.Struct"
	host := plugintest.New(t, blitzplugin.Plugin{Name: "provider", DatagenProvider: &blitzplugin.DatagenProvider{
		Contributes: []blitzplugin.Claim{{Surface: surface, Mode: blitzplugin.ModeAdd}},
		Contribute: func(context.Context, *blitzplugin.ContributeRequest) (*blitzplugin.Contribution, error) {
			return &blitzplugin.Contribution{Identities: []proto.Message{structWithManyFields()}}, nil
		},
	}})
	request := ask(0)
	request.Grants = []*pluginv1.SurfaceGrant{{Surface: surface, Mode: blitzplugin.ModeAdd}}
	first, err := host.Contribute(request)
	require.NoError(t, err)
	for range 20 {
		again, err := host.Contribute(request)
		require.NoError(t, err)
		require.True(t, proto.Equal(first, again))
	}
}

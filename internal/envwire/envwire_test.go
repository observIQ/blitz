package envwire

import (
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/datagen"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protopath"
	"google.golang.org/protobuf/reflect/protorange"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var fixedNow = time.Date(2026, 3, 4, 5, 6, 7, 89, time.UTC)

// generated returns the environment GenerateEnvironment builds for a fixed seed
// and time. It includes an ESXi host, whose application list is empty rather
// than nil.
func generated(t *testing.T) *datagen.Environment {
	t.Helper()
	seeds := datagen.NewSeedConfig()
	seeds.Shared = 42
	env, err := datagen.GenerateEnvironment(seeds, &datagen.EnvironmentOpts{
		DomainType:      datagen.DomainWindows,
		Now:             fixedNow,
		NetworkCount:    6,
		RequiredHosts:   []datagen.HostRequirement{{OS: datagen.OSESXi}},
		RequiredVendors: []datagen.ApplianceVendor{datagen.VendorF5, datagen.VendorPaloAlto},
		Changes:         datagen.ChangeOpts{Duration: time.Hour, Period: 2000 * time.Hour},
		Failures:        datagen.FailureOpts{Count: 8, Duration: time.Hour, Period: 2000 * time.Hour},
	})
	require.NoError(t, err)
	return env
}

func toBytes(t *testing.T, env *datagen.Environment) []byte {
	t.Helper()
	pb, err := ToProto(env)
	require.NoError(t, err)
	b, err := Marshal(pb)
	require.NoError(t, err)
	return b
}

func fromBytes(t *testing.T, b []byte) *datagen.Environment {
	t.Helper()
	pb, err := Unmarshal(b)
	require.NoError(t, err)
	env, err := FromProto(pb)
	require.NoError(t, err)
	return env
}

func TestRoundTripGeneratedEnvironment(t *testing.T) {
	want := generated(t)
	got := fromBytes(t, toBytes(t, want))

	// The wire does not tell an empty list from a nil one: both read back nil.
	empty := 0
	for _, s := range want.Systems {
		if s.Applications != nil && len(s.Applications) == 0 {
			s.Applications = nil
			empty++
		}
	}
	require.NotZero(t, empty, "the fixture should hold an empty list")
	require.NotEmpty(t, want.Systems)
	assert.Equal(t, want, got)

	require.NotEmpty(t, want.Machines())
	for i, m := range got.Machines() {
		assert.Equal(t, want.Machines()[i].ID, m.ID, "a reader names machines as the writer does")
	}
}

func TestRoundTripEmptyEnvironment(t *testing.T) {
	assert.Equal(t, &datagen.Environment{}, fromBytes(t, toBytes(t, &datagen.Environment{})))
}

// A Samba domain arrives as one, and a domain whose sender does not tell the type has
// Windows controllers.
func TestDomainTypeOnTheWire(t *testing.T) {
	want, err := datagen.GenerateEnvironment(datagen.NewSeedConfig(), &datagen.EnvironmentOpts{DomainType: datagen.DomainSamba, SystemCount: 5, Now: time.Now().UTC()})
	require.NoError(t, err)
	got := fromBytes(t, toBytes(t, want))
	require.Equal(t, want.Domain, got.Domain)
	require.Equal(t, want.Certificates, got.Certificates)

	pb, err := ToProto(&datagen.Environment{Domain: &datagen.DomainIdentity{Name: "corp.example.com"}})
	require.NoError(t, err)
	require.Empty(t, pb.GetDomain().GetType())
	old, err := FromProto(pb)
	require.NoError(t, err)
	require.Equal(t, datagen.DomainWindows, old.Domain.Type)
}

// Presence of a sub-message survives, even when every field in it is zero: a
// nil capability means the device lacks it.
func TestRoundTripKeepsPresence(t *testing.T) {
	want := &datagen.Environment{
		Domain: &datagen.DomainIdentity{Name: "corp.com", Type: datagen.DomainWindows, CA: &datagen.CertAuthority{}},
		NetworkSystems: []*datagen.NetworkSystemIdentity{
			{Firewall: &datagen.FirewallCapability{}},
			{L3Routing: &datagen.L3RoutingCapability{}},
		},
	}
	assert.Equal(t, want, fromBytes(t, toBytes(t, want)))
}

func TestTimesKeepTheInstant(t *testing.T) {
	zone := time.FixedZone("UTC-5", -5*60*60)
	for name, at := range map[string]time.Time{
		"another zone": time.Date(2026, 1, 2, 3, 4, 5, 6, zone),
		"before 1970":  time.Date(1950, 1, 2, 3, 4, 5, 6, time.UTC),
		"not set":      {},
	} {
		t.Run(name, func(t *testing.T) {
			env := &datagen.Environment{Domain: &datagen.DomainIdentity{Name: "corp.com", CA: &datagen.CertAuthority{ValidFrom: at}}}
			decoded := fromBytes(t, toBytes(t, env))
			require.NotNil(t, decoded.Domain)
			require.NotNil(t, decoded.Domain.CA)
			got := decoded.Domain.CA.ValidFrom
			assert.True(t, at.Equal(got), "got %s, want %s", got, at)
			assert.Equal(t, at.IsZero(), got.IsZero())
		})
	}
}

func TestBytesAreStable(t *testing.T) {
	first := toBytes(t, generated(t))
	require.NotEmpty(t, first)
	for range 5 {
		require.Equal(t, first, toBytes(t, generated(t)))
	}
	assert.Equal(t, first, toBytes(t, fromBytes(t, first)), "a decoded environment should encode to the same bytes")
}

// A reader must describe the same hosts as the sender, which depends on list
// order.
func TestDecodedEnvironmentSelectsTheSameHosts(t *testing.T) {
	want := generated(t)
	got := fromBytes(t, toBytes(t, want))
	for _, key := range []string{"apache", "wel", "hostmetrics", "traces"} {
		for ordinal := range 3 {
			w := want.SystemFor(key, ordinal, datagen.HostRequirement{})
			g := got.SystemFor(key, ordinal, datagen.HostRequirement{})
			require.NotNil(t, w)
			require.NotNil(t, g)
			assert.Equal(t, w.Hostname, g.Hostname)
		}
	}
	w, g := want.ApplianceFor("f5", 0, datagen.VendorF5), got.ApplianceFor("f5", 0, datagen.VendorF5)
	require.NotNil(t, w)
	assert.Equal(t, w, g)
}

// Processes that share an environment read the same clocks.
func TestDecodedEnvironmentKeepsTheSameTime(t *testing.T) {
	want := generated(t)
	got := fromBytes(t, toBytes(t, want))
	sender, err := datagen.NewTimeCoordinator(want)
	require.NoError(t, err)
	reader, err := datagen.NewTimeCoordinator(got)
	require.NoError(t, err)
	for i := range 500 {
		at := fixedNow.Add(time.Duration(i) * 67 * time.Second)
		for j := range want.Systems {
			w := sender.Now(want.Systems[j].Clock, at)
			require.NotEqual(t, at, w)
			require.Equal(t, w, reader.Now(got.Systems[j].Clock, at))
		}
		require.Equal(t, sender.Now(want.StorageSystems[0].Clock, at), reader.Now(got.StorageSystems[0].Clock, at))
		require.Equal(t, sender.Now(want.NetworkSystems[0].Clock, at), reader.Now(got.NetworkSystems[0].Clock, at))
	}
}

// Processes that share an environment agree on where its machines are.
func TestDecodedEnvironmentKeepsTheSameLocations(t *testing.T) {
	want := generated(t)
	require.NotEmpty(t, want.Sites)
	got := fromBytes(t, toBytes(t, want))
	sender, err := datagen.NewPhysicalLayout(want)
	require.NoError(t, err)
	reader, err := datagen.NewPhysicalLayout(got)
	require.NoError(t, err)
	for i, s := range want.Systems {
		require.NotNil(t, got.Systems[i].Location)
		w, g := sender.MachinesIn(*s.Location), reader.MachinesIn(*got.Systems[i].Location)
		require.NotEmpty(t, w)
		require.Len(t, g, len(w))
		for j := range w {
			require.Equal(t, w[j].ID, g[j].ID)
		}
		require.Equal(t, sender.PowerFeeds(*s.Location), reader.PowerFeeds(*got.Systems[i].Location))
	}
}

// Processes that share an environment agree on its accounts and certificates.
func TestDecodedEnvironmentKeepsTheSameSecurity(t *testing.T) {
	want := generated(t)
	require.NotNil(t, want.Directory)
	require.NotEmpty(t, want.ServiceAccounts)
	require.NotEmpty(t, want.Certificates)
	got := fromBytes(t, toBytes(t, want))
	require.NoError(t, datagen.ValidateSecurity(got))
	assert.Equal(t, want.Directory, got.Directory)
	assert.Equal(t, want.ServiceAccounts, got.ServiceAccounts)
	assert.Equal(t, want.Credentials, got.Credentials)
	assert.Equal(t, want.Certificates, got.Certificates)
	assert.Equal(t, want.AccessRoles, got.AccessRoles)
	assert.Equal(t, want.AccessPolicies, got.AccessPolicies)
}

// Processes that share an environment agree on what a failure affects.
func TestDecodedEnvironmentKeepsTheSameRelationships(t *testing.T) {
	want := generated(t)
	require.NotEmpty(t, want.Relationships)
	got := fromBytes(t, toBytes(t, want))
	assert.Equal(t, want.Relationships, got.Relationships)
	sender, err := datagen.NewRelationshipGraph(want)
	require.NoError(t, err)
	reader, err := datagen.NewRelationshipGraph(got)
	require.NoError(t, err)
	assert.Equal(t, slices.Collect(sender.All()), slices.Collect(reader.All()))
	affected := 0
	for _, m := range want.Machines() {
		failed := datagen.Endpoint{MachineID: m.ID}
		impacts := sender.Affected(failed)
		assert.Equal(t, impacts, reader.Affected(failed))
		affected += len(impacts)
	}
	assert.Positive(t, affected)
}

// Generators look hosts up while a snapshot is taken. Run with -race.
func TestToProtoWhileHostsAreSelected(t *testing.T) {
	env := generated(t)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() { env.SystemFor("apache", i, datagen.HostRequirement{}) })
		wg.Go(func() {
			_, err := ToProto(env)
			assert.NoError(t, err)
		})
	}
	wg.Wait()
}

// A list must not be shared between an environment and its message, in either
// direction, since each has its own owner.
func TestConversionCopiesLists(t *testing.T) {
	env := filledEnvironment(t, 0)
	pb, err := ToProto(env)
	require.NoError(t, err)
	got, err := FromProto(pb)
	require.NoError(t, err)
	lists := 0
	require.NoError(t, protorange.Range(pb.ProtoReflect(), func(p protopath.Values) error {
		list, ok := p.Index(-1).Value.Interface().(protoreflect.List)
		if !ok || p.Index(-1).Step.FieldDescriptor().Kind() != protoreflect.StringKind {
			return nil
		}
		lists++
		for i := range list.Len() {
			list.Set(i, protoreflect.ValueOfString("changed"))
		}
		return nil
	}))
	require.Greater(t, lists, 20)
	want := filledEnvironment(t, 0)
	assert.Equal(t, want, env, "ToProto shares a list")
	assert.Equal(t, want, got, "FromProto shares a list")
}

func TestTraceContextIsCarried(t *testing.T) {
	pb, err := ToProto(&datagen.Environment{})
	require.NoError(t, err)
	require.Nil(t, pb.GetTraceContext(), "ToProto starts no trace")
	pb.TraceContext = &environmentv1.TraceContext{
		Traceparent: "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
		Tracestate:  "vendor=value",
	}
	b, err := Marshal(pb)
	require.NoError(t, err)
	got, err := Unmarshal(b)
	require.NoError(t, err)
	assert.Equal(t, "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01", got.GetTraceContext().GetTraceparent())
	assert.Equal(t, "vendor=value", got.GetTraceContext().GetTracestate())
}

func TestSchemaVersion(t *testing.T) {
	pb, err := ToProto(&datagen.Environment{})
	require.NoError(t, err)
	require.Equal(t, SchemaVersion, pb.GetSchemaVersion())

	for name, version := range map[string]uint32{"not set": 0, "newer": SchemaVersion + 1} {
		t.Run(name, func(t *testing.T) {
			pb := &environmentv1.Environment{SchemaVersion: version}
			_, err := FromProto(pb)
			require.ErrorIs(t, err, ErrUnsupportedVersion)
			_, err = Marshal(pb)
			require.ErrorIs(t, err, ErrUnsupportedVersion)
			b, err := proto.Marshal(pb)
			require.NoError(t, err)
			_, err = Unmarshal(b)
			require.ErrorIs(t, err, ErrUnsupportedVersion)
		})
	}
}

// A sender with a later revision of the same version adds fields. The reader
// ignores them, and a relay that keeps the message passes them on.
func TestUnknownFieldsAreIgnored(t *testing.T) {
	extra := protowire.AppendString(protowire.AppendTag(nil, 1000, protowire.BytesType), "later")
	pb, err := ToProto(generated(t))
	require.NoError(t, err)
	require.NotEmpty(t, pb.GetSystems())
	want, err := FromProto(pb)
	require.NoError(t, err)
	pb.ProtoReflect().SetUnknown(extra)
	pb.Systems[0].ProtoReflect().SetUnknown(extra)
	b, err := Marshal(pb)
	require.NoError(t, err)

	received, err := Unmarshal(b)
	require.NoError(t, err)
	got, err := FromProto(received)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	relayed, err := Marshal(received)
	require.NoError(t, err)
	assert.Equal(t, b, relayed)
}

func TestToProtoRejects(t *testing.T) {
	year10000 := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	alice := &datagen.UserIdentity{Username: "alice"}
	storage := func(users []*datagen.UserIdentity, admin *datagen.UserIdentity) *datagen.Environment {
		return &datagen.Environment{Users: users, StorageSystems: []*datagen.StorageSystemIdentity{{AdminUserRef: admin}}}
	}
	unnamed := &datagen.UserIdentity{}
	nutanix := &datagen.HCINodeIdentity{ClusterName: "big", OS: &datagen.ApplianceOS{Vendor: "Nutanix", Family: "AOS"}, Hypervisor: datagen.OSInfo{Type: "esxi"}}
	for name, tc := range map[string]struct {
		env  *datagen.Environment
		want string
	}{
		"nil environment":   {nil, "environment is nil"},
		"nil network":       {&datagen.Environment{Networks: []*datagen.NetworkIdentity{nil}}, "networks[0] is nil"},
		"nil user":          {&datagen.Environment{Users: []*datagen.UserIdentity{alice, nil}}, "users[1] is nil"},
		"nil service":       {&datagen.Environment{Systems: []*datagen.SystemIdentity{{Services: []*datagen.ServiceIdentity{nil}}}}, "services[0] is nil"},
		"time out of range": {&datagen.Environment{Domain: &datagen.DomainIdentity{Name: "corp.com", CA: &datagen.CertAuthority{ValidTo: year10000}}}, "ca.valid_to"},
		"admin not a user":  {storage(nil, alice), `"alice"`},
		"admin is a copy":   {storage([]*datagen.UserIdentity{alice}, &datagen.UserIdentity{Username: "alice"}), `"alice"`},
		"admin has no name": {storage([]*datagen.UserIdentity{unnamed}, unnamed), `""`},
		"start too late":    {&datagen.Environment{Start: fixedNow.AddDate(300, 0, 0)}, "the simulation starts in the year 2326,"},
		"nil time server":   {&datagen.Environment{TimeServers: []*datagen.TimeServer{nil}}, "time_servers[0] is nil"},
		"impossible clock":  {&datagen.Environment{Systems: []*datagen.SystemIdentity{{Hostname: "web-01", Clock: &datagen.MachineClock{Upstream: "nobody"}}}}, `"nobody"`},
		"shared address": {&datagen.Environment{Systems: []*datagen.SystemIdentity{
			{Hostname: "web", Interfaces: []datagen.NetworkInterface{{IPv4: "10.0.0.5"}}}, {Hostname: "db", Interfaces: []datagen.NetworkInterface{{IPv4: "10.0.0.5"}}},
		}}, "system/web and system/db both have the address 10.0.0.5"},
		"nil site":             {&datagen.Environment{Sites: []*datagen.Site{nil}}, "sites[0] is nil"},
		"nil rack":             {&datagen.Environment{Sites: []*datagen.Site{{Rooms: []*datagen.Room{{Rows: []*datagen.Row{{Racks: []*datagen.Rack{nil}}}}}}}}, "racks[0] is nil"},
		"unknown place":        {&datagen.Environment{Systems: []*datagen.SystemIdentity{{Hostname: "web-01", Location: &datagen.PhysicalLocation{Site: "nowhere"}}}}, `"nowhere"`},
		"nil credential":       {&datagen.Environment{Credentials: []*datagen.Credential{nil}}, "credentials[0] is nil"},
		"nil computer account": {&datagen.Environment{Directory: &datagen.Directory{ComputerAccounts: []*datagen.ComputerAccount{nil}}}, "computer_accounts[0] is nil"},
		"credential time":      {&datagen.Environment{Credentials: []*datagen.Credential{{DueAt: year10000}}}, "credentials.due_at"},
		"account on no system": {&datagen.Environment{ServiceAccounts: []*datagen.ServiceAccount{{Name: "svc-web", Hosts: []string{"nowhere"}}}}, `"nowhere"`},
		"nil relationship":     {&datagen.Environment{Relationships: []*datagen.Relationship{nil}}, "relationships[0] is nil"},
		"related to nobody":    {&datagen.Environment{Relationships: []*datagen.Relationship{{Type: datagen.TalksTo, From: datagen.Endpoint{MachineID: "system/nobody"}}}}, `"system/nobody"`},
		"endless cluster":      {&datagen.Environment{HCINodes: slices.Repeat([]*datagen.HCINodeIdentity{nutanix}, 49)}, `"big" has more than 48 nodes`},
		"unknown cluster":      {&datagen.Environment{HCINodes: []*datagen.HCINodeIdentity{{ClusterName: "big"}}}, `"big" has the type "no software with no hypervisor"`},
		"nil user program":     {&datagen.Environment{UserPrograms: []*datagen.UserProgram{nil}}, "user_programs[0] is nil"},
		"nil change event":     {&datagen.Environment{ChangeEvents: []*datagen.ChangeEvent{nil}}, "change_events[0] is nil"},
		"change event time":    {&datagen.Environment{ChangeEvents: []*datagen.ChangeEvent{{Time: year10000}}}, "change_events.time"},
		"change to nobody":     {&datagen.Environment{ChangeEvents: []*datagen.ChangeEvent{{Time: fixedNow, Kind: datagen.ChangeDeploy, Target: datagen.Endpoint{MachineID: "system/nobody"}}}}, `"system/nobody"`},
		"parentless part":      {&datagen.Environment{Systems: []*datagen.SystemIdentity{{Hardware: &datagen.Hardware{Components: []datagen.Component{{ID: "fan-1", Type: "fan", Parent: "psu-9"}}}}}}, `"psu-9"`},
		"nil failure":          {&datagen.Environment{Failures: []*datagen.Failure{nil}}, "failures[0] is nil"},
		"failure time":         {&datagen.Environment{Failures: []*datagen.Failure{{Time: year10000}}}, "failures.time"},
		"failure of nobody":    {&datagen.Environment{Failures: []*datagen.Failure{{ID: "f", Time: fixedNow, Kind: datagen.FailureCrash, State: datagen.FailureDown, Lasts: 1, Targets: []datagen.Endpoint{{MachineID: "system/nobody"}}}}}, `"system/nobody"`},
		"nil partition":        {&datagen.Environment{Partitions: []*datagen.Partition{nil}}, "partitions[0] is nil"},
		"unowned machine":      {&datagen.Environment{Systems: []*datagen.SystemIdentity{{Hostname: "web"}}, Partitions: []*datagen.Partition{{Instance: "a"}}}, `"system/web" is in no partition`},
		"network device admin": {&datagen.Environment{NetworkSystems: []*datagen.NetworkSystemIdentity{{AdminUserRef: alice}}}, `"alice"`},
	} {
		t.Run(name, func(t *testing.T) {
			pb, err := ToProto(tc.env)
			require.ErrorContains(t, err, tc.want)
			assert.Nil(t, pb)
		})
	}
}

func TestFromProtoRejects(t *testing.T) {
	nutanix := &environmentv1.HciNode{ClusterName: "big", Os: &environmentv1.ApplianceOs{Vendor: "Nutanix", Family: "AOS"}, Hypervisor: &environmentv1.OsInfo{Type: "esxi"}}
	for name, tc := range map[string]struct {
		pb   *environmentv1.Environment
		want string
	}{
		"nil environment":   {nil, "environment is nil"},
		"unknown domain":    {&environmentv1.Environment{Domain: &environmentv1.Domain{Name: "corp.com", Type: "freeipa"}}, `got "freeipa"`},
		"samba with a CA":   {&environmentv1.Environment{Domain: &environmentv1.Domain{Name: "corp.com", Type: "samba", Ca: &environmentv1.CertAuthority{CommonName: "CA"}}}, `"corp.com" has the certificate authority "CA"`},
		"bad domain name":   {&environmentv1.Environment{Domain: &environmentv1.Domain{Name: "a..b"}}, `domain name "a..b"`},
		"nil system":        {&environmentv1.Environment{Systems: []*environmentv1.System{nil}}, "systems[0] is nil"},
		"start at 1 AD":     {&environmentv1.Environment{Start: timestamppb.New(time.Date(1, 1, 1, 0, 0, 1, 0, time.UTC))}, "the simulation starts in the year 1,"},
		"nil interface":     {&environmentv1.Environment{Systems: []*environmentv1.System{{Interfaces: []*environmentv1.NetworkInterface{nil}}}}, "interfaces[0] is nil"},
		"time out of range": {&environmentv1.Environment{Systems: []*environmentv1.System{{Cert: &environmentv1.Certificate{ValidFrom: &timestamppb.Timestamp{Nanos: -1}}}}}, "cert.valid_from"},
		"impossible clock":  {&environmentv1.Environment{NetworkSystems: []*environmentv1.NetworkSystem{{Hostname: "sw-01", Clock: &environmentv1.MachineClock{Upstream: "nobody"}}}}, `"nobody"`},
		"shared address": {&environmentv1.Environment{
			Systems:        []*environmentv1.System{{Hostname: "web", Interfaces: []*environmentv1.NetworkInterface{{MacAddress: "02:00:00:00:00:01"}}}},
			NetworkSystems: []*environmentv1.NetworkSystem{{Hostname: "sw", ManagementInterface: &environmentv1.NetworkInterface{MacAddress: "02:00:00:00:00:01"}}},
		}, "system/web and network_system/sw both have the address 02:00:00:00:00:01"},
		"nil datacenter":     {&environmentv1.Environment{Sites: []*environmentv1.Site{{Datacenters: []*environmentv1.Datacenter{nil}}}}, "datacenters[0] is nil"},
		"unknown place":      {&environmentv1.Environment{NetworkSystems: []*environmentv1.NetworkSystem{{Hostname: "sw-01", Location: &environmentv1.PhysicalLocation{Site: "nowhere"}}}}, `"nowhere"`},
		"nil role":           {&environmentv1.Environment{AccessRoles: []*environmentv1.AccessRole{nil}}, "access_roles[0] is nil"},
		"credential time":    {&environmentv1.Environment{Credentials: []*environmentv1.Credential{{SetAt: &timestamppb.Timestamp{Nanos: -1}}}}, "credentials.set_at"},
		"role of nobody":     {&environmentv1.Environment{ObjectStores: []*environmentv1.ObjectStore{{Hostname: "s"}}, AccessRoles: []*environmentv1.AccessRole{{ObjectStore: "s", Members: []string{"nobody"}}}}, `"nobody"`},
		"nil relationship":   {&environmentv1.Environment{Relationships: []*environmentv1.Relationship{nil}}, "relationships[0] is nil"},
		"related to nobody":  {&environmentv1.Environment{Relationships: []*environmentv1.Relationship{{Type: "talks_to", From: &environmentv1.RelationshipEndpoint{MachineId: "system/nobody"}}}}, `"system/nobody"`},
		"endless cluster":    {&environmentv1.Environment{HciNodes: slices.Repeat([]*environmentv1.HciNode{nutanix}, 100_000)}, `"big" has more than 48 nodes`},
		"unknown cluster":    {&environmentv1.Environment{HciNodes: []*environmentv1.HciNode{{ClusterName: "big"}}}, `"big" has the type "no software with no hypervisor"`},
		"nil user program":   {&environmentv1.Environment{UserPrograms: []*environmentv1.UserProgram{nil}}, "user_programs[0] is nil"},
		"nil change event":   {&environmentv1.Environment{ChangeEvents: []*environmentv1.ChangeEvent{nil}}, "change_events[0] is nil"},
		"change to nobody":   {&environmentv1.Environment{ChangeEvents: []*environmentv1.ChangeEvent{{Time: timestamppb.New(fixedNow), Kind: "deploy", Target: &environmentv1.RelationshipEndpoint{MachineId: "system/nobody"}}}}, `"system/nobody"`},
		"nil component":      {&environmentv1.Environment{Systems: []*environmentv1.System{{Hardware: &environmentv1.Hardware{Components: []*environmentv1.Component{nil}}}}}, "hardware.components[0] is nil"},
		"parentless part":    {&environmentv1.Environment{Mainframes: []*environmentv1.Mainframe{{Hardware: &environmentv1.Hardware{Components: []*environmentv1.Component{{Id: "fan-1", Type: "fan", Parent: "psu-9"}}}}}}, `"psu-9"`},
		"nil failure":        {&environmentv1.Environment{Failures: []*environmentv1.Failure{nil}}, "failures[0] is nil"},
		"failure of nobody":  {&environmentv1.Environment{Failures: []*environmentv1.Failure{{Id: "f", Time: timestamppb.New(fixedNow), Kind: "crash", State: "down", Lasts: 1, Targets: []*environmentv1.RelationshipEndpoint{{MachineId: "system/nobody"}}}}}, `"system/nobody"`},
		"nil partition":      {&environmentv1.Environment{Partitions: []*environmentv1.Partition{nil}}, "partitions[0] is nil"},
		"machine twice":      {&environmentv1.Environment{Systems: []*environmentv1.System{{Hostname: "web"}}, Partitions: []*environmentv1.Partition{{Instance: "a", MachineIds: []string{"system/web"}}, {Instance: "b", MachineIds: []string{"system/web"}}}}, `"system/web" is in the partitions of "a" and "b"`},
		"unknown admin":      {&environmentv1.Environment{NetworkSystems: []*environmentv1.NetworkSystem{{AdminUsername: "alice"}}}, `"alice"`},
		"traffic at no time": {&environmentv1.Environment{Traffic: &environmentv1.Traffic{Seed: 1}}, "traffic starts in the year 1,"},
		"traffic too early":  {&environmentv1.Environment{Start: timestamppb.New(fixedNow), Traffic: &environmentv1.Traffic{Start: timestamppb.New(fixedNow.Add(-time.Second))}}, "traffic starts at 2026-03-04T05:06:06.000000089Z, before the simulation at 2026-03-04T05:06:07.000000089Z"},
		"traffic too late":   {&environmentv1.Environment{Traffic: &environmentv1.Traffic{Start: timestamppb.New(fixedNow.AddDate(300, 0, 0))}}, "traffic starts in the year 2326,"},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.pb != nil {
				tc.pb.SchemaVersion = SchemaVersion
			}
			env, err := FromProto(tc.pb)
			require.ErrorContains(t, err, tc.want)
			assert.Nil(t, env)
		})
	}
}

func TestMarshalRejectsInvalidText(t *testing.T) {
	pb, err := ToProto(&datagen.Environment{Users: []*datagen.UserIdentity{{FirstName: "\xff"}}})
	require.NoError(t, err)
	_, err = Marshal(pb)
	require.Error(t, err)
}

func TestUnmarshalRejectsDamagedBytes(t *testing.T) {
	b := toBytes(t, generated(t))
	require.NotEmpty(t, b)
	_, err := Unmarshal(b[:len(b)-1])
	require.Error(t, err)
}

// An int is 32 bits on 32-bit ARM, narrower than the wire's int64. The int32
// cases show there what a 64-bit machine cannot.
func TestIntFrom(t *testing.T) {
	c := &converter{}
	assert.Equal(t, int32(math.MaxInt32), intFrom[int32](c, "disk_gb", math.MaxInt32))
	assert.Equal(t, int32(math.MinInt32), intFrom[int32](c, "disk_gb", math.MinInt32))
	require.NoError(t, c.err)
	assert.Zero(t, intFrom[int32](c, "disk_gb", math.MaxInt32+1))
	require.ErrorContains(t, c.err, "disk_gb")
}

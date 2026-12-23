package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envwire"
	"github.com/observiq/blitz/internal/plugintest"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
)

// contribution is a plugin that contributes, for one test.
type contribution struct {
	name    string
	claims  []*pluginv1.SurfaceClaim
	does    plugintest.Contributions
	datagen []string
	seed    int64
	more    func(*plugintest.Plugin)
}

func (c contribution) entry(t *testing.T) config.Plugin {
	t.Helper()
	p := plugintest.Plugin{Description: provider(c.name, c.claims...), Contributions: c.does}
	if c.more != nil {
		c.more(&p)
	}
	e := entry(t, c.name, p)
	e.Datagen, e.Seed = c.datagen, &c.seed
	return e
}

// settings has a domain, and a seed with which no two built-in machines draw the same
// address.
func settings() config.EnvironmentConfig {
	cfg := workgroup()
	cfg.DomainName = "blitz.local"
	return cfg
}

// workgroup is settings without a domain.
func workgroup() config.EnvironmentConfig {
	seed := int64(1)
	return config.EnvironmentConfig{SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}}
}

// build builds the environment of settings with contributions, for what needs says.
func build(t *testing.T, needs config.Needs, from ...contribution) (*datagen.Environment, error) {
	t.Helper()
	return buildWith(t, settings(), needs, from...)
}

func buildWith(t *testing.T, cfg config.EnvironmentConfig, needs config.Needs, from ...contribution) (*datagen.Environment, error) {
	t.Helper()
	entries := make([]config.Plugin, len(from))
	for i, c := range from {
		entries[i] = c.entry(t)
	}
	set := launch(t, Options{}, entries...)
	return cfg.BuildWith(t.Context(), zap.NewNop(), needs, set.Contributor(t.Context()))
}

func mustBuild(t *testing.T, from ...contribution) *datagen.Environment {
	t.Helper()
	env, err := build(t, config.Needs{}, from...)
	require.NoError(t, err)
	_, err = envwire.ToProto(env)
	require.NoError(t, err, "every reader can use it")
	return env
}

func builtIn(t *testing.T) *datagen.Environment {
	t.Helper()
	env, err := settings().Build(nil, nil, nil, 0)
	require.NoError(t, err)
	return env
}

// part returns a part of env as text. It leaves out the times, which follow the
// clock, the locations of storage, which move when a machine is added, and what only
// contributed nodes of a cluster say.
func part(t *testing.T, env *datagen.Environment, name string) string {
	t.Helper()
	pb, err := envwire.ToProto(env)
	require.NoError(t, err)
	field := pb.ProtoReflect().Descriptor().Fields().ByName(protoreflect.Name(name))
	for _, f := range fieldsOf(pb.ProtoReflect()) {
		if f != field {
			pb.ProtoReflect().Clear(f)
		}
	}
	if pb.Domain != nil {
		pb.Domain.Ca.ValidFrom, pb.Domain.Ca.ValidTo = nil, nil
	}
	for _, s := range pb.GetSystems() {
		if s.Cert != nil {
			s.Cert.ValidFrom, s.Cert.ValidTo = nil, nil
		}
	}
	for _, s := range pb.GetStorageSystems() {
		s.Location = nil
	}
	for _, n := range pb.GetHciNodes() {
		n.MaxClusterNodes, n.MaxFailedNodes = 0, nil
	}
	for _, s := range pb.GetObjectStores() {
		s.Location = nil
		for _, n := range s.GetNodes() {
			n.Location = nil
		}
	}
	data, err := envwire.Marshal(&environmentv1.Environment{SchemaVersion: 1})
	require.NoError(t, err)
	body, err := proto.MarshalOptions{Deterministic: true}.Marshal(pb)
	require.NoError(t, err)
	return string(data) + string(body)
}

func fieldsOf(m protoreflect.Message) []protoreflect.FieldDescriptor {
	var out []protoreflect.FieldDescriptor
	for f := range m.Range {
		out = append(out, f)
	}
	return out
}

func answer(surface string, resp *pluginv1.ContributeResponse) plugintest.Contributions {
	if resp == nil {
		return plugintest.Contributions{}
	}
	return plugintest.Contributions{Answers: map[string]*pluginv1.ContributeResponse{surface: resp}}
}

func lists(env *environmentv1.Environment) *pluginv1.ContributeResponse {
	env.SchemaVersion = 1
	return &pluginv1.ContributeResponse{Environment: env}
}

func infusionServer(hostname string) *environmentv1.System {
	return &environmentv1.System{
		Hostname: hostname, Role: "server", Tier: "production", Arch: "amd64", HostId: "4c4c4544-0051-4810-8057-b8c04f4d5231",
		OsInfo:       &environmentv1.OsInfo{Type: "linux", Name: "Ubuntu", Version: "22.04"},
		Applications: []*environmentv1.Application{{Name: "nginx", Version: "1.24.0"}},
	}
}

func adding(name string, systems ...*environmentv1.System) contribution {
	return contribution{
		name: name, claims: []*pluginv1.SurfaceClaim{claim("environment.systems", add, 0)},
		does: answer("environment.systems", lists(&environmentv1.Environment{Systems: systems})),
	}
}

func naming(name, prefix string) contribution {
	return contribution{
		name: name, claims: []*pluginv1.SurfaceClaim{claim("naming.hostname", override, 0)}, datagen: []string{"naming.hostname"},
		does: plugintest.Contributions{NamePrefix: prefix},
	}
}

func hostnames(env *datagen.Environment) map[string]bool {
	out := map[string]bool{}
	for _, m := range env.Machines() {
		out[m.ID] = true
	}
	return out
}

// TestAddingDisturbsNothing covers an addition without any extra configuration: the
// built-in lists stay as they are, and everything derived covers the new machine.
func TestAddingDisturbsNothing(t *testing.T) {
	plain := builtIn(t)
	env := mustBuild(t, adding("a", infusionServer("infusion-01")), adding("b", infusionServer("infusion-02")))
	require.Len(t, env.Systems, len(plain.Systems)+2)
	first, second := env.Systems[len(plain.Systems)], env.Systems[len(plain.Systems)+1]
	require.Equal(t, "infusion-01", first.Hostname, "in the order of the configuration")
	require.Equal(t, "infusion-02", second.Hostname)

	for _, m := range plain.Machines() {
		require.True(t, hostnames(env)[m.ID])
	}
	for _, name := range []string{"domain", "networks", "users", "storage_systems", "object_stores", "time_servers"} {
		require.Equal(t, part(t, plain, name), part(t, env, name), name)
	}
	require.Len(t, env.Groups, len(plain.Groups))
	for i, g := range plain.Groups {
		if g.Name == "Domain Computers" { // the new machines are in it as well
			require.Len(t, env.Groups[i].MemberSIDs, len(g.MemberSIDs)+2)
			require.Equal(t, g.MemberSIDs, env.Groups[i].MemberSIDs[:len(g.MemberSIDs)])
			continue
		}
		require.Equal(t, g, env.Groups[i])
	}
	for i, s := range plain.Systems {
		require.Equal(t, s.HostID, env.Systems[i].HostID)
		require.Equal(t, s.Interfaces, env.Systems[i].Interfaces)
		require.Equal(t, s.Clock, env.Systems[i].Clock)
	}

	// What the plugin left open is filled in.
	require.Equal(t, "infusion-01."+env.Domain.Name, first.FQDN)
	require.Equal(t, "infusion-01", first.Applications[0].SystemRef)
	require.NotEmpty(t, first.Interfaces[0].IPv4)
	require.NotEqual(t, first.Interfaces[0].IPv4, second.Interfaces[0].IPv4)
	require.NotNil(t, first.Clock)
	require.NotNil(t, first.Location)
	accounts := 0
	for _, a := range env.Directory.ComputerAccounts {
		if a.Hostname == "infusion-01" {
			accounts++
		}
	}
	require.Equal(t, 1, accounts)
	require.True(t, slices.ContainsFunc(env.Certificates, func(c *datagen.ServerCertificate) bool { return c.MachineID == "system/infusion-01" }))
}

// ubuntuWithUpdates returns the version and the kernel of an Ubuntu that has some later
// kernels. An update of the releases drops old ones, so none has its name here.
func ubuntuWithUpdates(t *testing.T) (version, kernel string) {
	t.Helper()
	data, err := os.ReadFile("../datagen/os_releases.json")
	require.NoError(t, err)
	var catalog struct {
		Families []struct {
			ID       string
			Releases []struct {
				Builds []struct{ Version, Build string }
			}
		}
	}
	require.NoError(t, json.Unmarshal(data, &catalog))
	for _, f := range catalog.Families {
		for _, r := range f.Releases {
			if f.ID == "ubuntu" && len(r.Builds) > 3 {
				return r.Builds[0].Version, r.Builds[0].Build
			}
		}
	}
	t.Fatal("no Ubuntu with four kernels")
	return "", ""
}

// TestContributedVersionsChangeForwards pins that a change event names the version that
// a contributed machine has, and that one of an unknown release gets no upgrade.
func TestContributedVersionsChangeForwards(t *testing.T) {
	first, firstKernel := ubuntuWithUpdates(t)
	database, _ := datagen.ProgramOf(datagen.OSInfo{Name: "Ubuntu", Version: first}, datagen.ArchAMD64, datagen.AppPostgreSQL)
	require.Greater(t, len(database.Versions), 1)
	server := func(hostname, version, kernel string) *environmentv1.System {
		s := infusionServer(hostname)
		s.Applications[0].Name, s.Applications[0].Version = datagen.AppPostgreSQL, version
		s.OsInfo.Version, s.OsInfo.BuildId = first, kernel
		return s
	}
	set := launch(t, Options{}, adding("a", server("known", database.Versions[0], firstKernel), server("unknown", "99.9", "5.15.0-999-acme")).entry(t))
	upgrades, patches := 0, 0
	for seed := range int64(10) {
		cfg := settings()
		cfg.SeedConfig.ChangeEvents = &seed
		cfg.ChangeEvents = config.EnvironmentChangeEvents{Enabled: true, Duration: time.Hour, Period: 90 * 24 * time.Hour}
		env, err := cfg.BuildWith(t.Context(), zap.NewNop(), config.Needs{}, set.Contributor(t.Context()))
		require.NoError(t, err)
		version, kernel := first, firstKernel
		for _, c := range env.ChangeEvents {
			if c.Kind != datagen.ChangeUpgrade && c.Kind != datagen.ChangePatch {
				continue
			}
			require.NotEqual(t, "system/unknown", c.Target.MachineID, "%s from %s to %s", c.Kind, c.From, c.To)
			if c.Target.MachineID != "system/known" {
				continue
			}
			if c.Kind == datagen.ChangeUpgrade {
				upgrades++
				require.Equal(t, database.Versions[0], c.From)
				require.Contains(t, database.Versions[1:], c.To)
				continue
			}
			patches++
			if c.OS.Version == version { // a new point release is named by its version
				require.Equal(t, kernel, c.From)
				require.Equal(t, c.OS.BuildID, c.To)
			} else {
				require.Equal(t, version, c.From)
				require.Equal(t, c.OS.Version, c.To)
			}
			version, kernel = c.OS.Version, c.OS.BuildID
		}
	}
	require.Positive(t, upgrades)
	require.Positive(t, patches)
}

func TestOverridingHostnames(t *testing.T) {
	plain := builtIn(t)
	env := mustBuild(t, naming("names", "ward"), adding("a", infusionServer("infusion-01")))
	seen := map[string]bool{}
	for _, m := range env.Machines() {
		if m.Kind == datagen.KindStorageSystem {
			continue
		}
		_, name, _ := strings.Cut(m.ID, "/")
		require.Regexp(t, `^ward-00-\d+$`, name)
		require.False(t, seen[name])
		seen[name] = true
	}
	for i, s := range env.Systems[:len(plain.Systems)] {
		require.Equal(t, plain.Systems[i].HostID, s.HostID, "only the names change")
		require.Equal(t, s.Hostname+"."+env.Domain.Name, s.FQDN)
		require.Equal(t, s.FQDN, s.Cert.SubjectCN)
		for _, v := range s.Services {
			require.Equal(t, s.Hostname, v.SystemRef)
		}
		for _, a := range s.Applications {
			require.Equal(t, s.Hostname, a.SystemRef)
		}
	}
	require.Equal(t, "https://"+env.ObjectStores[0].FQDN, env.ObjectStores[0].S3Endpoint)

	// A machine more has the last name, and the others keep theirs.
	alone := mustBuild(t, naming("names", "ward"))
	for i, m := range alone.NetworkSystems {
		require.Equal(t, m.Hostname, env.NetworkSystems[i].Hostname)
	}
	require.Equal(t, alone.EdgeGateways[0].Hostname, env.EdgeGateways[0].Hostname)
	require.NotContains(t, hostnames(alone), "system/"+env.Systems[len(plain.Systems)].Hostname)

	// Without the plugin the built-in names are back.
	require.Equal(t, hostnames(plain), hostnames(builtIn(t)))
}

// TestSameConfigurationSameEnvironment covers repeating a run with plugins, and that
// each has a seed of its own.
func TestSameConfigurationSameEnvironment(t *testing.T) {
	names := naming("names", "ward")
	names.seed = 12
	one, two := mustBuild(t, names, adding("a", infusionServer("x1"))), mustBuild(t, names, adding("a", infusionServer("x1")))
	for _, name := range []string{"domain", "networks", "users", "groups", "systems", "network_systems", "relationships", "directory"} {
		require.Equal(t, part(t, one, name), part(t, two, name), name)
	}
	require.Contains(t, one.Systems[0].Hostname, "ward-12-")
	names.seed = 13
	require.Contains(t, mustBuild(t, names).Systems[0].Hostname, "ward-13-")
}

func TestOverridingSeeds(t *testing.T) {
	seeds := func(value int64) contribution {
		return contribution{
			name: "seeds", claims: []*pluginv1.SurfaceClaim{claim("seed.users", override, 0)}, datagen: []string{"seed.users"},
			does: answer("seed.users", &pluginv1.ContributeResponse{Seeds: []*pluginv1.SeedContribution{{Surface: "seed.users", Seed: value}}}),
		}
	}
	want := settings()
	seven := int64(7)
	want.SeedConfig.Users = &seven
	expected, err := want.Build(nil, nil, nil, 0)
	require.NoError(t, err)
	env := mustBuild(t, seeds(7))
	require.Equal(t, part(t, expected, "users"), part(t, env, "users"))
	require.NotEqual(t, part(t, builtIn(t), "users"), part(t, env, "users"))
	require.Equal(t, part(t, builtIn(t), "networks"), part(t, env, "networks"))
	require.NotEqual(t, part(t, builtIn(t), "users"), part(t, mustBuild(t, seeds(-5)), "users"), "a negative seed is one as well")

	want = settings()
	want.SeedConfig.Shared = &seven
	expected, err = want.Build(nil, nil, nil, 0)
	require.NoError(t, err)
	env = mustBuild(t, contribution{
		name: "shared", claims: []*pluginv1.SurfaceClaim{claim("seed.shared", override, 0)}, datagen: []string{"seed.shared"},
		does: answer("seed.shared", &pluginv1.ContributeResponse{Seeds: []*pluginv1.SeedContribution{{Surface: "seed.shared", Seed: 7}}}),
	})
	require.Equal(t, part(t, expected, "networks"), part(t, env, "networks"))
	require.Equal(t, part(t, expected, "users"), part(t, env, "users"))
}

func values(surface string, mode pluginv1.ContributionMode, list ...*pluginv1.WeightedValue) contribution {
	c := contribution{
		name: "values-" + strings.ToLower(mode.String()[len("CONTRIBUTION_MODE_"):]), claims: []*pluginv1.SurfaceClaim{claim(surface, mode, 0)},
		does: answer(surface, &pluginv1.ContributeResponse{Values: []*pluginv1.ValueContribution{{Surface: surface, Values: list}}}),
	}
	if mode == override {
		c.datagen = []string{surface}
	}
	return c
}

func TestValues(t *testing.T) {
	departments := func(env *datagen.Environment) map[string]int {
		out := map[string]int{}
		for _, u := range env.Users {
			out[u.Department]++
		}
		return out
	}
	env := mustBuild(t, values("value.department", override, &pluginv1.WeightedValue{Value: "Radiology", Weight: 20}, &pluginv1.WeightedValue{Value: "Oncology"}))
	got := departments(env)
	require.Equal(t, len(env.Users), got["Radiology"]+got["Oncology"])
	require.Greater(t, got["Radiology"], got["Oncology"])

	got = departments(mustBuild(t, values("value.department", add, &pluginv1.WeightedValue{Value: "Radiology", Weight: 10})))
	require.NotZero(t, got["Radiology"])
	require.Greater(t, len(got), 2, "the built-in ones stay")

	got = departments(mustBuild(t,
		values("value.department", override, &pluginv1.WeightedValue{Value: "Oncology"}), values("value.department", add, &pluginv1.WeightedValue{Value: "Radiology"})))
	require.Len(t, got, 2)

	env = mustBuild(t, values("value.surname", override, &pluginv1.WeightedValue{Value: "O'Brien"}))
	require.Contains(t, env.Users[0].DisplayName, " O'Brien")
	require.Contains(t, env.Users[0].Username, "o'brien")
	require.NotEqual(t, env.Users[0].Username, env.Users[1].Username)
}

// TestOverridingEveryPart answers each environment surface with what is built in, which
// has to give the built-in environment again.
func TestOverridingEveryPart(t *testing.T) {
	plain := builtIn(t)
	for _, p := range datagen.Parts() {
		t.Run(string(p), func(t *testing.T) {
			t.Parallel()
			surface, requests := "environment."+string(p), filepath.Join(t.TempDir(), "requests")
			env := mustBuild(t, contribution{
				name: "echo", claims: []*pluginv1.SurfaceClaim{claim(surface, override, 0)}, datagen: []string{surface},
				does: plugintest.Contributions{Echo: surface, Requests: requests},
			})
			require.Len(t, plugintest.Requests(t, requests), 2)
			for _, name := range append(datagen.Parts(), "relationships", "sites", "access_roles", "service_accounts") {
				require.Equal(t, part(t, plain, string(name)), part(t, env, string(name)), name)
			}
		})
	}
}

// Active Directory counts in UTF-16, where a character outside of the first 65536 takes two.
func TestTheLongestNamesOfUsers(t *testing.T) {
	for name, char := range map[string]struct {
		text  string
		units int
	}{"ASCII": {"d", 1}, "umlaut": {"\u00fc", 1}, "emoji": {"\U0001f3e5", 2}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			username, department := strings.Repeat(char.text, 20/char.units), strings.Repeat(char.text, 64/char.units)
			user := func(username, department string) contribution {
				return contribution{name: "ward", claims: []*pluginv1.SurfaceClaim{claim("environment.users", add, 0)}, does: answer("environment.users", lists(&environmentv1.Environment{Users: []*environmentv1.User{{
					Username: username, DisplayName: "Nurse One", Upn: "nurse1@blitz.local", Sid: "S-1-5-21-1-2-3-70001", Dn: "CN=Nurse One,DC=blitz,DC=local", Department: department,
				}}}))}
			}
			env := mustBuild(t, user(username, department))
			last := env.Users[len(env.Users)-1]
			require.Equal(t, []string{username, department}, []string{last.Username, last.Department})
			env = mustBuild(t, values("value.department", override, &pluginv1.WeightedValue{Value: department}))
			require.Equal(t, department, env.Users[0].Department)

			_, err := build(t, config.Needs{}, user(username+char.text, department))
			require.ErrorContains(t, err, fmt.Sprintf("has %d characters, and Active Directory takes up to 20", 20+char.units))
			_, err = build(t, config.Needs{}, user(username, department+char.text))
			require.ErrorContains(t, err, fmt.Sprintf("has %d characters, and Active Directory takes up to 64", 64+char.units))
		})
	}
}

// TestContributingWholeTopologies has users, a group of theirs, a subnet and a machine
// in it, which refer to each other.
func TestContributingWholeTopologies(t *testing.T) {
	var claims []*pluginv1.SurfaceClaim
	for _, s := range []string{"environment.networks", "environment.users", "environment.groups", "environment.systems"} {
		claims = append(claims, claim(s, add, 0))
	}
	plain := builtIn(t)
	server := infusionServer("pump-gw-01")
	server.Interfaces = []*environmentv1.NetworkInterface{{Name: "eth0", Ipv4: "10.77.0.9"}, {Name: "eth1", SubnetId: "ward-7"}}
	env := mustBuild(t, contribution{name: "ward", claims: claims, does: plugintest.Contributions{Answers: map[string]*pluginv1.ContributeResponse{
		"environment.networks": lists(&environmentv1.Environment{Networks: []*environmentv1.Network{{Id: "ward-7", Name: "Ward 7", Cidr: "10.77.0.0/29", Gateway: "10.77.0.1", Vlan: 77}}}),
		"environment.users": lists(&environmentv1.Environment{Users: []*environmentv1.User{{
			Username: "nurse1", DisplayName: "Nurse One", Upn: "nurse1@blitz.local", Sid: "S-1-5-21-1-2-3-70001", Dn: "CN=Nurse One,OU=Ward,DC=blitz,DC=local", GroupSids: []string{plain.Groups[1].SID},
		}}}),
		"environment.groups": lists(&environmentv1.Environment{Groups: []*environmentv1.Group{{
			Name: "Ward 7", Sid: "S-1-5-21-1-2-3-70002", Dn: "CN=Ward 7,OU=Groups,DC=blitz,DC=local", Scope: "Global", Type: "Security", MemberSids: []string{"S-1-5-21-1-2-3-70001"},
		}}}),
		"environment.systems": lists(&environmentv1.Environment{Systems: []*environmentv1.System{server}}),
	}}}.fix(func(c *contribution) {
		c.does.Answers["environment.systems"].Environment.Systems[0].Interfaces[0].Ipv4 = "10.77.0.4"
	}))
	nurse := env.Users[len(env.Users)-1]
	require.Equal(t, []string{plain.Groups[1].SID, "S-1-5-21-1-2-3-70002"}, nurse.GroupSIDs, "the user knows the group that lists it")
	require.Contains(t, env.Groups[1].MemberSIDs, nurse.SID, "and the group knows the user that names it")
	ports := env.Systems[len(env.Systems)-1].Interfaces
	require.Equal(t, "ward-7", ports[0].SubnetID)
	require.Equal(t, 77, ports[0].VLAN)
	require.Contains(t, []string{"10.77.0.2", "10.77.0.3", "10.77.0.5", "10.77.0.6"}, ports[1].IPv4)
	require.True(t, slices.ContainsFunc(env.Directory.OrganizationalUnits, func(o *datagen.OrganizationalUnit) bool { return o.Name == "Ward" }))
}

// at is a server with one address.
func at(hostname, ipv4 string) *environmentv1.System {
	s := infusionServer(hostname)
	s.Interfaces = []*environmentv1.NetworkInterface{{Ipv4: ipv4}}
	return s
}

func (c contribution) fix(change func(*contribution)) contribution { change(&c); return c }

func pump(value string) *anypb.Any {
	return &anypb.Any{TypeUrl: "type.googleapis.com/acme.v1.Pump", Value: []byte(value)}
}

// TestExtraIdentitiesReachEveryPlugin follows them to a plugin, over the wire that
// instances share the environment by.
func TestExtraIdentitiesReachEveryPlugin(t *testing.T) {
	env := mustBuild(t, contribution{
		name: "pumps", claims: []*pluginv1.SurfaceClaim{claim("identity.acme.v1.Pump", add, 0)},
		does: answer("identity.acme.v1.Pump", &pluginv1.ContributeResponse{Identities: []*anypb.Any{pump("one"), pump("two")}}),
	})
	pb, err := envwire.ToProto(env)
	require.NoError(t, err)
	received, err := envwire.FromProto(pb)
	require.NoError(t, err)
	got, err := Context(received)
	require.NoError(t, err)
	require.Len(t, got.GetExtraIdentities(), 2)
	require.True(t, proto.Equal(pump("two"), got.GetExtraIdentities()[1]))
	require.Empty(t, got.GetEnvironment().GetExtraIdentities())
	require.Equal(t, uint64(1), got.GetRevision())

	_, err = Context(nil)
	require.Error(t, err)
}

// TestWhatAPluginIsAsked covers the request, and that every question comes twice with
// the second time in the opposite order.
func TestWhatAPluginIsAsked(t *testing.T) {
	requests := filepath.Join(t.TempDir(), "requests")
	c := naming("a", "ward")
	c.claims = append(c.claims, claim("environment.systems", add, 0))
	c.does.Answers = map[string]*pluginv1.ContributeResponse{"environment.systems": lists(&environmentv1.Environment{Systems: []*environmentv1.System{infusionServer("x1")}})}
	c.does.Requests, c.seed = requests, 5
	e := c.entry(t)
	plain, err := structpb.NewStruct(map[string]any{"Site": "North"})
	require.NoError(t, err)
	e.Settings = config.NewPluginSettings(plain)
	set := launch(t, Options{}, e)
	contributor := set.Contributor(t.Context())
	require.False(t, contributor.Used())
	before := time.Now()
	env, err := settings().BuildWith(t.Context(), nil, config.Needs{}, contributor)
	require.NoError(t, err)
	require.True(t, contributor.Used())

	asked := plugintest.Requests(t, requests)
	require.Len(t, asked, 4)
	for i, surface := range []string{"environment.systems", "naming.hostname", "naming.hostname", "environment.systems"} {
		require.Len(t, asked[i].GetGrants(), 1)
		require.Equal(t, surface, asked[i].GetGrants()[0].GetSurface())
		require.Equal(t, int64(5), asked[i].GetSeed())
		require.Equal(t, "North", asked[i].GetConfig().AsMap()["Site"])
		require.WithinRange(t, asked[i].GetNow().AsTime(), before, time.Now())
	}
	require.Equal(t, add, asked[0].GetGrants()[0].GetMode())
	require.Equal(t, override, asked[1].GetGrants()[0].GetMode())
	require.NotEmpty(t, asked[0].GetBase().GetSystems())
	require.Equal(t, env.Domain.CA.ValidFrom.Nanosecond(), asked[0].GetNow().AsTime().Nanosecond(), "the environment has the same now")
	require.True(t, proto.Equal(asked[0], asked[3]))

	subjects := asked[1].GetNameSubjects()
	require.Len(t, subjects, len(env.Machines())-len(env.StorageSystems))
	kinds := map[protoreflect.FieldNumber]int{}
	for i, s := range subjects {
		require.Equal(t, uint64(i), s.GetIndex()) // #nosec G115
		require.Equal(t, "naming.hostname", s.GetSurface())
		m := s.ProtoReflect()
		field := m.WhichOneof(m.Descriptor().Oneofs().ByName("subject"))
		kinds[field.Number()]++
		thing := m.Get(field).Message()
		require.Equal(t, s.GetDefaultName(), thing.Get(thing.Descriptor().Fields().ByName("hostname")).String())
	}
	require.Len(t, kinds, 7)
	require.Equal(t, "x1", subjects[len(subjects)-1].GetDefaultName(), "what is added comes last")
	reversed := asked[2].GetNameSubjects()
	require.True(t, proto.Equal(subjects[0], reversed[len(reversed)-1]))
}

// TestNamingMachinesOfPartitions has machines added for instances, which a plugin names
// when the others have a clock and a location already.
func TestNamingMachinesOfPartitions(t *testing.T) {
	requests := filepath.Join(t.TempDir(), "requests")
	c := naming("a", "ward")
	c.does.Requests = requests
	dc := datagen.HostRequirement{OS: datagen.OSWindows, Roles: []datagen.SystemRole{datagen.RoleDC}}
	env, err := build(t, config.Needs{Partitions: []string{"one", "two", "three"}, Hosts: []datagen.HostRequirement{dc, dc}}, c)
	require.NoError(t, err)
	_, err = envwire.ToProto(env)
	require.NoError(t, err)
	require.Len(t, env.Partitions, 3)

	var positions []uint64
	asked := plugintest.Requests(t, requests)
	require.Greater(t, len(asked), 2, "this needs an instance that lacks something")
	for _, r := range asked[:len(asked)/2] { // the rest asks again
		for _, s := range r.GetNameSubjects() {
			positions = append(positions, s.GetIndex())
		}
	}
	for i, at := range positions {
		require.Equal(t, uint64(i), at) // #nosec G115
	}
	named := 0
	for _, m := range env.Machines() {
		if m.Kind != datagen.KindStorageSystem {
			named++
		}
	}
	require.Len(t, positions, named)
}

func TestSetWithoutContributions(t *testing.T) {
	require.Nil(t, launch(t, Options{}, entry(t, "a", plugintest.Plugin{})).Contributor(t.Context()))
	require.Nil(t, (&Set{}).Contributor(t.Context()))
}

// Real hosts often have two versions of a runtime. They count as one program.
func TestAProgramThatIsInstalledTwice(t *testing.T) {
	runtimes := func(names ...string) *environmentv1.System {
		s := infusionServer("infusion-01")
		s.Applications = nil
		for _, name := range names {
			s.Applications = append(s.Applications, &environmentv1.Application{Name: name, Version: strconv.Itoa(17 + 4*len(s.Applications))})
		}
		return s
	}
	const java, node = "OpenJDK Runtime Environment", "Node.js"
	once, twice := mustBuild(t, adding("java", runtimes(java, node))), mustBuild(t, adding("java", runtimes(java, java, node)))
	require.Len(t, twice.Systems[len(twice.Systems)-1].Applications, 3, "it keeps both")
	require.Equal(t, once.Relationships, twice.Relationships)
	require.NotEmpty(t, once.ServiceAccounts)
	require.Equal(t, once.ServiceAccounts, twice.ServiceAccounts)
}

// Only what Blitz derives is reserved.
func TestAUserCanHaveAnyOtherAccount(t *testing.T) {
	sid := builtIn(t).Domain.DomainSID
	u := func(name, sid string) *environmentv1.User {
		return &environmentv1.User{Username: name, DisplayName: name, Upn: name + "@blitz.local", Sid: sid, Dn: "CN=" + name + ",DC=blitz,DC=local"}
	}
	mustBuild(t, contribution{
		name: "users", claims: []*pluginv1.SurfaceClaim{claim("environment.users", add, 0)},
		does: answer("environment.users", lists(&environmentv1.Environment{Users: []*environmentv1.User{
			u("Administrator", sid+"-500"), u("svc-backup", sid+"-99999"), u("elsewhere", "S-1-5-21-1-2-3-100000"),
		}})),
	})
}

// hciCluster returns the nodes of the cluster "ward-7", each like a built-in one with a change.
func hciCluster(t *testing.T, size int, change func(int, *environmentv1.HciNode)) []*environmentv1.HciNode {
	t.Helper()
	first := everyField(t).HciNodes[0]
	nodes := make([]*environmentv1.HciNode, size)
	for i := range nodes {
		n := proto.CloneOf(first)
		n.Hostname, n.Fqdn, n.Serial, n.ClusterName, n.ManagementInterface = fmt.Sprintf("node-%d", i), "", fmt.Sprintf("SN%d", i), "ward-7", nil
		change(i, n)
		nodes[i] = n
	}
	return nodes
}

// ofAcme gives a node software that Blitz does not know. Its cluster can lose no node.
func ofAcme(n *environmentv1.HciNode, most int64) {
	n.Os = &environmentv1.ApplianceOs{Vendor: "Acme", Family: "Pile", Version: "2.1"}
	n.Hypervisor = &environmentv1.OsInfo{Type: "kvm", Name: "Pile KVM"}
	n.MaxClusterNodes, n.MaxFailedNodes = most, proto.Int64(0)
}

// A plugin can bring the largest cluster that there can be, of a type that only it knows, and
// can add nodes to a built-in cluster. Every other instance takes the environment.
func TestContributedClusters(t *testing.T) {
	builtInCluster := builtIn(t).HCINodes[0].ClusterName
	nodes := hciCluster(t, 128, func(_ int, n *environmentv1.HciNode) { ofAcme(n, 128) })
	ours := hciCluster(t, 5, func(i int, n *environmentv1.HciNode) {
		n.Hostname, n.ClusterName, n.Serial = fmt.Sprintf("ours-%d", i), "ours", fmt.Sprintf("OURS%d", i)
	})
	more := hciCluster(t, 2, func(i int, n *environmentv1.HciNode) {
		n.Hostname, n.ClusterName, n.Serial = fmt.Sprintf("more-%d", i), builtInCluster, fmt.Sprintf("MORE%d", i)
		n.MaxFailedNodes = nil
	})
	env := mustBuild(t, contribution{
		name: "ward", claims: []*pluginv1.SurfaceClaim{claim("environment.hci_nodes", add, 0)},
		does: answer("environment.hci_nodes", lists(&environmentv1.Environment{HciNodes: slices.Concat(nodes, ours, more)})),
	})
	pb, err := envwire.ToProto(env)
	require.NoError(t, err)
	got, err := envwire.FromProto(pb)
	require.NoError(t, err)
	sizes, limits, losses := map[string]int{}, map[int]int{}, map[string]*int{}
	for _, n := range got.HCINodes {
		sizes[n.ClusterName]++
		limits[n.MaxClusterNodes]++
		losses[n.ClusterName] = n.MaxFailedNodes
		require.NotEmpty(t, n.Location.Rack)
	}
	require.Equal(t, map[string]int{"ward-7": 128, "ours": 5, builtInCluster: 5}, sizes)
	require.Equal(t, map[int]int{128: 128, 32: 7, 0: 3}, limits, "a built-in node has none")
	none, one := 0, 1
	require.Equal(t, map[string]*int{"ward-7": &none, "ours": &one, builtInCluster: nil}, losses, "0 is not the same as absent")
}

// TestBadContributions pins that each is an error with the plugin and the surface in
// it, and that nothing falls back to what is built in.
func TestBadContributions(t *testing.T) {
	builtInSID := builtIn(t).Domain.DomainSID
	system := func(change func(*environmentv1.System)) contribution {
		s := infusionServer("infusion-01")
		change(s)
		return adding("bad", s)
	}
	with := func(surface string, mode pluginv1.ContributionMode, resp *pluginv1.ContributeResponse) contribution {
		c := contribution{name: "bad", claims: []*pluginv1.SurfaceClaim{claim(surface, mode, 0)}, does: answer(surface, resp)}
		if mode == override {
			c.datagen = []string{surface}
		}
		return c
	}
	names := func(names ...string) contribution {
		return with("naming.hostname", override, &pluginv1.ContributeResponse{Names: names})
	}
	plain := builtIn(t)
	taken, count := plain.Systems[0], len(plain.Machines())-len(plain.StorageSystems)
	allNames := func(first, second string) []string {
		return append([]string{first, second}, make([]string, count-2)...)
	}

	named := func(surface string, mode pluginv1.ContributionMode, change func(*environmentv1.Environment)) contribution {
		pb, err := envwire.ToProto(plain)
		require.NoError(t, err)
		for _, f := range fieldsOf(pb.ProtoReflect()) {
			if f.Number() >= firstOwnField && "environment."+string(f.Name()) != surface {
				pb.ProtoReflect().Clear(f)
			}
		}
		change(pb)
		return with(surface, mode, lists(pb))
	}
	domain := func(change func(*environmentv1.Domain)) contribution {
		return named("environment.domain", override, func(e *environmentv1.Environment) { change(e.Domain) })
	}
	network := func(change func(*environmentv1.Network)) contribution {
		n := &environmentv1.Network{Id: "ward-7", Name: "Ward 7", Cidr: "10.77.0.0/24", Gateway: "10.77.0.1", Vlan: 77}
		change(n)
		return with("environment.networks", add, lists(&environmentv1.Environment{Networks: []*environmentv1.Network{n}}))
	}
	user := func(change func(*environmentv1.User)) contribution {
		u := &environmentv1.User{Username: "nurse1", DisplayName: "Nurse One", Upn: "nurse1@blitz.local", Sid: "S-1-5-21-1-2-3-70001", Dn: "CN=Nurse One,DC=blitz,DC=local"}
		change(u)
		return with("environment.users", add, lists(&environmentv1.Environment{Users: []*environmentv1.User{u}}))
	}
	group := func(change func(*environmentv1.Group)) contribution {
		g := &environmentv1.Group{Name: "Ward 7", Sid: "S-1-5-21-1-2-3-70002", Dn: "CN=Ward 7,DC=blitz,DC=local", Scope: "Global", Type: "Security"}
		change(g)
		return with("environment.groups", add, lists(&environmentv1.Environment{Groups: []*environmentv1.Group{g}}))
	}
	port := func(p *environmentv1.NetworkInterface) contribution {
		return system(func(s *environmentv1.System) { s.Interfaces = []*environmentv1.NetworkInterface{p} })
	}
	router := func(hardware *environmentv1.NetworkSystem) contribution {
		return with("environment.network_systems", override, lists(&environmentv1.Environment{NetworkSystems: []*environmentv1.NetworkSystem{hardware}}))
	}

	array := func(change func(*environmentv1.StorageSystem)) contribution {
		s := everyField(t).StorageSystems[:1]
		change(s[0])
		return with("environment.storage_systems", override, lists(&environmentv1.Environment{StorageSystems: s}))
	}

	cluster := func(size int, change func(int, *environmentv1.HciNode)) contribution {
		return with("environment.hci_nodes", add, lists(&environmentv1.Environment{HciNodes: hciCluster(t, size, change)}))
	}
	acme := func(most ...int64) func(int, *environmentv1.HciNode) {
		return func(i int, n *environmentv1.HciNode) { ofAcme(n, most[min(i, len(most)-1)]) }
	}
	hyperFlex := func(most int64) func(int, *environmentv1.HciNode) {
		return func(_ int, n *environmentv1.HciNode) { n.MaxClusterNodes = most }
	}

	losing := func(of func(int, *environmentv1.HciNode), lost ...*int64) func(int, *environmentv1.HciNode) {
		return func(i int, n *environmentv1.HciNode) {
			of(i, n)
			n.MaxFailedNodes = lost[min(i, len(lost)-1)]
		}
	}

	refuse := func(c *contribution) {
		c.more = func(p *plugintest.Plugin) { p.Refuse = map[string]string{"contribute": "no licence"} }
	}
	ward := lists(&environmentv1.Environment{Networks: []*environmentv1.Network{{Id: "ward-7", Name: "Ward 7", Cidr: "10.77.0.0/29", Gateway: "10.77.0.1"}}})
	many := infusionServer("infusion-01")
	for i := range 6 {
		many.Interfaces = append(many.Interfaces, &environmentv1.NetworkInterface{Name: "eth" + strconv.Itoa(i), SubnetId: "ward-7"})
	}
	crowded := contribution{
		name: "bad", claims: []*pluginv1.SurfaceClaim{claim("environment.networks", add, 0), claim("environment.systems", add, 0)},
		does: plugintest.Contributions{Answers: map[string]*pluginv1.ContributeResponse{
			"environment.networks": ward, "environment.systems": lists(&environmentv1.Environment{Systems: []*environmentv1.System{many}}),
		}},
	}
	none := config.Needs{}
	const systems = `surface "environment.systems": plugin "bad": `
	const hciNodes = `surface "environment.hci_nodes": plugin "bad": `
	for name, tc := range map[string]struct {
		from  contribution
		needs config.Needs
		want  string
	}{
		"too few names":       {names("a"), none, `surface "naming.hostname": plugin "bad": the number of names is 1, and there are`},
		"invalid name":        {names(allNames("a b", "")...), none, `the name of the system "` + taken.Hostname + `": "a b" is not a hostname`},
		"duplicate name":      {names(allNames("one", "ONE")...), none, `both get the name "ONE"`},
		"name kept elsewhere": {names(allNames("", taken.Hostname)...), none, `both get the name "` + taken.Hostname + `"`},
		"time server":         {names(allNames("ntp-01", "")...), none, `is the name of a time server`},

		"taken hostname": {adding("bad", infusionServer(strings.ToUpper(taken.Hostname))), none, systems + `the system "` + taken.Hostname + `" and the system "` + strings.ToUpper(taken.Hostname) + `" both have the hostname`},
		"no hostname":    {adding("bad", infusionServer("")), none, `"" is not a hostname`},
		"taken address": {system(func(s *environmentv1.System) {
			s.Interfaces = []*environmentv1.NetworkInterface{{Ipv4: taken.Interfaces[0].IPv4}}
		}), none, `the system "` + taken.Hostname + `" and the system "infusion-01" both have the address "` + taken.Interfaces[0].IPv4 + `"`},
		"taken MAC address": {system(func(s *environmentv1.System) {
			s.Interfaces = []*environmentv1.NetworkInterface{{MacAddress: strings.ToUpper(taken.Interfaces[0].MACAddress)}}
		}), none, `both have the address "` + taken.Interfaces[0].MACAddress + `"`},
		"one address twice": {adding("bad", at("infusion-01", "10.10.1.78"), at("infusion-02", "10.10.1.78")), none, `the system "infusion-01" and the system "infusion-02" both have the address "10.10.1.78"`},
		"IPv6 without a range": {contribution{
			name: "bad", claims: []*pluginv1.SurfaceClaim{claim("environment.networks", add, 0), claim("environment.systems", add, 0)},
			does: plugintest.Contributions{Answers: map[string]*pluginv1.ContributeResponse{
				"environment.networks": ward,
				"environment.systems": lists(&environmentv1.Environment{Systems: []*environmentv1.System{func() *environmentv1.System {
					s := infusionServer("infusion-01")
					s.Interfaces = []*environmentv1.NetworkInterface{{SubnetId: "ward-7", Ipv6: "fd00:77::9"}}
					return s
				}()}}),
			}},
		}, none, `its address fd00:77::9 is not one for a machine in the subnet "ward-7"`},
		"foreign address": {system(func(s *environmentv1.System) { s.Interfaces = []*environmentv1.NetworkInterface{{Ipv4: "192.0.2.1"}} }), none, `is in no subnet`},
		"other subnet": {system(func(s *environmentv1.System) {
			s.Interfaces = []*environmentv1.NetworkInterface{{Ipv4: "192.0.2.1", SubnetId: plain.Networks[0].ID}}
		}), none, `is not one for a machine in the subnet`},
		"unknown subnet": {system(func(s *environmentv1.System) { s.Interfaces = []*environmentv1.NetworkInterface{{SubnetId: "nowhere"}} }), none, `it is in the subnet "nowhere"`},
		"clock":          {system(func(s *environmentv1.System) { s.Clock = &environmentv1.MachineClock{Stratum: 1, PollSeconds: 64} }), none, `it has a clock, a location or hardware`},
		"hardware":       {system(func(s *environmentv1.System) { s.Hardware = &environmentv1.Hardware{} }), none, `it has a clock, a location or hardware`},
		"unknown role":   {system(func(s *environmentv1.System) { s.Role = "toaster" }), none, `Blitz has no role "toaster"`},
		"schema version": {with("environment.systems", add, &pluginv1.ContributeResponse{Environment: &environmentv1.Environment{}}), none, `unsupported environment schema version`},
		"no environment": {with("environment.systems", add, &pluginv1.ContributeResponse{}), none, `the answer has no environment`},
		"other part":     {with("environment.systems", add, lists(&environmentv1.Environment{Users: []*environmentv1.User{{}}})), none, `the answer has "users" as well, which is another surface`},
		"other family":   {with("environment.systems", add, &pluginv1.ContributeResponse{Names: []string{"x"}}), none, `the answer has "names", which this surface does not use`},
		"empty override": {with("environment.systems", override, lists(&environmentv1.Environment{})), none, `the new list has no entries`},
		"missing host": {
			with("environment.systems", override, lists(&environmentv1.Environment{Systems: []*environmentv1.System{infusionServer("x")}})),
			config.Needs{Hosts: []datagen.HostRequirement{{OS: datagen.OSWindows, Roles: []datagen.SystemRole{datagen.RoleDC}}}, HostsFor: []string{"the wel generator"}},
			systems + `the wel generator needs a windows dc, and the environment has 0 of the 1 that the configuration takes`,
		},

		"asked again":             {adding("bad").fix(func(c *contribution) { c.does.Once = true }), none, `surface "environment.systems": plugin "bad": contribute: rpc error: code = FailedPrecondition desc = asked before`},
		"seed refused":            {with("seed.users", override, nil).fix(refuse), none, `surface "seed.users": plugin "bad": contribute: `},
		"values refused":          {with("value.title", override, nil).fix(refuse), none, `surface "value.title": plugin "bad": contribute: `},
		"names refused":           {naming("bad", "x").fix(refuse), none, `surface "naming.hostname": plugin "bad": contribute: `},
		"identity refused":        {with("identity.acme.v1.Pump", add, nil).fix(refuse), none, `surface "identity.acme.v1.Pump": plugin "bad": contribute: `},
		"blank title":             {values("value.title", add, &pluginv1.WeightedValue{Value: " x"}), none, `" x" is empty, or has a control character or outer spaces`},
		"department with a comma": {values("value.department", add, &pluginv1.WeightedValue{Value: "R,D"}), none, `"R,D" has a character with a meaning in the names of directory entries`},
		"no room":                 {crowded, none, `the subnet "ward-7", 10.77.0.0/29, has no free IPv4 address left`},

		"other identity":  {with("identity.acme.v1.Pump", add, &pluginv1.ContributeResponse{Identities: []*anypb.Any{{TypeUrl: "type.googleapis.com/acme.v1.Door"}}}), none, `surface "identity.acme.v1.Pump": plugin "bad": the answer has an identity of the type "type.googleapis.com/acme.v1.Door"`},
		"no seed":         {with("seed.users", override, &pluginv1.ContributeResponse{}), none, `surface "seed.users": plugin "bad": the answer does not have exactly one seed`},
		"seed of another": {with("seed.users", override, &pluginv1.ContributeResponse{Seeds: []*pluginv1.SeedContribution{{Surface: "seed.groups"}}}), none, `does not have exactly one seed`},
		"no values":       {with("value.title", override, &pluginv1.ContributeResponse{}), none, `surface "value.title": plugin "bad": the answer does not have exactly one list`},
		"empty values":    {values("value.title", override), none, `there are no values`},
		"long department value": {values("value.department", add, &pluginv1.WeightedValue{Value: strings.Repeat("d", 65)}), none,
			`surface "value.department": plugin "values-add": the department "` + strings.Repeat("d", 65) + `" has 65 characters, and Active Directory takes up to 64`},
		"bad surname":     {values("value.surname", add, &pluginv1.WeightedValue{Value: "de la Cruz"}), none, `cannot become part of a username`},
		"too much weight": {values("value.title", add, &pluginv1.WeightedValue{Value: "x", Weight: 4294967295}), none, `the weights add up to more than`},
		"unsteady":        {naming("bad", "ward").fix(func(c *contribution) { c.does.Unsteady = true }), none, `surface "naming.hostname": plugin "bad": it does not answer the same question the same way. The first difference: names[0] is "ward-00-1" and then "ward-00-2"`},
		"refusal": {adding("bad").fix(func(c *contribution) {
			c.more = func(p *plugintest.Plugin) { p.Refuse = map[string]string{"contribute": "no licence"} }
		}), none, `surface "environment.systems": plugin "bad": contribute: `},
		"crash": {adding("bad").fix(func(c *contribution) { c.does.Crash = "environment.systems" }), none, `surface "environment.systems": plugin "bad": contribute: `},

		"domain missing":        {with("environment.domain", override, lists(&environmentv1.Environment{})), none, `surface "environment.domain": plugin "bad": there is no domain`},
		"domain name":           {domain(func(d *environmentv1.Domain) { d.Name = "a..b" }), none, `the domain name "a..b" is not valid`},
		"forest name":           {domain(func(d *environmentv1.Domain) { d.ForestName = "" }), none, `the forest name "" is not valid`},
		"NetBIOS name":          {domain(func(d *environmentv1.Domain) { d.NetbiosName = "ABCDEFGHIJKLMNOP" }), none, `the NetBIOS name "ABCDEFGHIJKLMNOP" does not have 1 to 15`},
		"domain SID, big part":  {domain(func(d *environmentv1.Domain) { d.DomainSid = "S-1-5-21-1-2-4294967296" }), none, `the SID "S-1-5-21-1-2-4294967296" is not one of a domain`},
		"domain SID":            {domain(func(d *environmentv1.Domain) { d.DomainSid = "S-1-5-32" }), none, `the SID "S-1-5-32" is not one of a domain`},
		"functional level":      {domain(func(d *environmentv1.Domain) { d.FunctionalLevel = "" }), none, `there is no functional level`},
		"domain without a site": {domain(func(d *environmentv1.Domain) { d.Sites = nil }), none, `a site is missing`},
		"no CA":                 {domain(func(d *environmentv1.Domain) { d.Ca = nil }), none, `there is no certificate authority`},
		"CA never valid":        {domain(func(d *environmentv1.Domain) { d.Ca.ValidTo = d.Ca.ValidFrom }), none, `the certificate authority is never valid`},

		"network without a name": {network(func(n *environmentv1.Network) { n.Name = "" }), none, `surface "environment.networks": plugin "bad": network "ward-7" (entry 0): it has no ID or no name`},
		"CIDR":                   {network(func(n *environmentv1.Network) { n.Cidr = "10.77.0.0" }), none, `CIDR`},
		"gateway":                {network(func(n *environmentv1.Network) { n.Gateway = "10.78.0.1" }), none, `the gateway "10.78.0.1" is not an address in 10.77.0.0/24`},
		"multicast":              {network(func(n *environmentv1.Network) { n.Cidr, n.Gateway = "192.0.0.0/2", "" }), none, `192.0.0.0/2 has multicast addresses`},
		"IPv6 multicast":         {network(func(n *environmentv1.Network) { n.Ipv6Cidr = "ff05::/64" }), none, `ff05::/64 has multicast addresses`},
		"VLAN":                   {network(func(n *environmentv1.Network) { n.Vlan = 4095 }), none, `there is no VLAN 4095`},
		"taken CIDR":             {network(func(n *environmentv1.Network) { n.Cidr, n.Gateway = plain.Networks[0].CIDR, "" }), none, `both have the CIDR`},
		"DNS server":             {network(func(n *environmentv1.Network) { n.DnsServers = []string{"dns-01"} }), none, `the DNS server "dns-01" is not an IP address`},
		"wider than a built-in one": {network(func(n *environmentv1.Network) { n.Cidr, n.Gateway = "10.10.0.0/16", "" }), none,
			`surface "environment.networks": plugin "bad": the network "` + plain.Networks[0].ID + `" and the network "ward-7" overlap: ` + plain.Networks[0].CIDR + ` and 10.10.0.0/16`},
		"inside a built-in one": {network(func(n *environmentv1.Network) {
			n.Cidr, n.Gateway = strings.Replace(plain.Networks[1].CIDR, ".0/24", ".64/29", 1), ""
		}), none, `overlap: ` + plain.Networks[1].CIDR},
		"IPv6 range of a built-in one": {network(func(n *environmentv1.Network) { n.Ipv6Cidr = "fd00:10:10::/48" }), none, `and fd00:10:10::/48`},
		"overlap in one answer": {with("environment.networks", override, lists(&environmentv1.Environment{Networks: []*environmentv1.Network{
			{Id: "x1", Name: "X1", Cidr: "172.30.0.0/16", Vlan: 3001}, {Id: "x2", Name: "X2", Cidr: "172.30.1.0/24", Vlan: 3002},
		}})), none, `surface "environment.networks": plugin "bad": the network "x1" and the network "x2" overlap: 172.30.0.0/16 and 172.30.1.0/24`},

		"user without a name": {user(func(u *environmentv1.User) { u.Upn = "" }), none, `surface "environment.users": plugin "bad": user "nurse1" (entry 0): it has no username`},
		"long username":       {user(func(u *environmentv1.User) { u.Username = "nurse-on-the-ward-007" }), none, `user "nurse-on-the-ward-007" (entry 0): the username "nurse-on-the-ward-007" has 21 characters, and Active Directory takes up to 20`},
		"long username, wide": {user(func(u *environmentv1.User) { u.Username = strings.Repeat("\u00fc", 21) }), none, `has 21 characters, and Active Directory takes up to 20`},
		"long department":     {user(func(u *environmentv1.User) { u.Department = strings.Repeat("d", 65) }), none, `the department "` + strings.Repeat("d", 65) + `" has 65 characters, and Active Directory takes up to 64`},
		"user SID":            {user(func(u *environmentv1.User) { u.Sid = "nurse" }), none, `the SID "nurse" is not valid`},
		"user SID, no number": {user(func(u *environmentv1.User) { u.Sid = builtInSID + "-nurse" }), none, `-nurse" is not valid`},
		"user SID, no RID":    {user(func(u *environmentv1.User) { u.Sid = builtInSID + "-" }), none, `-" is not valid`},
		"user SID, two RIDs":  {user(func(u *environmentv1.User) { u.Sid = builtInSID + "-1-x" }), none, `-1-x" is not valid`},
		"user SID, big RID":   {user(func(u *environmentv1.User) { u.Sid = builtInSID + "-4294967296" }), none, `-4294967296" is not valid`},
		"user DN":             {user(func(u *environmentv1.User) { u.Dn = "Nurse" }), none, `the DN "Nurse" is not one of a user`},
		"user in no group":    {user(func(u *environmentv1.User) { u.GroupSids = []string{"S-1-5-1"} }), none, `it is in the group "S-1-5-1", which`},
		"taken username":      {user(func(u *environmentv1.User) { u.Username = strings.ToUpper(plain.Users[0].Username) }), none, `both have the username`},

		"user SID of krbtgt":         {user(func(u *environmentv1.User) { u.Sid = builtInSID + "-502" }), none, `surface "environment.users": plugin "bad": user "nurse1" (entry 0): the SID "` + builtInSID + `-502" is one that Blitz gives`},
		"user SID of krbtgt, padded": {user(func(u *environmentv1.User) { u.Sid = builtInSID + "-0502" }), none, `-0502" is one that Blitz gives`},
		"user SID of a computer":     {user(func(u *environmentv1.User) { u.Sid = builtInSID + "-100000" }), none, `-100000" is one that Blitz gives`},
		"user SID of a service":      {user(func(u *environmentv1.User) { u.Sid = "S-1-5-80-1-2-3-4-5" }), none, `"S-1-5-80-1-2-3-4-5" is one that Blitz gives`},
		"username of krbtgt":         {user(func(u *environmentv1.User) { u.Username = "KRBTGT" }), none, `the username "KRBTGT" is one that Blitz gives`},
		"username of a computer":     {user(func(u *environmentv1.User) { u.Username = "web-01$" }), none, `the username "web-01$" is one that Blitz gives`},
		"username of a program":      {user(func(u *environmentv1.User) { u.Username = "svc-SP-prod" }), none, `the username "svc-SP-prod" is one that Blitz gives`},
		"group SID of computers":     {group(func(g *environmentv1.Group) { g.Sid = builtInSID + "-515" }), none, `-515" is one that Blitz gives`},
		"group name of computers":    {group(func(g *environmentv1.Group) { g.Name = "cert publishers" }), none, `the name "cert publishers" is one that Blitz gives`},
		"group SID of a computer":    {group(func(g *environmentv1.Group) { g.Sid = builtInSID + "-100001" }), none, `-100001" is one that Blitz gives`},

		"group without a name": {group(func(g *environmentv1.Group) { g.Name = "" }), none, `surface "environment.groups": plugin "bad": group "" (entry 0): it has no name`},
		"group SID":            {group(func(g *environmentv1.Group) { g.Sid = "" }), none, `the SID "" is not valid`},
		"group SID, negative":  {group(func(g *environmentv1.Group) { g.Sid = "S-1-5-21-1--2-3-4" }), none, `the SID "S-1-5-21-1--2-3-4" is not valid`},
		"group DN":             {group(func(g *environmentv1.Group) { g.Dn = "CN=Ward" }), none, `the DN "CN=Ward" is not one of a group`},
		"group scope":          {group(func(g *environmentv1.Group) { g.Scope = "World" }), none, `there is no scope "World"`},
		"group type":           {group(func(g *environmentv1.Group) { g.Type = "Mail" }), none, `there is no type "Mail"`},
		"group member":         {group(func(g *environmentv1.Group) { g.MemberSids = []string{"S-1-5-1"} }), none, `its member "S-1-5-1" is no user`},

		"FQDN":                {system(func(s *environmentv1.System) { s.Fqdn = "x.example" }), none, `the FQDN "x.example" is not "infusion-01.blitz.local"`},
		"nameless service":    {system(func(s *environmentv1.System) { s.Services = []*environmentv1.Service{{}} }), none, `a service has no name`},
		"nameless app":        {system(func(s *environmentv1.System) { s.Applications[0].Name = "" }), none, `an application has no name`},
		"app of another host": {system(func(s *environmentv1.System) { s.Applications[0].SystemRef = "x" }), none, `a service or application is on "x"`},
		"another domain":      {system(func(s *environmentv1.System) { s.Domain = "x" }), none, `it is in the domain "x"`},
		"unknown OS":          {system(func(s *environmentv1.System) { s.OsInfo.Type = "plan9" }), none, `Blitz has no operating system type "plan9"`},
		"nameless OS":         {system(func(s *environmentv1.System) { s.OsInfo.Name = "" }), none, `its operating system has no name`},
		"DC on Linux":         {system(func(s *environmentv1.System) { s.Role = "dc" }), none, `it is a domain controller that runs linux`},
		"unknown tier":        {system(func(s *environmentv1.System) { s.Tier = "prod" }), none, `Blitz has no tier "prod"`},
		"no host ID":          {system(func(s *environmentv1.System) { s.HostId = "" }), none, `it has no host ID`},
		"foreign certificate": {system(func(s *environmentv1.System) { s.Cert = &environmentv1.Certificate{Issuer: "x"} }), none, `its certificate is from "x"`},
		"unknown arch":        {system(func(s *environmentv1.System) { s.Arch = "vax" }), none, `Blitz has no architecture "vax"`},
		"negative cores":      {system(func(s *environmentv1.System) { s.CpuCores = -1 }), none, systems + `system "infusion-01" (entry 0): cpu_cores is -1, and has to be from 0 to 8192`},
		"negative memory":     {system(func(s *environmentv1.System) { s.MemoryMb = -1 }), none, systems + `system "infusion-01" (entry 0): memory_mb is -1`},
		"memory in bytes":     {system(func(s *environmentv1.System) { s.MemoryMb = 64 << 30 }), none, `memory_mb is 68719476736, and has to be from 0 to 268435456`},
		"disk in bytes":       {system(func(s *environmentv1.System) { s.DiskGb = 2_000_000_000 }), none, `disk_gb is 2000000000, and has to be from 0 to 1073741824`},
		"never valid":         {system(func(s *environmentv1.System) { s.Cert = &environmentv1.Certificate{Issuer: plain.Domain.CA.CommonName} }), none, `its certificate is never valid`},
		"same interface name": {system(func(s *environmentv1.System) {
			s.Interfaces = []*environmentv1.NetworkInterface{{Name: "eth0"}, {Name: "eth0"}}
		}), none, systems + `system "infusion-01" (entry 0): the interface name "eth0" is there twice`},
		"cluster with too many nodes": {cluster(33, hyperFlex(128)), none, hciNodes + `the hyperconverged cluster "ward-7" has more than 32 nodes, the most of a cluster of the type "Cisco HX Data Platform with esxi"`},
		"cluster over its own limit":  {cluster(9, acme(8)), none, hciNodes + `the hyperconverged cluster "ward-7" has more than 8 nodes, its max_cluster_nodes`},
		"cluster without a limit":     {cluster(3, acme(0)), none, hciNodes + `hci_node "node-0" (entry 0): max_cluster_nodes is 0, and has to be from 1 to 128`},
		"HyperFlex without a limit":   {cluster(3, hyperFlex(0)), none, hciNodes + `hci_node "node-0" (entry 0): max_cluster_nodes is 0, and has to be from 1 to 128`},
		"second node without a limit": {cluster(3, acme(8, 0)), none, hciNodes + `hci_node "node-1" (entry 1): max_cluster_nodes is 0, and has to be from 1 to 128`},
		"negative cluster limit":      {cluster(3, acme(-1)), none, hciNodes + `hci_node "node-0" (entry 0): max_cluster_nodes is -1, and has to be from 1 to 128`},
		"cluster limit over 128":      {cluster(3, acme(129)), none, hciNodes + `hci_node "node-0" (entry 0): max_cluster_nodes is 129, and has to be from 1 to 128`},
		"cluster without its losses":  {cluster(3, losing(acme(8), nil)), none, hciNodes + `the hyperconverged cluster "ward-7" has the type "Acme Pile with kvm"`},
		"second node without losses":  {cluster(3, losing(acme(8), proto.Int64(1), nil)), none, hciNodes + `the hyperconverged cluster "ward-7" has the type "Acme Pile with kvm"`},
		"negative losses":             {cluster(3, losing(acme(8), proto.Int64(-1))), none, hciNodes + `the hyperconverged cluster "ward-7" has the max_failed_nodes -1, and one of 3 nodes of the type "Acme Pile with kvm" can lose 0 to 2`},
		"every node lost":             {cluster(3, losing(acme(8), proto.Int64(3))), none, hciNodes + `the hyperconverged cluster "ward-7" has the max_failed_nodes 3, and one of 3 nodes of the type "Acme Pile with kvm" can lose 0 to 2`},
		"two losses":                  {cluster(3, losing(acme(8), proto.Int64(1), proto.Int64(2))), none, hciNodes + `the hyperconverged cluster "ward-7" has nodes with the max_failed_nodes 1 and 2`},
		"more than HyperFlex can":     {cluster(4, losing(hyperFlex(32), proto.Int64(2))), none, hciNodes + `the hyperconverged cluster "ward-7" has the max_failed_nodes 2, and one of 4 nodes of the type "Cisco HX Data Platform with esxi" can lose 0 to 1`},
		"two cluster limits":          {cluster(3, acme(8, 8, 9)), none, hciNodes + `the hyperconverged cluster "ward-7" has nodes with the max_cluster_nodes 8 and 9`},
		"controller like a part":      {array(func(s *environmentv1.StorageSystem) { s.Controllers[0].Id = "fan-1" }), none, `surface "environment.storage_systems": plugin "bad": storage_system`},
		"interface like a part":       {port(&environmentv1.NetworkInterface{Name: "disk-1"}), none, `the interface name "disk-1" is the name of another part of the machine`},
		"no IPv4 address":             {port(&environmentv1.NetworkInterface{Ipv4: "::1"}), none, `"::1" is not an IPv4 address`},
		"no IPv6 address":             {port(&environmentv1.NetworkInterface{Ipv6: "10.0.0.1"}), none, `"10.0.0.1" is not an IPv6 address`},
		"no MAC address":              {port(&environmentv1.NetworkInterface{MacAddress: "x"}), none, `"x" is not a MAC address`},
		"other VLAN":                  {port(&environmentv1.NetworkInterface{SubnetId: plain.Networks[0].ID, Vlan: 5}), none, `it is in the VLAN 5, and the subnet`},
		"appliance address": {named("environment.object_stores", override, func(e *environmentv1.Environment) {
			bare(e)
			e.ObjectStores[0].ManagementInterface = &environmentv1.NetworkInterface{Ipv4: "x"}
		}), none, `"x" is not an IPv4 address`},
		"later hostname": {with("environment.systems", override, lists(&environmentv1.Environment{Systems: []*environmentv1.System{infusionServer(plain.EdgeGateways[0].Hostname)}})), none, systems + `the system "` + plain.EdgeGateways[0].Hostname + `" and the edge_gateway`},

		"missing vendor": {router(switchOf(t, plain)), config.Needs{
			Vendors: []datagen.ApplianceVendor{plain.NetworkSystems[0].Vendor, plain.NetworkSystems[0].Vendor}, VendorsFor: []string{"the paloalto generator", "the f5 generator"},
		}, `surface "environment.network_systems": plugin "bad": the f5 generator needs a device of vendor "` + string(plain.NetworkSystems[0].Vendor) + `", and the environment has 1 of the 2`},
		"missing router": {router(switchOf(t, plain)), config.Needs{Routers: 3, OwnRouters: 3}, `the flow generators need 3 devices that route (l3_routing), and the environment has `},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env, err := build(t, tc.needs, tc.from)
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, env)
			var refused *datagen.SeedError
			require.Equal(t, !anySeed[name], errors.As(err, &refused), "whether another seed can help: %v", err)
		})
	}
}

// anySeed has the cases of TestBadContributions that no other seed can help with: a call
// that fails, an answer that is not one to the question, and
// values, which are asked for before anything is drawn.
var anySeed = map[string]bool{
	"asked again": true, "seed refused": true, "values refused": true, "names refused": true, "identity refused": true, "refusal": true, "crash": true,
	"schema version": true, "no environment": true, "other part": true, "other family": true, "other identity": true, "unsteady": true,
	"no seed": true, "seed of another": true, "no values": true, "empty values": true, "blank title": true, "bad surname": true,
	"department with a comma": true, "long department value": true, "too much weight": true,
}

// TestARefusedContributionTriesAnotherSeed has a plugin whose machine has the MAC address
// that a built-in one gets with the first seed. The plugin itself keeps the seed that it
// got at the start.
func TestARefusedContributionTriesAnotherSeed(t *testing.T) {
	cfg := workgroup()
	cfg.SeedConfig.Shared = nil
	first := cfg.ResolveSharedSeed()
	fixed := workgroup()
	fixed.SeedConfig.Shared = &first
	plain, err := fixed.Build(nil, nil, nil, 0)
	require.NoError(t, err)
	mac := plain.Systems[0].Interfaces[0].MACAddress

	pump := infusionServer("infusion-01")
	pump.Interfaces = []*environmentv1.NetworkInterface{{MacAddress: mac}}
	journal := filepath.Join(t.TempDir(), "requests")
	from := contribution{
		name: "pumps", seed: 12, datagen: []string{"seed.users"},
		claims: []*pluginv1.SurfaceClaim{claim("environment.systems", add, 0), claim("seed.users", override, 0)},
		does: plugintest.Contributions{Requests: journal, Answers: map[string]*pluginv1.ContributeResponse{
			"environment.systems": lists(&environmentv1.Environment{Systems: []*environmentv1.System{pump}}),
			"seed.users":          {Seeds: []*pluginv1.SeedContribution{{Surface: "seed.users", Seed: 7}}},
		}},
	}
	set := launch(t, Options{}, from.entry(t))
	core, logs := observer.New(zap.InfoLevel)
	env, err := cfg.BuildWith(t.Context(), zap.New(core), config.Needs{}, set.Contributor(t.Context()))
	require.NoError(t, err)
	require.Equal(t, mac, env.Systems[len(env.Systems)-1].Interfaces[0].MACAddress)

	rejected := logs.FilterMessage("impossible environment with this random seed").All()
	require.NotEmpty(t, rejected)
	require.Equal(t, first, rejected[0].ContextMap()["shared"])
	require.Contains(t, rejected[0].ContextMap()["error"], `surface "environment.systems": plugin "pumps": `)
	require.Contains(t, rejected[0].ContextMap()["error"], mac)
	for _, e := range logs.FilterMessage("datagen seeds initialized").All() {
		require.EqualValues(t, 7, e.ContextMap()["users"])
	}

	// Only the answers for the environment in use are asked for twice.
	asked := map[string]int{}
	requests := plugintest.Requests(t, journal)
	for _, r := range requests {
		asked[r.GetGrants()[0].GetSurface()]++
		require.EqualValues(t, 12, r.GetSeed())
		require.True(t, proto.Equal(requests[0].GetNow(), r.GetNow()), "the time is the same in every try")
	}
	require.Equal(t, map[string]int{"seed.users": 2, "environment.systems": len(rejected) + 2}, asked)

	_, err = fixed.BuildWith(t.Context(), zap.NewNop(), config.Needs{}, set.Contributor(t.Context()))
	require.ErrorContains(t, err, fmt.Sprintf(`impossible environment with this seed (%d): surface "environment.systems": plugin "pumps": `, first))
}

// TestAPluginThatNoSeedSuits pins that Blitz stops the search, and does not start one when
// the plugin is broken.
func TestAPluginThatNoSeedSuits(t *testing.T) {
	cfg := workgroup()
	cfg.SeedConfig.Shared = nil
	tries := func(from contribution) (int, error) {
		core, logs := observer.New(zap.InfoLevel)
		_, err := cfg.BuildWith(t.Context(), zap.New(core), config.Needs{}, launch(t, Options{}, from.entry(t)).Contributor(t.Context()))
		return logs.FilterMessage("datagen seeds initialized").Len(), err
	}
	n, err := tries(adding("bad", infusionServer("ntp-01")))
	require.ErrorContains(t, err, `no valid environment with 25 random seeds, so the requested environment is likely impossible. The last reason: surface "environment.systems": plugin "bad": `)
	require.Equal(t, 25, n)

	unsteady := naming("bad", "ward")
	unsteady.does.Unsteady = true
	n, err = tries(unsteady)
	require.ErrorContains(t, err, "it does not answer the same question the same way")
	require.NotContains(t, err.Error(), "random seeds")
	require.Equal(t, 1, n)
}

// bare takes out of the machines in e what Blitz fills in.
func bare(e *environmentv1.Environment) {
	for _, s := range e.GetSystems() {
		s.Clock, s.Location, s.Hardware = nil, nil, nil
	}
	for _, o := range e.GetObjectStores() {
		o.Fqdn, o.S3Endpoint, o.ManagementInterface, o.Clock, o.Location = "", "", nil, nil, nil
		for _, n := range o.Nodes {
			n.Location, n.Hardware = nil, nil
		}
	}
	for _, n := range e.GetNetworkSystems() {
		n.Fqdn, n.ManagementInterface, n.Clock, n.Location, n.Hardware = "", nil, nil, nil, nil
		for _, port := range n.Interfaces {
			port.MacAddress = ""
		}
	}
}

func switchOf(t *testing.T, env *datagen.Environment) *environmentv1.NetworkSystem {
	t.Helper()
	pb, err := envwire.ToProto(env)
	require.NoError(t, err)
	bare(pb)
	return pb.GetNetworkSystems()[0]
}

// TestAddingAnAppliance covers what Blitz fills in for one.
func TestAddingAnAppliance(t *testing.T) {
	pb, err := envwire.ToProto(builtIn(t))
	require.NoError(t, err)
	bare(pb)
	store, device := pb.GetObjectStores()[0], pb.GetNetworkSystems()[0]
	store.Hostname, device.Hostname = "ward-s3", "ward-sw"
	device.AdminUsername = pb.GetUsers()[1].GetUsername()
	env := mustBuild(t, contribution{
		name: "a", claims: []*pluginv1.SurfaceClaim{claim("environment.object_stores", add, 0), claim("environment.network_systems", add, 0)},
		does: plugintest.Contributions{Answers: map[string]*pluginv1.ContributeResponse{
			"environment.object_stores":   lists(&environmentv1.Environment{ObjectStores: []*environmentv1.ObjectStore{store}}),
			"environment.network_systems": lists(&environmentv1.Environment{NetworkSystems: []*environmentv1.NetworkSystem{device}}),
		}},
	})
	s3 := env.ObjectStores[len(env.ObjectStores)-1]
	require.Equal(t, "https://ward-s3."+env.Domain.Name, s3.S3Endpoint)
	require.NotEmpty(t, s3.ManagementInterface.IPv4)
	require.NotNil(t, s3.Location)
	sw := env.NetworkSystems[len(env.NetworkSystems)-1]
	require.Equal(t, "ward-sw."+env.Domain.Name, sw.FQDN)
	require.Same(t, env.Users[1], sw.AdminUserRef)
	require.NotEmpty(t, sw.ManagementInterface.MACAddress)
}

// distinct asserts that no two machines of env have the same address.
func distinct(t *testing.T, env *datagen.Environment) {
	t.Helper()
	require.NoError(t, datagen.ValidateAddresses(env))
}

// TestBuiltInMachinesMakeRoom has a plugin replace one part, with the addresses of
// built-in machines in parts before and after it.
func TestBuiltInMachinesMakeRoom(t *testing.T) {
	plain := builtIn(t)
	pb, err := envwire.ToProto(plain)
	require.NoError(t, err)
	bare(pb)
	device := pb.GetNetworkSystems()[0]
	host, gateway := plain.Systems[0].Interfaces[0], plain.EdgeGateways[0].ManagementInterface
	device.ManagementInterface = &environmentv1.NetworkInterface{Ipv4: host.IPv4, Ipv6: host.IPv6, MacAddress: gateway.MACAddress}
	env := mustBuild(t, contribution{
		name: "a", claims: []*pluginv1.SurfaceClaim{claim("environment.network_systems", override, 0)}, datagen: []string{"environment.network_systems"},
		does: answer("environment.network_systems", lists(&environmentv1.Environment{NetworkSystems: []*environmentv1.NetworkSystem{device}})),
	})
	got := env.NetworkSystems[0].ManagementInterface
	require.Equal(t, []string{host.IPv4, host.IPv6, gateway.MACAddress}, []string{got.IPv4, got.IPv6, got.MACAddress})
	distinct(t, env)
	moved := env.Systems[0].Interfaces[0]
	require.NotEqual(t, host.IPv4, moved.IPv4)
	require.Equal(t, []string{host.SubnetID, host.MACAddress}, []string{moved.SubnetID, moved.MACAddress}, "it keeps the rest")
	require.NotEqual(t, gateway.MACAddress, env.EdgeGateways[0].ManagementInterface.MACAddress)
	require.Equal(t, gateway.IPv4, env.EdgeGateways[0].ManagementInterface.IPv4)
	require.Equal(t, plain.Systems[1].Interfaces, env.Systems[1].Interfaces, "the others stay")
}

// TestFullSubnetsGetAnotherLikeThem covers a contributed subnet that has no room for the
// built-in machines, and no VLAN.
func TestFullSubnetsGetAnotherLikeThem(t *testing.T) {
	env := mustBuild(t, contribution{
		name: "a", claims: []*pluginv1.SurfaceClaim{claim("environment.networks", override, 0)}, datagen: []string{"environment.networks"},
		does: answer("environment.networks", lists(&environmentv1.Environment{Networks: []*environmentv1.Network{
			{Id: "ward-7", Name: "Ward 7", Cidr: "10.77.0.0/29", Gateway: "10.77.0.1"},
		}})),
	})
	require.Len(t, env.Networks, 2)
	require.Equal(t, "Ward 7-02", env.Networks[1].Name)
	require.Zero(t, env.Networks[1].VLAN)
	distinct(t, env)
	for _, s := range env.Systems {
		require.Empty(t, s.Interfaces[0].IPv6, "the subnet has no range for it")
	}
}

// TestAnAddressSaysWhichSubnet has a host with an address of one family. The other one
// can only be in the same subnet, so a full one takes no such host.
func TestAnAddressSaysWhichSubnet(t *testing.T) {
	host := infusionServer("infusion-01")
	host.Interfaces = []*environmentv1.NetworkInterface{{Name: "eth0", Ipv6: "fd00:10:10:1::77"}}
	only4 := infusionServer("infusion-02")
	only4.Interfaces = []*environmentv1.NetworkInterface{{Name: "eth0", Ipv4: "10.10.1.250"}}
	env := mustBuild(t, adding("a", host, only4))
	for _, s := range env.Systems[len(env.Systems)-2:] {
		require.Equal(t, "net-01", s.Interfaces[0].SubnetID)
		require.True(t, strings.HasPrefix(s.Interfaces[0].IPv4, "10.10.1."), s.Interfaces[0].IPv4)
	}
	require.Equal(t, "10.10.1.250", env.Systems[len(env.Systems)-1].Interfaces[0].IPv4)
	require.Empty(t, env.Systems[len(env.Systems)-1].Interfaces[0].IPv6)

	large := settings()
	large.Counts.Systems = 400
	set := launch(t, Options{}, adding("a", host).entry(t))
	_, err := large.BuildWith(t.Context(), zap.NewNop(), config.Needs{}, set.Contributor(t.Context()))
	require.ErrorContains(t, err, `surface "environment.systems": plugin "a"`)
	require.ErrorContains(t, err, `"infusion-01"`)
	require.ErrorContains(t, err, `the subnet "net-01", 10.10.1.0/24, has no free IPv4 address left`)
}

// TestAStoreInSeveralDatacenters has a store with more nodes than fit in one, under
// everything that Blitz derives from the machines.
func TestAStoreInSeveralDatacenters(t *testing.T) {
	pb, err := envwire.ToProto(builtIn(t))
	require.NoError(t, err)
	bare(pb)
	store := pb.ObjectStores[0]
	store.Hostname, store.Fqdn, store.S3Endpoint, store.ManagementInterface = "archive-01", "", "", nil
	node := store.Nodes[0]
	store.Nodes = nil
	for i := range 300 {
		n := proto.CloneOf(node)
		n.Name = "node-" + strconv.Itoa(i+1)
		store.Nodes = append(store.Nodes, n)
	}
	set := launch(t, Options{}, contribution{
		name: "a", claims: []*pluginv1.SurfaceClaim{claim("environment.object_stores", add, 0)},
		does: answer("environment.object_stores", lists(&environmentv1.Environment{ObjectStores: []*environmentv1.ObjectStore{store}})),
	}.entry(t))
	cfg := settings()
	cfg.Failures = config.EnvironmentFailures{Enabled: true, Count: 12}
	cfg.Traffic.Enabled = true
	env, err := cfg.BuildWith(t.Context(), zap.NewNop(), config.Needs{}, set.Contributor(t.Context()))
	require.NoError(t, err)
	got := env.ObjectStores[len(env.ObjectStores)-1]
	require.Len(t, got.Nodes, 300)
	require.Nil(t, got.Location)
	data, err := envwire.ToProto(env)
	require.NoError(t, err)
	_, err = envwire.FromProto(data)
	require.NoError(t, err)
}

// TestDerivedPartsCoverContributedMachines has a fleet of a plugin alone, under
// everything that Blitz derives from the machines.
func TestDerivedPartsCoverContributedMachines(t *testing.T) {
	pb, err := envwire.ToProto(builtIn(t))
	require.NoError(t, err)
	bare(pb)
	known, unknown := pb.GetNetworkSystems()[0], proto.CloneOf(pb.GetNetworkSystems()[0])
	known.Hostname, unknown.Hostname = "ward-sw", "ward-sw2"
	unknown.Model, unknown.Serial = "Ward 9000", "W9000"
	var hosts []*environmentv1.System
	for _, name := range []string{"pump-1", "pump-2", "pump-3"} {
		hosts = append(hosts, infusionServer(name))
	}
	cfg := settings()
	cfg.ChangeEvents.Enabled, cfg.Failures.Enabled, cfg.Traffic.Enabled = true, true, true
	set := launch(t, Options{}, contribution{
		name:    "ward",
		claims:  []*pluginv1.SurfaceClaim{claim("environment.systems", override, 0), claim("environment.network_systems", override, 0)},
		datagen: []string{"environment.systems", "environment.network_systems"},
		does: plugintest.Contributions{Answers: map[string]*pluginv1.ContributeResponse{
			"environment.systems":         lists(&environmentv1.Environment{Systems: hosts}),
			"environment.network_systems": lists(&environmentv1.Environment{NetworkSystems: []*environmentv1.NetworkSystem{known, unknown}}),
		}},
	}.entry(t))
	bound := false
	env, err := cfg.BuildWith(t.Context(), zap.NewNop(), config.Needs{Bind: func(env *datagen.Environment) error {
		bound = env.Systems[0].Hostname == "pump-1" && env.Systems[0].Hardware != nil
		return nil
	}}, set.Contributor(t.Context()))
	require.NoError(t, err)
	require.True(t, bound, "generators are bound to the final machines")
	_, err = envwire.ToProto(env)
	require.NoError(t, err)

	require.NoError(t, datagen.ValidateHardware(env))
	require.NoError(t, datagen.ValidateFailures(env))
	require.NoError(t, datagen.ValidateChangeEvents(env))
	for _, s := range env.Systems {
		require.NotEmpty(t, s.Hardware.Components, s.Hostname)
	}
	require.NotEmpty(t, env.NetworkSystems[0].Hardware.Components)
	require.Nil(t, env.NetworkSystems[1].Hardware, "Blitz does not know what is in this model")
	require.NotNil(t, env.Failures)
	require.NotNil(t, env.Traffic)
}

func TestFirstDifference(t *testing.T) {
	type response = pluginv1.ContributeResponse
	unknown := &response{}
	unknown.ProtoReflect().SetUnknown([]byte{0xf8, 0x7f, 1})
	seed := func(surface string) *response {
		return &response{Seeds: []*pluginv1.SeedContribution{{Surface: surface}}}
	}
	hosts := func(names ...string) *response {
		e := &environmentv1.Environment{}
		for _, n := range names {
			e.Systems = append(e.Systems, &environmentv1.System{Hostname: n})
		}
		return &response{Environment: e}
	}
	for want, pair := range map[string][2]*response{
		"":                                     {hosts("a"), hosts("a")},
		`seeds[0].surface is "a" and then "b"`: {seed("a"), seed("b")},
		`environment.systems[1].hostname is "b" and then "c"`:                    {hosts("a", "b"), hosts("a", "c")},
		"environment.systems has 1 entries and then 2":                           {hosts("a"), hosts("a", "b")},
		"environment is there only once":                                         {hosts(), {}},
		"identities[0].value has other bytes":                                    {{Identities: []*anypb.Any{pump("a")}}, {Identities: []*anypb.Any{pump("b")}}},
		"the answer differs in a field that this version of Blitz does not know": {unknown, {}},
	} {
		require.Equal(t, want, firstDifference("", pair[0].ProtoReflect(), pair[1].ProtoReflect()))
	}
}

// TestBuildEndsWithItsContext covers a plugin that never answers.
func TestBuildEndsWithItsContext(t *testing.T) {
	journal := filepath.Join(t.TempDir(), "journal")
	c := adding("slow")
	c.more = func(p *plugintest.Plugin) { p.Hang, p.Journal = "contribute", journal }
	ctx, cancel := context.WithCancel(t.Context())
	set := launch(t, Options{}, c.entry(t))
	failed := make(chan error, 1)
	go func() {
		_, err := settings().BuildWith(t.Context(), nil, config.Needs{}, set.Contributor(ctx))
		failed <- err
	}()
	require.Eventually(t, func() bool { return len(plugintest.Journal(t, journal)) == 2 }, 30*time.Second, 5*time.Millisecond)
	cancel()
	require.ErrorIs(t, <-failed, context.Canceled)
}

// TestContributionsAreLogged pins that the log says who has replaced what and because
// of what, and which plugin only adds although it could do more.
func TestContributionsAreLogged(t *testing.T) {
	const surface = "environment.users"
	both := func(name string) contribution {
		return contribution{
			name: name, claims: []*pluginv1.SurfaceClaim{claim(surface, override, 0), claim(surface, add, 0)},
			does: plugintest.Contributions{Echo: surface, Answers: map[string]*pluginv1.ContributeResponse{surface + " add": lists(&environmentv1.Environment{})}},
		}
	}
	logged := func(entries ...config.Plugin) map[string][]map[string]any {
		core, logs := observer.New(zap.InfoLevel)
		set := launch(t, Options{Logger: zap.New(core)}, entries...)
		require.Zero(t, logs.FilterField(zap.String("surface", surface)).Len(), "nobody knows yet whether this instance builds the environment")
		_, err := settings().BuildWith(t.Context(), nil, config.Needs{}, set.Contributor(t.Context()))
		require.NoError(t, err)
		out := map[string][]map[string]any{}
		for _, e := range logs.FilterField(zap.String("surface", surface)).All() {
			fields := e.ContextMap()
			delete(fields, "surface")
			out[e.Message] = append(out[e.Message], fields)
		}
		return out
	}
	const replaced, only, added = "a plugin has replaced a built-in part of the simulated environment",
		"a plugin only adds to a part of the simulated environment that it could also replace", "a plugin has added to the simulated environment"
	users := int64(len(builtIn(t).Users))
	a, b := both("a").entry(t), both("b").entry(t)
	adds := []map[string]any{{"plugin": "a", "entries": int64(0)}, {"plugin": "b", "entries": int64(0)}}
	how := `add "environment.users" to datagen in the plugin's entry`
	require.Equal(t, map[string][]map[string]any{
		only: {{"plugin": "a", "to_replace_it": how}, {"plugin": "b", "to_replace_it": how}}, added: adds,
	}, logged(a, b))

	seven := int32(7)
	b.Priority = &seven
	require.Equal(t, map[string][]map[string]any{
		replaced: {{"plugin": "b", "because": "priority is 7", "entries": users, "passed_over": []any{"a"}}}, added: adds[:1],
	}, logged(a, b))

	a.Datagen = []string{surface}
	require.Equal(t, map[string][]map[string]any{
		replaced: {{"plugin": "a", "because": "datagen lists the surface", "entries": users, "passed_over": []any{"b"}}}, added: adds[1:],
	}, logged(a, b))
}

package envwire

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/datagen"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// excluded lists the fields that never leave the process, as "Type.Field",
// with the reason. Every other field reachable from datagen.Environment must
// be on the wire. docs/environment-schema.md repeats this list.
var excluded = map[string]string{
	"Environment.mu":           "lock, meaningless in another process",
	"Environment.behind":       "when the sending process joined by its own clock, if that was before the start; the reader finds its own",
	"Environment.hostPicks":    "which host each configured generator describes, redone by the reader for its own config",
	"Environment.devicePicks":  "which device each configured generator describes, redone by the reader for its own config",
	"Environment.machinePicks": "which machine each hardware generator describes, redone by the reader for its own config",
	"Environment.graph":        "a cache of what the rest tells, built again by the reader",
	"Environment.bindings":     "the generators the sending process runs, recorded by the reader for its own config",
	"Environment.own":          "the machines the sending process speaks for, set by the reader from its own name",
	"Environment.instance":     "the name that own belongs to, set together with it",
}

// references lists the fields that point at a user of the same environment,
// with the wire field that carries the user's username.
var references = map[string]protoreflect.Name{
	"StorageSystemIdentity.AdminUserRef": "admin_username",
	"NetworkSystemIdentity.AdminUserRef": "admin_username",
}

// wireOnly lists the wire fields that describe the snapshot itself, so no
// datagen field feeds them.
var wireOnly = map[protoreflect.FullName]bool{
	"blitz.environment.v1.Environment.schema_version": true,
	"blitz.environment.v1.Environment.trace_context":  true,
}

var timeType = reflect.TypeFor[time.Time]()

// TestEveryFieldIsOnTheWire fails when a struct reachable from
// datagen.Environment gains a field that is neither converted nor excluded. A
// wire field must carry the datagen field of the same name, so two fields that
// are swapped fail too.
func TestEveryFieldIsOnTheWire(t *testing.T) {
	// Every other field gets its own value, but a bool has only two. Each pass
	// sets bools from another bit of the running count, so any two bools near
	// each other differ in some pass. In the last pass every bool is true, so one that
	// is not converted cannot stay false in all of them.
	for bit := range 5 {
		t.Run(fmt.Sprintf("pass %d", bit), func(t *testing.T) {
			env := filledEnvironment(t, bit)
			pb, err := ToProto(env)
			require.NoError(t, err)

			c := &comparison{t: t, goFields: map[string]bool{}, wireFields: map[protoreflect.FullName]bool{}}
			c.message(reflect.ValueOf(env).Elem(), pb.ProtoReflect())
			c.reportUnvisited(pb.ProtoReflect().Descriptor(), map[protoreflect.FullName]bool{})
			for _, listed := range [][]string{keys(excluded), keys(references)} {
				for _, field := range listed {
					assert.True(t, c.goFields[field], "%s is listed in this test but no longer exists", field)
				}
			}

			b, err := Marshal(pb)
			require.NoError(t, err)
			decoded, err := Unmarshal(b)
			require.NoError(t, err)
			got, err := FromProto(decoded)
			require.NoError(t, err)
			assert.Equal(t, env, got, "a field on the wire was not read back")
			require.Len(t, got.Users, 2)
			require.Len(t, got.StorageSystems, 2)
			require.Len(t, got.NetworkSystems, 2)
			assert.Same(t, got.Users[0], got.StorageSystems[0].AdminUserRef)
			assert.Same(t, got.Users[1], got.NetworkSystems[1].AdminUserRef)
		})
	}
}

func keys(m any) []string {
	var out []string
	for _, k := range reflect.ValueOf(m).MapKeys() {
		out = append(out, k.String())
	}
	return out
}

// filledEnvironment returns an Environment with a distinct non-zero value in
// every field that belongs on the wire.
func filledEnvironment(t *testing.T, bit int) *datagen.Environment {
	t.Helper()
	env := &datagen.Environment{}
	n := 0
	fill(t, reflect.ValueOf(env).Elem(), &n, bit)
	for i := range env.StorageSystems {
		env.StorageSystems[i].AdminUserRef = env.Users[i]
		env.NetworkSystems[i].AdminUserRef = env.Users[i]
	}
	// The domain has a type and names that Blitz accepts.
	env.Domain.Type, env.Domain.Name, env.Domain.ForestName = datagen.DomainWindows, "corp.example.com", "example.com"
	env.Domain.NetBIOSName, env.DNSSuffix = "CORP", "hosts.example.com"
	// Clocks have to form a hierarchy. Their other values stay as filled.
	first, second := env.TimeServers[0], env.TimeServers[1]
	first.Clock.Upstream, first.Clock.Stratum = "", 1
	second.Clock.Upstream, second.Clock.Stratum = first.Hostname, 2
	for i := range env.Systems {
		for _, m := range []*datagen.MachineClock{
			env.Systems[i].Clock, env.StorageSystems[i].Clock, env.NetworkSystems[i].Clock, env.ObjectStores[i].Clock,
			env.BackupAppliances[i].Clock, env.HCINodes[i].Clock, env.Mainframes[i].Clock, env.EdgeGateways[i].Clock,
		} {
			m.Upstream, m.Stratum = second.Hostname, 3
		}
	}
	// A cluster is of a type that Blitz knows.
	for i, family := range []datagen.ApplianceOSFamily{datagen.FamilyAOS, datagen.FamilyVSAN} {
		h := env.HCINodes[i]
		h.OS.Vendor, h.OS.Family = []datagen.ApplianceVendor{datagen.VendorNutanix, datagen.VendorVMware}[i], family
		h.Hypervisor.Type = datagen.OSESXi
	}
	// Every location has to be a slot of its own in a rack that exists, and racks
	// have at most 100 units.
	height := 0
	for _, site := range env.Sites {
		rooms := site.Rooms
		for _, d := range site.Datacenters {
			rooms = append(rooms, d.Rooms...)
		}
		for _, room := range rooms {
			for _, row := range room.Rows {
				for _, r := range row.Racks {
					height++
					r.Units = height
				}
			}
		}
	}
	rack := env.Sites[1].Datacenters[1].Rooms[1].Rows[1].Racks[1]
	rack.Units = 100
	unit := 0
	place := func(l *datagen.PhysicalLocation) {
		unit++
		*l = datagen.PhysicalLocation{
			Site: env.Sites[1].Name, Datacenter: env.Sites[1].Datacenters[1].Name, Room: env.Sites[1].Datacenters[1].Rooms[1].Name,
			Row: env.Sites[1].Datacenters[1].Rooms[1].Rows[1].Name, Rack: rack.Name, Unit: unit, Units: 1,
		}
	}
	for i := range env.Systems {
		for _, l := range []*datagen.PhysicalLocation{
			env.Systems[i].Location, env.StorageSystems[i].Location, env.NetworkSystems[i].Location,
			env.BackupAppliances[i].Location, env.HCINodes[i].Location, env.Mainframes[i].Location, env.EdgeGateways[i].Location,
		} {
			place(l)
		}
		for j := range env.ObjectStores[i].Nodes {
			place(env.ObjectStores[i].Nodes[j].Location)
		}
		// A store's own location has no units, because its nodes fill them.
		place(env.ObjectStores[i].Location)
		env.ObjectStores[i].Location.Unit, env.ObjectStores[i].Location.Units = 0, 0
	}
	// Every address belongs to one machine and is in the subnet it names.
	env.Networks[0].CIDR, env.Networks[0].IPv6CIDR, env.Networks[0].Gateway = "10.1.0.0/24", "fd00::/64", "10.1.0.1"
	host := 1
	address := func(i *datagen.NetworkInterface) {
		host++
		i.IPv4, i.IPv6 = fmt.Sprintf("10.1.0.%d", host), fmt.Sprintf("fd00::%d", host)
		i.MACAddress, i.SubnetID = fmt.Sprintf("02:00:00:00:00:%02x", host), env.Networks[0].ID
	}
	for i := range env.Systems {
		for j := range env.Systems[i].Interfaces {
			address(&env.Systems[i].Interfaces[j])
			address(&env.NetworkSystems[i].Interfaces[j])
		}
		for _, m := range []*datagen.NetworkInterface{
			env.StorageSystems[i].ManagementInterface, env.NetworkSystems[i].ManagementInterface, env.ObjectStores[i].ManagementInterface,
			env.BackupAppliances[i].ManagementInterface, env.HCINodes[i].ManagementInterface, env.Mainframes[i].ManagementInterface,
			env.EdgeGateways[i].ManagementInterface,
		} {
			address(m)
		}
	}
	// The security identities refer to the others by name.
	d := env.Directory
	d.CAHost = env.Systems[0].Hostname
	for i, s := range env.Systems {
		s.Role = datagen.RoleDC
		user, store := env.Users[i].Username, env.ObjectStores[i].Hostname
		d.ComputerAccounts[i].Hostname = s.Hostname
		d.DomainControllers[i].Hostname, d.DomainControllers[i].Site = s.Hostname, env.Domain.Sites[i]
		env.ServiceAccounts[i].Hosts = []string{s.Hostname, env.Systems[1-i].Hostname}
		env.ServiceAccounts[i].Owner = user
		env.ServiceAccounts[i].Kind = datagen.ServiceAccountObjectStore
		env.ServiceAccounts[i].ObjectStore = env.ObjectStores[1-i].Hostname
		// Each host of an account has all of its software.
		service, app := env.Systems[0].Services[i].Name, env.Systems[0].Applications[i].Name
		env.Systems[1].Services[i].Name, env.Systems[1].Applications[i].Name = service, app
		env.ServiceAccounts[i].Services, env.ServiceAccounts[i].Applications = []string{service}, []string{app}
		env.Certificates[i].Service, env.Certificates[i].Application = service, app
		env.Groups[i].MemberSIDs = []string{env.Users[i].SID, env.Users[1-i].SID}
		env.Certificates[i].MachineID = env.Machines()[i].ID
		env.Certificates[i].Owner = user
		env.Certificates[i].Cert.Issuer = env.Domain.CA.CommonName
		env.AccessRoles[i].ObjectStore, env.AccessRoles[i].Members = store, []string{user, env.Users[1-i].Username}
		env.AccessPolicies[i].ObjectStore = store
		for j := range env.AccessPolicies[i].Grants {
			env.AccessPolicies[i].Grants[j].Account = env.ServiceAccounts[1-i].Name
		}
	}
	for i, r := range env.Relationships {
		r.Type, r.Effect, r.Needed = datagen.DependsOn, datagen.EffectDown, 1
		r.From = datagen.Endpoint{MachineID: env.Machines()[i].ID, Software: env.Systems[i].Services[i].Name}
		r.To = datagen.Endpoint{MachineID: env.Machines()[1-i].ID, Software: env.Systems[1-i].Applications[i].Name}
		r.Transport = []string{"tcp", "udp"}[i]
		// Only one of several alternatives can be a standby.
		active := *r
		active.To.Software, active.Standby = "", false
		env.Relationships = append(env.Relationships, &active)
	}
	// Change events happen to machines, in order, and their numbers are factors.
	for i, c := range env.ChangeEvents {
		c.Target, c.ErrorShare = env.Relationships[i].From, 0.25+float64(i)/2
		c.Rate, c.Latency, c.PeerRate = c.Rate/100, c.Latency/100, c.PeerRate/100
		c.Peers = []datagen.Endpoint{env.Relationships[i].To, env.Relationships[1-i].To}
	}
	// Hardware is on a feed of its rack, and its parts are part of each other.
	for i := range env.Systems {
		all := []*datagen.Hardware{
			env.Systems[i].Hardware, env.StorageSystems[i].Hardware, env.NetworkSystems[i].Hardware, env.BackupAppliances[i].Hardware,
			env.HCINodes[i].Hardware, env.Mainframes[i].Hardware, env.EdgeGateways[i].Hardware,
		}
		for j := range env.ObjectStores[i].Nodes {
			all = append(all, env.ObjectStores[i].Nodes[j].Hardware)
		}
		for _, h := range all {
			h.SuppliesNeeded = 1
			h.Components[0].Type = datagen.ComponentPowerSupply
			for j := range h.Components {
				h.Components[j].Parent, h.Components[j].Feed = h.Components[1-j].ID, rack.PowerFeeds[j]
			}
		}
	}
	// Failures have a known state as well.
	for i, f := range env.Failures {
		f.State, f.ErrorShare = []datagen.FailureState{datagen.FailureDown, datagen.FailureDegraded}[i], 0.25+float64(i)/2
		f.Rate, f.Latency = f.Rate/100, f.Latency/100
		f.Targets, f.Component = []datagen.Endpoint{env.Relationships[i].From, env.Relationships[1-i].To}, ""
		if i == 1 {
			f.Targets, f.Component = []datagen.Endpoint{{MachineID: env.Machines()[0].ID}}, env.Systems[0].Hardware.Components[0].ID
		}
	}
	for i, m := range env.Machines() {
		p := env.Partitions[i%len(env.Partitions)]
		if i < len(env.Partitions) {
			p.MachineIDs = nil
		}
		p.MachineIDs = append(p.MachineIDs, m.ID)
	}
	return env
}

func fill(t *testing.T, v reflect.Value, n *int, bit int) {
	t.Helper()
	*n++
	if v.Type() == timeType {
		v.Set(reflect.ValueOf(time.Unix(int64(*n), int64(*n)).UTC()))
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			f := v.Type().Field(i)
			field := v.Type().Name() + "." + f.Name
			if excluded[field] != "" || references[field] != "" {
				continue
			}
			require.True(t, f.IsExported(), "%s is new and unexported: list it in excluded with the reason", field)
			fill(t, v.Field(i), n, bit)
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(t, v.Elem(), n, bit)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		fill(t, v.Index(0), n, bit)
		fill(t, v.Index(1), n, bit)
	case reflect.String:
		v.SetString(fmt.Sprintf("value-%d", *n))
	case reflect.Int, reflect.Int64:
		v.SetInt(int64(*n))
	case reflect.Float64:
		v.SetFloat(float64(*n) + 0.5)
	case reflect.Bool:
		v.SetBool(bit == 4 || *n>>bit&1 == 1)
	default:
		t.Fatalf("this test cannot fill a %s: teach it how", v.Type())
	}
}

// comparison walks a datagen struct and its message together.
type comparison struct {
	t          *testing.T
	goFields   map[string]bool
	wireFields map[protoreflect.FullName]bool
}

func (c *comparison) message(v reflect.Value, m protoreflect.Message) {
	c.t.Helper()
	for i := range v.NumField() {
		field := v.Type().Name() + "." + v.Type().Field(i).Name
		c.goFields[field] = true
		if excluded[field] != "" {
			continue
		}
		fd := wireField(m.Descriptor(), field)
		if fd == nil {
			c.t.Errorf("%s is not on the wire: add it to environment.proto and to this package, or list it in excluded with the reason", field)
			continue
		}
		c.wireFields[fd.FullName()] = true
		if references[field] != "" {
			user := v.Field(i).Interface().(*datagen.UserIdentity)
			assert.Equal(c.t, user.Username, m.Get(fd).String(), "%s on the wire", field)
			continue
		}
		if v.Field(i).Kind() != reflect.Slice {
			if fd.Message() != nil && !m.Has(fd) {
				c.t.Errorf("%s is in the schema but ToProto does not set it", field)
				continue
			}
			c.value(field, v.Field(i), m.Get(fd))
			continue
		}
		list := m.Get(fd).List()
		if !assert.Equal(c.t, v.Field(i).Len(), list.Len(), "length of %s on the wire", field) {
			continue
		}
		for j := range list.Len() {
			c.value(field, v.Field(i).Index(j), list.Get(j))
		}
	}
}

func (c *comparison) value(field string, v reflect.Value, w protoreflect.Value) {
	c.t.Helper()
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.Type() == timeType {
		ts := w.Message()
		fds := ts.Descriptor().Fields()
		want := v.Interface().(time.Time)
		assert.Equal(c.t, want.Unix(), ts.Get(fds.ByName("seconds")).Int(), "seconds of %s on the wire", field)
		assert.Equal(c.t, int64(want.Nanosecond()), ts.Get(fds.ByName("nanos")).Int(), "nanos of %s on the wire", field)
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		c.message(v, w.Message())
	case reflect.String:
		assert.Equal(c.t, v.String(), w.String(), "%s on the wire", field)
	case reflect.Int, reflect.Int64:
		assert.Equal(c.t, v.Int(), w.Int(), "%s on the wire", field)
	case reflect.Float64:
		assert.Equal(c.t, v.Float(), w.Float(), "%s on the wire", field)
	case reflect.Bool:
		assert.Equal(c.t, v.Bool(), w.Bool(), "%s on the wire", field)
	default:
		c.t.Fatalf("this test cannot compare a %s: teach it how", v.Type())
	}
}

// reportUnvisited fails for each field of md, and of the messages it holds,
// that no datagen field was compared with.
func (c *comparison) reportUnvisited(md protoreflect.MessageDescriptor, seen map[protoreflect.FullName]bool) {
	c.t.Helper()
	if seen[md.FullName()] || md.ParentFile().Path() != environmentv1.File_blitz_environment_v1_environment_proto.Path() {
		return
	}
	seen[md.FullName()] = true
	for i := range md.Fields().Len() {
		fd := md.Fields().Get(i)
		if wireOnly[fd.FullName()] {
			continue
		}
		assert.True(c.t, c.wireFields[fd.FullName()], "no datagen field feeds %s", fd.FullName())
		if fd.Message() != nil {
			c.reportUnvisited(fd.Message(), seen)
		}
	}
}

// wireField finds the wire field for a "Type.Field" datagen field: the one
// with the same name in snake_case.
func wireField(md protoreflect.MessageDescriptor, field string) protoreflect.FieldDescriptor {
	if name := references[field]; name != "" {
		return md.Fields().ByName(name)
	}
	_, name, _ := strings.Cut(field, ".")
	for i := range md.Fields().Len() {
		fd := md.Fields().Get(i)
		if strings.EqualFold(name, strings.ReplaceAll(string(fd.Name()), "_", "")) {
			return fd
		}
	}
	return nil
}

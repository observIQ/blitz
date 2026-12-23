package plugins

import (
	"maps"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/dispatch"
	"github.com/observiq/blitz/internal/envwire"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// oneAnswer is a contributor that overrides one part with pb, without a process. It
// notes whether Blitz refused that where the real one says who did it.
type oneAnswer struct {
	datagen.Contributor
	part    datagen.Part
	pb      *environmentv1.Environment
	refused error // never nil when an error is to be blamed on the plugin
}

func (*oneAnswer) Seeds(time.Time) (map[string]int64, error) { return nil, nil }
func (*oneAnswer) Values(string, []datagen.WeightedValue, func([]datagen.WeightedValue) error) error {
	return nil
}
func (*oneAnswer) Add(*datagen.Environment, func(datagen.Part) error) error { return nil }
func (*oneAnswer) Names(*datagen.Environment, []datagen.Machine, int, func([]string) error) error {
	return nil
}
func (*oneAnswer) Identities(*datagen.Environment) error { return nil }
func (*oneAnswer) Begin()                                {}
func (*oneAnswer) Finish() error                         { return nil }

func (o *oneAnswer) Blame(_ datagen.Part, err error) error {
	o.refused = err
	return err
}

func (o *oneAnswer) Override(part datagen.Part, env *datagen.Environment, check func() error) error {
	if part != o.part {
		return nil
	}
	given, err := envwire.PartFromProto(o.pb)
	if err == nil {
		env.Take(part, given, true)
		err = check()
	}
	o.refused = err
	return err
}

// contributedField is one that a plugin can fill in.
type contributedField struct {
	protoreflect.FieldDescriptor
	path string
	// in finds the message with the field in an environment.
	in func(*environmentv1.Environment) protoreflect.Message
}

// contributedFields lists the fields of m, which is what in finds, and of the messages in
// it. Of a list it takes the first entry.
func contributedFields(m protoreflect.Message, path string, in func(*environmentv1.Environment) protoreflect.Message) []contributedField {
	var out []contributedField
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		f := fields.Get(i)
		if name := f.Name(); f.Message() != nil && (name == "clock" || name == "location" || name == "hardware") {
			continue // Blitz refuses them.
		}
		out = append(out, contributedField{f, path + string(f.Name()), in})
		if f.Message() == nil || !m.Has(f) || f.Message().FullName() == "google.protobuf.Timestamp" {
			continue
		}
		next := func(e *environmentv1.Environment) protoreflect.Message {
			v := in(e).Mutable(f)
			if f.IsList() {
				return v.List().Get(0).Message()
			}
			return v.Message()
		}
		inner := m.Get(f)
		if f.IsList() {
			inner = inner.List().Get(0)
		}
		out = append(out, contributedFields(inner.Message(), path+string(f.Name())+".", next)...)
	}
	return out
}

// everyField returns an environment in which the first entry of each part has all the
// messages that it can have.
func everyField(t *testing.T) *environmentv1.Environment {
	t.Helper()
	pb, err := envwire.ToProto(builtIn(t))
	require.NoError(t, err)
	bare(pb)
	for _, name := range []protoreflect.Name{"storage_systems", "backup_appliances", "hci_nodes", "mainframes", "edge_gateways"} {
		list := pb.ProtoReflect().Get(pb.ProtoReflect().Descriptor().Fields().ByName(name)).List()
		for i := range list.Len() {
			m := list.Get(i).Message()
			for _, given := range []protoreflect.Name{"clock", "location", "hardware"} {
				m.Clear(m.Descriptor().Fields().ByName(given))
			}
		}
	}
	host := slices.IndexFunc(pb.Systems, func(s *environmentv1.System) bool { return s.Role == "server" })
	require.GreaterOrEqual(t, host, 0)
	pb.Systems[0], pb.Systems[host] = pb.Systems[host], pb.Systems[0]
	pb.Systems[0].Image = &environmentv1.HostImage{}
	// It runs all that any host does, since Blitz derives something else from each.
	for _, s := range pb.Systems[1:] {
		for _, a := range s.Applications {
			if !slices.ContainsFunc(pb.Systems[0].Applications, func(b *environmentv1.Application) bool { return a.Name == b.Name }) {
				a = proto.CloneOf(a)
				a.SystemRef = ""
				pb.Systems[0].Applications = append(pb.Systems[0].Applications, a)
			}
		}
		for _, v := range s.Services {
			if !slices.ContainsFunc(pb.Systems[0].Services, func(w *environmentv1.Service) bool { return v.Name == w.Name }) {
				v = proto.CloneOf(v)
				v.SystemRef = ""
				pb.Systems[0].Services = append(pb.Systems[0].Services, v)
			}
		}
	}
	pb.ObjectStores[0].ManagementInterface = &environmentv1.NetworkInterface{}
	for _, n := range pb.HciNodes {
		n.MaxClusterNodes, n.MaxFailedNodes = 32, proto.Int64(1)
	}
	n := pb.NetworkSystems[0]
	n.ManagementInterface = &environmentv1.NetworkInterface{}
	n.L2Switching, n.L3Routing, n.LoadBalancing = &environmentv1.L2Switching{}, &environmentv1.L3Routing{}, &environmentv1.LoadBalancing{}
	n.Wireless, n.WanOptimization = &environmentv1.Wireless{}, &environmentv1.WanOptimization{}
	n.Firewall, n.VpnTermination = &environmentv1.Firewall{VpnTermination: true}, &environmentv1.VpnTermination{Protocols: []string{"ssl"}}
	n.Proxy, n.Dpi = &environmentv1.Proxy{Forward: true}, &environmentv1.Dpi{Engine: "App-ID"}
	return pb
}

// TestNoFieldBreaksTheEnvironment puts values that nothing can have into each field that
// a plugin can contribute. Each is either refused where the error gets the name of the
// plugin and the surface, or is in an environment that every reader accepts.
func TestNoFieldBreaksTheEnvironment(t *testing.T) {
	type change struct {
		what     string
		nonsense bool // nothing real has it, so it has to be refused
		make     func(protoreflect.Message, protoreflect.FieldDescriptor)
	}
	set := func(what string, nonsense bool, v any) change {
		return change{what, nonsense, func(m protoreflect.Message, f protoreflect.FieldDescriptor) { m.Set(f, protoreflect.ValueOf(v)) }}
	}
	cleared := change{"cleared", false, func(m protoreflect.Message, f protoreflect.FieldDescriptor) { m.Clear(f) }}
	twice := change{"twice", false, func(m protoreflect.Message, f protoreflect.FieldDescriptor) {
		l := m.Mutable(f).List()
		if v := l.Get(0); f.Message() == nil {
			l.Append(v)
		} else {
			l.Append(protoreflect.ValueOfMessage(proto.Clone(v.Message().Interface()).ProtoReflect()))
		}
	}}
	eachTwice := change{"each twice", false, func(m protoreflect.Message, f protoreflect.FieldDescriptor) {
		l := m.Mutable(f).List()
		for i := range l.Len() {
			if v := l.Get(i); f.Message() == nil {
				l.Append(v)
			} else {
				l.Append(protoreflect.ValueOfMessage(proto.Clone(v.Message().Interface()).ProtoReflect()))
			}
		}
	}}
	emptyEntry := change{"an empty entry", false, func(m protoreflect.Message, f protoreflect.FieldDescriptor) {
		m.Mutable(f).List().Append(protoreflect.ValueOfString(""))
	}}
	whole := map[string]change{}
	for what, v := range map[string]int64{"-1": -1, "1<<31-1": math.MaxInt32, "the highest": math.MaxInt64, "the lowest": math.MinInt64} {
		whole[what] = set(what, true, v)
	}
	fraction := map[string]change{}
	for what, v := range map[string]float64{"-1": -1, "1e300": 1e300, "NaN": math.NaN(), "infinite": math.Inf(1)} {
		fraction[what] = set(what, true, v)
	}

	full := everyField(t)
	for _, part := range datagen.Parts() {
		only := &environmentv1.Environment{SchemaVersion: 1}
		list := only.ProtoReflect().Descriptor().Fields().ByName(protoreflect.Name(part))
		only.ProtoReflect().Set(list, full.ProtoReflect().Get(list))
		for _, f := range contributedFields(only.ProtoReflect(), "", (*environmentv1.Environment).ProtoReflect) {
			if f.Parent() == only.ProtoReflect().Descriptor() && f.FieldDescriptor != list {
				continue
			}
			if f.Message() != nil {
				require.True(t, f.in(only).Has(f.FieldDescriptor) || f.Message().FullName() == "google.protobuf.Timestamp",
					"nothing below %s is tried: set it in everyField", f.path)
			}
			changes := []change{cleared}
			switch {
			case f.IsList():
				if f.in(only).Get(f.FieldDescriptor).List().Len() > 0 {
					changes = append(changes, twice, eachTwice)
				}
				if f.Kind() == protoreflect.StringKind {
					changes = append(changes, emptyEntry)
				}
			case f.Kind() == protoreflect.StringKind:
				changes = append(changes, set("nonsense", false, "\x00 no, =\n"))
			case f.Kind() == protoreflect.Int64Kind:
				changes = slices.AppendSeq(changes, maps.Values(whole))
			case f.Kind() == protoreflect.DoubleKind:
				changes = slices.AppendSeq(changes, maps.Values(fraction))
			}
			for _, c := range changes {
				t.Run(f.path+"/"+c.what, func(t *testing.T) {
					t.Parallel()
					pb := proto.CloneOf(only)
					c.make(f.in(pb), f.FieldDescriptor)
					by := &oneAnswer{part: part, pb: pb}
					cfg := settings()
					cfg.ChangeEvents.Enabled, cfg.Failures.Enabled, cfg.Traffic.Enabled = true, true, true
					env, err := cfg.BuildWith(t.Context(), nil, config.Needs{}, by)
					if err != nil {
						require.ErrorIs(t, err, by.refused, "nobody says who caused it")
						return
					}
					require.False(t, c.nonsense, "it is accepted")
					pb, err = envwire.ToProto(env)
					require.NoError(t, err)
					env, err = envwire.FromProto(pb)
					require.NoError(t, err)
					_, err = dispatch.ConditionsOf(zap.NewNop(), clockwork.NewFakeClock(), env) // with its traffic
					require.NoError(t, err)
				})
			}
		}
	}
}

// The largest host that the wire allows is one that a plugin can add, since both have the
// same limits.
func TestTheLargestHostCanBeAdded(t *testing.T) {
	full := everyField(t)
	pb := &environmentv1.Environment{SchemaVersion: 1, Systems: full.Systems[:1]}
	pb.Systems[0].CpuCores, pb.Systems[0].MemoryMb, pb.Systems[0].DiskGb = 8192, 268435456, 1073741824
	env, err := settings().BuildWith(t.Context(), nil, config.Needs{}, &oneAnswer{part: datagen.PartSystems, pb: pb})
	require.NoError(t, err)
	_, err = envwire.ToProto(env)
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(env.Systems, func(s *datagen.SystemIdentity) bool { return s.MemoryMB == 268435456 }))
}

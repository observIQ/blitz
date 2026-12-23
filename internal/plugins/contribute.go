package plugins

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envwire"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// firstOwnField is the number from which the fields of an Environment message are about
// the environment, and not about the message.
const firstOwnField = 10

// Contributor lets the plugins of a set take part in building an environment. It is
// for one build, by one goroutine.
type Contributor struct {
	ctx      context.Context // of the build, since datagen has none
	logger   *zap.Logger
	surfaces map[string]Surface
	now      time.Time
	asked    []question
	seeds    int // how many of asked came from Seeds, whose answers hold for every try
	used     bool
}

// question is a call that Finish repeats.
type question struct {
	plugin   *Plugin
	surface  string
	request  *pluginv1.ContributeRequest
	response *pluginv1.ContributeResponse
}

// Contributor returns what datagen.EnvironmentOpts takes, for a build that ends with
// ctx. It is nil when no plugin contributes. Call it between Launch and Run.
func (s *Set) Contributor(ctx context.Context) *Contributor {
	if len(s.surfaces) == 0 {
		return nil
	}
	c := &Contributor{ctx: ctx, logger: s.logger, surfaces: map[string]Surface{}}
	for _, surface := range s.surfaces {
		c.surfaces[surface.Name] = surface
	}
	return c
}

// Used reports whether an environment was built with the contributions.
func (c *Contributor) Used() bool { return c.used }

// Seeds implements datagen.Contributor.
func (c *Contributor) Seeds(now time.Time) (map[string]int64, error) {
	c.used, c.now = true, now
	seeds := map[string]int64{}
	for _, name := range c.names(seedFamily) {
		err := c.each(c.surfaces[name], func(p *Plugin, mode pluginv1.ContributionMode) (int, error) {
			resp, err := c.ask(p, name, mode, &pluginv1.ContributeRequest{})
			if err != nil {
				return 0, err
			}
			if list := resp.GetSeeds(); len(list) != 1 || list[0].GetSurface() != name {
				return 0, blame(p, name, errors.New("the answer does not have exactly one seed, for this surface"))
			}
			// A negative seed would mean "use the shared one".
			seeds[strings.TrimPrefix(name, seedFamily)] = resp.GetSeeds()[0].GetSeed() & math.MaxInt64
			return 1, nil
		})
		if err != nil {
			return nil, err
		}
	}
	c.seeds = len(c.asked)
	return seeds, nil
}

// Begin implements datagen.Contributor.
func (c *Contributor) Begin() { c.asked = c.asked[:c.seeds] }

// Values implements datagen.Contributor.
func (c *Contributor) Values(name string, builtIn []datagen.WeightedValue, use func([]datagen.WeightedValue) error) error {
	surface := c.surfaces[valueFamily+name]
	values := slices.Clone(builtIn)
	return c.each(surface, func(p *Plugin, mode pluginv1.ContributionMode) (int, error) {
		resp, err := c.ask(p, surface.Name, mode, &pluginv1.ContributeRequest{})
		if err != nil {
			return 0, err
		}
		if list := resp.GetValues(); len(list) != 1 || list[0].GetSurface() != surface.Name {
			return 0, blame(p, surface.Name, errors.New("the answer does not have exactly one list of values, for this surface"))
		}
		if mode == modeOverride {
			values = nil
		}
		got := resp.GetValues()[0].GetValues()
		for _, v := range got {
			values = append(values, datagen.WeightedValue{Value: v.GetValue(), Weight: max(1, v.GetWeight())})
		}
		return len(got), blame(p, surface.Name, use(values))
	})
}

// Override implements datagen.Contributor.
func (c *Contributor) Override(part datagen.Part, env *datagen.Environment, check func() error) error {
	surface := c.surfaces[environmentFamily+string(part)]
	if surface.Override == nil {
		return nil
	}
	surface.Add = nil // later
	return c.each(surface, func(p *Plugin, mode pluginv1.ContributionMode) (int, error) {
		return c.change(p, surface.Name, mode, part, env, check)
	})
}

// Add implements datagen.Contributor.
func (c *Contributor) Add(env *datagen.Environment, check func(datagen.Part) error) error {
	for _, part := range datagen.Parts() {
		surface := c.surfaces[environmentFamily+string(part)]
		if surface.Override != nil { // done
			surface.Override, surface.PassedOver = nil, nil
		}
		err := c.each(surface, func(p *Plugin, mode pluginv1.ContributionMode) (int, error) {
			return c.change(p, surface.Name, mode, part, env, func() error { return check(part) })
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// change asks a plugin for a part of env and puts it there. It returns the number of
// entries.
func (c *Contributor) change(p *Plugin, surface string, mode pluginv1.ContributionMode, part datagen.Part, env *datagen.Environment, check func() error) (int, error) {
	base, err := envwire.ToProto(env)
	if err != nil {
		return 0, err // Safety net: datagen has checked each part.
	}
	resp, err := c.ask(p, surface, mode, &pluginv1.ContributeRequest{Base: base})
	if err != nil {
		return 0, err
	}
	answer := resp.GetEnvironment()
	if answer == nil {
		return 0, blame(p, surface, errors.New("the answer has no environment"))
	}
	entries := 0
	for field, value := range answer.ProtoReflect().Range {
		switch {
		case field.Name() == protoreflect.Name(part) && field.IsList():
			entries = value.List().Len()
		case field.Name() == protoreflect.Name(part):
			entries = 1
		case field.Number() >= firstOwnField:
			return 0, blame(p, surface, fmt.Errorf("the answer has %q as well, which is another surface", field.Name()))
		}
	}
	// A machine can refer to a user, so those have to be there to read it.
	whole := proto.CloneOf(answer)
	if part != datagen.PartUsers {
		whole.Users = base.GetUsers()
	}
	got, err := envwire.PartFromProto(whole)
	if err != nil {
		return 0, blame(p, surface, err)
	}
	env.Take(part, got, mode == modeOverride)
	return entries, refused(p, surface, check())
}

// Blame implements datagen.Contributor.
func (c *Contributor) Blame(part datagen.Part, err error) error {
	surface := environmentFamily + string(part)
	if p := c.surfaces[surface].Override; p != nil {
		return blame(p, surface, err)
	}
	return err // Safety net: what is built in has what the generators need.
}

// Names implements datagen.Contributor.
func (c *Contributor) Names(env *datagen.Environment, machines []datagen.Machine, first int, rename func([]string) error) error {
	surface := c.surfaces[hostnameSurface]
	return c.each(surface, func(p *Plugin, mode pluginv1.ContributionMode) (int, error) {
		subjects, err := nameSubjects(env, machines, first)
		if err != nil {
			return 0, err // Safety net: datagen has checked each part.
		}
		resp, err := c.ask(p, surface.Name, mode, &pluginv1.ContributeRequest{NameSubjects: subjects})
		if err != nil {
			return 0, err
		}
		return len(resp.GetNames()), refused(p, surface.Name, rename(resp.GetNames()))
	})
}

// nameSubjects describes the machines to a plugin that names them. first is the index
// of the first one.
func nameSubjects(env *datagen.Environment, machines []datagen.Machine, first int) ([]*pluginv1.NameSubject, error) {
	// Without clocks and locations, which some have already when others are still added.
	pb, err := envwire.ToProto(env.Describe(machines))
	if err != nil {
		return nil, err // Safety net: datagen has checked each part.
	}
	seen := map[datagen.MachineKind]int{} // the lists are in the same order
	subjects := make([]*pluginv1.NameSubject, len(machines))
	for n, m := range machines {
		s := &pluginv1.NameSubject{Surface: hostnameSurface, Index: uint64(first + n)} // #nosec G115 -- not negative
		i := seen[m.Kind]
		seen[m.Kind]++
		switch m.Kind {
		case datagen.KindSystem:
			v := pb.GetSystems()[i]
			s.DefaultName, s.Subject = v.GetHostname(), &pluginv1.NameSubject_System{System: v}
		case datagen.KindNetworkSystem:
			v := pb.GetNetworkSystems()[i]
			s.DefaultName, s.Subject = v.GetHostname(), &pluginv1.NameSubject_NetworkSystem{NetworkSystem: v}
		case datagen.KindObjectStore:
			v := pb.GetObjectStores()[i]
			s.DefaultName, s.Subject = v.GetHostname(), &pluginv1.NameSubject_ObjectStore{ObjectStore: v}
		case datagen.KindBackupAppliance:
			v := pb.GetBackupAppliances()[i]
			s.DefaultName, s.Subject = v.GetHostname(), &pluginv1.NameSubject_BackupAppliance{BackupAppliance: v}
		case datagen.KindHCINode:
			v := pb.GetHciNodes()[i]
			s.DefaultName, s.Subject = v.GetHostname(), &pluginv1.NameSubject_HciNode{HciNode: v}
		case datagen.KindMainframe:
			v := pb.GetMainframes()[i]
			s.DefaultName, s.Subject = v.GetHostname(), &pluginv1.NameSubject_Mainframe{Mainframe: v}
		case datagen.KindEdgeGateway:
			v := pb.GetEdgeGateways()[i]
			s.DefaultName, s.Subject = v.GetHostname(), &pluginv1.NameSubject_EdgeGateway{EdgeGateway: v}
		default:
			// Safety net for a new kind of machine that has a hostname.
			return nil, fmt.Errorf("the plugin interface has no way to name a %s", m.Kind)
		}
		subjects[n] = s
	}
	return subjects, nil
}

// Identities implements datagen.Contributor.
func (c *Contributor) Identities(env *datagen.Environment) error {
	for _, name := range c.names(identityFamily) {
		want := "type.googleapis.com/" + strings.TrimPrefix(name, identityFamily)
		err := c.each(c.surfaces[name], func(p *Plugin, mode pluginv1.ContributionMode) (int, error) {
			base, err := envwire.ToProto(env)
			if err != nil {
				return 0, err // Safety net: datagen has checked each part.
			}
			resp, err := c.ask(p, name, mode, &pluginv1.ContributeRequest{Base: base})
			if err != nil {
				return 0, err
			}
			for _, x := range resp.GetIdentities() {
				if x.GetTypeUrl() != want {
					return 0, blame(p, name, fmt.Errorf("the answer has an identity of the type %q, and not %q", x.GetTypeUrl(), want))
				}
				env.ExtraIdentities = append(env.ExtraIdentities, &datagen.ExtraIdentity{TypeURL: want, Value: x.GetValue()})
			}
			return len(resp.GetIdentities()), nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Finish implements datagen.Contributor. It asks everything again and compares, because
// a plugin that does not answer the same would make a run that nobody can repeat. The
// questions come in the opposite order, so a plugin that draws all its answers from one
// running generator of random numbers does not pass.
func (c *Contributor) Finish() error {
	for _, q := range slices.Backward(c.asked) {
		again := proto.CloneOf(q.request)
		slices.Reverse(again.NameSubjects)
		resp, err := q.plugin.Contribute(c.ctx, again)
		if err != nil {
			return fmt.Errorf("surface %q: %w", q.surface, err)
		}
		slices.Reverse(resp.Names)
		if at := firstDifference("", q.response.ProtoReflect(), resp.ProtoReflect()); at != "" {
			return blame(q.plugin, q.surface, fmt.Errorf(
				"it does not answer the same question the same way. The first difference: %s. Every random choice has to follow from the seed and the question", at))
		}
	}
	c.asked = nil
	return nil
}

// names lists the surfaces of a family that a plugin contributes to, sorted.
func (c *Contributor) names(family string) []string {
	var out []string
	for name := range c.surfaces {
		if strings.HasPrefix(name, family) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// each runs do for the plugin that overrides a surface and then for those that add to
// it. It logs who has done what and why, with the number of entries from do, so that
// nobody has to wonder where a part comes from.
func (c *Contributor) each(s Surface, do func(*Plugin, pluginv1.ContributionMode) (int, error)) error {
	log := func(message string, p *Plugin, more ...zap.Field) {
		c.logger.Info(message, append([]zap.Field{zap.String("surface", s.Name), zap.String("plugin", p.Name())}, more...)...)
	}
	if p := s.Override; p != nil {
		entries, err := do(p, modeOverride)
		if err != nil {
			return err
		}
		because := "datagen lists the surface"
		if !s.Assigned {
			because = fmt.Sprintf("priority is %d", *p.Config.Priority)
		}
		var passed []string
		for _, other := range s.PassedOver {
			passed = append(passed, other.Name())
		}
		log("a plugin has replaced a built-in part of the simulated environment", p,
			zap.String("because", because), zap.Int("entries", entries), zap.Strings("passed_over", passed))
	} else {
		for _, p := range s.PassedOver {
			log("a plugin only adds to a part of the simulated environment that it could also replace", p,
				zap.String("to_replace_it", fmt.Sprintf("add %q to datagen in the plugin's entry", s.Name)))
		}
	}
	for _, p := range s.Add {
		entries, err := do(p, modeAdd)
		if err != nil {
			return err
		}
		log("a plugin has added to the simulated environment", p, zap.Int("entries", entries))
	}
	return nil
}

// answerFields has the field of a response that each family of surfaces uses.
var answerFields = map[string]protoreflect.Name{
	seedFamily: "seeds", valueFamily: "values", environmentFamily: "environment", identityFamily: "identities", "naming.": "names",
}

// ask sends req about one surface to a plugin, and refuses an answer about others.
func (c *Contributor) ask(p *Plugin, surface string, mode pluginv1.ContributionMode, req *pluginv1.ContributeRequest) (*pluginv1.ContributeResponse, error) {
	req.Grants = []*pluginv1.SurfaceGrant{{Surface: surface, Mode: mode}}
	req.Seed, req.Now, req.Config = p.Seed, timestamppb.New(c.now), p.Config.Settings.Struct()
	resp, err := p.Contribute(c.ctx, req)
	if err != nil {
		return nil, fmt.Errorf("surface %q: %w", surface, err)
	}
	family, _, _ := strings.Cut(surface, ".")
	for field := range resp.ProtoReflect().Range {
		if field.Name() != answerFields[family+"."] {
			return nil, blame(p, surface, fmt.Errorf("the answer has %q, which this surface does not use", field.Name()))
		}
	}
	c.asked = append(c.asked, question{p, surface, req, proto.CloneOf(resp)})
	return resp, nil
}

// blame says which plugin and surface an error is about.
func blame(p *Plugin, surface string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("surface %q: plugin %q: %w", surface, p.Name(), err)
}

// refused is blame for an answer that does not fit the environment. The question has what
// was drawn, so another seed can get another answer, or one that fits.
func refused(p *Plugin, surface string, err error) error {
	if err == nil {
		return nil
	}
	return &datagen.SeedError{Err: blame(p, surface, err)}
}

// firstDifference returns where two messages of one type first differ, with both
// values, or "" when they are equal.
func firstDifference(path string, a, b protoreflect.Message) string {
	fields := a.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		at := strings.TrimPrefix(path+"."+string(field.Name()), ".")
		if !field.IsList() {
			if d := valueDifference(at, field, a, b, a.Get(field), b.Get(field)); d != "" {
				return d
			}
			continue
		}
		x, y := a.Get(field).List(), b.Get(field).List()
		for j := range min(x.Len(), y.Len()) {
			if d := valueDifference(fmt.Sprintf("%s[%d]", at, j), field, a, b, x.Get(j), y.Get(j)); d != "" {
				return d
			}
		}
		if x.Len() != y.Len() {
			return fmt.Sprintf("%s has %d entries and then %d", at, x.Len(), y.Len())
		}
	}
	if !bytes.Equal(a.GetUnknown(), b.GetUnknown()) {
		return cmp.Or(path, "the answer") + " differs in a field that this version of Blitz does not know"
	}
	return ""
}

// valueDifference is firstDifference for a field, or an entry of one.
func valueDifference(at string, field protoreflect.FieldDescriptor, a, b protoreflect.Message, x, y protoreflect.Value) string {
	if field.IsMap() {
		// Safety net: no answer has a map so far.
		if x.Equal(y) {
			return ""
		}
		return at + " differs"
	}
	if field.Message() != nil {
		if !field.IsList() && a.Has(field) != b.Has(field) {
			return at + " is there only once"
		}
		return firstDifference(at, x.Message(), y.Message())
	}
	if x.Equal(y) {
		return ""
	}
	if field.Kind() == protoreflect.BytesKind {
		return at + " has other bytes"
	}
	return fmt.Sprintf("%s is %#v and then %#v", at, x.Interface(), y.Interface())
}

// Context returns what plugins get of a finished environment.
func Context(env *datagen.Environment) (*pluginv1.EnvironmentContext, error) {
	pb, err := envwire.ToProto(env)
	if err != nil {
		return nil, err
	}
	out := &pluginv1.EnvironmentContext{Environment: pb, Revision: 1, ExtraIdentities: pb.GetExtraIdentities()}
	pb.ExtraIdentities = nil
	return out, nil
}

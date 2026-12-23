package blitzplugin

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/anypb"
)

// Mode is how a contribution relates to what Blitz has built in.
type Mode = pluginv1.ContributionMode

const (
	// ModeAdd adds entries, and everything built in stays.
	ModeAdd = pluginv1.ContributionMode_CONTRIBUTION_MODE_ADD
	// ModeOverride replaces what is built in.
	ModeOverride = pluginv1.ContributionMode_CONTRIBUTION_MODE_OVERRIDE
)

// Claim is a surface that a plugin can contribute to. AddClaim and OverrideClaim
// make one.
type Claim struct {
	// Surface is a family, a dot and a member, such as "naming.hostname".
	Surface string
	// Mode says whether the plugin adds to the surface or overrides it.
	Mode Mode
}

// AddClaim returns a claim to add entries next to the built-in ones.
func AddClaim(surface string) Claim { return Claim{Surface: surface, Mode: ModeAdd} }

// OverrideClaim returns a claim to replace what is built in. It takes effect only if
// the user's configuration allows it.
func OverrideClaim(surface string) Claim { return Claim{Surface: surface, Mode: ModeOverride} }

// ContributeRequest is what a contribution is made from.
type ContributeRequest struct {
	// Grants has the surfaces to contribute to, each with its mode.
	Grants map[string]Mode
	// Seed is for every random choice. Random already uses it.
	Seed int64
	// Now is the time to use as the current one.
	Now time.Time
	// Config is the plugin's configuration, the same as in InitializeRequest.
	Config Config
	// Base is what has been built so far, for environment and identity surfaces.
	Base *environmentv1.Environment
	// NameSubjects is what needs a name, for naming surfaces.
	NameSubjects []*pluginv1.NameSubject
}

// Granted reports whether Blitz wants a contribution to a surface.
func (r *ContributeRequest) Granted(surface string) bool {
	_, granted := r.Grants[surface]
	return granted
}

// Random returns the random numbers for one purpose, such as a subject's index. They
// are the same whenever it is asked, as Blitz expects of every answer.
func (r *ContributeRequest) Random(numbers ...uint64) *Random {
	return DeriveRandom(r.Seed, numbers...)
}

// Contribution is the answer to a ContributeRequest. It has something for each
// granted surface, and nothing else.
type Contribution struct {
	// Seeds has a seed for each granted seed surface.
	Seeds map[string]int64
	// Values has the values to draw from, for each granted value surface.
	Values map[string][]WeightedValue
	// Names has one name for each of NameSubjects, in the same order. An empty name
	// keeps the default.
	Names []string
	// Environment has only the granted fields, each with at least one entry. The SDK
	// sets schema_version.
	Environment *environmentv1.Environment
	// Identities has messages of the granted types. An *anypb.Any stands for the
	// message it holds. Set proto.MarshalOptions.Deterministic when you pack one
	// yourself, or a map in it makes each answer differ. Every plugin can read them, so
	// they are no place for secrets.
	Identities []proto.Message
}

// WeightedValue is a value and how often Blitz draws it.
type WeightedValue struct {
	// Value is the value as text.
	Value string
	// Weight is the share of the draws, relative to the other values. 0 counts as 1.
	Weight uint32
}

// newContributeRequest checks a request against the claims the plugin made.
func newContributeRequest(req *pluginv1.ContributeRequest, claims []*pluginv1.SurfaceClaim) (*ContributeRequest, error) {
	grants := map[string]Mode{}
	for _, grant := range req.GetGrants() {
		surface, mode := grant.GetSurface(), grant.GetMode()
		if !slices.ContainsFunc(claims, func(c *pluginv1.SurfaceClaim) bool { return c.GetSurface() == surface && c.GetMode() == mode }) {
			return nil, Errorf(codes.InvalidArgument, "the plugin has no claim on %q with mode %v", surface, mode)
		}
		if _, twice := grants[surface]; twice {
			return nil, Errorf(codes.InvalidArgument, "%q is granted twice", surface)
		}
		grants[surface] = mode
	}
	if req.GetBase() != nil {
		if err := checkSchema(req.GetBase()); err != nil {
			return nil, err
		}
	}
	return &ContributeRequest{
		Grants:       grants,
		Seed:         req.GetSeed(),
		Now:          req.GetNow().AsTime(),
		Config:       Config{req.GetConfig()},
		Base:         req.GetBase(),
		NameSubjects: req.GetNameSubjects(),
	}, nil
}

// response turns a contribution into its message, and checks that it has what was
// granted and nothing else.
func (r *ContributeRequest) response(c *Contribution) (*pluginv1.ContributeResponse, error) {
	if c == nil {
		c = &Contribution{}
	}
	if err := r.checkComplete("seed", "seeds", slices.Sorted(maps.Keys(c.Seeds))); err != nil {
		return nil, err
	}
	if err := r.checkComplete("value", "values", slices.Sorted(maps.Keys(c.Values))); err != nil {
		return nil, err
	}
	names := 0
	if len(r.granted("naming")) > 0 {
		names = len(r.NameSubjects)
	}
	if len(c.Names) != names {
		return nil, fmt.Errorf("the plugin has to give %d names, but it gave %d", names, len(c.Names))
	}

	resp := &pluginv1.ContributeResponse{Names: c.Names}
	for _, surface := range slices.Sorted(maps.Keys(c.Seeds)) {
		resp.Seeds = append(resp.Seeds, &pluginv1.SeedContribution{Surface: surface, Seed: c.Seeds[surface]})
	}
	for _, surface := range slices.Sorted(maps.Keys(c.Values)) {
		values := &pluginv1.ValueContribution{Surface: surface}
		for _, value := range c.Values[surface] {
			values.Values = append(values.Values, &pluginv1.WeightedValue{Value: value.Value, Weight: value.Weight})
		}
		resp.Values = append(resp.Values, values)
	}
	if c.Environment != nil {
		var err error
		c.Environment.ProtoReflect().Range(func(field protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
			if field.Name() != "schema_version" {
				err = r.checkGranted("environment." + string(field.Name()))
			}
			return err == nil
		})
		if err != nil {
			return nil, err
		}
		resp.Environment = proto.Clone(c.Environment).(*environmentv1.Environment)
		resp.Environment.SchemaVersion = schemaVersion
	}
	for _, message := range c.Identities {
		identity, isPacked := message.(*anypb.Any)
		if !isPacked {
			var err error
			if identity, err = pack(message); err != nil {
				return nil, fmt.Errorf("an identity cannot be sent: %w", err)
			}
		}
		if err := r.checkGranted("identity." + string(identity.MessageName())); err != nil {
			return nil, err
		}
		resp.Identities = append(resp.Identities, identity)
	}
	return resp, nil
}

// granted returns the granted surfaces of a family, sorted.
func (r *ContributeRequest) granted(family string) []string {
	var found []string
	for _, surface := range slices.Sorted(maps.Keys(r.Grants)) {
		if strings.HasPrefix(surface, family+".") {
			found = append(found, surface)
		}
	}
	return found
}

func (r *ContributeRequest) checkComplete(family, what string, got []string) error {
	if want := r.granted(family); !slices.Equal(want, got) {
		return fmt.Errorf("the plugin has to give %s for %v, but it gave them for %v", what, want, got)
	}
	return nil
}

func (r *ContributeRequest) checkGranted(surface string) error {
	if !r.Granted(surface) {
		return fmt.Errorf("the plugin contributed to %q, which Blitz did not grant", surface)
	}
	return nil
}

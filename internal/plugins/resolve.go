package plugins

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/observiq/blitz/internal/config"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The two modes a claim can have.
const (
	modeAdd      = pluginv1.ContributionMode_CONTRIBUTION_MODE_ADD
	modeOverride = pluginv1.ContributionMode_CONTRIBUTION_MODE_OVERRIDE
)

// Surface says who contributes to one surface of the simulated environment.
type Surface struct {
	// Name is the surface, such as "naming.hostname".
	Name string
	// Override is the plugin that replaces what is built in, or nil.
	Override *Plugin
	// Assigned reports that the datagen: key of the configuration chose Override.
	// Otherwise it has the highest priority.
	Assigned bool
	// Add are the plugins that add to the surface, in the order of the
	// configuration. The plugin in Override is not among them.
	Add []*Plugin
}

// candidate is an entry of the configuration with the plugin's answer to Describe.
type candidate struct {
	config config.Plugin
	desc   *pluginv1.DescribeResponse // nil when the plugin did not start
	plugin *Plugin
}

// bid is what the candidates want with one surface. The numbers are indexes of
// candidates, in ascending order.
type bid struct {
	assigned  []int
	overrides []int
	adds      []int
}

// resolve decides which plugin contributes to which surface. It never picks one of
// several equal plugins: that is an error, like a declaration that is not valid.
//
// The error lists every problem. It depends on the configuration and on what the
// plugins declare, and not on the order in which they answered or listed things.
func resolve(candidates []candidate) ([]Surface, error) {
	var errs []error
	bids := map[string]*bid{}
	on := func(surface string) *bid {
		if bids[surface] == nil {
			bids[surface] = &bid{}
		}
		return bids[surface]
	}
	for i, c := range candidates {
		if c.desc == nil {
			// Its assignments still settle a surface, so that its failure does not
			// bring up conflicts between the others.
			for _, surface := range uniqueSorted(c.config.Datagen) {
				on(surface).assigned = append(on(surface).assigned, i)
			}
			continue
		}
		claims, problems := checkDescription(c.config.Name, c.desc)
		offers := map[string]bool{}
		for _, claim := range claims {
			b := on(claim.GetSurface())
			if claim.GetMode() == modeAdd {
				b.adds = append(b.adds, i)
				continue
			}
			b.overrides = append(b.overrides, i)
			offers[claim.GetSurface()] = true
		}
		for _, surface := range uniqueSorted(c.config.Datagen) {
			if !offers[surface] {
				problems = append(problems, fmt.Sprintf("datagen: lists %q, but the plugin does not offer to override it. It offers %s",
					surface, quoted(slices.Sorted(maps.Keys(offers)), "none")))
				continue
			}
			on(surface).assigned = append(on(surface).assigned, i)
		}
		if c.config.Priority != nil && len(offers) == 0 && c.desc.GetTranslator() == nil {
			problems = append(problems, "it has a priority, but the plugin neither offers to override anything nor translates")
		}
		for _, problem := range problems {
			errs = append(errs, fmt.Errorf("plugins[%d] %q: %s", i, c.config.Name, problem))
		}
	}

	var surfaces []Surface
	for _, name := range slices.Sorted(maps.Keys(bids)) {
		b := bids[name]
		winner, err := pick(candidates, name, b)
		if err != nil {
			errs = append(errs, fmt.Errorf("surface %q: %w", name, err))
			continue
		}
		s := Surface{Name: name, Assigned: len(b.assigned) > 0}
		if winner >= 0 {
			s.Override = candidates[winner].plugin
		}
		for _, i := range b.adds {
			if i != winner {
				s.Add = append(s.Add, candidates[i].plugin)
			}
		}
		surfaces = append(surfaces, s)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return surfaces, nil
}

// pick returns the candidate that overrides a surface, or -1 when none wants to.
func pick(candidates []candidate, surface string, b *bid) (int, error) {
	switch len(b.assigned) {
	case 0:
	case 1:
		return b.assigned[0], nil
	default:
		return -1, fmt.Errorf("it is listed under datagen: of plugins %s. Only one plugin can override it",
			quoted(names(candidates, b.assigned), ""))
	}
	var best []int
	var highest int32
	for _, i := range b.overrides {
		priority := candidates[i].priority(surface)
		if len(best) == 0 || priority > highest {
			best, highest = nil, priority
		}
		if priority == highest {
			best = append(best, i)
		}
	}
	switch len(best) {
	case 0:
		return -1, nil
	case 1:
		return best[0], nil
	}
	all := "both"
	if len(best) > 2 {
		all = "all"
	}
	return -1, fmt.Errorf("plugins %s %s override it with priority %d. "+
		"List the surface under datagen: of one of them, or give them different priorities",
		quoted(names(candidates, best), ""), all, highest)
}

// priority returns the rank of the candidate's override of a surface. If the plugin
// claims it twice, which is an error, the highest counts, so that the order of the
// claims does not show in the other errors.
func (c candidate) priority(surface string) int32 {
	if c.config.Priority != nil {
		return *c.config.Priority
	}
	highest := int32(math.MinInt32)
	for _, claim := range c.desc.GetDatagenProvider().GetClaims() {
		if claim.GetSurface() == surface && claim.GetMode() == modeOverride {
			highest = max(highest, claim.GetPriority())
		}
	}
	return highest
}

// checkDescription returns the claims that are valid, and what is wrong with
// everything else that a plugin declares. name is its name in the configuration.
func checkDescription(name string, desc *pluginv1.DescribeResponse) (claims []*pluginv1.SurfaceClaim, problems []string) {
	switch desc.GetName() {
	case name:
	case "":
		problems = append(problems, "the program does not say what it is called")
	default:
		problems = append(problems, fmt.Sprintf(
			"the program calls itself %q. Use that as the name, and path if its file is called otherwise", desc.GetName()))
	}
	if desc.GetProducer() == nil && desc.GetOutput() == nil && desc.GetTranslator() == nil &&
		desc.GetEffector() == nil && desc.GetDatagenProvider() == nil {
		problems = append(problems, "it has no capability")
	}
	if p := desc.GetProducer(); p != nil {
		problems = append(problems, checkTypes("Producer", p.GetTypeUrls())...)
	}
	if o := desc.GetOutput(); o != nil {
		problems = append(problems, checkTypes("Output", o.GetTypeUrls())...)
	}
	if t := desc.GetTranslator(); t != nil {
		problems = append(problems, checkTranslations(t.GetTranslations())...)
	}
	if d := desc.GetDatagenProvider(); d != nil {
		var wrong []string
		claims, wrong = checkClaims(d.GetClaims())
		problems = append(problems, wrong...)
	}
	return claims, problems
}

func checkTypes(capability string, urls []string) []string {
	if len(urls) == 0 {
		return []string{"the " + capability + " capability lists no signal types"}
	}
	var problems []string
	for _, url := range uniqueSorted(urls) {
		if !validTypeURL(url) {
			problems = append(problems, fmt.Sprintf(
				`the %s capability: %q is not a signal type: it has to be "type.googleapis.com/" and the full name of a message`, capability, url))
		}
	}
	return problems
}

// validTypeURL accepts the one form that signal types have. They are compared as
// text, so another prefix would never match.
func validTypeURL(url string) bool {
	name, ok := strings.CutPrefix(url, "type.googleapis.com/")
	return ok && protoreflect.FullName(name).IsValid()
}

func checkTranslations(translations []*pluginv1.Translation) []string {
	if len(translations) == 0 {
		return []string{"the Translator capability lists no translations"}
	}
	var urls, problems []string
	for _, t := range translations {
		urls = append(urls, t.GetFromTypeUrl(), t.GetToTypeUrl())
		if t.GetFromTypeUrl() == t.GetToTypeUrl() {
			problems = append(problems, fmt.Sprintf("the Translator capability: it translates %q into itself", t.GetFromTypeUrl()))
		}
	}
	return append(checkTypes("Translator", urls), uniqueSorted(problems)...)
}

func checkClaims(claims []*pluginv1.SurfaceClaim) (valid []*pluginv1.SurfaceClaim, problems []string) {
	if len(claims) == 0 {
		return nil, []string{"the DatagenProvider capability lists no surfaces"}
	}
	type key struct {
		surface string
		mode    pluginv1.ContributionMode
	}
	seen := map[key]bool{}
	for _, claim := range claims {
		surface, mode := claim.GetSurface(), claim.GetMode()
		canAdd, canOverride := surfaceModes(surface)
		k := key{surface, mode}
		switch {
		case !canAdd && !canOverride:
			problems = append(problems, fmt.Sprintf("Blitz has no surface %q", surface))
		case mode != modeAdd && mode != modeOverride:
			problems = append(problems, fmt.Sprintf("surface %q: the mode is not set or not known (%d)", surface, mode))
		case mode == modeAdd && !canAdd:
			problems = append(problems, fmt.Sprintf("surface %q holds one answer, so a plugin can only override it", surface))
		case mode == modeOverride && !canOverride:
			problems = append(problems, fmt.Sprintf("surface %q has nothing built in, so a plugin can only add to it", surface))
		case seen[k]:
			problems = append(problems, fmt.Sprintf("surface %q is there twice with the same mode", surface))
		default:
			seen[k] = true
			valid = append(valid, claim)
		}
	}
	return valid, uniqueSorted(problems)
}

var memberPattern = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)*$`)

// surfaceModes says what a plugin can do with a surface. Blitz has no surface that
// allows neither.
func surfaceModes(surface string) (canAdd, canOverride bool) {
	family, member, _ := strings.Cut(surface, ".")
	switch family {
	case "seed":
		return false, slices.Contains(config.SeedKeys(), member)
	case "environment":
		field := (&environmentv1.Environment{}).ProtoReflect().Descriptor().Fields().ByName(protoreflect.Name(member))
		// The numbers below 10 are about the message and not about the environment.
		if field == nil || field.Number() < 10 {
			return false, false
		}
		return field.IsList(), true
	case "identity":
		// A type of the environment has a surface of its own.
		builtIn := strings.HasPrefix(member, "blitz.environment.")
		return !builtIn && protoreflect.FullName(member).IsValid(), false
	case "naming":
		return false, memberPattern.MatchString(member)
	case "value", "profile":
		// The environment generator has no list of its values, names and profiles
		// yet. Until it does, every member that is well formed is accepted.
		ok := memberPattern.MatchString(member)
		return ok, ok
	}
	return false, false
}

func names(candidates []candidate, indexes []int) []string {
	out := make([]string, len(indexes))
	for i, index := range indexes {
		out[i] = candidates[index].config.Name
	}
	return out
}

// quoted writes a list as text: "a", "b" and "c".
func quoted(list []string, none string) string {
	if len(list) == 0 {
		return none
	}
	parts := make([]string, len(list))
	for i, item := range list {
		parts[i] = fmt.Sprintf("%q", item)
	}
	last := len(parts) - 1
	if last == 0 {
		return parts[0]
	}
	return strings.Join(parts[:last], ", ") + " and " + parts[last]
}

// uniqueSorted returns a sorted copy without repetitions.
func uniqueSorted(list []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(list)))
}

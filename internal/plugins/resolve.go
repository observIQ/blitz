package plugins

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/observiq/blitz/internal/config"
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
	// Otherwise the priority: in its entry did.
	Assigned bool
	// Add are the plugins that add to the surface, in the order of the
	// configuration. The plugin in Override is not among them.
	Add []*Plugin
	// PassedOver are the plugins that offer to override the surface and do not,
	// because their entries do not allow it or another one comes first. Those that
	// can also add are in Add as well.
	PassedOver []*Plugin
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
// set holds the surfaces whose value the user has set in the configuration, with the
// name of the setting.
//
// The error lists every problem. It depends on the configuration and on what the
// plugins declare, and not on the order in which they answered or listed things.
func resolve(candidates []candidate, set map[string]string) ([]Surface, error) {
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

	// permission returns the lines that make an entry allow more overrides, on top of
	// those that it can have already.
	permission := func(i int, more ...string) string {
		list := slices.DeleteFunc(slices.Clone(candidates[i].config.Datagen), func(surface string) bool {
			return !slices.Contains(on(surface).overrides, i)
		})
		return fmt.Sprintf("\n  - name: %s\n    datagen: [%s]",
			candidates[i].config.Name, strings.Join(uniqueSorted(append(list, more...)), ", "))
	}

	var surfaces []Surface
	var conflicts []error
	refused := map[int][]string{} // surfaces that a candidate replaces without permission
	for _, name := range slices.Sorted(maps.Keys(bids)) {
		b := bids[name]
		winner, err := pick(candidates, b)
		if key := set[name]; err == nil && winner >= 0 && key != "" {
			err = fmt.Errorf("plugin %q overrides it, but %s is set as well. Remove one of the two", candidates[winner].config.Name, key)
		}
		if err != nil {
			conflicts = append(conflicts, fmt.Errorf("surface %q: %w", name, err))
			continue
		}
		if winner < 0 {
			// Those that can add as well do that, which needs no permission.
			if only := without(b.overrides, b.adds); len(only) == 1 {
				refused[only[0]] = append(refused[only[0]], name)
			} else if len(only) > 1 {
				conflicts = append(conflicts, fmt.Errorf(
					"surface %q: plugins %s %s replace it, which their entries do not allow. This allows it for one of them:%s",
					name, quoted(names(candidates, only), ""), bothOrAll(only), permission(only[0], name)))
			}
		}
		s := Surface{Name: name, Assigned: len(b.assigned) > 0}
		if winner >= 0 {
			s.Override = candidates[winner].plugin
		}
		for _, i := range without(b.adds, []int{winner}) {
			s.Add = append(s.Add, candidates[i].plugin)
		}
		for _, i := range without(b.overrides, []int{winner}) {
			s.PassedOver = append(s.PassedOver, candidates[i].plugin)
		}
		surfaces = append(surfaces, s)
	}
	for _, i := range slices.Sorted(maps.Keys(refused)) {
		errs = append(errs, fmt.Errorf("plugins[%d] %q: it replaces %s, which its entry does not allow. This allows it:%s",
			i, candidates[i].config.Name, quoted(refused[i], ""), permission(i, refused[i]...)))
	}
	if errs = append(errs, conflicts...); len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return surfaces, nil
}

// pick returns the candidate that overrides a surface, or -1 when none may. A plugin
// needs the user's permission for that: an assignment, or a priority in its entry. The
// priority that it gives itself does not count, or it could replace things unasked.
func pick(candidates []candidate, b *bid) (int, error) {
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
		priority := candidates[i].config.Priority
		if priority == nil {
			continue
		}
		if len(best) == 0 || *priority > highest {
			best, highest = nil, *priority
		}
		if *priority == highest {
			best = append(best, i)
		}
	}
	switch len(best) {
	case 0:
		return -1, nil
	case 1:
		return best[0], nil
	}
	return -1, fmt.Errorf("plugins %s %s override it with priority %d. "+
		"List the surface under datagen: of one of them, or give them different priorities",
		quoted(names(candidates, best), ""), bothOrAll(best), highest)
}

func bothOrAll(list []int) string {
	if len(list) > 2 {
		return "all"
	}
	return "both"
}

// without returns the items of list that are not in other.
func without(list, other []int) []int {
	return slices.DeleteFunc(slices.Clone(list), func(i int) bool { return slices.Contains(other, i) })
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
		canAdd, canOverride, problem := checkSurface(surface)
		k := key{surface, mode}
		switch {
		case problem != "":
			problems = append(problems, problem)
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

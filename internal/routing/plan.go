package routing

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Maker is a source of records, for the choice of translations.
type Maker struct {
	// Name is for messages, such as `plugin "acme"`.
	Name string
	// TypeURLs are the types it makes.
	TypeURLs []string
	// Generator says that it is built in. Without translators, what it lacks is left to
	// dispatch.ValidateSignalCompat.
	Generator bool
	// Only says that the plugin does nothing but make records.
	Only bool
}

// offer is one pair of types that a plugin translates.
type offer struct {
	plugin   int // position among the plugins
	name     string
	priority int32
	from, to string
}

// link is an offer that is used.
type link struct {
	offer
	makers []string
}

// plan picks a translation for each type that no output takes. There is one step
// from a maker to an output, so nothing can go in circles.
//
// If several plugins could do it, the one with the highest priority does, and equals
// are an error. If one plugin could do it in several ways, it gives logs, metrics,
// traces, flows, or else the type that is first by name. So the choice depends on
// nothing but the configuration and what the plugins declare.
//
// It is an error if a type goes nowhere and it comes from a generator, a translator is
// there for it, or it is all that a plugin does. Otherwise its records are dropped
// with a warning.
func plan(makers []Maker, offers []offer, taken func(typeURL string) bool) ([]link, error) {
	offers = slices.Clone(offers)
	slices.SortFunc(offers, func(a, b offer) int {
		return cmp.Or(-cmp.Compare(a.priority, b.priority), cmp.Compare(a.plugin, b.plugin),
			cmp.Compare(signalRank(a.to), signalRank(b.to)), strings.Compare(a.to, b.to), strings.Compare(a.from, b.from))
	})

	madeBy := map[string][]string{}
	var types []string // in the order of the makers
	for _, m := range makers {
		for _, typeURL := range m.TypeURLs {
			if madeBy[typeURL] == nil {
				types = append(types, typeURL)
			}
			if !slices.Contains(madeBy[typeURL], m.Name) {
				madeBy[typeURL] = append(madeBy[typeURL], m.Name)
			}
		}
	}

	var links []link
	var errs []error
	arrives, reported := map[string]bool{}, map[string]bool{}
	fail := func(typeURL, why string) {
		if !reported[typeURL] {
			reported[typeURL] = true
			errs = append(errs, fmt.Errorf("%s, made by %s: %s", typeText(typeURL), strings.Join(madeBy[typeURL], " and "), why))
		}
	}
	for _, typeURL := range types {
		if taken(typeURL) {
			arrives[typeURL] = true
			continue
		}
		var offered bool
		var useful []offer
		for _, o := range offers {
			if o.from == typeURL {
				offered = true
				if taken(o.to) {
					useful = append(useful, o)
				}
			}
		}
		if len(useful) == 0 {
			if offered {
				fail(typeURL, "no output takes this type, or what one translation can turn it into. "+available(offers))
			}
			continue
		}
		best := useful[0]
		if i := slices.IndexFunc(useful, func(o offer) bool { return o.plugin != best.plugin }); i >= 0 && useful[i].priority == best.priority {
			fail(typeURL, fmt.Sprintf("plugins %q and %q can both translate this type, with priority %d. Give one of them a higher priority",
				best.name, useful[i].name, best.priority))
			continue
		}
		arrives[typeURL] = true
		links = append(links, link{best, madeBy[typeURL]})
	}
	for _, m := range makers {
		all := !slices.ContainsFunc(m.TypeURLs, func(typeURL string) bool { return arrives[typeURL] })
		for _, typeURL := range m.TypeURLs {
			if !arrives[typeURL] && (m.Generator && len(offers) > 0 || m.Only && all) {
				fail(typeURL, "no output takes this type. "+available(offers))
			}
		}
	}
	return links, errors.Join(errs...)
}

// available lists what the translators of a run can do, for an error.
func available(offers []offer) string {
	if len(offers) == 0 {
		return "There are no translators"
	}
	const limit = 20
	var pairs []string
	for _, o := range offers[:min(len(offers), limit)] {
		pairs = append(pairs, fmt.Sprintf("plugin %q: %s to %s", o.name, typeText(o.from), typeText(o.to)))
	}
	if more := len(offers) - limit; more > 0 {
		pairs = append(pairs, fmt.Sprintf("%d more", more))
	}
	return "Available translations: " + strings.Join(pairs, ", ")
}

// signalRank orders the native signals before all other types.
func signalRank(typeURL string) int {
	for i, signal := range nativeSignals {
		if signal.typeURL == typeURL {
			return i
		}
	}
	return len(nativeSignals)
}

// typeText is a type for people: the name of a native signal, or the type URL.
func typeText(typeURL string) string {
	if i := signalRank(typeURL); i < len(nativeSignals) {
		return string(nativeSignals[i].telemetry)
	}
	return shorten(typeURL)
}

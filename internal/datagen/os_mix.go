package datagen

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
)

// OSShare is an operating system of EnvironmentOpts.OSMix.
type OSShare struct {
	// OS is the ID of a family in os_releases.json, such as "rhel".
	OS string
	// Version is a release, such as "9.6", or a major version, which stands for its newest
	// release. Empty means the newest release of the system.
	Version string
	// Percent is the share of the machines. Nil in every entry means equal shares.
	Percent *float64
}

// osMixEntry is an OSShare with what it comes to.
type osMixEntry struct {
	name   string // for errors
	family *osFamily
	// releases has one release, or without a version the newest one for each
	// architecture, which can differ. The oldest is first.
	releases []*osReleaseRow
	count    int // machines
}

// CheckOSMix returns what is wrong with an OS mix for a number of machines, or for the
// default number if that is 0.
func CheckOSMix(shares []OSShare, systems int) error {
	_, err := parseOSMix(shares, cmp.Or(systems, defaultSystemCount))
	return err
}

func parseOSMix(shares []OSShare, systems int) ([]*osMixEntry, error) {
	entries := make([]*osMixEntry, len(shares))
	for i, s := range shares {
		s.OS, s.Version = strings.ToLower(strings.TrimSpace(s.OS)), strings.ToLower(strings.TrimSpace(s.Version))
		if s.OS == "" {
			return nil, fmt.Errorf("environment.os_mix[%d] has no os", i)
		}
		e := &osMixEntry{name: fmt.Sprintf("environment.os_mix[%d] (%s)", i, strings.TrimSpace(s.OS+" "+s.Version))}
		var ids []string
		for _, f := range osReleases().Families {
			if ids = append(ids, f.ID); f.ID == s.OS {
				e.family = f
			}
		}
		if e.family == nil {
			return nil, fmt.Errorf("%s: unknown os %q, want one of: %s", e.name, s.OS, strings.Join(ids, ", "))
		}
		if e.releases = e.family.named(s.Version); len(e.releases) == 0 {
			return nil, fmt.Errorf("%s: unknown version %q, want one of: %s", e.name, s.Version, strings.Join(e.family.usable(), ", "))
		}
		for _, other := range entries[:i] {
			for _, rel := range e.releases {
				if slices.Contains(other.releases, rel) {
					return nil, fmt.Errorf("%s: its machines run %s %s, which %s lists already", e.name, e.family.ID, rel.ID, other.name)
				}
			}
		}
		entries[i] = e
	}
	percents, err := percentages(shares, entries)
	if err != nil {
		return nil, err
	}
	for i, n := range apportion(percents, systems) {
		if n == 0 {
			return nil, fmt.Errorf("%s: %.4g%% of %d systems is no machine, so raise environment.counts.systems or its percent", entries[i].name, percents[i], systems)
		}
		entries[i].count = n
	}
	return entries, nil
}

// percentages returns the share of each entry.
func percentages(shares []OSShare, entries []*osMixEntry) ([]float64, error) {
	out := make([]float64, len(shares))
	without := slices.IndexFunc(shares, func(s OSShare) bool { return s.Percent == nil })
	if !slices.ContainsFunc(shares, func(s OSShare) bool { return s.Percent != nil }) {
		for i := range out {
			out[i] = 100 / float64(len(out))
		}
		return out, nil
	}
	if without >= 0 {
		return nil, fmt.Errorf("%s has no percent, but others do: give one to every entry or to none", entries[without].name)
	}
	sum := 0.0
	for i, s := range shares {
		if !(*s.Percent > 0) { // also not a number
			return nil, fmt.Errorf("%s: percent must be above 0, got %v", entries[i].name, *s.Percent)
		}
		out[i] = *s.Percent
		sum += out[i]
	}
	if math.Abs(sum-100) > 1e-9 {
		return nil, fmt.Errorf("the percentages of environment.os_mix add up to %.10g, not to 100", sum)
	}
	return out, nil
}

// apportion divides n machines by percentages that add up to 100. Everyone gets the whole
// part of its share. What is left goes to the largest fractions, and of equal ones to the
// first.
func apportion(percents []float64, n int) []int {
	out := make([]int, len(percents))
	order, rest := make([]int, len(percents)), make([]float64, len(percents))
	left := n
	for i, p := range percents {
		const tiny = 1e-7 // more than the error of the calculation
		exact := p * float64(n) / 100
		whole := math.Floor(exact + tiny)
		out[i], order[i] = int(whole), i
		rest[i] = math.Round((exact-whole)/tiny) * tiny
		left -= out[i]
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(rest[b], rest[a]) })
	for _, i := range order[:max(left, 0)] {
		out[i]++
	}
	return out
}

// isOut reports whether a machine can run a release of f.
func (f *osFamily) isOut(rel *osReleaseRow) bool {
	return slices.ContainsFunc(archs, func(a Arch) bool { _, ok := osQuery{arch: a}.of(f, rel); return ok })
}

// usable lists the releases of f that a machine can run.
func (f *osFamily) usable() []string {
	var out []string
	for _, rel := range f.Releases {
		if f.isOut(rel) {
			out = append(out, rel.ID)
		}
	}
	return out
}

// named returns the release that version stands for, or nothing when there is none.
func (f *osFamily) named(version string) []*osReleaseRow {
	var out []*osReleaseRow
	if version == "" {
		for _, rel := range f.Releases {
			if slices.ContainsFunc(archs, func(a Arch) bool { c, ok := osQuery{os: f.OS, arch: a}.newest(f); return ok && c.row == rel }) {
				out = append(out, rel)
			}
		}
		return out
	}
	for _, rel := range f.Releases {
		switch {
		case !f.isOut(rel):
		case rel.ID == version:
			return []*osReleaseRow{rel}
		case !rel.Interim && (strings.HasPrefix(rel.ID, version+".") || strings.HasPrefix(rel.ID, version+"-")):
			out = []*osReleaseRow{rel}
		}
	}
	return out
}

// candidate returns the release of a machine that q describes and that is one of e. A
// Linux domain controller has only the patch levels whose Samba was recorded.
func (e *osMixEntry) candidate(q osQuery) (osCandidate, bool) {
	for _, rel := range slices.Backward(e.releases) {
		c, ok := q.of(e.family, rel)
		if ok && q.role == RoleDC && e.family.OS == OSLinux {
			c.builds = slices.DeleteFunc(c.builds, func(b *osBuild) bool {
				_, recorded := SambaReleaseOf(e.family.info(rel, b, q.arch))
				return !recorded
			})
		}
		if ok && len(c.builds) > 0 {
			return c, true
		}
	}
	return osCandidate{}, false
}

// controls reports whether the machines of e can be domain controllers.
func (e *osMixEntry) controls(kind DomainType) bool {
	switch kind {
	case DomainWindows:
		return e.family.OS == OSWindows && e.family.ID != familyWindowsClient
	case DomainSamba:
		_, recorded := e.candidate(osQuery{role: RoleDC, arch: ArchAMD64})
		return e.family.OS == OSLinux && recorded
	}
	return false
}

// specs returns what the machines of e can be that meet req, with the weights that the
// roles have in an environment without a mix.
func (e *osMixEntry) specs(req HostRequirement, kind DomainType) (specs []osRoleSpec, weights []float64) {
	add := func(spec osRoleSpec, weight float64) {
		if (req.OS == "" || req.OS == spec.os) && (len(req.Roles) == 0 || slices.Contains(req.Roles, spec.role)) && req.runsOn(spec.os, spec.role) {
			specs, weights = append(specs, spec), append(weights, weight)
		}
	}
	os := e.family.OS
	switch {
	case os == OSLinux && req.OS == OSOpenStackKVM:
		add(osRoleSpec{OSOpenStackKVM, RoleServer, RomanNames}, 1)
	case os == OSLinux || os == OSWindows:
		for i, spec := range fleetSpecs {
			switch {
			case spec.role == RoleDC && e.controls(kind):
				spec.os = os // Samba runs on Linux
			case spec.role == RoleDC, spec.os != os, os == OSWindows && (spec.role == RoleWorkstation) != (e.family.ID == familyWindowsClient):
				continue
			}
			add(spec, fleetWeights[i])
		}
	case os == OSMacOS:
		add(osRoleSpec{os, RoleWorkstation, RomanNames}, 1)
	default:
		add(osRoleSpec{os, RoleServer, RomanNames}, 1)
	}
	return specs, weights
}

// osMixPlan divides the machines of an OS mix between what needs one and the drawn ones.
type osMixPlan struct {
	// controller is what the first domain controller is one of, or nil when the domain
	// needs none apart from the hosts.
	controller *osMixEntry
	// hosts has an entry for each of EnvironmentOpts.RequiredHosts and each instance, or nil
	// for a host that is left out.
	hosts [][]*osMixEntry
	// drawn has the entry of each other machine, in no order.
	drawn []*osMixEntry
}

// mixNeed is what needs a machine of an OS mix.
type mixNeed struct {
	req HostRequirement
	by  string // who needs it, for errors
	set func(*osMixEntry)
}

const domainNeeds = "the domain"

// mixDomainError is about the domain, so whoever chose that one can be to blame.
type mixDomainError struct{ error }

func (n mixNeed) fails(format string, args ...any) error {
	err := fmt.Errorf(format, args...)
	if n.by == domainNeeds {
		return &mixDomainError{err}
	}
	return err
}

// newOSMixPlan sets a machine aside for the domain, and one for each required host and
// instance. A machine without a listed system, or more of them than the mix has, is an
// error unless the host is optional.
func newOSMixPlan(seed int64, opts *EnvironmentOpts) (*osMixPlan, error) {
	entries, err := parseOSMix(opts.OSMix, opts.SystemCount)
	if err != nil {
		return nil, err
	}
	instances := max(len(opts.Partitions), 1)
	plan := &osMixPlan{hosts: make([][]*osMixEntry, len(opts.RequiredHosts))}
	for i := range plan.hosts {
		plan.hosts[i] = make([]*osMixEntry, instances)
	}

	var needs, optional []mixNeed
	hasController := false
	for i, req := range opts.RequiredHosts {
		if req.Optional {
			continue
		}
		hasController = hasController || req.NeedsController()
		for instance := range instances {
			needs = append(needs, mixNeed{req, "a generator", func(e *osMixEntry) { plan.hosts[i][instance] = e }})
		}
	}
	if opts.DomainType != "" && !hasController {
		needs = slices.Insert(needs, 0, mixNeed{HostRequirement{Roles: []SystemRole{RoleDC}}, domainNeeds, func(e *osMixEntry) { plan.controller = e }})
		hasController = true
	}
	for i, req := range opts.RequiredHosts {
		if !req.Optional || req.NeedsController() && hasController && instances == 1 {
			continue
		}
		for instance := range instances {
			optional = append(optional, mixNeed{req: req, set: func(e *osMixEntry) { plan.hosts[i][instance] = e }})
		}
	}

	type machine struct {
		of *osMixEntry
		n  int
	}
	var machines []machine
	for _, e := range entries {
		for n := range min(e.count, len(needs)+len(optional)) { // no more can be taken
			machines = append(machines, machine{e, n})
		}
	}
	r := seededRNG(seed, "os mix")
	taken := &matching[machine]{holder: map[machine]int{}}
	var met []mixNeed
	for i, n := range slices.Concat(needs, optional) {
		can := map[*osMixEntry]bool{}
		for _, e := range entries {
			specs, _ := e.specs(n.req, opts.DomainType)
			can[e] = len(specs) > 0
		}
		r.Shuffle(len(machines), func(i, j int) { machines[i], machines[j] = machines[j], machines[i] })
		fits := slices.DeleteFunc(slices.Clone(machines), func(m machine) bool { return !can[m.of] })
		switch {
		case taken.assign(fits):
			met = append(met, n)
		case i >= len(needs): // optional
		case len(fits) > 0:
			return nil, n.fails("environment.os_mix has no machine left for %s, which %s needs: raise environment.counts.systems or the percent of its system", n.req.Describe(), n.by)
		case n.by == domainNeeds && opts.DomainType == DomainSamba:
			return nil, n.fails("environment.os_mix lists no Linux release that can be the domain controller of a samba domain, see docs/environment.md for those that can")
		case n.by == domainNeeds:
			return nil, n.fails("environment.os_mix lists no windows_server, which the domain controller of a windows domain needs")
		default:
			return nil, n.fails("environment.os_mix lists no system for %s, which %s needs", n.req.Describe(), n.by)
		}
	}
	free := map[*osMixEntry]int{}
	for _, e := range entries {
		free[e] = e.count
	}
	for m, i := range taken.holder {
		met[i].set(m.of)
		free[m.of]--
	}
	for _, e := range entries {
		plan.drawn = append(plan.drawn, slices.Repeat([]*osMixEntry{e}, free[e])...)
	}
	return plan, nil
}

// hostsAt returns the entries for a required host by instance, or nil without a mix.
func (p *osMixPlan) hostsAt(i int) []*osMixEntry {
	if p == nil {
		return nil
	}
	return p.hosts[i]
}

// mixed creates the systems of an OS mix: the domain controller, a host for each of
// required, and the drawn ones. With partitions, required is empty here.
func (b *systemBuilder) mixed(p *osMixPlan, required []HostRequirement) ([]*SystemIdentity, error) {
	var systems []*SystemIdentity
	add := func(e *osMixEntry, req HostRequirement) error {
		s, err := b.buildFor(req, e)
		if err != nil {
			return err // Safety net: only a domain without a CA fails.
		}
		systems = append(systems, s)
		return nil
	}
	if p.controller != nil {
		if err := add(p.controller, HostRequirement{Roles: []SystemRole{RoleDC}}); err != nil {
			return nil, err
		}
	}
	for i, req := range required {
		if e := p.hosts[i][0]; e != nil {
			if err := add(e, req); err != nil {
				return nil, err
			}
		}
	}

	drawn := slices.Clone(p.drawn)
	b.r.Shuffle(len(drawn), func(i, j int) { drawn[i], drawn[j] = drawn[j], drawn[i] })
	// An entry can take the host of a later one that is harder to please, so some of the
	// drawn machines fit that too, as in generateSystems. There can be too few.
	for i, req := range required {
		if req.Optional {
			continue
		}
		need := 1
		for _, prev := range required[:i] {
			if !prev.Optional && prev.overlaps(req) {
				need++
			}
		}
		for _, s := range systems {
			if req.accepts(s) && (!s.BuiltForApps || len(req.Applications) > 0) {
				need--
			}
		}
		for ; need > 0; need-- {
			at := slices.IndexFunc(drawn, func(e *osMixEntry) bool { specs, _ := e.specs(req, b.kind); return len(specs) > 0 })
			if at < 0 {
				break
			}
			if err := add(drawn[at], req); err != nil {
				return nil, err
			}
			drawn = slices.Delete(drawn, at, at+1)
		}
	}
	for _, e := range drawn {
		if err := add(e, HostRequirement{}); err != nil {
			return nil, err
		}
	}
	return systems, nil
}

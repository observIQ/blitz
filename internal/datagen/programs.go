package datagen

import (
	"bytes"
	"cmp"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// programFiles has one file for each program, with what the packages for each system
// install. docs/programs.md describes the format.
//
//go:embed programs/*.json
var programFiles embed.FS

// Program is a program as the packages for a system install it.
type Program struct {
	// Package is where the values come from. Compiled takes its place where neither the
	// distribution nor the vendor has one: it says what was looked up, and whose values
	// these are.
	Package  string `json:"package"`
	Compiled string `json:"compiled"`
	// Versions are what the release had, oldest first. Machines start with the first one,
	// and the upgrades of the change events bring them to a later one.
	Versions    []string `json:"versions"`
	Unit        string   `json:"unit"`        // the systemd service, without ".service"
	Description string   `json:"description"` // of the unit
	Path        string   `json:"path"`        // the program that the unit starts
	Account     string   `json:"account"`     // that does the work, also when root starts it
	Install     string   `json:"install"`     // what an application says about where it is, or "" for Path
	Data        string   `json:"data"`        // the directory with its data
	Config      string   `json:"config"`      // the configuration that its command line names
	// OnDemand is set when systemd has the port, and starts the program for a connection.
	OnDemand bool `json:"on_demand"`

	// row is the position of the first row in the file with the same versions.
	row int
}

// Version returns the version that machines start with, or "".
func (p Program) Version() string {
	if len(p.Versions) == 0 {
		return ""
	}
	return p.Versions[0]
}

// Major returns the first number of the version that machines start with, or 0.
func (p Program) Major() int {
	major, _, _ := strings.Cut(p.Version(), ".")
	n, _ := strconv.Atoi(major) // 0 without a version
	return n
}

// The names of the programs that are no application, whatever a distribution calls them.
const (
	ProgramSSH            = "sshd"
	ProgramCron           = "cron"
	ProgramSyslog         = "rsyslog"
	ProgramJournal        = "systemd-journald" // its version is that of systemd
	ProgramNodeExporter   = "prometheus-node-exporter"
	ProgramNetworkManager = "NetworkManager"
	ProgramTime           = "chronyd"
	ProgramLibvirt        = "libvirtd"
	ProgramNova           = "nova-compute"
	ProgramNeutron        = "neutron-openvswitch-agent"
	ProgramBus            = "dbus"
)

const (
	debianFamily = "debian_family"
	redHatFamily = "redhat_family"
)

// distributionFamilies are the distributions, as os_releases.json calls them, that share
// their packages.
var distributionFamilies = map[string][]string{
	debianFamily: {"ubuntu", "debian"},
	redHatFamily: {"rhel", "rocky", "almalinux", "centos", "fedora"},
}

// DebianFamily reports whether o is Debian or Ubuntu. Every other Linux here is of the Red
// Hat family.
func (o OSInfo) DebianFamily() bool {
	return strings.HasPrefix(o.Name, "Ubuntu") || strings.HasPrefix(o.Name, "Debian")
}

// programFile is a file in programs.
type programFile struct {
	// Name is what the code calls the program: a constant above, or the name of an
	// application.
	Name   string        `json:"name"`
	Vendor string        `json:"vendor"` // of an application
	Rows   []*programRow `json:"rows"`
}

// programRow has the values for some systems. It only needs what is different from the rows
// for more systems.
type programRow struct {
	For []programPlace `json:"for"`
	// Arch limits the row to machines with this processor. It goes before the rows without.
	Arch Arch `json:"arch"`
	Program
	// Missing takes the place of Package where nobody can have the program, because its
	// vendor has no build for Arch and its source is closed. It says what was looked up.
	Missing string   `json:"missing"`
	Sources []string `json:"sources"`
	Note    string   `json:"note"`
}

// programPlace is a part of the releases in os_releases.json: a family of distributions such
// as "redhat_family", or a system such as "ubuntu", with a version or without one. "9" is
// every minor release of 9, "9.4-9.8" goes from one to the other, and "22.10+" has no end.
type programPlace struct {
	text     string
	systems  []string
	family   bool
	from, to []int // to is nil without an end
	ranged   bool
}

// UnmarshalText reads a place.
func (p *programPlace) UnmarshalText(text []byte) (err error) {
	p.text = string(text)
	system, versions, versioned := strings.Cut(p.text, " ")
	p.systems, p.family = distributionFamilies[system]
	if !p.family {
		p.systems = []string{system}
	}
	if !versioned {
		return nil
	}
	from, to, ranged := strings.Cut(versions, "-")
	from, open := strings.CutSuffix(from, "+")
	p.ranged = ranged || open
	p.from, err = versionNumbers(from)
	if ranged && err == nil {
		p.to, err = versionNumbers(to)
	}
	if err != nil || ranged && (open || slices.Compare(p.from, p.to) >= 0) {
		return fmt.Errorf("%q is no place", p.text)
	}
	return nil
}

func versionNumbers(version string) ([]int, error) {
	var out []int
	for part := range strings.SplitSeq(version, ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

// closed reports whether the place has no releases that come out later, apart from minor
// ones.
func (p programPlace) closed() bool { return p.from != nil && (!p.ranged || p.to != nil) }

// has reports whether a release is in the place.
func (p programPlace) has(system string, version []int) bool {
	if !slices.Contains(p.systems, system) {
		return false
	}
	same := func(end []int) []int { return version[:min(len(version), len(end))] }
	if !p.ranged {
		return slices.Equal(same(p.from), p.from)
	}
	return slices.Compare(version, p.from) >= 0 && (p.to == nil || slices.Compare(same(p.to), p.to) <= 0)
}

// rank orders places from the one with most releases to the one with fewest. A version
// counts more than a distribution.
func (p programPlace) rank() int {
	rank := 0
	switch {
	case p.ranged:
		rank = 1
	case p.from != nil:
		rank = 1 + len(p.from)
	}
	rank *= 2
	if !p.family {
		rank++
	}
	return rank
}

// programKey is a program on a release, for a processor.
type programKey struct {
	program, system, release string
	arch                     Arch
}

// programArchs are the processors that the files know.
var programArchs = []Arch{ArchAMD64, ArchARM64}

// programTable has what the files say about each release. Nobody changes it after it is read.
type programTable struct {
	vendors  map[string]string // of the applications
	programs map[programKey]Program
}

var programs = sync.OnceValue(func() *programTable {
	t, err := readPrograms(programFiles, shippedOSReleases())
	if err != nil {
		panic(err) // Safety net: the tests read the same embedded files.
	}
	return t
})

// readPrograms reads the files in the folder "programs" of files.
func readPrograms(files fs.FS, releases *osCatalog) (*programTable, error) {
	names, err := fs.Glob(files, "programs/*.json")
	if err != nil {
		return nil, err // Safety net: the pattern is right.
	}
	t := &programTable{vendors: map[string]string{}, programs: map[programKey]Program{}}
	seen := map[string]bool{}
	for _, name := range names {
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, err
		}
		f := &programFile{}
		d := json.NewDecoder(bytes.NewReader(data))
		d.DisallowUnknownFields()
		if err = d.Decode(f); err == nil {
			err = f.check(releases)
		}
		if err == nil && seen[f.Name] {
			err = fmt.Errorf("another file has %q too", f.Name)
		}
		if err == nil {
			err = t.add(f, releases)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		seen[f.Name] = true
	}
	return t, nil
}

// check returns an error for a row that cannot be right, whatever its values are.
func (f *programFile) check(releases *osCatalog) error {
	if f.Name == "" || len(f.Rows) == 0 {
		return errors.New("a program needs a name and rows")
	}
	for i, row := range f.Rows {
		fail := func(text string) error { return fmt.Errorf("row %d: %s", i+1, text) }
		if len(row.For) == 0 {
			return fail("no place in \"for\"")
		}
		if len(row.Sources) == 0 {
			return fail("no sources")
		}
		if (row.Package != "" || row.Missing != "") && row.Compiled != "" || row.Package != "" && row.Missing != "" {
			return fail("a program is from a package, compiled or missing, not both")
		}
		if row.Arch != "" && !slices.Contains(programArchs, row.Arch) {
			return fail(fmt.Sprintf("no program is for the processor %q", row.Arch))
		}
		if row.Missing != "" && row.Arch == "" {
			return fail("\"missing\" needs the processor in \"arch\"")
		}
		if len(row.Versions) > 0 && row.Package == "" && row.Compiled == "" {
			return fail("versions need a package, or what was looked up in \"compiled\"")
		}
		for _, p := range row.For {
			if len(row.Versions)+len(row.Compiled) > 0 && !p.closed() {
				return fail(fmt.Sprintf("%q has releases that nobody has looked up yet, so it cannot have versions or be compiled", p.text))
			}
			if !p.known(releases) {
				return fail(fmt.Sprintf("no release is in %q", p.text))
			}
		}
	}
	return nil
}

func (p programPlace) known(releases *osCatalog) bool {
	for _, f := range releases.Families {
		for _, rel := range f.Releases {
			if version, err := versionNumbers(rel.ID); err == nil && p.has(f.ID, version) {
				return true
			}
		}
	}
	return false
}

// add works out the program on each release.
func (t *programTable) add(f *programFile, releases *osCatalog) error {
	if f.Vendor != "" {
		t.vendors[f.Name] = f.Vendor
	}
	for _, family := range releases.Families {
		for _, rel := range family.Releases {
			version, err := versionNumbers(rel.ID)
			if err != nil {
				continue // a system whose programs have no file, such as Windows
			}
			for _, arch := range programArchs {
				p, ok, err := f.on(family.ID, version, arch)
				if err != nil {
					return fmt.Errorf("%s %s %s: %w", family.ID, rel.ID, arch, err)
				}
				if ok {
					t.programs[programKey{f.Name, family.ID, rel.ID, arch}] = p
				}
			}
		}
	}
	return nil
}

// on returns the program on a release, or false when no row is for it or it is missing. Each
// field comes from the row for the fewest releases that has it, and a row for the processor
// goes before all others.
func (f *programFile) on(system string, version []int, arch Arch) (Program, bool, error) {
	type match struct{ rank, row int }
	var matches []match
	const forArch = 100 // more than any rank of a place
	for i, row := range f.Rows {
		if row.Arch != "" && row.Arch != arch {
			continue
		}
		rank := -1
		for _, p := range row.For {
			if p.has(system, version) {
				rank = max(rank, p.rank())
			}
		}
		if rank >= 0 {
			if row.Arch != "" {
				rank += forArch
			}
			matches = append(matches, match{rank, i})
		}
	}
	slices.SortStableFunc(matches, func(a, b match) int { return cmp.Compare(a.rank, b.rank) })

	var out Program
	missing := len(matches) == 0
	from := map[string]int{} // the rank that each field is from
	for _, m := range matches {
		row := f.Rows[m.row]
		var twice string
		set := func(field string, filled bool) bool {
			if rank, ok := from[field]; filled && ok && rank == m.rank {
				twice = field
			}
			if filled {
				from[field] = m.rank
			}
			return filled
		}
		for _, field := range []struct {
			name     string
			to, from *string
		}{
			{"unit", &out.Unit, &row.Unit},
			{"description", &out.Description, &row.Description},
			{"path", &out.Path, &row.Path},
			{"account", &out.Account, &row.Account},
			{"install", &out.Install, &row.Install},
			{"data", &out.Data, &row.Data},
			{"config", &out.Config, &row.Config},
		} {
			if set(field.name, *field.from != "") {
				*field.to = *field.from
			}
		}
		if set("versions", len(row.Versions) > 0) {
			out.Versions = row.Versions
			out.row = slices.IndexFunc(f.Rows, func(r *programRow) bool { return slices.Equal(r.Versions, row.Versions) })
		}
		if set("package", row.Package+row.Compiled+row.Missing != "") {
			out.Package, out.Compiled, missing = row.Package, row.Compiled, row.Missing != ""
		}
		out.OnDemand = out.OnDemand || row.OnDemand
		if twice != "" {
			return out, false, fmt.Errorf("two rows for as many releases have %q", twice)
		}
	}
	for _, path := range []*string{&out.Path, &out.Install, &out.Data, &out.Config} {
		*path = strings.ReplaceAll(*path, "{major}", strconv.Itoa(out.Major()))
	}
	return out, !missing, nil
}

// ProgramOf returns a program as a machine with o has it, or false for one that has no file,
// no row for the system, or no build for arch. name is a constant above or the name of an
// application. No arch counts as amd64, and so does one that the files do not know.
//
// A release that is not in os_releases.json counts as the newest one with the same major
// version, or else as the newest one of its system. A Linux that is not there counts as Red
// Hat Enterprise Linux, and so do the hosts of Xen and AHV.
func ProgramOf(o OSInfo, arch Arch, name string) (Program, bool) {
	system, release := knownRelease(o)
	key := programKey{name, system, release, arch}
	if !slices.Contains(programArchs, arch) {
		key.arch = ArchAMD64
	}
	p, ok := programs().programs[key]
	if !ok {
		return Program{}, false
	}
	for _, path := range []*string{&p.Path, &p.Install} {
		*path = strings.ReplaceAll(*path, "{arch}", string(cmp.Or(arch, ArchAMD64)))
	}
	p.Versions = slices.Clone(p.Versions)
	return p, true
}

// knownRelease returns the release of o as os_releases.json calls it.
func knownRelease(o OSInfo) (system, release string) {
	const otherLinux = "rhel"
	var family, other *osFamily
	for _, f := range shippedOSReleases().Families {
		if f.Name == o.Name && f.Name != "" && !hypervisorHostLinux[f.OS] {
			family = f
		}
		if f.ID == otherLinux {
			other = f
		}
	}
	if family == nil {
		if o.Type != "" && o.Type != OSLinux && !hypervisorHostLinux[o.Type] {
			return "", ""
		}
		family = other
	}
	major, _, _ := strings.Cut(o.Version, ".")
	newest, sameMajor := "", ""
	for _, rel := range family.Releases {
		if version := cmp.Or(rel.Version, rel.ID); o.Version == version || strings.HasPrefix(o.Version, version+".") {
			return family.ID, rel.ID
		}
		if rel.Interim || len(rel.Builds) == 0 {
			continue
		}
		newest = rel.ID
		if strings.HasPrefix(rel.ID, major+".") {
			sameMajor = rel.ID
		}
	}
	return family.ID, cmp.Or(sameMajor, newest)
}

// programServices returns the services of the named programs on a machine with o.
func programServices(o OSInfo, names ...string) []serviceTemplate {
	out := make([]serviceTemplate, len(names))
	for i, name := range names {
		p, _ := ProgramOf(o, "", name) // the same for every processor
		out[i] = serviceTemplate{p.Unit, p.Description, p.Path, StartAutomatic, p.Account}
		if p.OnDemand {
			out[i].startType = StartManual
		}
	}
	return out
}

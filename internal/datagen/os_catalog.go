package datagen

import (
	"bytes"
	"cmp"
	_ "embed" // for the releases
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// osReleasesJSON holds the releases of every operating system, with their dates and
// their sources. docs/os-releases.md describes the format.
//
//go:embed os_releases.json
var osReleasesJSON []byte

// osCatalog is what osReleasesJSON holds. Nobody changes it after it is read.
type osCatalog struct {
	Schema int `json:"schema"`
	// AsOf is the day on which the data was right. Ages count from it, and never from
	// today, so that a seed gives the same machines on any day.
	AsOf     osDate      `json:"as_of"`
	Families []*osFamily `json:"families"`
}

// osFamily is a product line, such as Ubuntu or Windows Server. What a release or a build
// says itself goes before what the family says.
type osFamily struct {
	ID          string `json:"id"`
	OS          OSType `json:"os"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// BuildArch is how the names of its kernels spell an architecture.
	BuildArch map[Arch]string `json:"build_arch"`
	Archs     []Arch          `json:"arch"` // empty = amd64 and arm64
	// Order is how the releases are sorted: "released" by date, "" by version.
	Order string `json:"order"`
	// BuildUnknown says that the vendor does not publish build IDs.
	BuildUnknown bool `json:"build_unknown"`
	// ListedOnly marks a family that only environments with it in their OS mix have.
	ListedOnly bool `json:"listed_only"`
	// Lines are the major releases of a product whose minor ones replace each other.
	Lines    []*osLine       `json:"lines"`
	Releases []*osReleaseRow `json:"releases"` // oldest first
}

// osLife is when a release came out and how long its vendor supports it.
type osLife struct {
	Released    osDate `json:"released"`
	SupportEnds osDate `json:"support_ends"` // zero = not published
	// PaidSupportEnds is when the support ends that costs extra.
	PaidSupportEnds osDate   `json:"paid_support_ends"`
	Sources         []string `json:"sources"`
}

type osLine struct {
	ID string `json:"id"`
	osLife
}

type osReleaseRow struct {
	ID string `json:"id"`
	osLife
	Line    string `json:"line"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Build   string `json:"build"`
	// FilesBuild is the build in the versions of the files of a Windows that is an older
	// one with an enablement package. That changes the build of the system only.
	FilesBuild  string `json:"files_build"`
	Description string `json:"description"`
	Archs       []Arch `json:"arch"`
	// Interim marks a release with short support between two with long support. It never
	// counts as the newest one.
	Interim bool   `json:"interim"`
	Note    string `json:"note"`
	// Builds are the patch levels, oldest first. A release without any is not used.
	Builds []*osBuild `json:"builds"`
}

type osBuild struct {
	Date    osDate `json:"date"`
	Version string `json:"version"`
	Build   string `json:"build"`
	Label   string `json:"label"`
	Arch    Arch   `json:"arch"`
}

// osDate is a day, or zero for one that is not known.
type osDate struct{ time.Time }

// UnmarshalJSON reads a day such as "2026-12-25", or "" for none.
func (d *osDate) UnmarshalJSON(data []byte) (err error) {
	if day := strings.Trim(string(data), `"`); day != "" {
		d.Time, err = time.Parse(time.DateOnly, day)
	}
	return err
}

func (d osDate) String() string {
	if d.IsZero() {
		return ""
	}
	return d.Format(time.DateOnly)
}

func parseOSCatalog(data []byte) (*osCatalog, error) {
	c := &osCatalog{}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(c); err != nil {
		return nil, fmt.Errorf("read the OS releases: %w", err)
	}
	return c, nil
}

var shippedOSReleases = sync.OnceValue(func() *osCatalog {
	c, err := parseOSCatalog(osReleasesJSON)
	if err != nil {
		panic(err) // Safety net: the tests read the same embedded file.
	}
	return c
})

// osReleases returns the releases that machines run.
var osReleases = shippedOSReleases

// runsOn reports whether a release runs on an architecture.
func (f *osFamily) runsOn(rel *osReleaseRow, arch Arch) bool {
	for _, archs := range [][]Arch{rel.Archs, f.Archs} {
		if len(archs) > 0 {
			return slices.Contains(archs, arch)
		}
	}
	return arch == ArchAMD64 || arch == ArchARM64
}

// buildsFor returns the builds that a release has for an architecture.
func (f *osFamily) buildsFor(rel *osReleaseRow, arch Arch) []*osBuild {
	if !f.runsOn(rel, arch) {
		return nil
	}
	var out []*osBuild
	for _, b := range rel.Builds {
		if b.Arch == "" || b.Arch == arch {
			out = append(out, b)
		}
	}
	return out
}

// info returns what a machine with a build of a release says about its OS.
func (f *osFamily) info(rel *osReleaseRow, b *osBuild, arch Arch) OSInfo {
	o := OSInfo{Type: f.OS, Name: cmp.Or(rel.Name, f.Name)}
	o.Version, o.BuildID = f.versionOf(rel, b, arch)
	o.Description = cmp.Or(rel.Description, f.Description)
	// A strings.Replacer would cost more than the rest of a small environment.
	for _, v := range [][2]string{{"{version}", o.Version}, {"{build}", o.BuildID}, {"{label}", b.Label}} {
		o.Description = strings.ReplaceAll(o.Description, v[0], v[1])
	}
	return o
}

// versionOf returns the version and the build of info, without the cost of the rest.
func (f *osFamily) versionOf(rel *osReleaseRow, b *osBuild, arch Arch) (version, build string) {
	return cmp.Or(b.Version, rel.Version), strings.ReplaceAll(cmp.Or(b.Build, rel.Build), "{arch}", f.BuildArch[arch])
}

// WindowsFileVersion returns the version that the files of a Windows have, such as
// 10.0.26100.9711 for the Windows version 10.0.26200.9711.
func WindowsFileVersion(windows string) string {
	for _, f := range osReleases().Families {
		if f.OS != OSWindows {
			continue
		}
		for _, rel := range f.Releases {
			if update, ok := strings.CutPrefix(windows, "10.0."+rel.Build+"."); ok && rel.FilesBuild != "" {
				return "10.0." + rel.FilesBuild + "." + update
			}
		}
	}
	return windows
}

// patchLag is how far behind machines are with their patches, as shares of the time since
// the first build of their release, or of a year if that is shorter. So machines differ on a
// release that is a few weeks old too.
type patchLag struct{ least, most float64 }

var (
	productionLag = patchLag{90. / 365, 1}
	otherLag      = patchLag{30. / 365, 120. / 365}
)

// draw returns the OS of a machine with the patch level that was current some time ago. It
// takes three numbers from r. The first two are for a choice of family and release, which
// the policy leaves none of today. Taking them anyway keeps everything else about the
// machines independent of what a policy allows.
func (p osPolicy) draw(r *rand.Rand, q osQuery, lag patchLag) OSInfo {
	_, _, roll := r.Float64(), r.Float64(), r.Float64() // #nosec G404
	c, ok := p.release(q)
	if !ok {
		return OSInfo{Type: q.os} // Safety net, see fitArch.
	}
	return q.at(c, lag.least+roll*(lag.most-lag.least))
}

// at returns what a machine says that is behind by a share of the time that patchLag counts.
func (q osQuery) at(c osCandidate, share float64) OSInfo {
	asOf := osReleases().AsOf
	period := min(asOf.Sub(c.builds[0].Date.Time), 365*oneDay)
	then := asOf.Add(-time.Duration(share * float64(period)))
	b := c.builds[0]
	for _, next := range c.builds {
		if !next.Date.After(then) {
			b = next
		}
	}
	o := c.family.info(c.row, b, q.arch)
	o.Type = q.os // that of an OpenStack host is not the one of its distribution
	return o
}

// nextOSRelease returns the release that a patch brings a machine to: the next build of
// the same release. It returns false when this package knows none, as for a machine of a
// plugin with a release or a kernel of its own.
func nextOSRelease(o OSInfo) (OSInfo, bool) {
	for _, f := range osReleases().Families {
		if f.OS != o.Type && (o.Type != OSOpenStackKVM || f.OS != OSLinux) {
			continue
		}
		for _, rel := range f.Releases {
			if cmp.Or(rel.Name, f.Name) != o.Name {
				continue
			}
			for _, arch := range archs {
				if next, ok := f.nextBuild(rel, arch, o); ok {
					next.Type = o.Type
					return next, true
				}
			}
		}
	}
	return OSInfo{}, false
}

func (f *osFamily) nextBuild(rel *osReleaseRow, arch Arch, o OSInfo) (OSInfo, bool) {
	builds := f.buildsFor(rel, arch)
	for i, b := range builds {
		version, build := f.versionOf(rel, b, arch)
		if f.OS == OSWindows {
			// A machine can have an update that is not in the list.
			update, ok := strings.CutPrefix(o.Version, "10.0."+build+".")
			from, err := strconv.Atoi(update)
			if to, _ := strconv.Atoi(b.Version[strings.LastIndex(b.Version, ".")+1:]); ok && err == nil && to > from {
				return f.info(rel, b, arch), true
			}
			continue
		}
		if version == o.Version && build == o.BuildID && i+1 < len(builds) {
			return f.info(rel, builds[i+1], arch), true
		}
	}
	return OSInfo{}, false
}

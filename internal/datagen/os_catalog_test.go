package datagen

import (
	"bytes"
	"cmp"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// family returns a family by its ID.
func (c *osCatalog) family(id string) *osFamily {
	if i := slices.IndexFunc(c.Families, func(f *osFamily) bool { return f.ID == id }); i >= 0 {
		return c.Families[i]
	}
	return nil
}

func readOSCatalog(t *testing.T, data []byte) *osCatalog {
	t.Helper()
	c, err := parseOSCatalog(data)
	require.NoError(t, err)
	return c
}

// useOSReleases replaces the shipped releases for one test, which cannot run in parallel.
func useOSReleases(t *testing.T, c *osCatalog) {
	t.Helper()
	read := osReleases
	t.Cleanup(func() { osReleases = read })
	osReleases = func() *osCatalog { return c }
}

// useFixedOSReleases is for a test that names releases or builds. An update of the shipped
// file adds new ones and drops old ones, and leaves this copy alone.
func useFixedOSReleases(t *testing.T) {
	t.Helper()
	useOSReleases(t, fixedOSCatalog(t))
}

func fixedOSCatalog(t *testing.T) *osCatalog {
	t.Helper()
	data, err := os.ReadFile("testdata/os_releases.json")
	require.NoError(t, err)
	return readOSCatalog(t, data)
}

var numbers = regexp.MustCompile(`\d+`)

// byNumbers compares versions by the numbers in them.
func byNumbers(a, b string) int {
	parse := func(v string) (out []int) {
		for _, n := range numbers.FindAllString(v, -1) {
			i, _ := strconv.Atoi(n)
			out = append(out, i)
		}
		return out
	}
	return slices.Compare(parse(a), parse(b))
}

// updates returns the update numbers of a Windows, by the day they came out.
func updates(rel *osReleaseRow) map[string]string {
	out := map[string]string{}
	for _, b := range rel.Builds {
		out[b.Date.String()] = strings.TrimPrefix(b.Version, "10.0."+rel.Build+".")
	}
	return out
}

// filesBuildProblems lists what is wrong with the files_build of a family. Releases with
// the same files get the same updates, so their update numbers of a day are equal, and
// those of other releases are not.
func filesBuildProblems(f *osFamily) []string {
	var out []string
	for i, rel := range f.Releases {
		name, files := f.ID+" "+rel.ID, cmp.Or(rel.FilesBuild, rel.Build)
		if rel.FilesBuild != "" {
			own, _ := strconv.Atoi(rel.Build)
			base, err := strconv.Atoi(rel.FilesBuild)
			switch {
			case f.OS != OSWindows:
				out = append(out, name+": files_build is for Windows only")
				continue
			case err != nil || base >= own:
				out = append(out, fmt.Sprintf("%s: files_build %q is not an earlier build", name, rel.FilesBuild))
			}
			if !slices.ContainsFunc(rel.Sources, func(s string) bool { return strings.HasPrefix(s, "https://support.microsoft.com/") }) {
				out = append(out, name+": files_build without the page of the enablement package")
			}
		}
		if f.OS != OSWindows {
			continue
		}
		for _, before := range f.Releases[:i] {
			same, differ := 0, 0
			own := updates(rel)
			for day, update := range updates(before) {
				switch own[day] {
				case "":
				case update:
					same++
				default:
					differ++
				}
			}
			switch shared := files == cmp.Or(before.FilesBuild, before.Build); {
			case shared && differ > 0:
				out = append(out, fmt.Sprintf("%s: the same files as %s, but other updates", name, before.ID))
			case !shared && same > 0:
				out = append(out, fmt.Sprintf("%s: the updates of %s, but another files_build", name, before.ID))
			}
		}
	}
	return out
}

// catalogProblems lists what is wrong with the releases.
func catalogProblems(c *osCatalog) []string {
	var out []string
	say := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	life := func(name string, l osLife) {
		switch {
		case l.Released.IsZero():
			say("%s: no release date", name)
		case l.Released.After(c.AsOf.Time):
			say("%s: released after the date of the file", name)
		case !l.SupportEnds.IsZero() && !l.SupportEnds.After(l.Released.Time):
			say("%s: support ends before the release", name)
		case !l.PaidSupportEnds.IsZero() && l.SupportEnds.IsZero():
			say("%s: paid support without a free one", name)
		case !l.PaidSupportEnds.IsZero() && !l.PaidSupportEnds.After(l.SupportEnds.Time):
			say("%s: paid support ends before the free one", name)
		}
		if len(l.Sources) == 0 {
			say("%s: no source", name)
		}
		for _, s := range l.Sources {
			if u, err := url.Parse(s); err != nil || u.Host == "" {
				say("%s: %q is no address", name, s)
			}
		}
	}
	if c.Schema != 1 {
		say("schema %d", c.Schema)
	}
	if c.AsOf.IsZero() {
		say("the file has no date")
	}
	families := map[string]bool{}
	for _, f := range c.Families {
		if families[f.ID] {
			say("%s: twice", f.ID)
		}
		families[f.ID] = true
		if !simulatableOSes[f.OS] {
			say("%s: no OS %q", f.ID, f.OS)
		}
		lines := map[string]*osLine{}
		for _, l := range f.Lines {
			name := f.ID + " " + l.ID
			life(name, l.osLife)
			if l.SupportEnds.IsZero() {
				say("%s: no end of support", name)
			}
			if lines[l.ID] != nil {
				say("%s: twice", name)
			}
			lines[l.ID] = l
		}
		used := false
		for i, rel := range f.Releases {
			name := f.ID + " " + rel.ID
			life(name, rel.osLife)
			used = used || len(rel.Builds) > 0
			switch line := lines[rel.Line]; {
			case line == nil && (rel.Line != "" || len(f.Lines) > 0):
				say("%s: no line %q", name, rel.Line)
			case line != nil && !strings.HasPrefix(rel.ID, rel.Line+"."):
				say("%s: not one of line %s", name, rel.Line)
			case line != nil && rel.Released.Before(line.Released.Time):
				say("%s: older than its line", name)
			}
			if i > 0 {
				last := f.Releases[i-1]
				if rel.Line != "" && last.Line == rel.Line && last.SupportEnds.IsZero() {
					say("%s %s: no end of support, but %s is out", f.ID, last.ID, rel.ID)
				}
				if f.Order == "" && byNumbers(last.ID, rel.ID) >= 0 || f.Order == "released" && !last.Released.Before(rel.Released.Time) {
					say("%s: not after %s", name, last.ID)
				}
			}
			if f.ID == "ubuntu" && rel.Interim == strings.HasSuffix(rel.Description, " LTS") {
				say("%s: interim is for the releases without long support", name)
			}
			for _, b := range rel.Builds {
				if !slices.ContainsFunc(archs, func(a Arch) bool { return slices.Contains(f.buildsFor(rel, a), b) }) {
					say("%s: no machine can have %s", name, cmp.Or(b.Build, b.Version))
				}
			}
			for _, arch := range archs {
				var last *osBuild
				for _, b := range f.buildsFor(rel, arch) {
					o := f.info(rel, b, arch)
					if o.Name == "" || o.Version == "" || o.Description == "" || (o.BuildID == "") != f.BuildUnknown ||
						strings.ContainsAny(o.Name+o.Version+o.BuildID+o.Description, "{}") || strings.HasSuffix(o.Description, " ") {
						say("%s: incomplete: %+v", name, o)
					}
					if strings.Contains(b.Build, "{arch}") && f.BuildArch[arch] == "" {
						say("%s: %s has no spelling of %s", name, b.Build, arch)
					}
					if b.Date.Before(rel.Released.Time) || b.Date.After(c.AsOf.Time) {
						say("%s: %s is from %s", name, o.BuildID, b.Date)
					}
					if last != nil && (b.Date.Before(last.Date.Time) || byNumbers(last.Version, b.Version) > 0 ||
						byNumbers(last.Version+" "+last.Build, b.Version+" "+b.Build) == 0) {
						say("%s: %s is not after %s", name, b.Version+" "+b.Build, last.Version+" "+last.Build)
					}
					if last != nil && last.Version == b.Version && byNumbers(last.Build, b.Build) >= 0 {
						say("%s: %s is not after %s", name, b.Build, last.Build)
					}
					last = b
				}
			}
		}
		if !used {
			say("%s: no release has a build", f.ID)
		}
		out = append(out, filesBuildProblems(f)...)
	}
	return out
}

func TestOSReleasesAreComplete(t *testing.T) {
	c := readOSCatalog(t, osReleasesJSON)
	require.Empty(t, catalogProblems(c))
	for os := range simulatableOSes {
		if os != OSOpenStackKVM {
			require.True(t, slices.ContainsFunc(c.Families, func(f *osFamily) bool { return f.OS == os }), os)
		}
	}
	for _, id := range []string{"rocky", "almalinux", "centos"} {
		require.NotNil(t, c.family(id))
	}
	require.True(t, slices.ContainsFunc(c.family("windows_server").Releases, func(rel *osReleaseRow) bool {
		return rel.Name == "Microsoft Windows Server 2025"
	}))
}

// releaseRow returns a release of a family.
func releaseRow(c *osCatalog, family, id string) *osReleaseRow {
	releases := c.family(family).Releases
	return releases[slices.IndexFunc(releases, func(rel *osReleaseRow) bool { return rel.ID == id })]
}

// The files of a Windows that is an older one with an enablement package still have the
// build of that one. A patch changes the update number of both.
func TestTheFilesOfWindows(t *testing.T) {
	useFixedOSReleases(t)
	for windows, want := range map[string]string{
		"10.0.19045.7943":  "10.0.19041.7943",
		"10.0.22631.6199":  "10.0.22621.6199",
		"10.0.26100.9711":  "10.0.26100.9711",
		"10.0.26200.10253": "10.0.26100.10253",
		"10.0.26300.10253": "10.0.26100.10253",
		"10.0.28000.3784":  "10.0.28000.3784", // 26H1 is a release of its own
		"10.0.20348.6019":  "10.0.20348.6019",
		"10.0.262001.1":    "10.0.262001.1",
		"10.0.26200":       "10.0.26200",
		"":                 "",
	} {
		require.Equal(t, want, WindowsFileVersion(windows), windows)
	}
}

// The check of the file finds each kind of mistake.
func TestMistakesInOSReleasesAreFound(t *testing.T) {
	t.Parallel()
	require.Empty(t, catalogProblems(fixedOSCatalog(t)))
	day := func(y int) osDate { return osDate{time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC)} }
	for want, change := range map[string]func(*osCatalog){
		"schema 2":                                      func(c *osCatalog) { c.Schema = 2 },
		"the file has no date":                          func(c *osCatalog) { c.AsOf = osDate{} },
		"no release date":                               func(c *osCatalog) { c.family("ubuntu").Releases[0].Released = osDate{} },
		"no source":                                     func(c *osCatalog) { c.family("ubuntu").Releases[0].Sources = nil },
		"rocky 9: no source":                            func(c *osCatalog) { c.family("rocky").Lines[1].Sources = nil },
		"rocky 9: no end of support":                    func(c *osCatalog) { c.family("rocky").Lines[1].SupportEnds = osDate{} },
		"rocky 9: twice":                                func(c *osCatalog) { f := c.family("rocky"); f.Lines = append(f.Lines, f.Lines[1]) },
		"rocky 10.0: older than its line":               func(c *osCatalog) { c.family("rocky").Lines[2].Released = day(2026) },
		"rocky 10.0: not one of line 9":                 func(c *osCatalog) { c.family("rocky").Releases[5].Line = "9" },
		"rhel 9.7: no end of support, but 9.8 is out":   func(c *osCatalog) { c.family("rhel").Releases[4].SupportEnds = osDate{} },
		"paid support without a free one":               func(c *osCatalog) { c.family("macos").Releases[4].PaidSupportEnds = day(2100) },
		"no machine can have":                           func(c *osCatalog) { c.family("windows_server").Releases[0].Builds[0].Arch = ArchARM64 },
		"is no address":                                 func(c *osCatalog) { c.family("ubuntu").Releases[0].Sources = []string{"somewhere"} },
		"released after":                                func(c *osCatalog) { c.family("esxi").Releases[3].Released = day(2100) },
		"support ends before":                           func(c *osCatalog) { c.family("esxi").Releases[3].SupportEnds = day(2000) },
		"paid support ends before":                      func(c *osCatalog) { c.family("ubuntu").Releases[1].PaidSupportEnds = day(2000) },
		"ubuntu: twice":                                 func(c *osCatalog) { c.Families = append(c.Families, c.family("ubuntu")) },
		"no OS \"beos\"":                                func(c *osCatalog) { c.family("macos").OS = "beos" },
		"no line \"7\"":                                 func(c *osCatalog) { c.family("rhel").Releases[0].Line = "7" },
		"ubuntu 26.10: interim is for":                  func(c *osCatalog) { releaseRow(c, "ubuntu", "26.10").Interim = false },
		"ubuntu 26.04: interim is for":                  func(c *osCatalog) { releaseRow(c, "ubuntu", "26.04").Interim = true },
		"not after 26.10":                               func(c *osCatalog) { slices.Reverse(c.family("ubuntu").Releases) },
		"nutanix_ahv 10.0: not after 11":                func(c *osCatalog) { slices.Reverse(c.family("nutanix_ahv").Releases) },
		"incomplete":                                    func(c *osCatalog) { c.family("debian").Releases[0].Builds[0].Build = "" },
		"no spelling of arm64":                          func(c *osCatalog) { delete(c.family("debian").BuildArch, ArchARM64) },
		"is from":                                       func(c *osCatalog) { c.family("esxi").Releases[3].Builds[0].Date = day(2000) },
		"is not after":                                  func(c *osCatalog) { slices.Reverse(c.family("rhel").Releases[0].Builds) },
		"no release has a build":                        func(c *osCatalog) { c.family("solaris").Releases[0].Builds = nil },
		"ubuntu 24.04: files_build is for Windows only": func(c *osCatalog) { releaseRow(c, "ubuntu", "24.04").FilesBuild = "1" },
		"11-25h2: files_build \"26200\" is not an earlier build":                  func(c *osCatalog) { releaseRow(c, familyWindowsClient, "11-25h2").FilesBuild = "26200" },
		"11-25h2: files_build \"24H2\" is not an earlier build":                   func(c *osCatalog) { releaseRow(c, familyWindowsClient, "11-25h2").FilesBuild = "24H2" },
		"11-23h2: files_build without the page":                                   func(c *osCatalog) { r := releaseRow(c, familyWindowsClient, "11-23h2"); r.Sources = r.Sources[:1] },
		"11-26h2: the updates of 11-25h2, but another files_build":                func(c *osCatalog) { releaseRow(c, familyWindowsClient, "11-26h2").FilesBuild = "" },
		"windows_client 11-26h2: the updates of 11-25h2, but another files_build": func(c *osCatalog) { releaseRow(c, familyWindowsClient, "11-26h2").FilesBuild = "26200" },
		"11-26h1: the same files as 11-25h2, but other updates":                   func(c *osCatalog) { releaseRow(c, familyWindowsClient, "11-26h1").FilesBuild = "26100" },
	} {
		c := fixedOSCatalog(t)
		change(c)
		assert.Contains(t, strings.Join(catalogProblems(c), "\n"), want)
	}

	_, err := parseOSCatalog([]byte(`{"schema": 1, "familys": []}`))
	require.ErrorContains(t, err, `read the OS releases: json: unknown field "familys"`)
	_, err = parseOSCatalog(bytes.Replace(osReleasesJSON, []byte(`"as_of": "20`), []byte(`"as_of": "x`), 1))
	require.ErrorContains(t, err, "read the OS releases")
}

// Support for more than two years costs extra at Red Hat, and belongs in paid_support_ends.
// An odd release there and every one of the rebuilds ends when the next one comes out. Only
// the last minor release, which is 10, has the support of its major one.
func TestTheSupportOfMinorReleases(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"rhel", "rocky", "almalinux"} {
		f := readOSCatalog(t, osReleasesJSON).family(id)
		for i, rel := range f.Releases {
			major, minor, _ := strings.Cut(rel.ID, ".")
			n, err := strconv.Atoi(minor)
			require.NoError(t, err)
			var want osDate
			switch {
			case n == 10:
				want = f.Lines[slices.IndexFunc(f.Lines, func(l *osLine) bool { return l.ID == major })].SupportEnds
			case id == "rhel" && n%2 == 0:
				require.False(t, rel.SupportEnds.IsZero(), rel.ID)
				require.True(t, rel.SupportEnds.Before(rel.Released.AddDate(0, 25, 0)), "%s: %s", rel.ID, rel.SupportEnds)
				continue
			case i+1 < len(f.Releases) && f.Releases[i+1].Line == rel.Line:
				want = f.Releases[i+1].Released
			}
			require.Equal(t, want, rel.SupportEnds, "%s %s", id, rel.ID)
		}
	}
}

// linuxOSes returns what every build of every Linux release says, on amd64.
func linuxOSes() []OSInfo {
	var out []OSInfo
	for _, f := range osReleases().Families {
		for _, rel := range f.Releases {
			for _, b := range f.buildsFor(rel, ArchAMD64) {
				if f.OS == OSLinux {
					out = append(out, f.info(rel, b, ArchAMD64))
				}
			}
		}
	}
	return out
}

// The next release is the next build of the same one.
func TestNextOSRelease(t *testing.T) {
	useFixedOSReleases(t)
	builds := func(family, release string, arch Arch) (out []OSInfo) {
		f := osReleases().family(family)
		rel := f.Releases[slices.IndexFunc(f.Releases, func(rel *osReleaseRow) bool { return rel.ID == release })]
		for _, b := range f.buildsFor(rel, arch) {
			out = append(out, f.info(rel, b, arch))
		}
		return out
	}
	change := func(o OSInfo, f func(*OSInfo)) OSInfo { f(&o); return o }
	server := builds("windows_server", "2022", ArchAMD64)
	_, updates, _ := strings.Cut(server[1].Version, "10.0.20348.")
	n, err := strconv.Atoi(updates)
	require.NoError(t, err)
	debian, arm := builds("debian", "12", ArchAMD64), builds("debian", "12", ArchARM64)
	noble := builds("ubuntu", "24.04", ArchAMD64)
	point := slices.IndexFunc(noble, func(o OSInfo) bool { return o.Version != noble[0].Version })
	mac, esxi := builds("macos", "26", ArchARM64), builds("esxi", "8.0", ArchAMD64)
	kvm := func(o OSInfo) OSInfo { o.Type = OSOpenStackKVM; return o }

	for name, tc := range map[string]struct{ from, want OSInfo }{
		"windows":              {server[0], server[1]},
		"windows, the last":    {server[len(server)-1], OSInfo{}},
		"windows, unknown":     {OSInfo{Type: OSWindows, Name: "Microsoft Windows Server 2022", Version: "new"}, OSInfo{}},
		"windows, other build": {change(server[0], func(o *OSInfo) { o.Version = "10.0.20349.2700" }), OSInfo{}},
		"windows, between two": {change(server[1], func(o *OSInfo) { o.Version = fmt.Sprintf("10.0.20348.%d", n-1) }), server[1]},
		"windows, no build ID": {change(server[0], func(o *OSInfo) { o.BuildID = "" }), server[1]},
		"linux":                {debian[0], debian[1]},
		"linux on arm64":       {arm[0], arm[1]},
		"linux, the last":      {debian[len(debian)-1], OSInfo{}},
		"linux, own kernel":    {change(debian[0], func(o *OSInfo) { o.BuildID = "6.1.90-custom" }), OSInfo{}},
		"linux, no kernel":     {change(debian[0], func(o *OSInfo) { o.BuildID = "" }), OSInfo{}},
		"linux, unknown":       {OSInfo{Type: OSLinux, Name: "Gentoo", Version: "2.17", BuildID: "6.1.0"}, OSInfo{}},
		"ubuntu, next point":   {noble[point-1], noble[point]},
		"macos":                {mac[0], mac[1]},
		"macos, the last":      {mac[len(mac)-1], OSInfo{}},
		"esxi":                 {esxi[0], esxi[1]},
		"esxi, the last":       {esxi[len(esxi)-1], OSInfo{}},
		"openstack host":       {kvm(noble[0]), kvm(noble[1])},
	} {
		got, ok := nextOSRelease(tc.from)
		require.Equal(t, tc.want, got, name)
		require.Equal(t, tc.want != OSInfo{}, ok, name)
	}
}

// Nutanix does not publish the kernels of its hypervisor, so there is none.
func TestNutanixHostsHaveNoKernel(t *testing.T) {
	for seed := range int64(20) {
		o := GenerateOSInfo(rand.New(rand.NewSource(seed)), OSNutanixAHV, RoleServer) // #nosec G404
		require.Empty(t, o.BuildID)
		require.Equal(t, "Nutanix AHV "+o.Version, o.Description)
	}
}

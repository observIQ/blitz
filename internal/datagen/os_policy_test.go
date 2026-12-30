package datagen

import (
	"maps"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// osRow returns the family and the release that a machine runs.
func osRow(t *testing.T, s *SystemIdentity) (*osFamily, *osReleaseRow) {
	t.Helper()
	for _, f := range osReleases().Families {
		for _, rel := range f.Releases {
			for _, b := range f.buildsFor(rel, s.Arch) {
				o := f.info(rel, b, s.Arch)
				if o.Type = s.OSInfo.Type; o == s.OSInfo {
					return f, rel
				}
			}
		}
	}
	require.Fail(t, "unknown release", "%s runs %+v on %s", s.Hostname, s.OSInfo, s.Arch)
	return nil, nil
}

// everyOS asks for a host with each OS, twice.
func everyOS() []HostRequirement {
	var out []HostRequirement
	for _, os := range OSTypes() {
		out = append(out, HostRequirement{OS: os}, HostRequirement{OS: os})
	}
	return append(out, HostRequirement{OS: OSWindows, Roles: []SystemRole{RoleWorkstation}})
}

// everyOSBut is everyOS without the hosts that only some Linux distributions can be.
func everyOSBut(os OSType) []HostRequirement {
	return slices.DeleteFunc(everyOS(), func(h HostRequirement) bool { return h.OS == os })
}

// endAt makes a release the newest one of its family.
func endAt(c *osCatalog, family, id string) {
	releases := c.family(family).Releases
	for i := slices.Index(releases, releaseRow(c, family, id)) + 1; i < len(releases); i++ {
		releases[i].Builds = nil
	}
}

// distribution returns the family that all Linux machines of an environment run.
func distribution(t *testing.T, env *Environment) string {
	t.Helper()
	found := ""
	for _, s := range env.Systems {
		if s.OSInfo.Type != OSLinux && s.OSInfo.Type != OSOpenStackKVM {
			continue
		}
		f, _ := osRow(t, s)
		if found == "" {
			found = f.ID
		}
		require.Equal(t, found, f.ID, "%s runs another distribution", s.Hostname)
	}
	require.NotEmpty(t, found)
	return found
}

var linuxFamilies = []string{"ubuntu", "debian", "rhel", "rocky", "almalinux", "fedora"}

// Every machine runs the newest release of its system, whatever asks for it, and all Linux
// machines of an environment run the same distribution. The seed decides which.
func TestMachinesRunTheNewestReleases(t *testing.T) {
	useFixedOSReleases(t)
	newest := map[string]string{
		"ubuntu": "26.04", "debian": "13", "rhel": "10.3", "rocky": "10.3", "almalinux": "10.3", "fedora": "45",
		"windows_server": "2025", "windows_client": "11-26h2", "esxi": "9.1", "aix": "7.3.4", "solaris": "11.4",
		"freebsd": "15.2", "openbsd": "8.0", "xcp-ng": "8.3", "nutanix_ahv": "11.0",
		"macos amd64": "26", "macos arm64": "27",
	}
	for name, opts := range map[string]EnvironmentOpts{
		"no domain":      {SystemCount: 30, RequiredHosts: everyOS()},
		"windows domain": {SystemCount: 30, DomainType: DomainWindows, RequiredHosts: everyOS()},
		"divided":        {SystemCount: 6, RequiredHosts: everyOS(), Partitions: instanceNames(3)},
	} {
		t.Run(name, func(t *testing.T) {
			seen, chosen := map[string]bool{}, map[string]int{}
			for seed := range int64(60) {
				env := clockEnvironment(t, sharedSeed(seed), opts)
				chosen[distribution(t, env)]++
				for _, s := range env.Systems {
					f, rel := osRow(t, s)
					id := f.ID
					if id == "macos" {
						id += " " + string(s.Arch)
					}
					require.Equal(t, newest[id], rel.ID, "%s runs %s", s.Hostname, s.OSInfo.Description)
					seen[id] = true
				}
			}
			require.Len(t, seen, len(newest))
			require.Len(t, chosen, len(linuxFamilies), "%v", chosen)
		})
	}
}

// The distributions share the seeds equally.
func TestTheSeedChoosesTheDistribution(t *testing.T) {
	useFixedOSReleases(t)
	const seeds = 6000
	chosen := map[string]int{}
	for seed := range int64(seeds) {
		p := newOSPolicy(seed)
		chosen[p.linux]++
	}
	for _, id := range linuxFamilies {
		require.InDelta(t, seeds/len(linuxFamilies), chosen[id], 120, id)
	}

	// With a third of the distributions gone, the others keep their seeds.
	without := fixedOSCatalog(t)
	without.Families = slices.DeleteFunc(without.Families, func(f *osFamily) bool { return f.ID == "rhel" || f.ID == "fedora" })
	before := map[int64]string{}
	for seed := range int64(200) {
		p := newOSPolicy(seed)
		before[seed] = p.linux
	}
	useOSReleases(t, without)
	for seed, was := range before {
		p := newOSPolicy(seed)
		if was != "rhel" && was != "fedora" {
			require.Equal(t, was, p.linux)
		}
	}
}

// Nothing that an environment needs changes which distribution its seed chooses, or leaves
// one out.
func TestNoNeedChangesTheDistribution(t *testing.T) {
	useFixedOSReleases(t)
	kvm := []HostRequirement{{OS: OSOpenStackKVM}}
	needs := map[string]EnvironmentOpts{
		"nothing":        {},
		"openstack":      {RequiredHosts: kvm},
		"windows domain": {DomainType: DomainWindows},
		"samba domain":   {DomainType: DomainSamba},
		"every system":   {RequiredHosts: everyOS()},
		"partitions":     {RequiredHosts: everyOS(), Partitions: instanceNames(3)},
		"all of it":      {DomainType: DomainSamba, RequiredHosts: everyOS(), Partitions: instanceNames(2)},
	}
	chosen := map[string]map[string]bool{}
	for seed := range int64(40) {
		want := ""
		for _, need := range slices.Sorted(maps.Keys(needs)) {
			opts := needs[need]
			opts.SystemCount = 12
			got := distribution(t, clockEnvironment(t, sharedSeed(seed), opts))
			if want == "" {
				want = got
			}
			require.Equal(t, want, got, "seed %d with %s", seed, need)
			if chosen[need] == nil {
				chosen[need] = map[string]bool{}
			}
			chosen[need][got] = true
		}
	}
	for need, families := range chosen {
		require.Len(t, families, len(linuxFamilies), need)
	}
}

// Every machine with a Samba domain controller needs recorded values, and the seed can
// choose any distribution. So whoever adds a release has to record its Samba first.
func TestTheNewestReleasesHaveSambaValues(t *testing.T) {
	for _, f := range osReleases().Families {
		if f.OS != OSLinux || f.ListedOnly {
			continue
		}
		for _, arch := range []Arch{ArchAMD64, ArchARM64} {
			c, ok := osQuery{os: OSLinux, role: RoleDC, arch: arch}.newest(f)
			require.True(t, ok, f.ID)
			for _, b := range c.builds {
				o := f.info(c.row, b, arch)
				_, recorded := SambaReleaseOf(o)
				require.True(t, recorded, "%s is the newest release of its distribution, and sambaReleases in samba.go has no values for it: record a controller, see docs/os-releases.md", o.Description)
			}
		}
	}
}

// The newest release comes from the data. It has to be out, known, no interim one, and for
// the architecture.
func TestTheDataSaysWhatIsNewest(t *testing.T) {
	c := fixedOSCatalog(t)
	useOSReleases(t, c)
	debian := c.family("debian")
	yesterday, tomorrow := osDate{c.AsOf.AddDate(0, 0, -1)}, osDate{c.AsOf.AddDate(0, 0, 1)}
	last := *releaseRow(c, "debian", "13")
	newest := func(arch Arch) string {
		got, ok := osQuery{os: OSLinux, arch: arch}.newest(debian)
		require.True(t, ok)
		return got.row.ID
	}
	require.Equal(t, "13", newest(ArchAMD64))
	next := func(change func(*osReleaseRow)) *osReleaseRow {
		row := last
		row.ID, row.Released, row.Builds = "14", yesterday, []*osBuild{{Date: yesterday, Build: "7.4.0-{arch}"}}
		change(&row)
		return &row
	}
	for name, tc := range map[string]struct {
		change     func(*osReleaseRow)
		amd64, arm string
	}{
		"out":                   {func(*osReleaseRow) {}, "14", "14"},
		"not out":               {func(r *osReleaseRow) { r.Released, r.Builds[0].Date = tomorrow, tomorrow }, "13", "13"},
		"not out, with a build": {func(r *osReleaseRow) { r.Released = tomorrow }, "13", "13"},
		"no build is out":       {func(r *osReleaseRow) { r.Builds[0].Date = tomorrow }, "13", "13"},
		"no builds":             {func(r *osReleaseRow) { r.Builds = nil }, "13", "13"},
		"interim":               {func(r *osReleaseRow) { r.Interim = true }, "13", "13"},
		"arm64 only":            {func(r *osReleaseRow) { r.Archs = []Arch{ArchARM64} }, "13", "14"},
	} {
		t.Run(name, func(t *testing.T) {
			had := debian.Releases
			defer func() { debian.Releases = had }()
			debian.Releases = append(slices.Clone(had), next(tc.change))
			require.Equal(t, tc.amd64, newest(ArchAMD64))
			require.Equal(t, tc.arm, newest(ArchARM64))
		})
	}

	debian.Releases = nil
	_, ok := osQuery{os: OSLinux, arch: ArchAMD64}.newest(debian)
	require.False(t, ok)
}

// Ages count from the date in the file, so a seed gives the same machines on any day.
func TestMachinesDoNotDependOnToday(t *testing.T) {
	for seed := range int64(5) {
		var first []*SystemIdentity
		for _, today := range []time.Time{clockNow, clockNow.AddDate(0, 0, 45), clockNow.AddDate(9, 0, 0)} {
			env, err := GenerateEnvironment(sharedSeed(seed), &EnvironmentOpts{SystemCount: 60, RequiredHosts: everyOS(), Now: today})
			require.NoError(t, err)
			if first == nil {
				first = env.Systems
			}
			require.Len(t, env.Systems, len(first))
			for i, s := range env.Systems {
				require.Equal(t, identityOf(first[i]), identityOf(s))
			}
		}
	}
}

// With data of half a year ago, no machine has anything newer, whatever the clock of the
// computer says.
func TestAgesCountFromTheDateOfTheData(t *testing.T) {
	old := *osReleases()
	old.AsOf.Time = old.AsOf.AddDate(0, -6, 0)
	useOSReleases(t, &old)
	for seed := range int64(40) {
		for _, s := range clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{SystemCount: 20}).Systems {
			f, rel := osRow(t, s)
			require.False(t, rel.Released.After(old.AsOf.Time), "%s %s", f.ID, rel.ID)
			i := slices.IndexFunc(rel.Builds, func(b *osBuild) bool {
				o := f.info(rel, b, s.Arch)
				return o == s.OSInfo
			})
			require.False(t, rel.Builds[i].Date.After(old.AsOf.Time), "%s", s.OSInfo.BuildID)
		}
	}
}

// buildDates draws the patch level of many machines, and returns the dates of their builds.
func buildDates(t *testing.T, c osCandidate, lag patchLag) []time.Time {
	t.Helper()
	p := osPolicy{c.family.ID}
	q := osQuery{os: c.family.OS, role: RoleServer, arch: ArchAMD64}
	r := rand.New(rand.NewSource(1)) // #nosec G404
	var out []time.Time
	for range 400 {
		o := p.draw(r, q, lag)
		i := slices.IndexFunc(c.builds, func(b *osBuild) bool { return c.family.info(c.row, b, ArchAMD64) == o })
		require.GreaterOrEqual(t, i, 0, "%+v", o)
		out = append(out, c.builds[i].Date.Time)
	}
	slices.SortFunc(out, time.Time.Compare)
	return out
}

// Machines differ in their patch level, and production is further behind than the others,
// also on a release that is only weeks old.
func TestProductionIsBehind(t *testing.T) {
	for _, id := range append(slices.Clone(linuxFamilies), "windows_server") {
		f := osReleases().family(id)
		c, ok := osQuery{os: f.OS, arch: ArchAMD64}.newest(f)
		require.True(t, ok)
		prod, other := buildDates(t, c, productionLag), buildDates(t, c, otherLag)
		half := len(prod) / 2
		require.True(t, prod[half].Before(other[half]), "%s: %s is not before %s", id, prod[half], other[half])
		require.False(t, prod[0].After(other[0]), id)
		require.False(t, prod[len(prod)-1].After(other[len(other)-1]), id)
		for _, dates := range [][]time.Time{prod, other} {
			require.Greater(t, len(slices.Compact(dates)), 1, "%s: all have one patch level", id)
		}
	}
}

// lagOf returns how many days the machines are behind with their patches, in production and
// elsewhere.
func lagOf(t *testing.T, opts EnvironmentOpts, which func(*SystemIdentity) bool) (production, others float64) {
	t.Helper()
	sums, counts := map[bool]float64{}, map[bool]float64{}
	for seed := range int64(100) {
		for _, s := range clockEnvironment(t, sharedSeed(seed), opts).Systems {
			if !which(s) {
				continue
			}
			f, rel := osRow(t, s)
			i := slices.IndexFunc(rel.Builds, func(b *osBuild) bool { return f.info(rel, b, s.Arch) == s.OSInfo })
			sums[s.Tier == TierProd] += osReleases().AsOf.Sub(rel.Builds[i].Date.Time).Hours() / 24
			counts[s.Tier == TierProd]++
		}
	}
	return sums[true] / counts[true], sums[false] / counts[false]
}

// The tier of a machine decides how far it is behind, and that of a Samba controller too.
func TestTheTierDecidesThePatchLevel(t *testing.T) {
	for name, tc := range map[string]struct {
		kind  DomainType
		which func(*SystemIdentity) bool
	}{
		"windows":           {DomainWindows, func(s *SystemIdentity) bool { return s.OSInfo.Type == OSWindows }},
		"linux":             {DomainWindows, func(s *SystemIdentity) bool { return s.OSInfo.Type == OSLinux }},
		"samba controllers": {DomainSamba, func(s *SystemIdentity) bool { return s.Role == RoleDC }},
	} {
		t.Run(name, func(t *testing.T) {
			production, others := lagOf(t, EnvironmentOpts{SystemCount: 40, DomainType: tc.kind}, tc.which)
			require.Greater(t, production, 1.5*others)
		})
	}
}

// The patch level is what was current some time before the date of the file: a share of a
// year, or of the life of a younger release.
func TestPatchLevels(t *testing.T) {
	asOf := osDate{time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)}
	before := func(days int) *osBuild {
		return &osBuild{Date: osDate{asOf.AddDate(0, 0, -days)}, Version: "1", Build: strings.Repeat("x", days/10)}
	}
	useOSReleases(t, &osCatalog{AsOf: asOf})
	f := &osFamily{ID: "f", OS: OSLinux, Name: "F"}
	q := osQuery{os: OSLinux, arch: ArchAMD64}
	for name, tc := range map[string]struct {
		days []int // when the builds came out, before the date of the file
		want map[float64]int
	}{
		"old":   {[]int{500, 360, 180, 10}, map[float64]int{0: 10, 0.03: 180, 0.49: 180, 0.5: 360, 0.98: 360, 1: 500}},
		"young": {[]int{40, 20, 10}, map[float64]int{0: 10, 0.2: 10, 0.3: 20, 0.5: 20, 0.6: 40, 1: 40}},
		"one":   {[]int{100}, map[float64]int{0: 100, 1: 100}},
	} {
		c := osCandidate{family: f, row: &osReleaseRow{}}
		for _, d := range tc.days {
			c.builds = append(c.builds, before(d))
		}
		for share, days := range tc.want {
			require.Equal(t, before(days).Build, q.at(c, share).BuildID, "%s %v", name, share)
		}
	}
	for _, lag := range []patchLag{productionLag, otherLag} {
		require.Less(t, lag.least, lag.most)
		require.LessOrEqual(t, lag.most, 1.0)
	}
}

// The draw of a release takes as much of the RNG for any system, data and policy, so
// nothing else about the machines depends on those.
func TestDrawingAReleaseTakesAFixedShareOfTheRNG(t *testing.T) {
	next := func(p osPolicy, q osQuery) int64 {
		r := rand.New(rand.NewSource(5)) // #nosec G404
		p.draw(r, q, otherLag)
		return r.Int63()
	}
	want := next(osPolicy{"ubuntu"}, osQuery{os: OSLinux, arch: ArchAMD64})
	for os := range simulatableOSes {
		require.Equal(t, want, next(osPolicy{"ubuntu"}, osQuery{os: os, arch: ArchAMD64}), os)
	}
	require.Equal(t, want, next(osPolicy{"debian"}, osQuery{os: OSLinux, arch: ArchARM64}))
	require.Equal(t, want, next(osPolicy{}, osQuery{os: OSLinux, arch: ArchAMD64}), "no release")
}

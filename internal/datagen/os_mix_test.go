package datagen

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"math/rand"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// share is an entry of an OS mix. "rhel 9" has a version, and "rhel" has none.
func share(system string, percent float64) OSShare {
	s := even(system)
	s.Percent = &percent
	return s
}

func even(system string) OSShare {
	name, version, _ := strings.Cut(system, " ")
	return OSShare{OS: name, Version: version}
}

// exampleMix is the example of the documentation.
func exampleMix() []OSShare {
	return []OSShare{share("rhel 9", 70), share("windows_server 2022", 30)}
}

// releasesOf counts the machines of an environment by release.
func releasesOf(t *testing.T, env *Environment) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, s := range env.Systems {
		f, rel := osRow(t, s)
		out[f.ID+" "+rel.ID]++
	}
	return out
}

// The mix decides how many machines run each system, whatever the environment needs and
// however it is divided.
func TestOSMixGivesExactNumbers(t *testing.T) {
	useFixedOSReleases(t)
	servers := []SystemRole{RoleServer}
	hosts := []HostRequirement{
		{OS: OSLinux}, {OS: OSWindows}, {Roles: servers, Apps: true},
		{OS: OSLinux, Roles: servers, Apps: true, Applications: []string{AppNginx}},
		{OS: OSOpenStackKVM},
	}
	for name, opts := range map[string]EnvironmentOpts{
		"alone":           {},
		"hosts":           {RequiredHosts: hosts},
		"windows domain":  {DomainType: DomainWindows, RequiredHosts: hosts},
		"samba domain":    {DomainType: DomainSamba, RequiredHosts: hosts},
		"divided":         {RequiredHosts: hosts, Partitions: instanceNames(2)},
		"divided, domain": {DomainType: DomainWindows, RequiredHosts: hosts, Partitions: instanceNames(2)},
		"own controllers": {DomainType: DomainWindows, RequiredHosts: []HostRequirement{{OS: OSWindows, Roles: []SystemRole{RoleDC}}}, Partitions: instanceNames(3)},
		"everything runs": {DomainType: DomainWindows, RequiredHosts: hosts, Traffic: true,
			Failures: FailureOpts{Count: 8, Duration: 10 * oneDay, Period: 30 * oneDay}, Changes: ChangeOpts{Duration: 10 * oneDay, Period: 30 * oneDay}},
	} {
		t.Run(name, func(t *testing.T) {
			for seed := range int64(30) {
				o := opts
				o.OSMix, o.Now = exampleMix(), clockNow
				env, err := GenerateEnvironment(sharedSeed(seed), &o)
				require.NoError(t, err)
				require.Equal(t, map[string]int{"rhel 9.9": 14, "windows_server 2022": 6}, releasesOf(t, env))
				require.Equal(t, opts.DomainType != "", len(controllers(env)) > 0)
				for _, dc := range controllers(env) {
					require.Equal(t, opts.DomainType == DomainSamba, dc.OSInfo.Type == OSLinux)
				}
				instances := max(1, len(o.Partitions))
				for _, req := range o.RequiredHosts {
					n := 0
					for _, s := range env.Systems {
						if req.accepts(s) {
							n++
						}
					}
					require.GreaterOrEqual(t, n, instances, req.Describe())
				}
				names := map[string]bool{}
				for _, s := range env.Systems {
					require.NotEmpty(t, s.Interfaces[0].IPv4)
					require.NotNil(t, s.Location)
					require.NotNil(t, s.Clock)
					names[s.Hostname] = true
				}
				require.Len(t, names, 20)
			}
		})
	}
}

// Every instance has the hosts that it needs in its own part.
func TestOSMixGivesEveryPartitionItsHosts(t *testing.T) {
	useFixedOSReleases(t)
	hosts := []HostRequirement{
		{OS: OSLinux, Roles: []SystemRole{RoleServer}, Apps: true, Applications: []string{AppPostgreSQL}},
		{OS: OSWindows, Roles: []SystemRole{RoleServer}},
		{OS: OSAIX, Optional: true},
	}
	for seed := range int64(20) {
		env := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{OSMix: exampleMix(), RequiredHosts: hosts, Partitions: instanceNames(3)})
		require.Len(t, env.Systems, 20)
		for _, name := range instanceNames(3) {
			require.NoError(t, env.SpeakFor(name))
			for i, req := range hosts[:2] {
				require.NotNil(t, env.SystemFor("k", i, req), "%s: %s", name, req.Describe())
			}
			require.Nil(t, env.SystemFor("k", 2, hosts[2]))
		}
	}
}

// Machines can run any system in any combination, with every stage of the generation on.
func TestOSMixWithEverySystem(t *testing.T) {
	useFixedOSReleases(t)
	var all []OSShare
	for _, f := range osReleases().Families {
		for _, id := range f.usable() {
			all = append(all, even(f.ID+" "+id))
		}
	}
	require.Greater(t, len(all), 40)
	check := func(mix []OSShare, systems int, kind DomainType) {
		env, err := GenerateEnvironment(sharedSeed(3), &EnvironmentOpts{
			OSMix: mix, SystemCount: systems, DomainType: kind, Now: clockNow, Traffic: true,
			Failures: FailureOpts{Count: 6, Duration: 10 * oneDay, Period: 30 * oneDay}, Changes: ChangeOpts{Duration: 10 * oneDay, Period: 30 * oneDay},
		})
		require.NoError(t, err)
		want := map[string]int{}
		for _, s := range mix {
			want[s.OS+" "+s.Version] = systems / len(mix)
		}
		require.Equal(t, want, releasesOf(t, env))
		for _, s := range env.Systems {
			workstation := s.OSInfo.Type == OSMacOS || strings.HasPrefix(s.OSInfo.Name, "Microsoft Windows 1")
			require.Equal(t, workstation, s.Role == RoleWorkstation, "%s is a %s", s.OSInfo.Name, s.Role)
		}
	}
	for _, s := range all {
		check([]OSShare{s}, 3, "")
	}
	check(all, 4*len(all), "")
	check(all, 4*len(all), DomainWindows)
	check(all, 4*len(all), DomainSamba)
}

// A version is a release, the newest minor release of a major one, or without one the
// newest release as in any other environment.
func TestVersionsInAnOSMix(t *testing.T) {
	useFixedOSReleases(t)
	for system, want := range map[string]string{
		"rhel 9": "9.9", "rhel 9.6": "9.6", "rhel 8": "8.10", "rhel": "10.3", " RHEL 10 ": "10.3",
		"ubuntu": "26.04", "ubuntu 26": "26.04", "ubuntu 26.10": "26.10", "ubuntu 22.04": "22.04",
		"windows_server": "2025", "windows_server 2016": "2016",
		"windows_client": "11-26h2", "windows_client 11": "11-26h2", "windows_client 10": "10-22h2", "windows_client 11-25H2": "11-25h2",
		"macos": "26 27", "macos 27": "27", "macos 26": "26", "freebsd 14": "14.5", "aix": "7.3.4", "aix 7.3.1": "7.3.1", "esxi 8": "8.0",
		"centos": "8.5.2111", "centos 8": "8.5.2111", "centos 8.5": "8.5.2111", "nutanix_ahv 20230302": "20230302",
	} {
		entries, err := parseOSMix([]OSShare{even(strings.TrimSpace(system))}, 1)
		require.NoError(t, err, system)
		var ids []string
		for _, rel := range entries[0].releases {
			ids = append(ids, rel.ID)
		}
		require.Equal(t, want, strings.Join(ids, " "), system)
	}

	// macOS 27 runs on arm64 only, so naming it gives such machines.
	env := clockEnvironment(t, sharedSeed(1), EnvironmentOpts{OSMix: []OSShare{share("macos 27", 50), share("windows_server", 50)}})
	for _, s := range env.Systems {
		require.Equal(t, s.OSInfo.Type == OSMacOS, s.Arch == ArchARM64)
	}
}

func TestMistakesInAnOSMix(t *testing.T) {
	useFixedOSReleases(t)
	domain := func(kind DomainType) EnvironmentOpts { return EnvironmentOpts{DomainType: kind} }
	needs := func(hosts ...HostRequirement) EnvironmentOpts { return EnvironmentOpts{RequiredHosts: hosts} }
	workstation := HostRequirement{OS: OSWindows, Roles: []SystemRole{RoleWorkstation}}
	for name, tc := range map[string]struct {
		mix  []OSShare
		opts EnvironmentOpts
		want string
	}{
		"too little":     {[]OSShare{share("rhel 9", 70), share("debian", 20)}, EnvironmentOpts{}, "the percentages of environment.os_mix add up to 90, not to 100"},
		"too much":       {[]OSShare{share("rhel 9", 70), share("debian", 30.5)}, EnvironmentOpts{}, "the percentages of environment.os_mix add up to 100.5, not to 100"},
		"zero":           {[]OSShare{share("rhel 9", 100), share("debian", 0)}, EnvironmentOpts{}, "environment.os_mix[1] (debian): percent must be above 0, got 0"},
		"negative":       {[]OSShare{share("rhel 9", 110), share("debian", -10)}, EnvironmentOpts{}, "environment.os_mix[1] (debian): percent must be above 0, got -10"},
		"not a number":   {[]OSShare{share("rhel 9", math.NaN())}, EnvironmentOpts{}, "environment.os_mix[0] (rhel 9): percent must be above 0, got NaN"},
		"only some":      {[]OSShare{share("rhel 9", 100), even("debian")}, EnvironmentOpts{}, "environment.os_mix[1] (debian) has no percent, but others do: give one to every entry or to none"},
		"no os":          {[]OSShare{even("rhel"), {Version: "9"}}, EnvironmentOpts{}, "environment.os_mix[1] has no os"},
		"unknown os":     {[]OSShare{even("suse 15")}, EnvironmentOpts{}, `environment.os_mix[0] (suse 15): unknown os "suse", want one of: ubuntu, debian, rhel, rocky, almalinux, centos, fedora, windows_server, windows_client, macos, esxi, aix, solaris, freebsd, openbsd, xcp-ng, nutanix_ahv`},
		"unknown minor":  {[]OSShare{even("windows_server 2012")}, EnvironmentOpts{}, `environment.os_mix[0] (windows_server 2012): unknown version "2012", want one of: 2016, 2019, 2022, 2025`},
		"half a number":  {[]OSShare{even("freebsd 1")}, EnvironmentOpts{}, `environment.os_mix[0] (freebsd 1): unknown version "1"`},
		"no builds":      {[]OSShare{even("nutanix_ahv 10.0")}, EnvironmentOpts{}, `environment.os_mix[0] (nutanix_ahv 10.0): unknown version "10.0", want one of: 20230302, 11.0`},
		"only interim":   {[]OSShare{even("ubuntu 25")}, EnvironmentOpts{}, `environment.os_mix[0] (ubuntu 25): unknown version "25"`},
		"twice":          {[]OSShare{share("rhel 9", 50), share("rhel 9", 50)}, EnvironmentOpts{}, "environment.os_mix[1] (rhel 9): its machines run rhel 9.9, which environment.os_mix[0] (rhel 9) lists already"},
		"twice, by name": {[]OSShare{even("rhel 9"), even("rocky 9"), even("rhel 9.9")}, EnvironmentOpts{}, "environment.os_mix[2] (rhel 9.9): its machines run rhel 9.9, which environment.os_mix[0] (rhel 9) lists already"},
		"twice, newest":  {[]OSShare{even("macos 26"), even("macos")}, EnvironmentOpts{}, "environment.os_mix[1] (macos): its machines run macos 26, which environment.os_mix[0] (macos 26) lists already"},
		"no machine":     {[]OSShare{share("rhel 9", 99), share("debian", 1)}, EnvironmentOpts{}, "environment.os_mix[1] (debian): 1% of 20 systems is no machine, so raise environment.counts.systems or its percent"},
		"even, too many": {[]OSShare{even("rhel"), even("debian")}, EnvironmentOpts{SystemCount: 1}, "environment.os_mix[1] (debian): 50% of 1 systems is no machine, so raise environment.counts.systems or its percent"},

		"generator":           {exampleMix(), needs(workstation), "environment.os_mix lists no system for a windows workstation, which a generator needs"},
		"generator, unix":     {exampleMix(), needs(HostRequirement{OS: OSAIX}), "environment.os_mix lists no system for an aix host, which a generator needs"},
		"generator, program":  {[]OSShare{even("esxi")}, needs(HostRequirement{Roles: []SystemRole{RoleServer}, Apps: true}), "environment.os_mix lists no system for a server that runs applications, which a generator needs"},
		"openstack, no linux": {[]OSShare{even("esxi")}, needs(HostRequirement{OS: OSOpenStackKVM}), "environment.os_mix lists no system for an openstack-kvm host, which a generator needs"},
		"too many generators": {[]OSShare{share("rhel", 95), share("windows_client", 5)}, needs(workstation, workstation), "environment.os_mix has no machine left for a windows workstation, which a generator needs: raise environment.counts.systems or the percent of its system"},
		"windows domain":      {[]OSShare{even("rhel"), even("windows_client")}, domain(DomainWindows), "environment.os_mix lists no windows_server, which the domain controller of a windows domain needs"},
		"samba domain":        {[]OSShare{even("rhel 9.6"), even("centos"), even("windows_server")}, domain(DomainSamba), "environment.os_mix lists no Linux release that can be the domain controller of a samba domain, see docs/environment.md for those that can"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.opts.OSMix = tc.mix
			_, err := GenerateEnvironment(sharedSeed(1), &tc.opts)
			require.ErrorContains(t, err, tc.want)
			if len(tc.opts.RequiredHosts) == 0 && tc.opts.DomainType == "" {
				require.ErrorContains(t, CheckOSMix(tc.mix, tc.opts.SystemCount), tc.want)
			} else {
				require.NoError(t, CheckOSMix(tc.mix, 0))
			}
		})
	}
}

// Everyone gets the whole part of its share, and the largest fractions get the rest. The
// first ones win a tie.
func TestApportion(t *testing.T) {
	third := 100. / 3
	for _, tc := range []struct {
		percents []float64
		n        int
		want     []int
	}{
		{[]float64{70, 30}, 20, []int{14, 6}},
		{[]float64{50, 50}, 5, []int{3, 2}},
		{[]float64{10, 30, 60}, 5, []int{1, 1, 3}},
		{[]float64{60, 30, 10}, 5, []int{3, 2, 0}},
		{[]float64{third, third, third}, 20, []int{7, 7, 6}},
		{[]float64{third, third, third}, 21, []int{7, 7, 7}},
		{[]float64{33.4, 33.3, 33.3}, 1000, []int{334, 333, 333}},
		{[]float64{12.5, 87.5}, 8, []int{1, 7}},
		{[]float64{1, 99}, 20, []int{0, 20}},
		{[]float64{100}, 7, []int{7}},
	} {
		require.Equal(t, tc.want, apportion(tc.percents, tc.n), "%v of %d", tc.percents, tc.n)
	}
	for n := range 300 {
		for p := 1.; p < 100; p++ {
			got := apportion([]float64{p, 100 - p}, n)
			require.Equal(t, n, got[0]+got[1])
			require.InDelta(t, p*float64(n)/100, got[0], 0.5+1e-9)
		}
	}
}

// CentOS Linux is there only when somebody lists it. Its last kernel is years old, so all
// machines have it, in production and elsewhere.
func TestCentOSIsOnlyThereWhenListed(t *testing.T) {
	useFixedOSReleases(t)
	const name = "CentOS Linux"
	for seed := range int64(100) {
		for _, opts := range []EnvironmentOpts{
			{RequiredHosts: everyOSBut(OSOpenStackKVM)},
			{OSMix: []OSShare{even("rhel 8"), even("rocky"), even("windows_server")}},
		} {
			for _, s := range clockEnvironment(t, sharedSeed(seed), opts).Systems {
				require.NotEqual(t, name, s.OSInfo.Name)
			}
		}
		require.NotEqual(t, name, GenerateOSInfo(seededRNG(seed, "os"), OSLinux, RoleServer).Name)
	}

	env := clockEnvironment(t, sharedSeed(1), EnvironmentOpts{
		SystemCount: 60, OSMix: []OSShare{share("centos 8", 90), share("windows_server", 10)},
		Changes: ChangeOpts{Duration: 10 * oneDay, Period: 90 * oneDay},
	})
	tiers, found := map[DeploymentTier]bool{}, map[Arch]bool{}
	ids := map[string]bool{}
	for _, s := range env.Systems {
		if s.OSInfo.Type == OSWindows {
			continue
		}
		tiers[s.Tier], found[s.Arch], ids[systemID(s.Hostname)] = true, true, true
		require.Equal(t, OSInfo{
			Type: OSLinux, Name: name, Version: "8", Description: "CentOS Linux 8",
			BuildID: "4.18.0-348.7.1.el8_5." + map[Arch]string{ArchAMD64: "x86_64", ArchARM64: "aarch64"}[s.Arch],
		}, s.OSInfo)
	}
	require.Len(t, tiers, len(DeploymentTiers))
	require.Len(t, found, 2)
	for _, e := range env.ChangeEvents {
		require.False(t, e.Kind == ChangePatch && ids[e.Target.MachineID], "there are no patches any more")
	}
}

// The same seed gives the same machines, and another one others.
func TestOSMixIsDeterministic(t *testing.T) {
	useFixedOSReleases(t)
	names := func(seed int64) (out []string) {
		env := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{OSMix: exampleMix(), RequiredHosts: []HostRequirement{{OS: OSLinux}}})
		for _, s := range env.Systems {
			out = append(out, s.Hostname+" "+s.OSInfo.Version+" "+s.OSInfo.BuildID+" "+string(s.Role)+" "+s.Interfaces[0].IPv4)
		}
		return out
	}
	require.Equal(t, names(1), names(1))
	require.NotEqual(t, names(1), names(2))
}

// Without a mix, a seed gives the machines that it gave before there was one.
func TestWithoutAnOSMixNothingChanges(t *testing.T) {
	useFixedOSReleases(t)
	h := sha256.New()
	for seed := range int64(50) {
		for _, s := range clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{}).Systems {
			fmt.Fprintln(h, s.Hostname, s.OSInfo, s.HostID, s.Arch, s.Role, s.Tier, s.CPUCores, s.Interfaces)
		}
	}
	require.Equal(t, "b8c4af631ba05e9eb91cb79106e6b860816401eaf3b21134a8e1ee73664d6e5f", hex.EncodeToString(h.Sum(nil)))
}

// Everything else about the machines is as in other environments.
func TestMachinesOfAnOSMixVary(t *testing.T) {
	useFixedOSReleases(t)
	roles, tiers, builds := map[string]int{}, map[DeploymentTier]bool{}, map[string]bool{}
	for seed := range int64(20) {
		for _, s := range clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{OSMix: exampleMix()}).Systems {
			roles[string(s.OSInfo.Type)+" "+string(s.Role)]++
			tiers[s.Tier], builds[s.OSInfo.Version+s.OSInfo.BuildID] = true, true
		}
	}
	require.Len(t, tiers, len(DeploymentTiers))
	require.Greater(t, len(builds), 5)
	require.Len(t, roles, 4, "%v", roles)
	require.Greater(t, roles["linux server"], 3*roles["linux router"])
	require.Greater(t, roles["windows server"], roles["windows dc"])
}

// Two generators of one type get a host each, also when the first could take the only one
// that the second can.
func TestOSMixLeavesScarceHosts(t *testing.T) {
	useFixedOSReleases(t)
	hosts := []HostRequirement{{OS: OSWindows}, {OS: OSWindows, Roles: []SystemRole{RoleDC}}}
	for seed := range int64(60) {
		env := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{OSMix: exampleMix(), RequiredHosts: hosts})
		require.NotSame(t, env.SystemFor("wel", 0, hosts[0]), env.SystemFor("wel", 1, hosts[1]))
	}
	// With a single machine, they share it as well as they can.
	env := clockEnvironment(t, sharedSeed(1), EnvironmentOpts{OSMix: []OSShare{even("windows_server")}, SystemCount: 2, RequiredHosts: hosts})
	require.Len(t, env.Systems, 2)
}

// Whether an OS mix has enough machines, and what it says when not, does not depend on the
// seed.
func TestNoSeedChangesWhatAnOSMixCanGive(t *testing.T) {
	useFixedOSReleases(t)
	servers := []SystemRole{RoleServer}
	kinds := []HostRequirement{
		{OS: OSWindows}, {OS: OSWindows, Roles: servers}, {OS: OSWindows, Roles: []SystemRole{RoleDC}}, {OS: OSLinux},
		{OS: OSOpenStackKVM}, {Roles: servers, Apps: true}, {}, {OS: OSLinux, Roles: []SystemRole{RoleRouter}}, {OS: OSAIX, Optional: true},
	}
	mixes := [][]OSShare{exampleMix(), {even("debian"), even("windows_server"), even("windows_client")}, {even("rhel 9.6"), even("rocky 9"), even("windows_server")}}
	outcomes := map[bool]int{}
	r := rand.New(rand.NewSource(1)) // #nosec G404
	for range 300 {
		opts := EnvironmentOpts{OSMix: mixes[r.Intn(len(mixes))], SystemCount: 4 + r.Intn(6), DomainType: []DomainType{DomainWindows, DomainSamba}[r.Intn(2)]}
		for range 1 + r.Intn(6) {
			opts.RequiredHosts = append(opts.RequiredHosts, kinds[r.Intn(len(kinds))])
		}
		if r.Intn(3) == 0 {
			opts.Partitions = instanceNames(2)
		}
		_, want := newOSMixPlan(0, &opts)
		outcomes[want == nil]++
		for seed := range int64(20) {
			_, err := newOSMixPlan(seed+1, &opts)
			require.Equal(t, want, err)
		}
	}
	require.Greater(t, outcomes[true], 50)
	require.Greater(t, outcomes[false], 50)
}

// An optional host is there when the mix can give one, and is no reason to stop.
func TestOptionalHostsOfAnOSMix(t *testing.T) {
	useFixedOSReleases(t)
	servers := []SystemRole{RoleServer}
	postgres := HostRequirement{OS: OSLinux, Roles: servers, Apps: true, Applications: []string{AppPostgreSQL}, Optional: true}
	dc := HostRequirement{OS: OSWindows, Roles: []SystemRole{RoleDC}, Optional: true}
	aix := HostRequirement{OS: OSAIX, Optional: true}
	kvm := HostRequirement{OS: OSOpenStackKVM, Optional: true}
	for seed := range int64(20) {
		env := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{OSMix: exampleMix(), RequiredHosts: []HostRequirement{postgres, dc, aix, kvm}})
		require.Len(t, env.Systems, 20)
		require.True(t, slices.ContainsFunc(env.Systems, postgres.accepts))
		require.True(t, slices.ContainsFunc(env.Systems, kvm.accepts))
		require.False(t, slices.ContainsFunc(env.Systems, aix.accepts))
	}
	// The controller of the domain is enough, so another machine is left for a member.
	member := HostRequirement{OS: OSWindows, Roles: servers, Optional: true}
	for seed := range int64(20) {
		env := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{OSMix: []OSShare{even("windows_server"), even("esxi")}, SystemCount: 4, RequiredHosts: []HostRequirement{dc, member}})
		require.Len(t, controllers(env), 1)
		require.True(t, slices.ContainsFunc(env.Systems, member.accepts))
	}
	// What is needed goes first.
	need := HostRequirement{OS: OSLinux, Roles: servers}
	env := clockEnvironment(t, sharedSeed(1), EnvironmentOpts{OSMix: []OSShare{even("rhel"), even("windows_server")}, SystemCount: 2, RequiredHosts: []HostRequirement{postgres, kvm, need}})
	require.Len(t, env.Systems, 2)
	require.True(t, slices.ContainsFunc(env.Systems, need.accepts))
}

func TestDescribeRequirements(t *testing.T) {
	for want, req := range map[string]HostRequirement{
		"a host":                        {},
		"an aix host":                   {OS: OSAIX},
		"a windows dc or server":        {OS: OSWindows, Roles: []SystemRole{RoleDC, RoleServer}},
		"a server that runs nginx":      {Roles: []SystemRole{RoleServer}, Apps: true, Applications: []string{AppNginx}},
		"a host that runs applications": {Apps: true},
	} {
		require.Equal(t, want, req.Describe())
	}
}

// Every machine of a listed Linux release has the programs of that release, whatever its
// patch level.
func TestEveryLinuxReleaseHasEveryProgram(t *testing.T) {
	applications, services := linuxProgramNames()
	releases := 0
	for _, f := range osReleases().Families {
		if f.OS != OSLinux {
			continue
		}
		for _, id := range f.usable() {
			releases++
			for _, arch := range archs {
				c, ok := osQuery{arch: arch}.of(f, f.named(id)[0])
				if !ok {
					continue
				}
				for _, b := range c.builds {
					o := f.info(c.row, b, arch)
					for _, name := range append(slices.Clone(applications), services...) {
						p, ok := ProgramOf(o, arch, name)
						require.Equal(t, !slices.Contains(noBuild[arch], name), ok, "%s on %s", name, o.Description)
						if !ok {
							continue
						}
						want := programs().programs[programKey{name, f.ID, c.row.ID, arch}]
						require.NotEmpty(t, want.Path, "%s on %s", name, o.Description)
						require.Equal(t, want.Versions, p.Versions, "%s on %s", name, o.Description)
					}
				}
			}
		}
	}
	require.Greater(t, releases, 20)
}

// Machines of listed releases have the applications of their own release, and upgrades bring
// them to a version that it had.
func TestListedReleasesHaveTheirPrograms(t *testing.T) {
	first, seen, upgrades := map[string]string{}, map[string]bool{}, 0
	for seed := range int64(12) {
		env, err := GenerateEnvironment(sharedSeed(seed), &EnvironmentOpts{
			SystemCount: 40, Now: clockNow, Changes: ChangeOpts{Duration: time.Hour, Period: 90 * oneDay},
			OSMix: []OSShare{share("ubuntu 22.04", 25), share("ubuntu 24.04", 25), share("rhel 9.4", 25), share("centos 8", 25)},
		})
		require.NoError(t, err)
		systems := map[string]*SystemIdentity{}
		for _, m := range env.Machines() {
			if s, ok := m.Identity.(*SystemIdentity); ok {
				systems[m.ID] = s
			}
		}
		for _, s := range env.Systems {
			f, rel := osRow(t, s)
			for _, a := range s.Applications {
				if a.Name != AppPostgreSQL && a.Name != AppMySQL {
					continue
				}
				key := f.ID + " " + rel.ID + " " + a.Name
				require.Equal(t, cmp.Or(first[key], a.Version), a.Version, key)
				first[key] = a.Version
			}
		}
		for _, c := range env.ChangeEvents {
			if s := systems[c.Target.MachineID]; c.Kind == ChangeUpgrade {
				upgrades++
				require.Contains(t, programOf(t, s.OSInfo, s.Arch, c.Subject).Versions, c.To, "%s on %s", c.Subject, s.OSInfo.Description)
				seen[s.OSInfo.Name] = true
			}
		}
	}
	require.Equal(t, map[string]string{
		"ubuntu 22.04 PostgreSQL": "14.2", "ubuntu 24.04 PostgreSQL": "16.2", "rhel 9.4 PostgreSQL": "13.14", "centos 8.5.2111 PostgreSQL": "10.17",
		"ubuntu 22.04 MySQL": "8.0.28", "ubuntu 24.04 MySQL": "8.0.36", "rhel 9.4 MySQL": "8.0.36", "centos 8.5.2111 MySQL": "8.0.26",
	}, first)
	require.Positive(t, upgrades)
	require.Len(t, seen, 3, "%v", seen)
}

// The listed releases that can be a Samba controller are those in the documentation, on
// every patch level.
func TestSambaControllersOfAnOSMix(t *testing.T) {
	data, err := os.ReadFile("../../docs/environment.md")
	require.NoError(t, err)
	_, section, _ := strings.Cut(string(data), "### Samba domains")
	section, _, _ = strings.Cut(section, "The Samba packages of")
	documented := map[string]bool{}
	for _, row := range regexp.MustCompile(`(?m)^\| (.+?) ([\d.]+) \| [\d.]+ \|`).FindAllStringSubmatch(section, -1) {
		for _, name := range regexp.MustCompile(`, | and `).Split(row[1], -1) {
			documented[name+" "+row[2]] = true
		}
	}
	found := map[string]bool{}
	for _, f := range osReleases().Families {
		if f.OS != OSLinux {
			continue
		}
		for _, id := range f.usable() {
			entries, err := parseOSMix([]OSShare{even(f.ID + " " + id)}, 1)
			require.NoError(t, err)
			_, err = GenerateEnvironment(sharedSeed(1), &EnvironmentOpts{SystemCount: 3, DomainType: DomainSamba, OSMix: []OSShare{even(f.ID + " " + id)}})
			if !entries[0].controls(DomainSamba) {
				require.ErrorContains(t, err, "lists no Linux release that can be the domain controller")
				continue
			}
			require.NoError(t, err)
			name, _, _ := strings.Cut(f.Name, " GNU/Linux")
			found[strings.TrimSuffix(name, " Linux")+" "+id] = true
			all, _ := osQuery{arch: ArchAMD64}.of(f, entries[0].releases[0])
			some, _ := entries[0].candidate(osQuery{role: RoleDC, arch: ArchAMD64})
			require.Len(t, some.builds, len(all.builds), "%s %s", f.ID, id)
		}
	}
	short := map[string]bool{}
	for name := range documented {
		at := strings.LastIndex(name, " ")
		short[strings.TrimSuffix(name[:at], " Linux")+name[at:]] = true
	}
	require.Equal(t, short, found)
}

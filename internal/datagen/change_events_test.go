package datagen

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/scaletest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var changeStart = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

const month = 30 * oneDay

// changingEnvironment is a fleet that is large enough for every kind of event.
func changingEnvironment(t *testing.T, seed int64, systems int, changes ChangeOpts) *Environment {
	t.Helper()
	seeds := NewSeedConfig()
	seeds.Shared = seed
	env, err := GenerateEnvironment(seeds, &EnvironmentOpts{DomainType: DomainWindows, SystemCount: systems, NetworkSystemCount: 12, Now: changeStart, Changes: changes})
	require.NoError(t, err)
	return env
}

func TestNoChangeEventsUnlessAskedFor(t *testing.T) {
	quiet := changingEnvironment(t, 1, 20, ChangeOpts{})
	require.Empty(t, quiet.ChangeEvents)
	require.Empty(t, quiet.UserPrograms)
	busy := changingEnvironment(t, 1, 20, ChangeOpts{Duration: 10 * time.Minute, Period: month})
	require.NotEmpty(t, busy.ChangeEvents)
	busy.ChangeEvents, busy.UserPrograms = nil, nil
	require.Equal(t, quiet, busy, "the events change nothing else")
}

func TestASeedReproducesTheTimeline(t *testing.T) {
	opts := ChangeOpts{Duration: 10 * time.Minute, Period: month}
	one, same := changingEnvironment(t, 5, 40, opts), changingEnvironment(t, 5, 40, opts)
	require.Equal(t, one.ChangeEvents, same.ChangeEvents)

	seeds := NewSeedConfig()
	seeds.Shared, seeds.ChangeEvents = 5, 6
	other, err := GenerateEnvironment(seeds, &EnvironmentOpts{DomainType: DomainWindows, SystemCount: 40, NetworkSystemCount: 12, Now: changeStart, Changes: opts})
	require.NoError(t, err)
	require.NotEqual(t, one.ChangeEvents, other.ChangeEvents)
	require.Equal(t, one.Systems, other.Systems)
}

// Every program has a name and a version, also when the run has no room for a
// release of it. The first release replaces that version.
func TestEveryRuntimeHasAProgram(t *testing.T) {
	t.Parallel()
	unreleased := 0
	for seed := range int64(40) {
		env := changingEnvironment(t, seed, 20, ChangeOpts{Duration: time.Minute, Period: month})
		programs, names := map[string]*UserProgram{}, map[string]bool{}
		for _, p := range env.UserPrograms {
			require.Contains(t, programNames, p.Name)
			require.Regexp(t, `^\d+\.\d+\.\d+$`, p.Version)
			require.False(t, names[p.Name], "%s runs in two runtimes", p.Name)
			require.Nil(t, programs[p.Runtime], "%s has two programs", p.Runtime)
			programs[p.Runtime], names[p.Name] = p, true
		}
		released := map[Endpoint]bool{}
		for _, c := range env.ChangeEvents {
			if c.Kind != ChangeDeploy {
				continue
			}
			p := programs[c.Target.Software]
			require.NotNil(t, p, c.Target.Software)
			require.Equal(t, p.Name, c.Subject)
			if !released[c.Target] {
				require.Equal(t, p.Version, c.From)
			}
			released[c.Target] = true
		}
		for _, s := range env.Systems {
			for _, app := range s.Applications {
				if slices.Contains(deployRuntimes, app.Name) {
					require.NotNil(t, programs[app.Name], "%s on %s", app.Name, s.Hostname)
					if !released[Endpoint{systemID(s.Hostname), app.Name}] {
						unreleased++
					}
				}
			}
		}
	}
	require.Positive(t, unreleased, "some programs get no release in a run this short")
}

func TestTimelinesMakeSense(t *testing.T) {
	t.Parallel()
	kinds := map[ChangeKind]int{}
	for _, tc := range []ChangeOpts{
		{Duration: 10 * time.Minute, Period: month},
		{Duration: time.Minute, Period: oneWeek},
		{Duration: 24 * time.Hour, Period: 24 * time.Hour},
		{Duration: 10 * time.Minute, Period: 365 * oneDay},
	} {
		for seed := range int64(12) {
			env := changingEnvironment(t, seed, 20+20*int(seed%3), tc)
			require.NoError(t, ValidateChangeEvents(env))
			require.NotEmpty(t, env.ChangeEvents)
			for _, c := range env.ChangeEvents {
				kinds[c.Kind]++
				require.False(t, c.Time.Before(changeStart))
				require.False(t, c.End().After(changeStart.Add(tc.Duration)))
				if c.Outage > 0 {
					require.GreaterOrEqual(t, c.Outage, min(minOutage, tc.Duration/4), "a generator misses a record")
				}
				changed := c.Outage > 0 || c.Rate > 0 || c.ErrorShare > 0 || c.Latency > 0 || c.OS != nil || c.Kind == ChangeScaleOut
				require.True(t, changed, "%s changes nothing", c.Kind)
				require.NotEmpty(t, c.Subject)
			}
			checkAlternativesStayUp(t, env)
			checkTiersInOrder(t, env)
		}
	}
	for _, kind := range []ChangeKind{ChangeDeploy, ChangeConfig, ChangePatch, ChangeUpgrade, ChangeScaleIn, ChangeScaleOut, ChangeIncident, ChangeCredentialRotation, ChangeCertificateRenewal} {
		assert.Positive(t, kinds[kind], "no %s in any timeline", kind)
	}
}

// checkAlternativesStayUp asserts that a machine has one outage at a time, and
// that a pair never loses both.
func checkAlternativesStayUp(t *testing.T, env *Environment) {
	t.Helper()
	pairs := map[[2]string]bool{}
	members := map[Endpoint]map[string][]string{}
	for _, r := range env.Relationships {
		if r.Type == ReplicatesTo {
			pairs[[2]string{r.From.MachineID, r.To.MachineID}] = true
		}
		if r.Type == DependsOn {
			if members[r.From] == nil {
				members[r.From] = map[string][]string{}
			}
			members[r.From][r.Requirement] = append(members[r.From][r.Requirement], r.To.MachineID)
		}
	}
	for _, byName := range members {
		for _, m := range byName {
			if len(m) == 2 {
				pairs[[2]string{m[0], m[1]}] = true
			}
		}
	}
	for i, a := range env.ChangeEvents {
		for _, b := range env.ChangeEvents[i+1:] {
			if a.Outage == 0 || b.Outage == 0 || !b.Time.Before(a.End()) {
				continue
			}
			x, y := a.Target.MachineID, b.Target.MachineID
			require.NotEqual(t, x, y, "%s and %s at once", a.Kind, b.Kind)
			require.False(t, pairs[[2]string{x, y}] || pairs[[2]string{y, x}], "%s and %s are down at once", x, y)
		}
	}
}

// checkTiersInOrder asserts that a version reaches production last.
func checkTiersInOrder(t *testing.T, env *Environment) {
	t.Helper()
	tiers := map[string]DeploymentTier{}
	for _, m := range env.Machines() {
		if s, ok := m.Identity.(*SystemIdentity); ok {
			tiers[m.ID] = s.Tier
		}
	}
	reached := map[string]int{}
	for _, c := range env.ChangeEvents {
		if c.Kind != ChangeDeploy && c.Kind != ChangeUpgrade {
			continue
		}
		release := c.Target.Software + string(c.Kind) + c.To
		tier := slices.Index(rolloutTiers, tiers[c.Target.MachineID])
		require.GreaterOrEqual(t, tier, reached[release], "%s %s reached %s too late", c.Subject, c.To, tiers[c.Target.MachineID])
		reached[release] = tier
	}
}

// Each version follows the one before it, and an installed product only gets one
// that its vendor released.
func TestVersionsFollowEachOther(t *testing.T) {
	t.Parallel()
	known := map[string][]string{}
	for _, p := range laterReleases {
		known[p.app] = p.later
	}
	upgrades, patches := 0, 0
	for seed := range int64(10) {
		env := changingEnvironment(t, seed, 40, ChangeOpts{Duration: time.Hour, Period: 90 * oneDay})
		version, os := map[Endpoint]string{}, map[string]OSInfo{}
		for _, m := range env.Machines() {
			if s, ok := m.Identity.(*SystemIdentity); ok {
				os[m.ID] = s.OSInfo
				for _, a := range s.Applications {
					version[Endpoint{m.ID, a.Name}] = a.Version
				}
			}
		}
		program := map[Endpoint]string{}
		for _, c := range env.ChangeEvents {
			switch c.Kind {
			case ChangeUpgrade:
				upgrades++
				require.Equal(t, version[c.Target], c.From)
				require.Contains(t, known[c.Subject], c.To)
				version[c.Target] = c.To
			case ChangePatch:
				patches++
				before := os[c.Target.MachineID]
				require.Equal(t, before.Name, c.OS.Name)
				require.NotEqual(t, before, *c.OS)
				require.NotEqual(t, c.From, c.To)
				os[c.Target.MachineID] = *c.OS
			case ChangeDeploy:
				if last, ok := program[c.Target]; ok {
					require.Equal(t, last, c.From)
				}
				require.Positive(t, compareVersions(t, c.To, c.From))
				program[c.Target] = c.To
			}
		}
	}
	require.Positive(t, upgrades)
	require.Positive(t, patches)
}

// A host can have any version, also one that is never drawn. An upgrade starts from the
// one it has, never goes back, and leaves alone what is not in the list of releases.
func TestUpgradesStartFromTheInstalledVersion(t *testing.T) {
	t.Parallel()
	releases := map[string][]string{}
	for _, p := range laterReleases {
		releases[p.app] = append([]string{p.installed}, p.later...)
	}
	upgrades := 0
	for seed := range int64(20) {
		env := changingEnvironment(t, seed, 40, ChangeOpts{})
		installed := map[Endpoint]string{}
		for i, m := range env.Machines() {
			s, ok := m.Identity.(*SystemIdentity)
			if !ok {
				continue
			}
			for _, a := range s.Applications {
				if known := releases[a.Name]; known != nil {
					a.Version = append(known, "0.1", "99.0", "")[(i+int(seed))%(len(known)+3)]
				}
				installed[Endpoint{m.ID, a.Name}] = a.Version
			}
		}
		assignChangeEvents(env, seed, changeStart, ChangeOpts{Duration: time.Hour, Period: 90 * oneDay})
		for _, c := range env.ChangeEvents {
			if c.Kind != ChangeUpgrade {
				continue
			}
			upgrades++
			require.Equal(t, installed[c.Target], c.From, c.Subject)
			from := slices.Index(releases[c.Subject], c.From)
			require.GreaterOrEqual(t, from, 0, "%s %s is no known release", c.Subject, c.From)
			require.Greater(t, slices.Index(releases[c.Subject], c.To), from, "%s from %s to %s", c.Subject, c.From, c.To)
		}
	}
	require.Positive(t, upgrades)
}

// The user's own program is what deploys replace.
func TestProgramsAreDeployed(t *testing.T) {
	for _, runtime := range deployRuntimes {
		require.Equal(t, runtime, (&SystemIdentity{Applications: []*ApplicationIdentity{{Name: runtime}}}).Program())
	}
	for seed := range int64(5) {
		for _, s := range changingEnvironment(t, seed, 40, ChangeOpts{}).Systems {
			if program := s.Program(); program != "" {
				require.Contains(t, deployRuntimes, program)
			}
		}
	}
}

func compareVersions(t *testing.T, a, b string) int {
	t.Helper()
	parse := func(v string) (out []int) {
		for _, part := range strings.FieldsFunc(v, func(r rune) bool { return r < '0' || r > '9' }) {
			n, err := strconv.Atoi(part)
			require.NoError(t, err)
			out = append(out, n)
		}
		return out
	}
	return slices.Compare(parse(a), parse(b))
}

func TestReleaseListsAreInOrder(t *testing.T) {
	installed := map[string]string{}
	for _, list := range [][]appTemplate{windowsServerApps, linuxServerApps} {
		for _, a := range list {
			if v, ok := installed[a.name]; ok {
				require.Equal(t, v, a.version, "%s has one version everywhere", a.name)
			}
			installed[a.name] = a.version
		}
	}
	for _, p := range laterReleases {
		require.Equal(t, installed[p.app], p.installed, p.app)
		last := p.installed
		for _, v := range p.later {
			require.Positive(t, compareVersions(t, v, last), "%s %s after %s", p.app, v, last)
			last = v
		}
	}
	for _, rel := range linuxReleases {
		last := rel.kernel
		for _, kernel := range linuxKernelUpdates[[2]string{rel.name, rel.version}] {
			require.Positive(t, compareVersions(t, kernel, last), "%s after %s", kernel, last)
			last = kernel
		}
	}
}

// Ubuntu has called itself 22.04.5 since September 10, 2024, when kernel 119 was the
// newest.
func TestUbuntuKernelsAreNoOlderThanThePointRelease(t *testing.T) {
	require.Equal(t, "22.04.5", linuxReleases[0].version)
	for _, kernel := range append([]string{linuxReleases[0].kernel}, linuxKernelUpdates[[2]string{"Ubuntu", "22.04.5"}]...) {
		require.GreaterOrEqual(t, compareVersions(t, kernel, "5.15.0-119"), 0, kernel)
	}
}

func TestNextOSRelease(t *testing.T) {
	win := func(ubr int) OSInfo { return buildWindowsOSInfo(windowsReleases[0], ubr) }
	esxi := func(i int) OSInfo { return buildExtendedOSInfo(OSESXi, extendedReleases[OSESXi][i]) }
	kvm := extendedReleases[OSOpenStackKVM][0]
	debian := buildLinuxOSInfo(linuxReleases[1])
	patched := debian
	patched.BuildID = "6.1.0-20-amd64"
	kernel := func(o OSInfo, id string) OSInfo { o.BuildID = id; return o }
	version := func(o OSInfo, v string) OSInfo { o.Version = v; return o }
	for name, tc := range map[string]struct{ from, want OSInfo }{
		"windows":                   {win(2762), win(4405)},
		"windows, the last":         {win(5386), OSInfo{}},
		"windows, unknown":          {OSInfo{Type: OSWindows, Name: "Microsoft Windows Server 2022", Version: "new"}, OSInfo{}},
		"windows, other build":      {version(win(2762), "10.0.20349.2700"), OSInfo{}},
		"windows, between two":      {version(win(2762), "10.0.20348.2700"), win(2762)},
		"linux, newer kernel":       {kernel(debian, "6.1.0-40-amd64"), OSInfo{}},
		"linux, own kernel":         {kernel(debian, "6.1.90-custom"), OSInfo{}},
		"linux, other distribution": {kernel(debian, "5.15.0-91-generic"), OSInfo{}},
		"linux, no kernel":          {kernel(debian, ""), OSInfo{}},
		"macos":                     {buildMacOSInfo(macReleases[0]), buildMacOSInfo(macReleases[1])},
		"macos, the last":           {buildMacOSInfo(macReleases[len(macReleases)-1]), OSInfo{}},
		"linux":                     {debian, patched},
		"linux, the last":           {OSInfo{Type: OSLinux, Name: "Debian GNU/Linux", Version: "12", BuildID: "6.1.0-31-amd64"}, OSInfo{}},
		"linux, no list":            {buildLinuxOSInfo(linuxReleases[4]), OSInfo{}},
		"esxi, next major":          {esxi(0), OSInfo{}},
		"esxi":                      {esxi(1), esxi(2)},
		"kvm, other distro":         {buildExtendedOSInfo(OSOpenStackKVM, kvm), OSInfo{}},
	} {
		got, ok := nextOSRelease(tc.from)
		require.Equal(t, tc.want, got, name)
		require.Equal(t, tc.want != OSInfo{}, ok, name)
	}
}

// What has a date of its own happens on that date, on the compressed scale. Only a
// machine that has to be up for others gets its certificate later, as soon as they are
// back.
func TestDueDatesAreKept(t *testing.T) {
	t.Parallel()
	const (
		compression = 90 * 24 * 6 // 90 days in ten minutes
		rounding    = 2 * time.Millisecond
	)
	type service struct{ machineID, software, subject string }
	rotated, onTime, waited := 0, 0, 0
	for seed := range int64(60) {
		env := changingEnvironment(t, seed, 40, ChangeOpts{Duration: 10 * time.Minute, Period: 90 * oneDay})
		passwords, certificates := map[string]time.Time{}, map[service]time.Time{}
		for _, c := range env.Credentials {
			passwords[c.ID] = c.DueAt
		}
		for _, c := range env.Certificates {
			s := service{c.MachineID, c.Application, c.Cert.SubjectCN}
			require.NotContains(t, certificates, s)
			certificates[s] = c.Cert.ValidTo
		}
		var renewals []*ChangeEvent
		for _, c := range env.ChangeEvents {
			if c.Kind == ChangeCertificateRenewal {
				renewals = append(renewals, c)
			}
		}
		date := func(due time.Time) time.Time { return changeStart.Add(due.Sub(changeStart) / compression) }
		for _, c := range env.ChangeEvents {
			if c.Kind == ChangeCredentialRotation {
				rotated++
				require.WithinDuration(t, date(passwords[c.Subject]), c.Time, rounding)
			}
		}
		for _, c := range renewals {
			s := service{c.Target.MachineID, c.Target.Software, c.Subject}
			require.Contains(t, certificates, s)
			due := date(certificates[s])
			require.False(t, c.Time.Before(due.Add(-rounding)), "%v is before %v", c.Time, due)
			if c.Time.Sub(due) <= rounding {
				onTime++
				continue
			}
			waited++
			// Back from its time, one renewal after the other was in the way until
			// before it was due. Each machine then stays up for half an outage.
			for at := c.Time; at.After(due.Add(rounding)); {
				i := slices.IndexFunc(renewals, func(o *ChangeEvent) bool {
					return o != c && o.End().Add(o.Outage/2).Sub(at).Abs() <= rounding && standInFor(env, o.Target.MachineID, c.Target.MachineID)
				})
				require.GreaterOrEqual(t, i, 0, "seed %d: %s is due at %v, but nothing keeps it from %v", seed, c.Target.MachineID, due, at)
				at = renewals[i].Time.Add(-c.Outage)
			}
		}
	}
	require.Positive(t, rotated)
	require.Positive(t, waited)
	require.Greater(t, onTime, 10*waited, "few have to wait")
}

// standInFor reports whether a and b must not always be down together: they are the
// same machine, one is a replica of the other, or something needs either of them.
func standInFor(env *Environment, a, b string) bool {
	type need struct {
		from        Endpoint
		requirement string
	}
	needsA, needsB := map[need]bool{}, map[need]bool{}
	for _, r := range env.Relationships {
		switch {
		case r.Type == ReplicatesTo && (r.From.MachineID == a && r.To.MachineID == b || r.From.MachineID == b && r.To.MachineID == a):
			return true
		case r.Type == DependsOn && r.To.MachineID == a:
			needsA[need{r.From, r.Requirement}] = true
		case r.Type == DependsOn && r.To.MachineID == b:
			needsB[need{r.From, r.Requirement}] = true
		}
	}
	for n := range needsA {
		if needsB[n] {
			return true
		}
	}
	return a == b
}

// With the default scale, web servers get new certificates. Object stores and the
// Kerberos service take theirs without a stop, so there is no event.
func TestOnlyWebServersStopForACertificate(t *testing.T) {
	t.Parallel()
	due, renewed, others := 0, 0, 0
	for seed := range int64(60) {
		env := changingEnvironment(t, seed, 20, ChangeOpts{Duration: 10 * time.Minute, Period: month})
		for _, c := range env.Certificates {
			switch {
			case c.Cert.ValidTo.Sub(changeStart) >= month:
			case c.Application != "":
				due++
			default:
				others++
			}
		}
		for _, c := range env.ChangeEvents {
			if c.Kind == ChangeCertificateRenewal {
				renewed++
				require.Contains(t, webApps, c.Target.Software)
			}
		}
	}
	require.Positive(t, others)
	require.Greater(t, renewed, 30, "about one in each run")
	require.InDelta(t, due, renewed, float64(due)/10, "few do not fit in the duration")
}

func TestScalingMovesTheWorkToThePeers(t *testing.T) {
	t.Parallel()
	seen := 0
	for seed := range int64(20) {
		env := changingEnvironment(t, seed, 40, ChangeOpts{Duration: 10 * time.Minute, Period: month})
		for i, c := range env.ChangeEvents {
			if c.Kind != ChangeScaleIn {
				continue
			}
			seen++
			n, err := strconv.Atoi(c.From)
			require.NoError(t, err)
			require.Len(t, c.Peers, n-1)
			require.NotContains(t, c.Peers, c.Target)
			require.InDelta(t, float64(n), c.PeerRate*float64(n-1), 1e-9)
			back := slices.IndexFunc(env.ChangeEvents[i:], func(o *ChangeEvent) bool {
				return o.Kind == ChangeScaleOut && o.Target == c.Target && o.Time.Equal(c.End()) && o.To == c.From
			})
			require.True(t, back > 0 || c.End().Equal(changeStart.Add(10*time.Minute)))
		}
	}
	require.Positive(t, seen)
}

func TestScalingCountsTheServersThatAreLeft(t *testing.T) {
	// So many servers can miss two at a time.
	const servers = 6
	env := &Environment{}
	balancer := Endpoint{MachineID: "system/balancer", Software: "HAProxy"}
	for i := range servers {
		s := &SystemIdentity{Hostname: fmt.Sprintf("web-%d", i), Applications: []*ApplicationIdentity{{Name: "nginx"}}}
		env.Systems = append(env.Systems, s)
		env.Relationships = append(env.Relationships, &Relationship{
			Type: DependsOn, From: balancer, To: Endpoint{systemID(s.Hostname), "nginx"}, Requirement: requirementPool + "nginx",
		})
	}
	seen := 0
	for seed := range int64(50) {
		env.ChangeEvents = nil
		assignChangeEvents(env, seed, changeStart, ChangeOpts{Duration: 10 * time.Minute, Period: 12 * month})
		inPool := servers
		for _, c := range env.ChangeEvents {
			if c.Kind != ChangeScaleIn && c.Kind != ChangeScaleOut {
				continue
			}
			seen++
			require.Equal(t, strconv.Itoa(inPool), c.From, "seed %d: %s at %s", seed, c.Kind, c.Time)
			var err error
			inPool, err = strconv.Atoi(c.To)
			require.NoError(t, err)
		}
	}
	require.Greater(t, seen, 100)
}

func TestValidateChangeEventsRefuses(t *testing.T) {
	good := func() *ChangeEvent {
		return &ChangeEvent{Time: changeStart, Kind: ChangeDeploy, Target: Endpoint{"system/a", "nginx"}, Rate: 1000}
	}
	for want, change := range map[string]func(*ChangeEvent){
		"has no kind":                  func(c *ChangeEvent) { c.Kind = "" },
		"has no time":                  func(c *ChangeEvent) { c.Time = time.Time{} },
		"lasts a negative time":        func(c *ChangeEvent) { c.Outage = -1 },
		"has the factor NaN":           func(c *ChangeEvent) { c.Rate = math.NaN() },
		"has the factor -1":            func(c *ChangeEvent) { c.Latency = -1 },
		"has the factor +Inf":          func(c *ChangeEvent) { c.PeerRate = math.Inf(1) },
		"has the factor 1000.5":        func(c *ChangeEvent) { c.Rate = 1000.5 },
		"has the factor 1e+300":        func(c *ChangeEvent) { c.Latency = 1e300 },
		"has the factor 1e+12":         func(c *ChangeEvent) { c.PeerRate = 1e12 },
		"happens in the year 1969":     func(c *ChangeEvent) { c.Time = time.Date(1969, 12, 31, 0, 0, 0, 0, time.UTC) },
		"happens in the year 2201":     func(c *ChangeEvent) { c.Time = time.Date(2201, 1, 1, 0, 0, 0, 0, time.UTC) },
		"has the error share 2":        func(c *ChangeEvent) { c.ErrorShare = 2 },
		`"system/b", which is no`:      func(c *ChangeEvent) { c.Target.MachineID = "system/b" },
		`"vim", which does not run on`: func(c *ChangeEvent) { c.Target.Software = "vim" },
		`"system/c", which is no`:      func(c *ChangeEvent) { c.Peers = []Endpoint{{MachineID: "system/c"}} },
		"is before the one it follows": func(c *ChangeEvent) { c.Time = c.Time.Add(-1) },
	} {
		env := &Environment{Systems: []*SystemIdentity{{Hostname: "a", Applications: []*ApplicationIdentity{{Name: "nginx"}}}}, ChangeEvents: []*ChangeEvent{good(), good()}}
		require.NoError(t, ValidateChangeEvents(env))
		change(env.ChangeEvents[1])
		require.ErrorContains(t, ValidateChangeEvents(env), "change_events[1] ")
		require.ErrorContains(t, ValidateChangeEvents(env), want)
		env.ChangeEvents[1] = nil
		require.ErrorContains(t, ValidateChangeEvents(env), "change_events[1] is nil")
	}
}

func TestAFleetWithNothingToChange(t *testing.T) {
	env := &Environment{}
	assignChangeEvents(env, 1, changeStart, ChangeOpts{Duration: time.Minute})
	require.Empty(t, env.ChangeEvents)
	p := changePlanner{env: env, opts: ChangeOpts{Duration: time.Minute}}
	_, ok := p.add(ChangeEvent{Kind: ChangeConfig}, time.Minute)
	require.False(t, ok, "nothing happens after the duration")
	require.Empty(t, env.ChangeEvents)
}

// A seed gives the same times on every processor. This fails where the compiler fuses
// a multiplication and an addition, such as on arm64.
func TestTimesAreTheSameEverywhere(t *testing.T) {
	p, r, h := changePlanner{opts: ChangeOpts{Duration: 90 * oneDay, Period: 365 * oneDay}}, seededRNG(1, "times"), sha256.New()
	for _, at := range p.times(r, oneDay) {
		_, _ = fmt.Fprintln(h, int64(at))
	}
	require.Equal(t, "9ceffc6af224566d63359dd655015e7ac2fbc3338639d89f0088823bcb5f63ab", hex.EncodeToString(h.Sum(nil)))
}

func TestPlanningChangesGrowsWithTheFleet(t *testing.T) {
	scaletest.RequireLinear(t, 2000, func(machines int) func() {
		// All of them stand in for each other, as the hosts of a cluster do.
		p := &changePlanner{opts: ChangeOpts{Duration: time.Duration(machines) * time.Minute}}
		g := &standInGroup{limit: 2}
		return func() {
			for i := range machines {
				_, ok := p.place(strconv.Itoa(i), time.Duration(i)*time.Second, time.Second, g)
				require.True(t, ok)
			}
		}
	})
}

func TestValidatingEventsOfOneMachineTakesLinearTime(t *testing.T) {
	scaletest.RequireLinear(t, 5000, func(events int) func() {
		web := &SystemIdentity{Hostname: "web"}
		env := &Environment{Systems: []*SystemIdentity{web}}
		start := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
		for i := range events {
			name := fmt.Sprintf("program-%06d", i)
			web.Applications = append(web.Applications, &ApplicationIdentity{Name: name})
			env.ChangeEvents = append(env.ChangeEvents, &ChangeEvent{Kind: ChangeDeploy, Time: start, Target: Endpoint{"system/web", name}})
		}
		return func() { require.NoError(t, ValidateChangeEvents(env)) }
	})
}

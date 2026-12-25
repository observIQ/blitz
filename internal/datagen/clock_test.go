package datagen

import (
	"cmp"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var clockNow = time.Date(2026, 3, 4, 5, 6, 7, 89, time.UTC)

// coordinatorFor returns the coordinator of an environment holding servers.
func coordinatorFor(t *testing.T, servers ...*TimeServer) *TimeCoordinator {
	t.Helper()
	c, err := NewTimeCoordinator(&Environment{TimeServers: servers})
	require.NoError(t, err)
	return c
}

// lastSync returns when m last synchronized at or before at.
func lastSync(m *MachineClock, at time.Time) time.Time {
	poll := int64(m.PollSeconds)
	since := (at.Unix() - m.phase()) % poll
	return time.Unix(at.Unix()-since, 0).UTC()
}

func TestNilClockIsRight(t *testing.T) {
	c := coordinatorFor(t)
	assert.Equal(t, clockNow, c.Now(nil, clockNow))
	assert.Zero(t, c.Offset(nil, clockNow))
	assert.Zero(t, c.Offset(&MachineClock{}, clockNow), "a clock that was never set up")
}

func TestClockDriftsUntilItSynchronizes(t *testing.T) {
	c := coordinatorFor(t)
	// 20 ppm over 1000 s is 20 ms, corrected at 500 ppm in 40 s.
	for name, drift := range map[string]int{"fast": 20_000, "slow": -20_000} {
		t.Run(name, func(t *testing.T) {
			sign := time.Duration(1)
			if drift < 0 {
				sign = -1
			}
			m := &MachineClock{Stratum: 1, PollSeconds: 1000, DriftPPB: drift, StepMicros: 128_000, Seed: 7}
			sync := lastSync(m, clockNow)
			at := func(d time.Duration) time.Duration { return c.Offset(m, sync.Add(d)) }

			assert.Equal(t, sign*20*time.Millisecond, at(0), "the correction starts at the synchronization")
			assert.Equal(t, sign*(10*time.Millisecond+400*time.Microsecond), at(20*time.Second), "half corrected, plus 20 s of drift")
			assert.Equal(t, sign*800*time.Microsecond, at(40*time.Second), "only the drift since the synchronization is left")
			assert.Equal(t, sign*10*time.Millisecond, at(500*time.Second))
			assert.Equal(t, sign*20*time.Millisecond, at(1000*time.Second), "the next synchronization")
			assert.Equal(t, sync.Add(500*time.Second+sign*10*time.Millisecond), c.Now(m, sync.Add(500*time.Second)))
		})
	}
}

func TestClockStepsOverALargeError(t *testing.T) {
	c := coordinatorFor(t)
	m := &MachineClock{Stratum: 1, PollSeconds: 1000, DriftPPB: 200_000, StepMicros: 128_000, Seed: 7}
	sync := lastSync(m, clockNow)
	before, after := c.Now(m, sync.Add(-time.Millisecond)), c.Now(m, sync)
	assert.Greater(t, before.Sub(sync), 198*time.Millisecond)
	assert.Equal(t, sync, after, "the clock jumps back to the right time")

	m.StepMicros = 200_000
	assert.Equal(t, 200*time.Millisecond, c.Offset(m, sync), "an error at the threshold is not above it")
}

// A clock that never steps still finishes a large correction before the next
// synchronization, by correcting faster.
func TestLargeCorrectionFinishesInOnePoll(t *testing.T) {
	c := coordinatorFor(t)
	m := &MachineClock{Stratum: 1, PollSeconds: 64, OffsetMicros: 0, JitterMicros: 400_000, Seed: 7}
	sync := lastSync(m, clockNow)
	for k := range 200 {
		next := sync.Add(time.Duration(k) * 64 * time.Second)
		gap := c.Offset(m, next.Add(-time.Microsecond)) - c.Offset(m, next)
		assert.Less(t, gap.Abs(), 100*time.Microsecond, "the clock jumped at synchronization %d", k)
	}
}

func TestClockRunsForwardBetweenSteps(t *testing.T) {
	c := coordinatorFor(t)
	m := &MachineClock{Stratum: 1, PollSeconds: 64, OffsetMicros: 300, JitterMicros: 5000, DriftPPB: -15_000, StepMicros: 128_000, Seed: 3}
	last := c.Now(m, clockNow)
	for i := range 200_000 {
		now := c.Now(m, clockNow.Add(time.Duration(i+1)*time.Millisecond))
		require.True(t, now.After(last), "went from %s to %s", last, now)
		last = now
	}
}

func TestClockFollowsItsUpstream(t *testing.T) {
	server := &TimeServer{Hostname: "ntp-01", Clock: &MachineClock{Stratum: 1, PollSeconds: 16, OffsetMicros: 5000}}
	c := coordinatorFor(t, server)
	m := &MachineClock{Upstream: "ntp-01", Stratum: 2, PollSeconds: 64, OffsetMicros: -1000}
	assert.Equal(t, 4*time.Millisecond, c.Offset(m, clockNow))

	// The coordinator keeps its own copy.
	server.Clock.OffsetMicros = 0
	assert.Equal(t, 4*time.Millisecond, c.Offset(m, clockNow))
}

// Another instance can send a server without a name. No clock follows that one, least
// of all itself.
func TestReferenceClockOfAServerWithoutAName(t *testing.T) {
	server := &TimeServer{Clock: &MachineClock{Stratum: 1, PollSeconds: 16, OffsetMicros: 5000}}
	assert.Equal(t, 5*time.Millisecond, coordinatorFor(t, server).Offset(server.Clock, clockNow))
}

// A client carries on the error its upstream had when it asked, not the one
// the upstream has now.
func TestClockCopiesItsUpstreamWhenItSynchronizes(t *testing.T) {
	up := &MachineClock{Stratum: 1, PollSeconds: 1000, DriftPPB: 10_000, Seed: 5}
	c := coordinatorFor(t, &TimeServer{Hostname: "ntp-01", Clock: up})
	m := &MachineClock{Upstream: "ntp-01", Stratum: 2, PollSeconds: 300, Seed: 9}
	sync := lastSync(m, clockNow)
	want := c.Offset(up, sync)
	require.NotZero(t, want)
	assert.Equal(t, want, c.Offset(m, sync.Add(299*time.Second)))
	assert.NotEqual(t, want, c.Offset(up, sync.Add(299*time.Second)))
}

func TestJitterHasTheGivenSize(t *testing.T) {
	m := &MachineClock{JitterMicros: 1000, Seed: 11}
	const n = 20_000
	var sum, squares, largest float64
	for k := range int64(n) {
		j := float64(m.jitter(k - n/2))
		sum += j
		squares += j * j
		largest = max(largest, math.Abs(j))
	}
	assert.InDelta(t, 0, sum/n, 30_000, "centered on zero")
	assert.InDelta(t, 1_000_000, math.Sqrt(squares/n), 20_000, "RMS in nanoseconds")
	assert.LessOrEqual(t, largest, 3.4641*1_000_000)
	assert.Greater(t, largest, 2.5*1_000_000)
}

// These readings must never change for a given clock: instances running
// different builds or architectures share an environment.
func TestClockReadingsArePinned(t *testing.T) {
	c := coordinatorFor(t, &TimeServer{Hostname: "ntp-01", Clock: &MachineClock{Stratum: 1, PollSeconds: 16, OffsetMicros: 2, JitterMicros: 3, DriftPPB: 77, StepMicros: 128_000, Seed: math.MaxInt64}})
	m := &MachineClock{Upstream: "ntp-01", Stratum: 2, PollSeconds: 1024, OffsetMicros: -120, JitterMicros: 90, DriftPPB: 913, Seed: 1234567890123}
	for at, want := range map[time.Time]time.Duration{
		clockNow:                   169_978,
		clockNow.Add(time.Hour):    584_755,
		time.Unix(0, 0):            637_177,
		time.Unix(-1_000_000, 500): 151_504,
	} {
		assert.Equal(t, want, c.Offset(m, at), "at %s", at.UTC())
	}

	// A correction too large for 500 ppm.
	fast := &MachineClock{Stratum: 1, PollSeconds: 64, JitterMicros: 400_000, Seed: 7}
	assert.Equal(t, time.Duration(642_426_501), c.Offset(fast, lastSync(fast, clockNow).Add(20*time.Second)))
}

// clockEnvironment builds an environment at clockNow, with a domain.
func clockEnvironment(t *testing.T, seeds *SeedConfig, opts EnvironmentOpts) *Environment {
	t.Helper()
	opts.DomainType = cmp.Or(opts.DomainType, DomainWindows)
	opts.Now = clockNow
	env, err := GenerateEnvironment(seeds, &opts)
	require.NoError(t, err)
	return env
}

func sharedSeed(seed int64) *SeedConfig {
	seeds := NewSeedConfig()
	seeds.Shared = seed
	return seeds
}

// machineClocks lists every machine's clock by the machine's ID.
func machineClocks(env *Environment) map[string]*MachineClock {
	out := map[string]*MachineClock{}
	for _, m := range env.Machines() {
		out[m.ID] = *m.clock()
	}
	return out
}

func TestEveryMachineIsInTheHierarchy(t *testing.T) {
	t.Parallel()
	members, standalone := 0, 0
	for seed := range int64(100) {
		opts := EnvironmentOpts{RequiredHosts: []HostRequirement{{OS: OSESXi}, {OS: OSAIX}}}
		var env *Environment
		if seed < 50 {
			env = clockEnvironment(t, sharedSeed(seed), opts)
		} else {
			env = withoutDomain(t, seed, opts)
		}
		_, err := NewTimeCoordinator(env)
		require.NoError(t, err)

		strata := map[string]int{}
		for _, s := range env.TimeServers {
			require.NotNil(t, s.Clock)
			strata[s.Hostname] = s.Clock.Stratum
		}
		require.Contains(t, strata, "ntp-01")
		var dcs []string
		for _, s := range env.Systems {
			if s.Role == RoleDC {
				dcs = append(dcs, s.Hostname)
			}
		}
		for _, s := range env.Systems {
			require.NotNil(t, s.Clock, s.Hostname)
			switch {
			case len(dcs) > 0 && s.Hostname == dcs[0]:
				assert.Equal(t, 1, strata[s.Clock.Upstream], "the domain's first DC follows an outside source")
			case s.Role == RoleDC:
				assert.Equal(t, dcs[0], s.Clock.Upstream, "other DCs follow the first")
			case s.OSInfo.Type == OSWindows && len(dcs) > 0:
				members++
				assert.Contains(t, dcs, s.Clock.Upstream, "domain members follow a DC")
			default:
				if s.OSInfo.Type == OSWindows {
					standalone++
				}
				assert.Equal(t, 2, strata[s.Clock.Upstream], "%s follows an NTP server", s.Hostname)
			}
		}
		for _, h := range env.HCINodes {
			require.NotNil(t, h.Clock, h.Hostname)
			if h.Hypervisor.Type == OSESXi {
				assert.NotZero(t, h.Clock.StepMicros, "ESXi runs ntpd")
			} else {
				assert.Zero(t, h.Clock.StepMicros, "AHV runs chrony")
			}
		}
		clocks := machineClocks(env)
		require.Len(t, clocks, len(env.Machines()))
		for name, clock := range clocks {
			require.NotNil(t, clock, name)
			assert.GreaterOrEqual(t, clock.Stratum, 2, name)
			assert.LessOrEqual(t, clock.Stratum, 4, name)
			assert.NotZero(t, clock.Seed, name)
		}
	}
	assert.NotZero(t, members)
	assert.NotZero(t, standalone, "some fleet has no domain")
}

// The values are those of docs/environment.md and of the time services' own
// documentation.
func TestEachKindOfMachineKeepsTimeItsOwnWay(t *testing.T) {
	t.Parallel()
	type behavior struct{ minPoll, maxPoll, step, drift int }
	seen := map[string]behavior{}
	add := func(kind, id string, clock *MachineClock) {
		b, ok := seen[kind]
		if !ok {
			b = behavior{clock.PollSeconds, clock.PollSeconds, clock.StepMicros, 0}
		}
		require.Equal(t, b.step, clock.StepMicros, "%s is a %s", id, kind)
		b.minPoll = min(b.minPoll, clock.PollSeconds)
		b.maxPoll = max(b.maxPoll, clock.PollSeconds)
		// Rounded up to 1 ppm, since no draw hits the limit itself.
		b.drift = max(b.drift, (max(clock.DriftPPB, -clock.DriftPPB)+999)/1000)
		seen[kind] = b
	}
	for seed := range int64(100) {
		opts := EnvironmentOpts{RequiredHosts: []HostRequirement{{OS: OSESXi}, {OS: OSAIX}}}
		opts.Now = clockNow
		if seed < 50 {
			opts.DomainType = DomainWindows
		}
		env, err := GenerateEnvironment(sharedSeed(seed), &opts)
		require.NoError(t, err)
		for _, s := range env.TimeServers {
			add(fmt.Sprintf("time server of stratum %d", s.Clock.Stratum), s.Hostname, s.Clock)
		}
		hasDC := false
		for _, s := range env.Systems {
			hasDC = hasDC || s.Role == RoleDC
		}
		for _, m := range env.Machines() {
			kind := "appliance"
			var os OSType
			switch id := m.Identity.(type) {
			case *SystemIdentity:
				os = id.OSInfo.Type
				if id.Role == RoleDC {
					kind = "domain controller"
				}
			case *HCINodeIdentity:
				os = id.Hypervisor.Type
			}
			switch {
			case os == "":
			case os == OSLinux || hypervisorHostLinux[os]:
				kind = "chrony"
			case os != OSWindows:
				kind = "ntpd"
			case kind == "domain controller":
			case hasDC:
				kind = "domain member"
			default:
				kind = "workgroup"
			}
			add(kind, m.ID, *m.clock())
		}
	}
	assert.Equal(t, map[string]behavior{
		"time server of stratum 1": {16, 16, 128_000, 1},
		"time server of stratum 2": {64, 1024, 128_000, 1},
		"chrony":                   {64, 1024, 0, 1},
		"ntpd":                     {64, 1024, 128_000, 1},
		"appliance":                {64, 1024, 128_000, 5},
		"domain controller":        {64, 1024, 300_000_000, 5},
		"domain member":            {1024, 32768, 300_000_000, 5},
		"workgroup":                {1024, 32768, 1_000_000, 5},
	}, seen)
}

// Each machine's error grows between synchronizations and stays within what
// its own clock and those above it allow.
func TestClockErrorIsBounded(t *testing.T) {
	for seed := range int64(5) {
		env := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{})
		c, err := NewTimeCoordinator(env)
		require.NoError(t, err)

		byName := map[string]*MachineClock{}
		for _, s := range env.TimeServers {
			byName[s.Hostname] = s.Clock
		}
		for _, s := range env.Systems {
			byName[s.Hostname] = s.Clock
		}
		clocks := machineClocks(env)
		var bound func(m *MachineClock) time.Duration
		bound = func(m *MachineClock) time.Duration {
			if m == nil {
				return 0
			}
			micros := math.Abs(float64(m.OffsetMicros)) + 3.4642*float64(m.JitterMicros) + math.Abs(float64(m.DriftPPB))*float64(m.PollSeconds)/1000
			return bound(byName[m.Upstream]) + time.Duration(micros*1000) + time.Microsecond
		}
		for name, m := range clocks {
			limit, largest := bound(m), time.Duration(0)
			require.Less(t, limit, time.Second, "%s: no machine strays by a second", name)
			for i := range 2000 {
				offset := c.Offset(m, clockNow.Add(time.Duration(i)*97*time.Second)).Abs()
				largest = max(largest, offset)
			}
			assert.LessOrEqual(t, largest, limit, name)
			assert.Greater(t, largest, 10*time.Microsecond, "%s keeps perfect time", name)
		}
	}
}

func TestMachinesDisagree(t *testing.T) {
	env := clockEnvironment(t, sharedSeed(42), EnvironmentOpts{})
	c, err := NewTimeCoordinator(env)
	require.NoError(t, err)
	clocks := machineClocks(env)
	offsets := map[time.Duration]bool{}
	for _, m := range clocks {
		offsets[c.Offset(m, clockNow)] = true
	}
	assert.Len(t, offsets, len(clocks))
}

func TestTimeSeedDrivesOnlyTheClocks(t *testing.T) {
	first := clockEnvironment(t, sharedSeed(42), EnvironmentOpts{})
	require.NotEmpty(t, first.TimeServers)
	assert.Equal(t, first, clockEnvironment(t, sharedSeed(42), EnvironmentOpts{}))

	seeds := sharedSeed(42)
	seeds.Time = 43
	other := clockEnvironment(t, seeds, EnvironmentOpts{})
	assert.NotEqual(t, machineClocks(first), machineClocks(other))
	dropClocks(first)
	dropClocks(other)
	assert.Equal(t, first, other)
}

func dropClocks(env *Environment) {
	env.TimeServers = nil
	for _, m := range env.Machines() {
		*m.clock() = nil
	}
}

// Another machine in the fleet leaves the clocks of the rest alone.
func TestClocksSurviveAGrowingFleet(t *testing.T) {
	small := clockEnvironment(t, sharedSeed(42), EnvironmentOpts{})
	large := clockEnvironment(t, sharedSeed(42), EnvironmentOpts{
		RequiredHosts:   []HostRequirement{{OS: OSMacOS}, {OS: OSESXi}},
		RequiredVendors: []ApplianceVendor{VendorF5, VendorF5, VendorF5},
		MainframeCount:  3,
	})
	before, after := machineClocks(small), machineClocks(large)
	require.Greater(t, len(after), len(before))
	for name, m := range before {
		require.NotNil(t, m, name)
		assert.Equal(t, m, after[name], name)
	}
}

// A host added to run an application comes with a clock, and leaves every
// other machine and its clock as they were.
func TestApplicationHostsGetClocks(t *testing.T) {
	added := 0
	for seed := range int64(20) {
		plain := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{SystemCount: 3})
		env := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{SystemCount: 3, RequiredHosts: []HostRequirement{
			{Roles: []SystemRole{RoleServer}, Applications: []string{AppNginx}},
			{Roles: []SystemRole{RoleServer}, Applications: []string{AppPostgreSQL, AppApacheHTTPServer}},
		}})
		before, after := machineClocks(plain), machineClocks(env)
		for name, m := range before {
			require.NotNil(t, m, name)
			require.Equal(t, m, after[name], "seed %d: %s", seed, name)
		}
		require.Equal(t, plain.TimeServers, env.TimeServers)
		for _, s := range env.Systems {
			if s.BuiltForApps {
				added++
				require.NotNil(t, s.Clock)
				require.NotContains(t, before, "system/"+s.Hostname)
			}
		}
		_, err := NewTimeCoordinator(env)
		require.NoError(t, err)
	}
	require.Positive(t, added)
}

func TestClockFollowsARenamedHost(t *testing.T) {
	env := clockEnvironment(t, sharedSeed(42), EnvironmentOpts{})
	require.NotNil(t, env.Systems[0].Clock)
	assert.Same(t, env.Systems[0].Clock, env.Systems[0].WithHostname("other").Clock)
}

// Run with -race. Any order of calls gives the same readings.
func TestTimeCoordinatorIsSafeForConcurrentUse(t *testing.T) {
	env := clockEnvironment(t, sharedSeed(42), EnvironmentOpts{})
	c, err := NewTimeCoordinator(env)
	require.NoError(t, err)
	again, err := NewTimeCoordinator(clockEnvironment(t, sharedSeed(42), EnvironmentOpts{}))
	require.NoError(t, err)

	const instants = 200
	want := make([]time.Duration, instants)
	at := func(i int) time.Time { return clockNow.Add(time.Duration(i) * 41 * time.Second) }
	clock := func(i int) *MachineClock { return env.Systems[i%len(env.Systems)].Clock }
	for i := range want {
		want[i] = c.Offset(clock(i), at(i))
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := instants - 1; i >= 0; i-- {
				assert.Equal(t, want[i], c.Offset(clock(i), at(i)))
				assert.Equal(t, want[i], again.Offset(clock(i), at(i)))
			}
		})
	}
	wg.Wait()
}

func TestNewTimeCoordinatorRejects(t *testing.T) {
	good := func() *MachineClock { return &MachineClock{Upstream: "ntp-01", Stratum: 2, PollSeconds: 64} }
	with := func(change func(m *MachineClock)) *MachineClock {
		m := good()
		change(m)
		return m
	}
	for name, tc := range map[string]struct {
		clock *MachineClock
		want  string
	}{
		"unknown upstream":         {with(func(m *MachineClock) { m.Upstream = "nobody" }), `"nobody"`},
		"itself":                   {with(func(m *MachineClock) { m.Upstream = "web-01" }), "stratum"},
		"stratum skips a level":    {with(func(m *MachineClock) { m.Stratum = 3 }), "stratum"},
		"no upstream at stratum 2": {with(func(m *MachineClock) { m.Upstream = "" }), "stratum"},
		"stratum 0":                {with(func(m *MachineClock) { m.Stratum = 0 }), "stratum"},
		"unsynchronized upstream":  {&MachineClock{Upstream: "deep", Stratum: 16, PollSeconds: 64}, "stratum"},
		"upstream without a clock": {&MachineClock{Upstream: "clockless", Stratum: 1, PollSeconds: 64}, `"clockless"`},
		"no poll interval":         {with(func(m *MachineClock) { m.PollSeconds = 0 }), "poll"},
		"poll interval too long":   {with(func(m *MachineClock) { m.PollSeconds = 1<<17 + 1 }), "poll"},
		"offset too large":         {with(func(m *MachineClock) { m.OffsetMicros = 1_000_000_001 }), "offset"},
		"offset too large, behind": {with(func(m *MachineClock) { m.OffsetMicros = -1_000_000_001 }), "offset"},
		"jitter too large":         {with(func(m *MachineClock) { m.JitterMicros = 1_000_000_001 }), "jitter"},
		"negative jitter":          {with(func(m *MachineClock) { m.JitterMicros = -1 }), "jitter"},
		"drift too large":          {with(func(m *MachineClock) { m.DriftPPB = 500_001 }), "drift"},
		"drift too large, slow":    {with(func(m *MachineClock) { m.DriftPPB = -500_001 }), "drift"},
		"negative step threshold":  {with(func(m *MachineClock) { m.StepMicros = -1 }), "step"},
		"step threshold too large": {with(func(m *MachineClock) { m.StepMicros = 1_000_000_001 }), "step"},
	} {
		t.Run(name, func(t *testing.T) {
			env := &Environment{
				TimeServers: []*TimeServer{{Hostname: "ntp-01", Clock: &MachineClock{Stratum: 1, PollSeconds: 16}}},
				Systems:     []*SystemIdentity{{Hostname: "clockless"}, {Hostname: "web-01", Clock: tc.clock}},
			}
			up := "ntp-01"
			for stratum := 2; stratum <= 15; stratum++ {
				host := "deep"
				if stratum < 15 {
					host = strings.Repeat("x", stratum)
				}
				env.Systems = append(env.Systems, &SystemIdentity{Hostname: host, Clock: &MachineClock{Upstream: up, Stratum: stratum, PollSeconds: 64}})
				up = host
			}
			c, err := NewTimeCoordinator(env)
			require.ErrorContains(t, err, "web-01")
			require.ErrorContains(t, err, tc.want)
			assert.Nil(t, c)

			env.Systems[1].Clock = good()
			_, err = NewTimeCoordinator(env)
			require.NoError(t, err)
		})
	}

	// Every kind of machine is checked, not only the systems.
	bad := &MachineClock{Stratum: 1}
	for name, env := range map[string]*Environment{
		"time server":    {TimeServers: []*TimeServer{{Hostname: "ntp-01", Clock: bad}}},
		"storage system": {StorageSystems: []*StorageSystemIdentity{{Serial: "S1", Clock: bad}}},
		"network system": {NetworkSystems: []*NetworkSystemIdentity{{Hostname: "sw-01", Clock: bad}}},
		"edge gateway":   {EdgeGateways: []*EdgeGatewayIdentity{{Hostname: "gw-01", Clock: bad}}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewTimeCoordinator(env)
			require.ErrorContains(t, err, "poll")
		})
	}
}

// The largest values allowed must not overflow.
func TestClockAtItsLimits(t *testing.T) {
	m := &MachineClock{Stratum: 1, PollSeconds: 1 << 17, OffsetMicros: 1_000_000_000, JitterMicros: 1_000_000_000, DriftPPB: 500_000, Seed: 1}
	c := coordinatorFor(t, &TimeServer{Hostname: "ntp-01", Clock: m})
	limit := 1000*time.Second + 3465*time.Second + 66*time.Second
	for i := range 5000 {
		require.LessOrEqual(t, c.Offset(m, clockNow.Add(time.Duration(i)*time.Hour)).Abs(), limit)
	}
}

// A kind of machine without a clock keeps perfect time.
func TestUnknownKindHasNoClock(t *testing.T) {
	assert.Nil(t, *Machine{ID: "robot/r2", Identity: &struct{}{}}.clock())
}

package datagen

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func appServer(apps ...string) HostRequirement {
	return HostRequirement{Roles: []SystemRole{RoleServer}, Apps: true, Applications: apps}
}

func runs(s *SystemIdentity, app string) bool {
	return slices.ContainsFunc(s.Applications, func(a *ApplicationIdentity) bool { return a.Name == app })
}

// envWith builds an environment at a fixed time, so two builds compare equal.
func envWith(t *testing.T, seed int64, systems int, required ...HostRequirement) *Environment {
	t.Helper()
	seeds := NewSeedConfig()
	seeds.Shared = seed
	env, err := GenerateEnvironment(seeds, &EnvironmentOpts{
		SystemCount: systems, RequiredHosts: required, Now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	})
	require.NoError(t, err)
	return env
}

// TestApplicationRequirementNeedsTheApplication pins that a requirement
// naming applications accepts only a host whose Applications hold them all.
func TestApplicationRequirementNeedsTheApplication(t *testing.T) {
	host := &SystemIdentity{Role: RoleServer, OSInfo: OSInfo{Type: OSLinux},
		Applications: []*ApplicationIdentity{{Name: AppPostgreSQL}, {Name: "Redis"}}}
	require.True(t, appServer(AppPostgreSQL).accepts(host))
	require.True(t, appServer(AppPostgreSQL, "Redis").accepts(host))
	require.False(t, appServer(AppNginx).accepts(host))
	require.False(t, appServer(AppPostgreSQL, AppNginx).accepts(host))
}

// TestBoundApplicationsAreInstallable pins that the application names
// generators bind to are ones a Linux server can run, spelled as the
// application tables spell them.
func TestBoundApplicationsAreInstallable(t *testing.T) {
	for _, app := range []string{AppNginx, AppApacheHTTPServer, AppPostgreSQL} {
		_, err := appServer(app).Merge(HostRequirement{OS: OSLinux})
		require.NoError(t, err)
	}
}

// TestMergeRequirements pins the requirement one machine must meet to satisfy
// two, and the reason given when no machine can.
func TestMergeRequirements(t *testing.T) {
	win := HostRequirement{OS: OSWindows, Roles: []SystemRole{RoleDC, RoleServer, RoleWorkstation}}
	for name, tc := range map[string]struct {
		a, b HostRequirement
		want HostRequirement
		err  string
	}{
		"adds the os":        {a: appServer(AppNginx), b: HostRequirement{OS: OSLinux}, want: HostRequirement{OS: OSLinux, Roles: []SystemRole{RoleServer}, Apps: true, Applications: []string{AppNginx}}},
		"joins applications": {a: appServer(AppNginx), b: appServer(AppPostgreSQL, AppNginx), want: appServer(AppNginx, AppPostgreSQL)},
		"narrows the roles":  {a: win, b: HostRequirement{Roles: []SystemRole{RoleServer}}, want: HostRequirement{OS: OSWindows, Roles: []SystemRole{RoleServer}}},
		"os conflict":        {a: win, b: HostRequirement{OS: OSLinux}, err: "one needs windows and the other linux"},
		"role conflict":      {a: HostRequirement{Roles: []SystemRole{RoleDC}}, b: appServer(), err: "one needs a dc and the other a server"},
		"app not on the os":  {a: win, b: appServer(AppPostgreSQL), err: "no windows server runs PostgreSQL"},
		"no apps on the os":  {a: HostRequirement{OS: OSMacOS}, b: appServer(), err: "no macos server runs applications"},
		"no role named":      {a: HostRequirement{OS: OSESXi}, b: HostRequirement{Applications: []string{AppNginx}}, err: "no esxi host runs nginx"},
		"apps never together": {
			a: appServer(AppPostgreSQL), b: appServer("Oracle Database 19c"),
			err: "no server runs PostgreSQL and Oracle Database 19c",
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := tc.a.Merge(tc.b)
			if tc.err != "" {
				require.EqualError(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

// TestEnvironmentBuildsApplicationHosts pins that the environment always holds
// a separate host running a required application for every entry, however
// small the drawn fleet.
func TestEnvironmentBuildsApplicationHosts(t *testing.T) {
	t.Parallel()
	for _, app := range []string{AppNginx, AppApacheHTTPServer, AppPostgreSQL} {
		for _, systems := range []int{1, 5, 20} {
			for seed := int64(0); seed < 60; seed++ {
				env := envWith(t, seed, systems, appServer(app), appServer(app))
				a, b := env.SystemFor("k", 0, appServer(app)), env.SystemFor("k", 1, appServer(app))
				require.NotNil(t, a)
				require.NotNil(t, b)
				require.NotSame(t, a, b, "%s seed %d", app, seed)
				require.True(t, runs(a, app) && runs(b, app), "%s seed %d", app, seed)
				for _, s := range env.Systems {
					for i, x := range s.Applications {
						require.Equal(t, s.Hostname, x.SystemRef)
						for _, y := range s.Applications[:i] {
							require.NotEqual(t, x.Name, y.Name, "%s lists an application twice", s.Hostname)
						}
					}
				}
			}
		}
	}
}

// TestApplicationHostsLeaveTheFleetUnchanged pins that naming an application
// changes no machine the environment would hold without it: the drawn fleet
// and the hosts built for other requirements come first, identical, and
// application hosts follow. An entry naming no application also keeps the host
// it would have had.
func TestApplicationHostsLeaveTheFleetUnchanged(t *testing.T) {
	t.Parallel()
	mac := HostRequirement{OS: OSMacOS}
	built := 0
	for seed := int64(0); seed < 100; seed++ {
		plain := envWith(t, seed, 3, appServer(), mac, appServer())
		named := envWith(t, seed, 3, appServer(AppPostgreSQL), mac, appServer(AppNginx))
		require.GreaterOrEqual(t, len(named.Systems), len(plain.Systems))
		require.Equal(t, plain.Systems, named.Systems[:len(plain.Systems)], "seed %d", seed)
		built += len(named.Systems) - len(plain.Systems)
		for i, req := range []HostRequirement{{}, mac, appServer()} {
			key := string(rune('a' + i))
			require.Equal(t, plain.SystemFor(key, 0, req), named.SystemFor(key, 0, req), "seed %d %+v", seed, req)
		}
	}
	require.Positive(t, built, "some seed must build an application host")
}

// TestApplicationHostIsUsedWhenNothingElseMeetsTheRequirement pins that an
// entry naming no application may still take a host built for one when that is
// the only host meeting its requirement.
func TestApplicationHostIsUsedWhenNothingElseMeetsTheRequirement(t *testing.T) {
	built := &SystemIdentity{Hostname: "built", OSInfo: OSInfo{Type: OSFreeBSD}, BuiltForApps: true}
	env := &Environment{Systems: []*SystemIdentity{{Hostname: "drawn", OSInfo: OSInfo{Type: OSLinux}}, built}}
	require.Same(t, built, env.SystemFor("hostmetrics", 0, HostRequirement{OS: OSFreeBSD}))
	require.Equal(t, "drawn", env.SystemFor("filegen", 0, HostRequirement{}).Hostname)
}

// TestPlaceSharesOneMachine pins placement: every member resolves to the
// placement's machine, two placements get two machines, and another entry of a
// member's type gets its own.
func TestPlaceSharesOneMachine(t *testing.T) {
	hm := HostRequirement{OS: OSLinux}
	for seed := int64(0); seed < 100; seed++ {
		merged := HostRequirement{OS: OSLinux, Roles: []SystemRole{RoleServer}, Apps: true, Applications: []string{AppPostgreSQL}}
		env := envWith(t, seed, 1, merged, merged, appServer(AppPostgreSQL))
		require.Equal(t, -1, env.Place([]Placement{
			{merged, []GeneratorRef{{"postgres", 1}, {"hostmetrics", 0}}},
			{merged, []GeneratorRef{{"postgres", 2}, {"hostmetrics", 1}}},
		}))
		first := env.SystemFor("postgres", 1, appServer(AppPostgreSQL))
		second := env.SystemFor("postgres", 2, appServer(AppPostgreSQL))
		require.NotSame(t, first, second, "seed %d", seed)
		require.Same(t, first, env.SystemFor("hostmetrics", 0, hm))
		require.Same(t, second, env.SystemFor("hostmetrics", 1, hm))
		other := env.SystemFor("postgres", 0, appServer(AppPostgreSQL))
		require.NotSame(t, first, other, "seed %d", seed)
		require.NotSame(t, second, other, "seed %d", seed)
	}
	require.Equal(t, 0, (&Environment{}).Place([]Placement{{hm, []GeneratorRef{{"hostmetrics", 0}}}}))
}

// TestPlaceFindsAnAssignment pins that placements move out of each other's way:
// placing fails only when no assignment gives each a system of its own, and
// then leaves no selection behind.
func TestPlaceFindsAnAssignment(t *testing.T) {
	oses := []OSType{OSLinux, OSAIX, OSFreeBSD}
	var systems []*SystemIdentity
	for _, os := range oses {
		systems = append(systems, &SystemIdentity{Hostname: string(os), Role: RoleServer, OSInfo: OSInfo{Type: os}})
	}
	systems = append(systems, &SystemIdentity{Hostname: "built", Role: RoleWorkstation, OSInfo: OSInfo{Type: OSLinux}, BuiltForApps: true})
	anyHost, server := HostRequirement{}, HostRequirement{Roles: []SystemRole{RoleServer}}
	aix, freebsd := HostRequirement{OS: OSAIX}, HostRequirement{OS: OSFreeBSD}
	for _, tc := range []struct {
		reqs []HostRequirement
		want int
	}{
		{[]HostRequirement{anyHost, server, aix, freebsd}, -1},
		{[]HostRequirement{server, server, anyHost, aix}, -1},
		{[]HostRequirement{anyHost, anyHost, anyHost, anyHost}, -1},
		{[]HostRequirement{anyHost, aix, freebsd, server}, -1},
		{[]HostRequirement{server, server, aix, freebsd}, 3},
		{[]HostRequirement{aix, anyHost, aix}, 2},
	} {
		for shift := range systems {
			env := &Environment{Systems: slices.Concat(systems[shift:], systems[:shift])}
			var placements []Placement
			for i, req := range tc.reqs {
				placements = append(placements, Placement{req, []GeneratorRef{{"g", i}}})
			}
			require.Equal(t, tc.want, env.Place(placements), "%v shift %d", tc.reqs, shift)
			if tc.want >= 0 {
				require.Empty(t, env.hostPicks)
				continue
			}
			used := map[*SystemIdentity]bool{}
			for i, req := range tc.reqs {
				s := env.SystemFor("g", i, req)
				require.True(t, req.accepts(s))
				used[s] = true
			}
			require.Len(t, used, len(tc.reqs), "%v shift %d", tc.reqs, shift)
		}
	}
}

// TestDeviceAndHostSelectionsAreSeparate pins that a generator describing both
// a device and a host (F5) keeps both selections: resolving one does not
// forget the other.
func TestDeviceAndHostSelectionsAreSeparate(t *testing.T) {
	running := func(app string) *SystemIdentity {
		return &SystemIdentity{Hostname: app, Applications: []*ApplicationIdentity{{Name: app}}}
	}
	a, b := running("a"), running("b")
	env := &Environment{Systems: []*SystemIdentity{a, b}, NetworkSystems: []*NetworkSystemIdentity{{Hostname: "f5-lb-01", Vendor: VendorF5}}}
	// Place it on the host the default selection would not have picked, so a
	// forgotten selection shows.
	def := env.SystemFor("f5", 0, HostRequirement{})
	env = &Environment{Systems: env.Systems, NetworkSystems: env.NetworkSystems}
	placed := a
	if def == a {
		placed = b
	}
	require.Equal(t, -1, env.Place([]Placement{{HostRequirement{Applications: []string{placed.Hostname}}, []GeneratorRef{{"f5", 0}}}}))
	require.NotNil(t, env.ApplianceFor("f5", 0, VendorF5))
	require.Same(t, placed, env.SystemFor("f5", 0, HostRequirement{}))
}

// TestGeneratorsOnReportsBindings pins the read API: bindings come back in the
// order they were bound, per machine, as a copy, and reads are safe while a
// binding is added.
func TestGeneratorsOnReportsBindings(t *testing.T) {
	host, other := &SystemIdentity{Hostname: "a"}, &SystemIdentity{Hostname: "a"}
	device := &NetworkSystemIdentity{Hostname: "f5-lb-01"}
	env := &Environment{}
	require.Empty(t, env.GeneratorsOn(Machine{Identity: host}))

	pg := GeneratorBinding{Type: "postgres", Application: AppPostgreSQL, Workers: 2, Rate: time.Second}
	f5 := GeneratorBinding{Type: "f5", Workers: 1, Rate: time.Minute}
	js := GeneratorBinding{Type: "json", Ordinal: 1, Workers: 1, Rate: time.Millisecond}
	env.Bind(Machine{Identity: host}, pg)
	env.Bind(Machine{Identity: device}, f5)
	env.Bind(Machine{Identity: host}, js)
	require.Equal(t, []GeneratorBinding{pg, js}, env.GeneratorsOn(Machine{Identity: host}))
	require.Equal(t, []GeneratorBinding{f5}, env.GeneratorsOn(Machine{Identity: device}))
	require.Empty(t, env.GeneratorsOn(Machine{Identity: other}), "a machine is its identity, not its name")

	env.GeneratorsOn(Machine{Identity: host})[0].Type = "changed"
	require.Equal(t, pg, env.GeneratorsOn(Machine{Identity: host})[0])

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() { defer wg.Done(); env.Bind(Machine{Identity: host}, js) }()
		go func() { defer wg.Done(); _ = env.GeneratorsOn(Machine{Identity: host}) }()
	}
	wg.Wait()
	require.Len(t, env.GeneratorsOn(Machine{Identity: host}), 10)
}

// TestEventsPerSecond pins the load that a binding stands for.
func TestEventsPerSecond(t *testing.T) {
	for name, tc := range map[string]struct {
		b    GeneratorBinding
		want float64
	}{
		"every worker emits": {GeneratorBinding{Workers: 4, Rate: 100 * time.Millisecond}, 40},
		"a slow one":         {GeneratorBinding{Workers: 1, Rate: time.Minute}, 1.0 / 60},
		"a share":            {GeneratorBinding{Workers: 2, Rate: time.Second, Share: 0.25}, 0.5},
		"no rate":            {GeneratorBinding{Workers: 2}, 0},
	} {
		require.InDelta(t, tc.want, tc.b.EventsPerSecond(), 1e-9, name)
	}
}

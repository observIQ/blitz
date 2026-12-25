package datagen

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/scaletest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

var tenMinutes = FailureOpts{Count: 4, Duration: 10 * time.Minute, Period: month}

func failingEnvironment(t testing.TB, seed int64, opts EnvironmentOpts) *Environment {
	t.Helper()
	opts.DomainType, opts.Now = DomainWindows, changeStart
	env, err := GenerateEnvironment(sharedSeed(seed), &opts)
	require.NoError(t, err)
	return env
}

// class is the one that a kind is drawn from.
func class(k FailureKind) string {
	switch k {
	case FailureDisk, FailureMemory, FailureProcessor, FailureDiskController, FailureBattery, FailurePowerSupply, FailureFan, FailureMachine:
		return "hardware"
	case FailureCrash, FailureHang, FailureOutOfMemory:
		return "service"
	case FailurePort, FailureNetworkDevice, FailurePartition:
		return "network"
	case FailurePowerFeed, FailureRackPower, FailureSitePower:
		return "power"
	}
	return "date"
}

func TestNoFailuresUnlessAskedFor(t *testing.T) {
	changes := ChangeOpts{Duration: 10 * time.Minute, Period: month}
	quiet := failingEnvironment(t, 1, EnvironmentOpts{Changes: changes})
	require.Empty(t, quiet.Failures)
	busy := failingEnvironment(t, 1, EnvironmentOpts{Changes: changes, Failures: tenMinutes})
	require.NotEmpty(t, busy.Failures)
	busy.Failures = nil
	require.Equal(t, quiet, busy, "the failures change nothing else, not even the change events")
}

func TestASeedReproducesTheFailures(t *testing.T) {
	opts := EnvironmentOpts{SystemCount: 40, Failures: tenMinutes}
	one, same := failingEnvironment(t, 5, opts), failingEnvironment(t, 5, opts)
	require.NotEmpty(t, one.Failures)
	require.Equal(t, one.Failures, same.Failures)

	seeds := sharedSeed(5)
	seeds.Failures = 6
	opts.DomainType, opts.Now = DomainWindows, changeStart
	other, err := GenerateEnvironment(seeds, &opts)
	require.NoError(t, err)
	require.NotEqual(t, one.Failures, other.Failures)
	require.Equal(t, one.Systems, other.Systems)
}

// Whatever the fleet, the failures keep to the rules.
func TestFailuresMakeSense(t *testing.T) {
	t.Parallel()
	kinds, asked, planned := map[FailureKind]int{}, 0, 0
	for name, tc := range map[string]struct {
		seeds int64
		fleet EnvironmentOpts
	}{
		"default":            {40, EnvironmentOpts{Failures: tenMinutes}},
		"with changes":       {20, EnvironmentOpts{Failures: tenMinutes, Changes: ChangeOpts{Duration: 10 * time.Minute, Period: month}}},
		"tiny":               {40, EnvironmentOpts{SystemCount: 1, StorageSystemCount: 1, NetworkSystemCount: 1, HCINodeCount: 1, Failures: tenMinutes}},
		"short":              {20, EnvironmentOpts{Failures: FailureOpts{Count: 3, Duration: 6 * time.Second, Period: month}}},
		"real time":          {10, EnvironmentOpts{Failures: FailureOpts{Count: 6, Duration: month, Period: month}}},
		"many":               {10, EnvironmentOpts{SystemCount: 100, NetworkSystemCount: 12, Failures: FailureOpts{Count: 12, Duration: 10 * time.Minute, Period: month}}},
		"large, two sites":   {2, EnvironmentOpts{SystemCount: 5000, NetworkSystemCount: 100, StorageSystemCount: 10, Failures: FailureOpts{Count: 40, Duration: time.Hour, Period: month}}},
		"large and changing": {1, EnvironmentOpts{SystemCount: 1000, NetworkSystemCount: 40, Failures: tenMinutes, Changes: ChangeOpts{Duration: 10 * time.Minute, Period: month}}},
	} {
		t.Run(name, func(t *testing.T) {
			for seed := range tc.seeds {
				env := failingEnvironment(t, seed, tc.fleet)
				require.NoError(t, ValidateFailures(env))
				for _, f := range env.Failures {
					kinds[f.Kind]++
				}
				asked += tc.fleet.Failures.Count
				for _, f := range env.Failures {
					if class(f.Kind) != "date" {
						planned++
					}
				}
				checkFailures(t, env, tc.fleet.Failures)
			}
			t.Logf("%d of %d", planned, asked)
		})
	}
	for _, kind := range []FailureKind{
		FailureDisk, FailureMemory, FailureProcessor, FailureDiskController, FailureBattery, FailurePowerSupply, FailureFan, FailureMachine,
		FailureCrash, FailureHang, FailureOutOfMemory, FailurePort,
		FailureNetworkDevice, FailurePartition, FailurePowerFeed, FailureRackPower, FailureSitePower,
	} {
		assert.Positive(t, kinds[kind], "no %s anywhere", kind)
	}
	t.Log(kinds)
	assert.Greater(t, float64(planned), 0.95*float64(asked), "nearly all that were asked for fit")
}

// checkStandIns requires that no change event takes down what has to do the work of
// something that is gone, which a program that reports only errors is too.
func checkStandIns(t *testing.T, env *Environment, consequences []Consequence) {
	t.Helper()
	graph, err := NewRelationshipGraph(env)
	require.NoError(t, err)
	check := func(on Endpoint, state FailureState, from, until time.Time) {
		if !state.Silent() && state != FailureFailing {
			return
		}
		for r := range graph.To(on.MachineID, DependsOn) {
			if on.Software != "" && r.To != on {
				continue
			}
			for other := range graph.From(r.From.MachineID, DependsOn) {
				if other.From != r.From || other.Requirement != r.Requirement {
					continue
				}
				for _, e := range env.ChangeEvents {
					require.False(t, e.Outage > 0 && e.Target.MachineID == other.To.MachineID && (e.Target.Software == "" || e.Target.Software == other.To.Software) &&
						e.Time.Before(until) && !e.End().Before(from), "a %s of %v, while %v is %s", e.Kind, e.Target, on, state)
				}
			}
		}
	}
	for _, f := range env.Failures {
		for _, on := range f.Targets {
			check(on, f.State, f.Begin(), f.End())
		}
	}
	for _, c := range consequences {
		check(c.On, c.State, c.From, c.Until)
	}
}

func checkFailures(t *testing.T, env *Environment, opts FailureOpts) {
	t.Helper()
	layout, err := NewPhysicalLayout(env)
	require.NoError(t, err)
	consequences, err := Consequences(env)
	require.NoError(t, err)
	machines := machinesByID(env)
	var instants []time.Time
	for _, f := range env.Failures {
		require.False(t, f.Time.Before(changeStart))
		require.False(t, f.End().After(changeStart.Add(opts.Duration)))
		require.GreaterOrEqual(t, f.Lasts, min(minOutage, opts.Duration/4))
		require.LessOrEqual(t, f.Lasts, max(opts.Duration/10, minOutage))
		instants = append(instants, f.Time, f.Begin())

		powered := map[string]bool{}
		switch f.Kind {
		case FailurePowerFeed:
			require.Len(t, f.Feeds, 1)
			require.Equal(t, FailureDegraded, f.State, "its Hardware decides whether a machine stops")
			for _, m := range layout.MachinesPoweredBy(f.Feeds[0]) {
				for _, h := range m.Hardware() {
					for _, c := range h.OfType(ComponentPowerSupply) {
						if c.Feed == f.Feeds[0] {
							powered[m.ID] = true
						}
					}
				}
			}
		case FailureRackPower, FailureSitePower:
			for _, m := range env.Machines() {
				if at := m.Location(); at != nil && strings.HasPrefix(at.String()+"/", f.Subject+"/") || at != nil && strings.HasPrefix(at.String()+" ", f.Subject+" ") {
					powered[m.ID] = true
				}
			}
			require.NotEmpty(t, f.Feeds)
			require.True(t, f.PowerLost())
		default:
			continue
		}
		require.Len(t, f.Targets, len(powered), "%s of %s", f.Kind, f.Subject)
		for _, e := range f.Targets {
			require.True(t, powered[e.MachineID])
		}
	}
	for _, c := range consequences {
		instants = append(instants, c.From)
		require.NotEmpty(t, c.Causes)
		require.NotEqual(t, len(c.Lost) == 0, len(c.Parts) == 0)
		require.True(t, c.Until.After(c.From))
		if len(env.ChangeEvents) > 0 && c.State.Silent() {
			for _, e := range env.ChangeEvents {
				require.False(t, e.Target.MachineID == c.On.MachineID && (c.On.Software == "" || e.Target.Software == c.On.Software) &&
					e.Time.Before(c.Until) && !e.End().Before(c.From), "a %s of %v, which is %s", e.Kind, e.Target, c.State)
			}
		}
	}
	if len(env.ChangeEvents) > 0 {
		checkStandIns(t, env, consequences)
	}
	for _, f := range env.Failures {
		for _, on := range f.Targets {
			for _, e := range env.ChangeEvents {
				require.False(t, f.State.Silent() && e.Target.MachineID == on.MachineID && (on.Software == "" || e.Target.Software == on.Software) &&
					e.Time.Before(f.End()) && !e.End().Before(f.Begin()), "a %s of %v, which is %s", e.Kind, e.Target, f.State)
			}
		}
	}
	// No more than two failures at a time, and half of the hosts still talk.
	for _, at := range instants {
		holding, silent := 0, map[string]bool{}
		quiet := func(e Endpoint, s FailureState) {
			if machines[e.MachineID].Kind == KindSystem && e.Software == "" && s.Silent() {
				silent[e.MachineID] = true
			}
		}
		for _, f := range env.Failures {
			if !f.Time.After(at) && f.End().After(at) {
				holding++
				if !f.Begin().After(at) {
					for _, e := range f.Targets {
						quiet(e, f.State)
					}
				}
			}
		}
		for _, c := range consequences {
			if !c.From.After(at) && c.Until.After(at) {
				quiet(c.On, c.State)
			}
		}
		require.LessOrEqual(t, holding, 2)
		require.LessOrEqual(t, len(silent), max(1, len(env.Systems)/2))
	}
}

// Every failure reaches something that a generator can describe.
func TestEveryFailureIsNoticed(t *testing.T) {
	t.Parallel()
	for seed := range int64(60) {
		env := failingEnvironment(t, seed, EnvironmentOpts{NetworkSystemCount: 6, Failures: tenMinutes})
		machines := machinesByID(env)
		consequences, err := Consequences(env)
		require.NoError(t, err)
		visible := func(e Endpoint) bool {
			kind := machines[e.MachineID].Kind
			return kind == KindSystem || kind == KindNetworkSystem
		}
		for _, f := range env.Failures {
			require.True(t, f.Component != "" || len(f.Feeds) > 0 || slices.ContainsFunc(f.Targets, visible) || slices.ContainsFunc(consequences, func(c Consequence) bool {
				return !c.Failover && visible(c.On) && slices.Contains(c.Causes, f.ID)
			}), "%s of %v", f.Kind, f.Targets)
		}
	}
}

// A run has one failure of each class before any class has two.
func TestTheClassesTakeTurns(t *testing.T) {
	t.Parallel()
	complete := 0
	for seed := range int64(40) {
		classes := map[string]int{}
		for _, f := range failingEnvironment(t, seed, EnvironmentOpts{Failures: tenMinutes}).Failures {
			classes[class(f.Kind)]++
		}
		delete(classes, "date")
		if len(classes) == 4 {
			complete++
		}
	}
	require.Greater(t, complete, 20, "a fleet without a rack to lose has another failure in its place")
}

// Nobody renews what is due, unless the change events do.
func TestDatesThatNobodyKeeps(t *testing.T) {
	t.Parallel()
	year := FailureOpts{Count: 8, Duration: time.Hour, Period: 365 * oneDay}
	kinds := map[FailureKind]int{}
	for seed := range int64(30) {
		fleet := EnvironmentOpts{SystemCount: 40, Failures: year}
		env := failingEnvironment(t, seed, fleet)
		for _, f := range env.Failures {
			var due time.Time
			switch f.Kind {
			case FailureExpiredCertificate:
				i := slices.IndexFunc(env.Certificates, func(c *ServerCertificate) bool {
					return c.Cert.SubjectCN == f.Subject && c.MachineID == f.Targets[0].MachineID && c.Application == f.Targets[0].Software
				})
				require.GreaterOrEqual(t, i, 0, "%v", f)
				due = env.Certificates[i].Cert.ValidTo
			case FailureExpiredCredential:
				i := slices.IndexFunc(env.Credentials, func(c *Credential) bool { return c.ID == f.Subject })
				require.GreaterOrEqual(t, i, 0)
				due = env.Credentials[i].DueAt
				require.Equal(t, appSharePoint, f.Targets[0].Software)
			default:
				continue
			}
			kinds[f.Kind]++
			at := float64(due.Sub(changeStart)) / float64(year.Period) * float64(year.Duration)
			require.InDelta(t, at, float64(f.Time.Sub(changeStart)), float64(time.Millisecond))
		}
		fleet.Changes = ChangeOpts{Duration: year.Duration, Period: year.Period}
		for _, f := range failingEnvironment(t, seed, fleet).Failures {
			require.NotEqual(t, "date", class(f.Kind), "the change events renew it")
		}
	}
	require.Positive(t, kinds[FailureExpiredCertificate])
	require.Positive(t, kinds[FailureExpiredCredential])
}

// With the default scale, certificates expire too. That cuts no object store off:
// its nodes run on and can be watched, but it cannot serve anyone.
func TestCertificatesExpireInADefaultRun(t *testing.T) {
	t.Parallel()
	servers, stores := 0, 0
	for seed := range int64(100) {
		for _, f := range failingEnvironment(t, seed, EnvironmentOpts{Failures: tenMinutes}).Failures {
			switch {
			case f.Kind != FailureExpiredCertificate:
			case f.Targets[0].Software != "":
				servers++
				require.Equal(t, FailureDegraded, f.State)
			default:
				stores++
				require.Equal(t, FailureFailing, f.State)
			}
		}
	}
	require.Greater(t, servers, 30)
	require.Positive(t, stores)
}

// The repair times have the median and mean that they are drawn from.
func TestRepairTimes(t *testing.T) {
	r := seededRNG(1, "test")
	for _, want := range []repairTime{hardwareRepair, softwareRepair, networkRepair, powerRepair} {
		draws := make([]time.Duration, 20001)
		logs := 0.0
		for i := range draws {
			draws[i] = want.draw(r)
			logs += math.Log(float64(draws[i]) / float64(want.median))
		}
		slices.Sort(draws)
		require.InEpsilon(t, float64(want.median), float64(draws[len(draws)/2]), 0.06)
		variance := 0.0
		for _, d := range draws {
			x := math.Log(float64(d)/float64(want.median)) - logs/float64(len(draws))
			variance += x * x
		}
		mean := float64(want.median) * math.Exp(variance/float64(len(draws))/2)
		require.InEpsilon(t, float64(want.mean), mean, 0.1)
	}
}

// No time is spent on what cannot fit any more, so that the generators start soon.
func TestAFullRunIsPlannedSoon(t *testing.T) {
	p, err := newFailurePlanner(failingEnvironment(t, 1, EnvironmentOpts{}), changeStart, FailureOpts{Count: 1000, Duration: 10 * time.Minute, Period: month})
	require.NoError(t, err)
	p.draw(seededRNG(1, "drawn"))
	require.Greater(t, len(p.planned), 30)
	tries := 0
	for _, n := range p.rejected {
		tries += n
	}
	require.Less(t, tries, 30_000)
}

// A failure that does not fit gets shorter bit by bit, not the shortest there is at
// once.
func TestFailuresKeepTheirLength(t *testing.T) {
	t.Parallel()
	shortest, all := 0, 0
	for seed := range int64(20) {
		opts := FailureOpts{Count: 8, Duration: time.Hour, Period: month}
		for _, f := range failingEnvironment(t, seed, EnvironmentOpts{Failures: opts}).Failures {
			all++
			if f.Lasts == minOutage {
				shortest++
			}
		}
	}
	require.Less(t, float64(shortest), 0.05*float64(all), "%d of %d", shortest, all)
}

// The log tells the time scale, and why there are fewer failures than asked for.
func TestThePlanIsLogged(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	env := failingEnvironment(t, 1, EnvironmentOpts{Failures: tenMinutes, Logger: zap.New(core)})
	expired := int64(len(env.Failures) - 4)
	entries := logs.FilterMessage("failures drawn").All()
	require.Len(t, entries, 1)
	require.Equal(t, map[string]any{"asked": int64(4), "drawn": int64(4), "expired": expired, "duration": 10 * time.Minute, "period": month}, entries[0].ContextMap())
	require.Zero(t, logs.FilterMessage("fewer failures than asked for").Len())

	failingEnvironment(t, 1, EnvironmentOpts{Failures: FailureOpts{Count: 100, Duration: time.Minute, Period: month}, Logger: zap.New(core)})
	entries = logs.FilterMessage("fewer failures than asked for").All()
	require.Len(t, entries, 1)
	require.Equal(t, zapcore.WarnLevel, entries[0].Level)
	fields := entries[0].ContextMap()
	require.EqualValues(t, 100, fields["asked"])
	require.Less(t, fields["drawn"], int64(100))
	require.Positive(t, fields["rejected"].(map[string]int)[rejectedOverlap])
}

func TestValidateFailures(t *testing.T) {
	good := func() *Failure { return broken("f1", FailureDown, 10, 20, host("db1")) }
	for name, tc := range map[string]struct {
		change func(*Failure)
		err    string
	}{
		"good":            {func(*Failure) {}, ""},
		"unknown kind":    {func(f *Failure) { f.Kind = "flood" }, ""},
		"no ID":           {func(f *Failure) { f.ID = "" }, "has no ID"},
		"no kind":         {func(f *Failure) { f.Kind = "" }, "has no kind"},
		"no time":         {func(f *Failure) { f.Time = time.Time{} }, "has no time"},
		"no target":       {func(f *Failure) { f.Targets = nil }, "has no target"},
		"unknown machine": {func(f *Failure) { f.Targets[0].MachineID = "x" }, `names "x", which is no machine`},
		"unknown program": {func(f *Failure) { f.Targets[0].Software = "x" }, `names "x", which does not run on "system/db1"`},
		"unknown state":   {func(f *Failure) { f.State = "odd" }, `has the unknown state "odd"`},
		"no length":       {func(f *Failure) { f.Lasts = 0 }, "does not last"},
		"negative lead":   {func(f *Failure) { f.Lead = -1 }, "negative"},
		"negative switch": {func(f *Failure) { f.Failover = -1 }, "negative"},
		"factor":          {func(f *Failure) { f.Latency = math.NaN() }, "has the factor NaN"},
		"rate":            {func(f *Failure) { f.Rate = math.Inf(1) }, "has the factor +Inf"},
		"large latency":   {func(f *Failure) { f.Latency = 1e300 }, "has the factor 1e+300, want 0 to 1000"},
		"large rate":      {func(f *Failure) { f.Rate = 1e12 }, "has the factor 1e+12, want 0 to 1000"},
		"early":           {func(f *Failure) { f.Time = time.Date(1969, 12, 31, 0, 0, 0, 0, time.UTC) }, "happens in the year 1969, want 1970 to 2200"},
		"late":            {func(f *Failure) { f.Time = time.Date(2201, 1, 1, 0, 0, 0, 0, time.UTC) }, "happens in the year 2201, want 1970 to 2200"},
		"share":           {func(f *Failure) { f.ErrorShare = 2 }, "has the error share 2"},
		"component":       {func(f *Failure) { f.Component = "psu-1" }, ""},
		"no component":    {func(f *Failure) { f.Component = "psu-9" }, `names the component "psu-9", which "system/db1" does not have`},
		"part of two":     {func(f *Failure) { f.Component = "psu-1"; f.Targets = append(f.Targets, onWeb) }, "needs one machine"},
		"part of program": {func(f *Failure) { f.Component = "psu-1"; f.Targets = []Endpoint{onDB1} }, "needs one machine"},
		"feed":            {func(f *Failure) { f.Feeds = []string{""} }, "names a power feed without a name"},
	} {
		t.Run(name, func(t *testing.T) {
			env, f := builtShop(), good()
			tc.change(f)
			env.Failures = []*Failure{f}
			err := ValidateFailures(env)
			if tc.err == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "failures[0] ")
			require.ErrorContains(t, err, tc.err)
		})
	}
	env := shop()
	env.Failures = []*Failure{nil}
	require.ErrorContains(t, ValidateFailures(env), "failures[0] is nil")
	env.Failures = []*Failure{good(), good()}
	require.ErrorContains(t, ValidateFailures(env), `failures[1] has the ID "f1" of another`)
	env.Failures = []*Failure{good(), broken("f2", FailureDown, 5, 6, onDB1)}
	require.ErrorContains(t, ValidateFailures(env), "failures[1] is before the one it follows")
}

func TestFailuresNeedAValidEnvironment(t *testing.T) {
	env := &Environment{Relationships: []*Relationship{nil}}
	require.Error(t, assignFailures(env, 1, changeStart, tenMinutes, nil))
	env.Failures = []*Failure{broken("f1", FailureDown, 1, 2, host("a"))}
	_, err := Consequences(env)
	require.Error(t, err)
	env = &Environment{Sites: []*Site{nil}}
	require.Error(t, assignFailures(env, 1, changeStart, tenMinutes, nil))
}

func BenchmarkFailures(b *testing.B) {
	env := failingEnvironment(b, 1, EnvironmentOpts{SystemCount: 1000, NetworkSystemCount: 40, Changes: ChangeOpts{Duration: 10 * time.Minute, Period: month}})
	for b.Loop() {
		env.Failures = nil
		if err := assignFailures(env, 1, changeStart, tenMinutes, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func TestValidatingFailuresOfOneMachineTakesLinearTime(t *testing.T) {
	scaletest.RequireLinear(t, 5000, func(failures int) func() {
		web := &SystemIdentity{Hostname: "web", Hardware: &Hardware{}}
		env := &Environment{Systems: []*SystemIdentity{web}}
		for i := range failures {
			name := strconv.Itoa(1_000_000 + i)
			web.Hardware.Components = append(web.Hardware.Components, Component{ID: name, Type: ComponentFan})
			web.Applications = append(web.Applications, &ApplicationIdentity{Name: name})
			part, crash := broken("part-"+name, FailureDegraded, i, i+1, host("web")), broken("crash-"+name, FailureDown, i, i+1, Endpoint{"system/web", name})
			part.Component = name
			env.Failures = append(env.Failures, part, crash)
		}
		return func() { require.NoError(t, ValidateFailures(env)) }
	})
}

package hostmetrics

import (
	"slices"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// launchedRig scrapes a machine with PostgreSQL every interval. The generator is made
// a moment after the launch.
func launchedRig(t *testing.T, interval, moment time.Duration, effects ...condition.Effect) (*rig, *clockwork.FakeClock) {
	t.Helper()
	s := machineWith("rhel", "h", nil, []string{datagen.AppPostgreSQL})
	clock := clockwork.NewFakeClockAt(bootTime.Add(moment))
	effects = append(effects, condition.Effect{Target: datagen.Endpoint{MachineID: "system/none"}})
	r := newRig(t, environmentOf(s), s, func(c *Config) {
		c.Rate, c.Launched = interval, bootTime
		c.Hook = condition.NewSet(zap.NewNop(), clock, effects).Hook(datagen.Endpoint{MachineID: "system/h"})
	})
	r.machine.now = clock.Now
	return r, clock
}

func TestMachinesBootWhenBlitzIsLaunched(t *testing.T) {
	for _, interval := range []time.Duration{100 * time.Millisecond, time.Second, time.Minute} {
		r, clock := launchedRig(t, interval, 20*time.Millisecond)
		for scrape := 1; scrape <= 3; scrape++ {
			clock.Advance(interval)
			points := r.next()
			uptime, booted := cpuTime(points)
			require.Equal(t, bootTime, booted)
			require.InDelta(t, (time.Duration(scrape) * interval).Seconds(), uptime, 0.001)
			for _, p := range readings(points) {
				require.False(t, p.start.Before(booted), "%s started before the boot", p.name())
				require.False(t, p.start.After(clock.Now()), "%s starts in the future", p.name())
				require.LessOrEqual(t, p.cpu(), 8*uptime)
			}
		}
	}
}

// The first scrape can come long after the launch, such as when the host of an embedded
// Blitz was slow to start its modules.
func TestTheUptimeCountsFromTheLaunchAndNotTheFirstScrape(t *testing.T) {
	r, clock := launchedRig(t, time.Minute, time.Hour)
	clock.Advance(time.Minute)
	uptime, booted := cpuTime(r.next())
	require.Equal(t, bootTime, booted)
	require.InDelta(t, 61*60, uptime, 0.001)
}

// The values of a seed do not depend on the milliseconds that a start takes.
func TestValuesDoNotDependOnTheMomentOfTheStart(t *testing.T) {
	values := func(moment time.Duration) (out []map[string]float64) {
		r, clock := launchedRig(t, time.Second, moment)
		for range 3 {
			clock.Advance(time.Second)
			for _, p := range r.processes() {
				out = append(out, p.values)
			}
		}
		return out
	}
	require.Equal(t, values(3*time.Millisecond), values(250*time.Millisecond))
}

// A program that restarts between two scrapes does not start before that, however
// long the start of Blitz took.
func TestARestartIsNotBeforeItsTime(t *testing.T) {
	r, clock := launchedRig(t, time.Second, 900*time.Millisecond,
		onSoftware(datagen.AppPostgreSQL, condition.Effect{From: after(2 * time.Second), Until: after(2800 * time.Millisecond), Absent: true}))
	clock.Advance(time.Second)
	r.next()
	clock.Advance(time.Second)
	require.Equal(t, after(2800*time.Millisecond), only(t, r.processes(), "/usr/pgsql-16").start)
}

func TestARebootResetsTheUptimeSinceTheLaunch(t *testing.T) {
	r, clock := launchedRig(t, time.Minute, 0, onMachine(condition.Effect{From: after(90 * time.Second), Until: after(150 * time.Second), Absent: true}))
	clock.Advance(time.Minute)
	r.next()
	clock.Advance(2 * time.Minute)
	uptime, booted := cpuTime(r.next())
	require.Equal(t, after(150*time.Second), booted)
	require.InDelta(t, 30, uptime, 0.001)
}

// A generator that reached its count, or that waits for its output, does not scrape.
// The machine runs on meanwhile.
func TestTimePassesWithoutScrapes(t *testing.T) {
	after := func(waits ...time.Duration) (used, uptime float64) {
		r, clock := launchedRig(t, time.Minute, 0)
		r.machine.hook, r.machine.programs = nil, nil // as when nothing ever happens
		for _, d := range waits {
			clock.Advance(d)
			points := r.next()
			used = 0
			for _, p := range readings(points) {
				used += p.cpu()
			}
			uptime, _ = cpuTime(points)
		}
		return used, uptime
	}
	want, wantUptime := after(slices.Repeat([]time.Duration{time.Minute}, 62)...)
	used, uptime := after(time.Minute, time.Hour, time.Minute)
	require.InDelta(t, wantUptime, uptime, 0.001)
	require.InEpsilon(t, want, used, 0.3) // the load of an hour is as uneven as that of a minute
}

// The clock of an instance can be behind that of the one that began the simulation.
func TestAMachineIsNeverUpForLessThanNothing(t *testing.T) {
	r, clock := launchedRig(t, time.Second, -10*time.Second)
	for range 3 {
		clock.Advance(time.Second)
		points := r.next()
		uptime, booted := cpuTime(points)
		require.GreaterOrEqual(t, uptime, 0.0)
		require.False(t, booted.After(clock.Now()))
		for _, p := range readings(points) {
			require.False(t, p.start.After(clock.Now()), "%s starts in the future", p.name())
		}
	}
}

func TestWithoutALaunchTheUptimeCountsFromNew(t *testing.T) {
	clock := clockwork.NewFakeClockAt(bootTime)
	s := machineWith("rhel", "h", nil, nil)
	r := newRig(t, environmentOf(s), s, func(c *Config) {
		c.Launched = time.Time{}
		c.Hook = condition.NewSet(zap.NewNop(), clock, []condition.Effect{{}}).Hook(datagen.Endpoint{MachineID: "system/h"})
	})
	r.machine.now = clock.Now
	clock.Advance(r.rate)
	_, booted := cpuTime(r.next())
	require.Equal(t, bootTime, booted)
}

// Scrapes that are not a whole number of intervals apart, as with a slow output, leave the
// uptime no more than an interval off the clock.
func TestTheUptimeKeepsUpWithTheClock(t *testing.T) {
	for _, gap := range []time.Duration{1300 * time.Millisecond, 1400 * time.Millisecond, 1600 * time.Millisecond, 2500 * time.Millisecond} {
		r, clock := launchedRig(t, time.Second, 0)
		for n := 1; n <= 100; n++ {
			clock.Advance(gap)
			uptime, _ := cpuTime(r.next())
			require.InDelta(t, (time.Duration(n) * gap).Seconds(), uptime, 1.001, "%s after %d scrapes", gap, n)
		}
	}
}

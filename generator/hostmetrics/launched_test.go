package hostmetrics

import (
	"slices"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
)

// launchedRig scrapes a machine with PostgreSQL every interval. The first scrape is
// an interval and a moment after the launch.
func launchedRig(t *testing.T, interval, moment time.Duration) (r *rig, wait func(time.Duration)) {
	t.Helper()
	s := machineWith("rhel", "h", nil, []string{datagen.AppPostgreSQL})
	r = newRig(t, environmentOf(s), s, func(c *Config) { c.Rate, c.Launched = interval, bootTime })
	now := bootTime.Add(moment)
	r.machine.now = func() time.Time { return now }
	return r, func(d time.Duration) { now = now.Add(d) }
}

func cpuTime(points []embed.MetricPoint) (uptime float64) {
	for _, p := range points {
		if p.Name == "system.cpu.time" && p.Metadata.Attributes["cpu"] == "cpu0" {
			uptime += value(p)
		}
	}
	return uptime
}

func TestMachinesBootWhenBlitzIsLaunched(t *testing.T) {
	for _, interval := range []time.Duration{100 * time.Millisecond, time.Second, time.Minute} {
		r, wait := launchedRig(t, interval, 20*time.Millisecond)
		for scrape := 1; scrape <= 3; scrape++ {
			wait(interval)
			points := r.next()
			uptime := cpuTime(points)
			require.Equal(t, bootTime, r.machine.boot)
			require.InDelta(t, (time.Duration(scrape) * interval).Seconds(), uptime, 0.001)
			for _, p := range readings(points) {
				require.False(t, p.start.Before(bootTime), "%s started before the boot", p.name())
				require.False(t, p.start.After(r.machine.at), "%s starts in the future", p.name())
				require.LessOrEqual(t, p.cpu(), 8*uptime)
			}
		}
	}
}

// The first scrape can come long after the launch, such as when the host of an embedded
// Blitz was slow to start its modules.
func TestTheUptimeCountsFromTheLaunchAndNotTheFirstScrape(t *testing.T) {
	r, wait := launchedRig(t, time.Minute, time.Hour)
	wait(time.Minute)
	require.InDelta(t, 61*60, cpuTime(r.next()), 0.001)
}

// The values of a seed do not depend on the milliseconds that a start takes.
func TestValuesDoNotDependOnTheMomentOfTheStart(t *testing.T) {
	values := func(moment time.Duration) (out []map[string]float64) {
		r, wait := launchedRig(t, time.Second, moment)
		for range 3 {
			wait(time.Second)
			for _, p := range r.processes() {
				out = append(out, p.values)
			}
		}
		return out
	}
	require.Equal(t, values(3*time.Millisecond), values(250*time.Millisecond))
}

// A generator that reached its count, or that waits for its output, does not scrape.
// The machine runs on meanwhile.
func TestTimePassesWithoutScrapes(t *testing.T) {
	after := func(waits ...time.Duration) (used, uptime float64) {
		r, wait := launchedRig(t, time.Minute, 0)
		for _, d := range waits {
			wait(d)
			points := r.next()
			used = 0
			for _, p := range readings(points) {
				used += p.cpu()
			}
			uptime = cpuTime(points)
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
	r, wait := launchedRig(t, time.Second, -10*time.Second)
	for range 3 {
		wait(time.Second)
		points := r.next()
		require.GreaterOrEqual(t, cpuTime(points), 0.0)
		for _, p := range readings(points) {
			require.False(t, p.start.After(r.machine.at), "%s starts in the future", p.name())
		}
	}
}

func TestWithoutALaunchTheUptimeCountsFromNew(t *testing.T) {
	before := time.Now()
	s := machineWith("rhel", "h", nil, nil)
	r := newRig(t, environmentOf(s), s, func(c *Config) { c.Launched = time.Time{} })
	require.WithinRange(t, r.machine.launched, before, time.Now())
}

// Scrapes that are not a whole number of intervals apart, as with a slow output, leave the
// uptime no more than an interval off the clock.
func TestTheUptimeKeepsUpWithTheClock(t *testing.T) {
	for _, gap := range []time.Duration{1300 * time.Millisecond, 1400 * time.Millisecond, 1600 * time.Millisecond, 2500 * time.Millisecond} {
		r, wait := launchedRig(t, time.Second, 0)
		for n := 1; n <= 100; n++ {
			wait(gap)
			require.InDelta(t, (time.Duration(n) * gap).Seconds(), cpuTime(r.next()), 1.001, "%s after %d scrapes", gap, n)
		}
	}
}

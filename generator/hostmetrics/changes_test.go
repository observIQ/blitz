package hostmetrics

import (
	"slices"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
)

// changingRig is a machine with nginx under load, PostgreSQL and Redis, to which
// the effects happen.
func changingRig(t *testing.T, effects ...condition.Effect) (*rig, *clockwork.FakeClock) {
	t.Helper()
	s := machineWith("rhel", "h", []string{"postgresql", "no-process"}, []string{datagen.AppPostgreSQL, datagen.AppNginx, "Redis"})
	env := environmentOf(s)
	bind(env, s, "nginx", datagen.AppNginx, 2000)
	clock := clockwork.NewFakeClockAt(bootTime)
	effects = append(effects, condition.Effect{Target: datagen.Endpoint{MachineID: "system/none"}})
	r := newRig(t, env, s, func(c *Config) {
		c.Rate = time.Minute
		c.ScraperNames = append(c.ScraperNames, "load")
		c.Hook = condition.NewSet(zap.NewNop(), clock, effects).Hook(datagen.Endpoint{MachineID: "system/h"})
	})
	r.machine.now = clock.Now
	return r, clock
}

func onMachine(e condition.Effect) condition.Effect {
	e.Target = datagen.Endpoint{MachineID: "system/h"}
	return e
}

func onSoftware(name string, e condition.Effect) condition.Effect {
	e.Target = datagen.Endpoint{MachineID: "system/h", Software: name}
	return e
}

func after(d time.Duration) time.Time { return bootTime.Add(d) }

// cpuTime is all that the processors have counted, which is their uptime.
func cpuTime(points []embed.MetricPoint) (uptime float64, start time.Time) {
	sum := 0.0
	for _, p := range pointsOf(points, "system.cpu.time") {
		sum += value(p)
		start = p.Metadata.StartTime
	}
	return sum / 8, start
}

func pids(ps []reading) map[int64]time.Time {
	out := map[int64]time.Time{}
	for _, p := range ps {
		out[p.pid()] = p.start
	}
	return out
}

func TestARebootStartsAllOver(t *testing.T) {
	r, clock := changingRig(t,
		onSoftware("Redis", condition.Effect{From: after(10 * time.Second), Until: after(20 * time.Second), Absent: true}),
		onMachine(condition.Effect{From: after(90 * time.Second), Until: after(150 * time.Second), Absent: true}))
	first := r.next()
	uptime, booted := cpuTime(first)
	require.Equal(t, longAgo, booted)
	require.InDelta(t, uptime, bootTime.Sub(booted).Seconds(), 0.1, "the counters say since when they count")

	clock.Advance(time.Minute)
	r.next() // the machine keeps what the old Redis has used, until it reboots
	clock.Advance(2 * time.Minute)
	again := r.next()
	for _, p := range pointsOf(again, "system.cpu.time") {
		require.GreaterOrEqual(t, value(p), 0.0)
	}
	uptime, booted = cpuTime(again)
	require.InDelta(t, 30, uptime, 0.1)
	require.Equal(t, after(150*time.Second), booted)
	old := pids(readings(first))
	require.Len(t, readings(again), len(old))
	for _, p := range readings(again) {
		if p.pid() != 1 { // init is always 1
			require.NotEqual(t, old[p.pid()], p.start, p.name())
		}
		require.False(t, p.start.Before(booted), "%s started before the boot", p.name())
		require.False(t, p.start.After(clock.Now()), "%s starts in the future", p.name())
		require.LessOrEqual(t, p.cpu(), 8*30.0)
	}
	require.Less(t, total(readings(again), reading.cpu), total(readings(first), reading.cpu)/100)

	clock.Advance(time.Minute)
	next := r.next()
	uptime, start := cpuTime(next)
	require.InDelta(t, 90, uptime, 0.1)
	require.Equal(t, booted, start)
	require.Equal(t, pids(readings(again)), pids(readings(next)))
}

// A machine that stops again while it boots has a process table all the same.
func TestScrapeRightAfterABoot(t *testing.T) {
	r, clock := changingRig(t, onMachine(condition.Effect{From: after(time.Second), Until: after(time.Minute), Absent: true}))
	first := len(readings(r.next()))
	clock.Advance(time.Minute)
	for _, p := range r.processes() {
		require.Equal(t, after(time.Minute), p.start)
		require.Zero(t, p.cpu())
		first--
	}
	require.Zero(t, first)
	clock.Advance(time.Minute)
	uptime, _ := cpuTime(r.next())
	require.InDelta(t, 60, uptime, 0.1)
}

// Whenever the first scrape after a boot comes, no process starts after it and no
// counter is below zero.
func TestScrapesWhileTheMachineStarts(t *testing.T) {
	r, clock := changingRig(t)
	for late := time.Duration(0); late < 5*time.Second; late += 7 * time.Millisecond {
		r.machine.at = clock.Now().Add(late)
		r.machine.reboot(clock.Now(), time.Minute)
		for p := range r.machine.all {
			require.LessOrEqual(t, p.start, late, p.spec.executable())
			for _, used := range []float64{p.used.user, p.used.system, p.used.read, p.used.write} {
				require.GreaterOrEqual(t, used, 0.0, p.spec.executable())
			}
		}
	}
}

func TestIsolationLeavesTheMachineRunning(t *testing.T) {
	r, clock := changingRig(t, onMachine(condition.Effect{From: after(90 * time.Second), Until: after(10*time.Minute - 1), Absent: true, Isolated: true}))
	first := r.next()
	uptime, booted := cpuTime(first)
	clock.Advance(10 * time.Minute)
	again := r.next()
	later, stillBooted := cpuTime(again)
	require.InDelta(t, 600, later-uptime, 0.1, "the time in between counts")
	require.Equal(t, booted, stillBooted)
	require.Equal(t, pids(readings(first)), pids(readings(again)))
	clock.Advance(time.Minute)
	minute := total(r.processes(), reading.cpu) - total(readings(again), reading.cpu)
	require.InDelta(t, 10*minute, total(readings(again), reading.cpu)-total(readings(first), reading.cpu), 5*minute)
}

// While nothing comes from the machine, its programs go on, each in its own way.
// The counters tell afterwards.
func TestCountersShowWhatHappenedDuringAnIsolation(t *testing.T) {
	cut := condition.Effect{From: after(30 * time.Second), Until: after(20*time.Minute + 30*time.Second), Absent: true, Isolated: true}
	idle, restart := cut, cut
	idle.Absent, idle.Isolated, idle.Rate = false, false, 0.1
	restart.Isolated, restart.Until = false, after(10*time.Minute)
	used := func(effects ...condition.Effect) (nginx float64, postgres reading) {
		r, clock := changingRig(t, append(effects, onMachine(cut))...)
		before := total(named(r.processes(), "nginx"), reading.cpu)
		clock.Advance(21 * time.Minute)
		ps := r.processes()
		return total(named(ps, "nginx"), reading.cpu) - before, only(t, ps, "/usr/pgsql-16")
	}
	busy, whole := used()
	starved, _ := used(onSoftware(datagen.AppNginx, idle))
	require.InEpsilon(t, 0.15, starved/busy, 0.3, "a tenth of the work for 20 of 21 minutes")
	_, restarted := used(onSoftware(datagen.AppPostgreSQL, restart))
	require.NotEqual(t, whole.pid(), restarted.pid())
	require.Equal(t, after(10*time.Minute), restarted.start)
	require.Less(t, restarted.cpu(), whole.cpu())
}

// A late scrape leaves the uptime behind the clock. A restart in a gap after that
// still has its own time.
func TestARestartInAGapAfterALateScrape(t *testing.T) {
	r, clock := changingRig(t, onSoftware(datagen.AppPostgreSQL, condition.Effect{From: after(190 * time.Second), Until: after(195 * time.Second), Absent: true}))
	r.next()
	clock.Advance(80 * time.Second)
	r.next()
	clock.Advance(10 * time.Minute)
	require.Equal(t, after(195*time.Second), only(t, r.processes(), "/usr/pgsql-16").start)
}

// A program that hangs keeps its processes, which do nothing any more. A crashed
// one has none. That is the difference between the two.
func TestAHangLeavesTheProcesses(t *testing.T) {
	r, clock := changingRig(t, onSoftware(datagen.AppNginx, condition.Effect{From: after(30 * time.Second), Absent: true, Isolated: true, Rate: 0.001}))
	first := named(r.processes(), "nginx")
	clock.Advance(time.Minute)
	r.next()
	hung := named(r.processes(), "nginx")
	clock.Advance(time.Minute)
	later := named(r.processes(), "nginx")
	require.Equal(t, pids(first), pids(hung))
	require.Equal(t, pids(first), pids(later))
	require.Less(t, total(later, reading.cpu)-total(hung, reading.cpu), 0.01*(total(hung, reading.cpu)-total(first, reading.cpu)))
}

func TestAProgramRestartsAlone(t *testing.T) {
	r, clock := changingRig(t,
		onSoftware(datagen.AppPostgreSQL, condition.Effect{From: after(50 * time.Second), Until: after(70 * time.Second), Absent: true}),
		onSoftware("Redis", condition.Effect{From: after(80 * time.Second), Until: after(90 * time.Second), Absent: true}))
	const postgres, redis = "/usr/pgsql-16", "/usr/bin/redis-server"
	first := r.next()
	uptime, booted := cpuTime(first)

	clock.Advance(time.Minute)
	require.Empty(t, named(r.processes(), postgres))
	clock.Advance(time.Minute)
	points := r.next()
	again := readings(points)
	for name, started := range map[string]time.Time{postgres: after(70 * time.Second), redis: after(90 * time.Second)} {
		old, back := only(t, readings(first), name), only(t, again, name)
		require.NotEqual(t, old.pid(), back.pid(), "%s, also when it was down between two scrapes", name)
		require.Equal(t, started, back.start)
		require.Less(t, back.cpu(), old.cpu())
	}
	require.Equal(t, pids(named(readings(first), "nginx")), pids(named(again, "nginx")))
	later, stillBooted := cpuTime(points)
	require.InDelta(t, 120, later-uptime, 0.1)
	require.Equal(t, booted, stillBooted)
}

// A version that the software has from the start does not restart it.
func TestVersionsShowOnTheProcesses(t *testing.T) {
	version := func(v string) map[string]string { return map[string]string{"service.version": v} }
	r, clock := changingRig(t,
		onSoftware(datagen.AppPostgreSQL, condition.Effect{Attributes: version("16.1")}),
		onSoftware(datagen.AppPostgreSQL, condition.Effect{From: after(90 * time.Second), Attributes: version("16.2")}),
		onMachine(condition.Effect{From: after(150 * time.Second), Attributes: map[string]string{"os.version": "9.4"}}))
	first := only(t, r.processes(), "/usr/pgsql-16")
	require.Equal(t, "16.1", first.text("service.version"))
	require.Equal(t, "9.3", first.text("os.version"))
	require.True(t, first.start.Before(after(-time.Hour)))
	clock.Advance(time.Minute)
	require.Equal(t, first.pid(), only(t, r.processes(), "/usr/pgsql-16").pid())

	clock.Advance(time.Minute)
	ps := r.processes()
	second := only(t, ps, "/usr/pgsql-16")
	require.Equal(t, "16.2", second.text("service.version"))
	require.NotEqual(t, first.pid(), second.pid())
	nginx := named(ps, "nginx")
	for _, p := range nginx {
		require.Empty(t, p.text("service.version"))
	}

	clock.Advance(time.Minute)
	for _, p := range r.processes() {
		require.Equal(t, "9.4", p.text("os.version"))
	}
	require.Equal(t, "9.3", nginx[0].text("os.version"), "what has been sent does not change")
}

func TestSoftwareThatIsDownFromTheStart(t *testing.T) {
	r, clock := changingRig(t, onSoftware("Redis", condition.Effect{Until: after(30 * time.Second), Absent: true}))
	require.Empty(t, named(r.processes(), "/usr/bin/redis-server"))
	clock.Advance(time.Minute)
	require.Equal(t, after(30*time.Second), only(t, r.processes(), "/usr/bin/redis-server").start)
}

// The metrics of a machine under strain still agree with its processes.
func TestStrainActsThroughTheProcesses(t *testing.T) {
	r, clock := changingRig(t,
		onMachine(condition.Effect{From: after(90 * time.Second), Until: after(150 * time.Second), Latency: 3}),
		onSoftware(datagen.AppNginx, condition.Effect{From: after(210 * time.Second), Rate: 2}))
	var last []embed.MetricPoint
	step := func() (busy, nginx float64) {
		points := r.next()
		clock.Advance(time.Minute)
		if last != nil {
			spent := total(readings(points), reading.cpu) - total(readings(last), reading.cpu)
			busy = value(pointsOf(points, "system.cpu.utilization")[0])
			require.InDelta(t, spent/60/8+kernelShare, busy, 0.002)
			nginx = total(named(readings(points), "nginx: worker"), reading.cpu) - total(named(readings(last), "nginx: worker"), reading.cpu)
		}
		last = points
		return busy, nginx
	}
	step()
	usual, work := step()
	step() // the state is that of the scrape, and the time before it had the other one
	strained, _ := step()
	require.InDelta(t, 3, (strained-kernelShare)/(usual-kernelShare), 1)
	relaxed, _ := step()
	require.InDelta(t, 1, (relaxed-kernelShare)/(usual-kernelShare), 0.4)
	_, more := step()
	require.InDelta(t, 2, more/work, 0.6, "twice the requests are twice the work")
}

// A service host runs on while one of its services restarts.
func TestOneServiceOfAServiceHostRestarts(t *testing.T) {
	s := machineWith("server", "h", []string{"WinRM", "CryptSvc"}, nil)
	clock := clockwork.NewFakeClockAt(bootTime)
	down := func(name string, from time.Duration) condition.Effect {
		return onSoftware(name, condition.Effect{From: after(from), Until: after(from + time.Second), Absent: true})
	}
	set := condition.NewSet(zap.NewNop(), clock, []condition.Effect{down("WinRM", 10*time.Second), down("WinRM", 70*time.Second), down("CryptSvc", 70*time.Second)})
	r := newRig(t, environmentOf(s), s, func(c *Config) {
		c.Rate, c.Hook = time.Minute, set.Hook(datagen.Endpoint{MachineID: "system/h"})
	})
	r.machine.now = clock.Now
	first := only(t, r.processes(), "svchost.exe")
	clock.Advance(time.Minute)
	require.Equal(t, first.pid(), only(t, r.processes(), "svchost.exe").pid())
	clock.Advance(time.Minute)
	require.Equal(t, after(71*time.Second), only(t, r.processes(), "svchost.exe").start, "both of them did")
}

// An instance can start after things have happened. It shows what one that was
// there all the time does.
func TestAnInstanceStartsAfterChanges(t *testing.T) {
	const redis = "/usr/bin/redis-server"
	down := func(from time.Duration) condition.Effect {
		return condition.Effect{From: after(from), Until: after(from + time.Minute), Absent: true}
	}
	for name, tc := range map[string]struct {
		effects       []condition.Effect
		booted, redis time.Duration // zero for Redis when it is not known
	}{
		"reboot":                        {[]condition.Effect{onMachine(down(-3 * time.Hour))}, -179 * time.Minute, 0},
		"reboot, then a program":        {[]condition.Effect{onMachine(down(-3 * time.Hour)), onSoftware("Redis", down(-time.Hour))}, -179 * time.Minute, -59 * time.Minute},
		"program, then a reboot":        {[]condition.Effect{onSoftware("Redis", down(-3*time.Hour)), onMachine(down(-time.Hour))}, -59 * time.Minute, 0},
		"program":                       {[]condition.Effect{onSoftware("Redis", down(-time.Hour))}, -30 * 24 * time.Hour, -59 * time.Minute},
		"program, before the launch":    {[]condition.Effect{onSoftware("Redis", down(-100*24*time.Hour))}, time.Minute - 100*24*time.Hour, time.Minute - 100*24*time.Hour},
		"program twice, and is patched": {[]condition.Effect{onSoftware("Redis", down(-3*time.Hour)), onSoftware("Redis", down(-time.Hour)), onSoftware("Redis", condition.Effect{From: after(-time.Hour), Attributes: map[string]string{"service.version": "7.2.5"}})}, -30 * 24 * time.Hour, -59 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			r, clock := changingRig(t, tc.effects...)
			points := r.next()
			uptime, booted := cpuTime(points)
			require.InDelta(t, bootTime.Sub(booted).Seconds(), uptime, 0.1)
			require.Equal(t, after(tc.booted), booted)
			for _, p := range readings(points) {
				require.False(t, p.start.Before(booted), "%s started before the boot", p.name())
				require.False(t, p.start.After(clock.Now()), "%s starts in the future", p.name())
			}
			server := only(t, readings(points), redis)
			if tc.redis != 0 {
				require.Equal(t, after(tc.redis), server.start)
			}
			require.Positive(t, server.cpu())
			require.LessOrEqual(t, server.cpu(), 8*bootTime.Sub(server.start).Seconds())

			clock.Advance(time.Minute)
			next := r.next()
			later, still := cpuTime(next)
			require.Equal(t, booted, still)
			require.InDelta(t, 60, later-uptime, 0.1)
			require.Equal(t, pids(readings(points)), pids(readings(next)))
		})
	}
}

// Process 1 takes over what the System Resource Controller of AIX has started, once that
// ends. An instance that starts later shows the same.
func TestAControllerRestartsWithoutItsPrograms(t *testing.T) {
	down := func(name string, from time.Duration) condition.Effect {
		return onSoftware(name, condition.Effect{From: after(from), Until: after(from + time.Minute), Absent: true})
	}
	for name, begin := range map[string]time.Duration{"there all along": -3 * time.Hour, "starts later": 0} {
		t.Run(name, func(t *testing.T) {
			s := machineWith("aix", "h", []string{"srcmstr", "syslogd", "inetd"}, nil)
			clock := clockwork.NewFakeClockAt(after(begin))
			set := condition.NewSet(zap.NewNop(), clock, []condition.Effect{down("srcmstr", -2*time.Hour), down("inetd", -time.Hour)})
			r := newRig(t, environmentOf(s), s, func(c *Config) {
				c.Rate, c.Hook = time.Minute, set.Hook(datagen.Endpoint{MachineID: "system/h"})
			})
			r.machine.now = clock.Now
			r.checkIDs(false)
			clock.Advance(-begin)
			ps := r.checkIDs(false)
			require.EqualValues(t, 1, only(t, ps, "syslogd").resource["process.parent_pid"], "the new one has not started it")
			require.Equal(t, only(t, ps, "srcmstr").pid(), only(t, ps, "inetd").resource["process.parent_pid"])
		})
	}
}

// loadedRig is a Windows Server that sends 1000 records per second of a generator,
// with the effects on it.
func loadedRig(t *testing.T, generator string, services, apps []string, effects ...condition.Effect) (*rig, *clockwork.FakeClock) {
	t.Helper()
	s := machineWith("server", "h", services, apps)
	env := environmentOf(s)
	bind(env, s, generator, "", 1000)
	clock := clockwork.NewFakeClockAt(bootTime)
	effects = append(effects, condition.Effect{Target: datagen.Endpoint{MachineID: "system/none"}})
	r := newRig(t, env, s, func(c *Config) {
		c.Rate = time.Minute
		c.Hook = condition.NewSet(zap.NewNop(), clock, effects).Hook(datagen.Endpoint{MachineID: "system/h"})
	})
	r.machine.now = clock.Now
	return r, clock
}

// A rate of the whole machine counts once for each program, however many services
// share it, and also for a program that is no service or application.
func TestTheRateOfAMachineCountsOnce(t *testing.T) {
	events := func(program string, services []string, effects ...condition.Effect) float64 {
		r, _ := loadedRig(t, "wel", services, nil, effects...)
		r.next()
		for _, s := range r.machine.software {
			if slices.Contains(s.members, program) {
				return s.events(r.machine.state.Rate)
			}
		}
		require.Fail(t, "no such program", program)
		return 0
	}
	double := onMachine(condition.Effect{From: bootTime, Rate: 2})
	for _, services := range [][]string{nil, {"EventLog"}, {"EventLog", "AudioSrv"}} {
		require.InDelta(t, 1000, events("EventLog", services), 1e-6)
		require.InDelta(t, 2000, events("EventLog", services, double), 1e-6, "%v", services)
		require.InDelta(t, 2000, events("otelcol-contrib", services, double), 1e-6, "%v", services)
	}
	both := []string{"EventLog", "AudioSrv"}
	require.InDelta(t, 6000, events("EventLog", both, double, onSoftware("EventLog", condition.Effect{From: bootTime, Rate: 3})), 1e-6)
	require.InDelta(t, 2000, events("EventLog", both, double, onSoftware("AudioSrv", condition.Effect{From: bootTime, Rate: 3})), 1e-6,
		"another service has no part in the work")
}

func TestAttributesEndWithTheirEffect(t *testing.T) {
	r, clock := changingRig(t, onMachine(condition.Effect{From: bootTime, Until: after(30 * time.Second), Attributes: map[string]string{"maintenance": "yes"}}))
	for _, want := range []any{"yes", nil} {
		points := pointsOf(r.next(), "process.cpu.time")
		require.NotEmpty(t, points)
		for _, p := range points {
			require.Equal(t, want, p.Metadata.Resource["maintenance"])
		}
		clock.Advance(time.Minute)
	}
}

// On a server without a runtime, IIS is what a deploy restarts, so it does the work too.
func TestIISDoesTheWorkOfAServerWithoutARuntime(t *testing.T) {
	r, _ := loadedRig(t, "json", nil, []string{"Internet Information Services"})
	r.next()
	for _, s := range r.machine.software {
		if slices.Contains(s.members, "W3SVC") {
			require.InDelta(t, 1000, s.events(1), 1e-6)
			return
		}
	}
	require.Fail(t, "IIS does not run")
}

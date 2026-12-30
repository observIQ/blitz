package hostmetrics

import (
	"maps"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/observiq/blitz/internal/datagen"
)

// scrapedSystems are the systems that the process scraper supports.
func scrapedSystems() []datagen.OSType {
	return slices.DeleteFunc(datagen.OSTypes(), func(os datagen.OSType) bool { return catalogFor(os) == nil })
}

// busyRig is a machine that runs every program of its catalog, with as many database
// connections as the server allows.
func busyRig(t *testing.T, o datagen.OSInfo, arch datagen.Arch, cores int, seed int64) *rig {
	t.Helper()
	c := catalogFor(o.Type)
	s := machineWith("ubuntu", "h", slices.Concat(slices.Sorted(maps.Keys(c.programs)), slices.Sorted(maps.Keys(c.groups))), nil)
	s.OSInfo, s.Arch, s.CPUCores = o, arch, cores
	env := environmentOf(s)
	bind(env, s, "postgres", datagen.AppPostgreSQL, 10000)
	return newRig(t, env, s, func(c *Config) { c.Seed = seed })
}

// restart ends a program and starts it again.
func (r *rig) restart(program string) {
	r.machine.setState(program, softwareState{Stopped: true})
	r.next()
	r.machine.setState(program, softwareState{})
}

// idsOf returns the lowest and the highest process ID that a system gives to a program,
// apart from process 1, and what all of them are a multiple of.
//   - Linux: RESERVED_PIDS and pid_idr_init in kernel/pid.c, PID_MAX_LIMIT in
//     linux/threads.h, and 50-pid-max.conf of systemd 243. The threads of the kernel have
//     the first ones.
//   - FreeBSD and macOS: PID_MAX in sys/proc.h and sys/proc_internal.h. The kernel of
//     FreeBSD has the first ones, and macOS begins again at 100.
//   - Windows: 0 is the idle process and 4 the system.
//   - AIX: 26 bits, of which the last is only set in process 1.
func idsOf(s *datagen.SystemIdentity) (lowest, highest, multiple int64) {
	switch s.OSInfo.Type {
	case datagen.OSWindows:
		return 8, 1<<26 - 4, 4
	case datagen.OSAIX:
		return 2, 1<<26 - 2, 2
	case datagen.OSFreeBSD, datagen.OSMacOS:
		return 100, 99998, 1
	}
	perCore := max(32768, 1024*int64(s.CPUCores))
	switch {
	case s.Arch == datagen.ArchARM32 || s.Arch == datagen.ArchPPC32 || s.Arch == datagen.ArchX86:
		return 300, 32767, 1
	case s.OSInfo.Type == datagen.OSXenDom0 || s.OSInfo.Type == datagen.OSNutanixAHV,
		isRedHat(s.OSInfo.Name) && strings.HasPrefix(s.OSInfo.Version+".", "8."):
		return 300, min(perCore, 1<<22) - 1, 1
	}
	return 300, 1<<22 - 1, 1
}

// checkIDs checks the IDs and the parents of all processes of a scrape. begunAgain is
// whether the system may have used up its IDs, so that a child can have a lower one than
// its parent.
func (r *rig) checkIDs(begunAgain bool) []reading {
	t := r.t
	t.Helper()
	ps := r.processes()
	require.Len(t, ps, r.machine.count(), "two processes have the same ID")
	byID := map[int64]reading{}
	for _, p := range ps {
		byID[p.pid()] = p
	}
	s := r.machine.host.id
	windows := s.OSInfo.Type == datagen.OSWindows
	lowest, highest, multiple := idsOf(s)
	for i, p := range ps {
		id, parent := p.pid(), p.resource["process.parent_pid"].(int64)
		if i == 0 && !windows {
			require.EqualValues(t, 1, id, p.name())
			require.Zero(t, parent, p.name())
			continue
		}
		require.GreaterOrEqual(t, id, lowest, "%s has an ID that the system keeps", p.name())
		require.LessOrEqual(t, id, highest, p.name())
		require.Zero(t, id%multiple, p.name())
		require.NotEqual(t, id, parent, "%s is its own parent", p.name())
		if !begunAgain {
			require.Less(t, parent, id, "%s is older than its parent", p.name())
		}
		starter, listed := byID[parent]
		switch name := p.name(); {
		case windows && name == "smss.exe":
			require.EqualValues(t, 4, parent)
		case windows && slices.Contains([]string{"csrss.exe", "wininit.exe", "winlogon.exe"}, name):
			require.False(t, listed, "the parent of %s has ended, and is not %s", name, starter.name())
			require.GreaterOrEqual(t, parent, lowest, name)
			require.Zero(t, parent%multiple, name)
		default:
			require.True(t, listed, "%s has the parent %d, which is not there", name, parent)
			require.False(t, p.start.Before(starter.start), "%s started before its parent %s", name, starter.name())
		}
	}
	return ps
}

// TestProcessIDs pins the rules that the process IDs of a real system follow, on every
// system and release, with everything that can run there, through restarts and reboots.
func TestProcessIDs(t *testing.T) {
	for _, os := range scrapedSystems() {
		t.Run(string(os), func(t *testing.T) {
			t.Parallel()
			ran := map[string]bool{}
			for seed := range int64(40) {
				o := datagen.GenerateOSInfo(rand.New(rand.NewSource(seed)), os, datagen.RoleServer)
				r := busyRig(t, o, datagen.ArchAMD64, 4, seed)
				for _, s := range r.machine.software {
					ran[s.members[0]] = ran[s.members[0]] || len(s.build()) > 0
				}
				r.checkIDs(false)
				for boot := range 12 {
					r.machine.reboot(bootTime.Add(-time.Duration(boot)*time.Hour), time.Second)
					r.checkIDs(false)
				}
				for i := range 4 {
					s := r.machine.software[(int(seed)+i*7)%len(r.machine.software)]
					for _, name := range s.members {
						r.restart(name)
					}
					r.checkIDs(false)
				}
			}
			for name := range catalogFor(os).programs {
				if name == datagen.AppSamba && os != datagen.OSLinux {
					continue // the hypervisors have no release that it runs on
				}
				if name == "sshd" && os == datagen.OSOpenStackKVM {
					continue // these hosts run Ubuntu, which starts it for a connection
				}
				require.True(t, ran[name], "%s had no process on any release", name)
			}
		})
	}
}

// TestProcessIDsBeginAgain pins what happens when a system has used up its IDs: it goes on
// from the start, and leaves out those that are in use.
func TestProcessIDsBeginAgain(t *testing.T) {
	for _, os := range scrapedSystems() {
		for _, arch := range []datagen.Arch{datagen.ArchAMD64, datagen.ArchARM32} {
			t.Run(string(os)+" "+string(arch), func(t *testing.T) {
				t.Parallel()
				o := datagen.GenerateOSInfo(rand.New(rand.NewSource(1)), os, datagen.RoleServer)
				r := busyRig(t, o, arch, 4, 1)
				lowest, highest, multiple := idsOf(r.machine.host.id)
				r.next()
				for boot := range 5 {
					r.machine.reboot(bootTime.Add(-time.Duration(boot)*time.Hour), time.Second)
					r.machine.pid = highest - 60*multiple
					for range 4 {
						for _, s := range r.machine.software[1:] {
							for _, name := range s.members {
								r.restart(name)
							}
							r.checkIDs(true)
						}
					}
					require.Less(t, r.machine.pid, highest-60*multiple, "it has begun again")
					require.GreaterOrEqual(t, r.machine.pid, lowest)
				}
			})
		}
	}
}

// TestProcessIDsOfTheLargestMachine pins that the workers of a web server on as many
// processors as a machine can have get IDs of their own, although they and what ran before
// them take more than there are.
func TestProcessIDsOfTheLargestMachine(t *testing.T) {
	for name, arch := range map[string]datagen.Arch{"freebsd": datagen.ArchAMD64, "debian": datagen.ArchARM32, "ubuntu": datagen.ArchAMD64} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := busyRig(t, releases[name], arch, 8192, 1)
			require.Greater(t, len(r.checkIDs(true)), 8192)
			for range 3 {
				r.restart(datagen.AppPostgreSQL)
				r.restart(datagen.AppNginx)
				r.checkIDs(true)
			}
		})
	}
}

// TestProgramsOutliveTheirController pins that process 1 takes over what the System
// Resource Controller of AIX has started when that ends, as Unix does. What was sent before
// does not change.
func TestProgramsOutliveTheirController(t *testing.T) {
	s := machineWith("aix", "h", []string{"srcmstr", "syslogd"}, nil)
	r := newRig(t, environmentOf(s), s)
	parent := func(p reading) int64 { return p.resource["process.parent_pid"].(int64) }
	first := r.checkIDs(false)
	before := only(t, first, "syslogd")
	require.Equal(t, only(t, first, "srcmstr").pid(), parent(before))

	r.machine.setState("srcmstr", softwareState{Stopped: true})
	left := only(t, r.checkIDs(false), "syslogd")
	require.Equal(t, before.pid(), left.pid())
	require.EqualValues(t, 1, parent(left))
	require.NotEqualValues(t, 1, parent(before))

	r.machine.setState("srcmstr", softwareState{})
	require.EqualValues(t, 1, parent(only(t, r.checkIDs(false), "syslogd")), "the new one has not started it")
	r.restart("syslogd")
	again := r.checkIDs(false)
	require.Equal(t, only(t, again, "srcmstr").pid(), parent(only(t, again, "syslogd")))
}

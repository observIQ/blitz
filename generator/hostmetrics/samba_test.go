package hostmetrics

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/observiq/blitz/internal/datagen"
)

// sambaRecording is what a real controller of a release showed.
type sambaRecording struct {
	directory string            // of the programs
	prefix    string            // of the titles of the tasks
	untitled  bool              // the tasks keep the command line of the samba program
	kdc       []string          // which serve Kerberos
	scanner   bool              // there is a task ft_scanner
	smbd      map[string]string // the command lines of its children, by name
	winbindd  map[string]string
	partial   bool   // neither descriptors nor disk traffic
	ssh       string // the unit of the OpenSSH server
	onDemand  bool   // which has no process without a connection
	// The number of processes, and their descriptors and resident memory in MiB in
	// total. Not given for the oldest recordings.
	processes, files int
	residentMiB      float64
}

const sambaOptions = " -D --option=server role check:inhibit=yes --foreground"

// sambaRecordings has the recordings by the release of the machine.
func sambaRecordings() map[string]sambaRecording {
	workers := []string{"kdc(0)", "kdc(1)", "kdc(2)", "kdc(3)"}
	const smbd, winbindd = "/usr/sbin/smbd" + sambaOptions, "/usr/sbin/winbindd" + sambaOptions
	bookworm := sambaRecording{
		directory: "/usr/sbin/", prefix: "samba: ", kdc: workers, ssh: "ssh",
		smbd:     map[string]string{"smbd-notifyd": smbd, "cleanupd": smbd},
		winbindd: map[string]string{"winbindd": "winbindd: domain child [CORP]"},
	}
	bullseye := bookworm
	bullseye.smbd = map[string]string{"smbd-notifyd": smbd, "cleanupd": smbd, "lpqd": smbd}
	jammy := bookworm
	jammy.smbd = map[string]string{
		"smbd-notifyd": smbd, "cleanupd": smbd,
		"samba-bgqd": "/usr/lib/x86_64-linux-gnu/samba/samba-bgqd --ready-signal-fd=46 --parent-watch-fd=12 --debuglevel=0 -F",
	}
	jammy.winbindd = map[string]string{"winbindd": "winbindd: domain child [CORP]", "winbindd ": "winbindd: idmap child"}
	trixie := bookworm
	trixie.smbd = map[string]string{"smbd-notifyd": "smbd: notifyd .", "smbd-cleanupd": "smbd: cleanupd "}
	trixie.winbindd = map[string]string{"wb[CORP]": "winbindd: domain child [CORP]"}
	trixie.processes, trixie.files, trixie.residentMiB = 58, 1161, 2056.5
	resolute := trixie
	resolute.scanner, resolute.onDemand = true, true
	resolute.processes, resolute.files, resolute.residentMiB = 60, 1212, 2131.5

	el94 := sambaRecording{
		directory: "/usr/sbin/", untitled: true, partial: true, kdc: []string{"krb5kdc"}, ssh: "sshd",
		smbd:     map[string]string{"smbd-notifyd": smbd, "smbd-cleanupd": smbd},
		winbindd: map[string]string{"wb[CORP]": winbindd, "wb-idmap": winbindd},
	}
	el9 := sambaRecording{
		directory: "/usr/sbin/", scanner: true, kdc: []string{"krb5kdc"}, ssh: "sshd",
		smbd:      map[string]string{"smbd-notifyd": "notifyd", "smbd-cleanupd": "cleanupd"},
		winbindd:  map[string]string{"wb[CORP]": "domain child [CORP]", "wb-idmap": "idmap child"},
		processes: 55, files: 1099, residentMiB: 1960.4,
	}
	el10 := el9
	el10.residentMiB = 1943.2
	fedora := el9
	fedora.directory, fedora.files, fedora.residentMiB = "/usr/bin/", 1067, 2020.4

	return map[string]sambaRecording{
		"Debian GNU/Linux 11": bullseye, "Debian GNU/Linux 12": bookworm, "Debian GNU/Linux 13": trixie,
		"Ubuntu 22.04.5": jammy, "Ubuntu 26.04": resolute, "Ubuntu 26.04.1": resolute,
		"Red Hat Enterprise Linux 9.4": el94,
		"Red Hat Enterprise Linux 9.9": el9, "Rocky Linux 9.9": el9, "AlmaLinux 9.9": el9,
		"Red Hat Enterprise Linux 10.3": el10, "Rocky Linux 10.3": el10, "AlmaLinux 10.3": el10,
		"Fedora Linux 45": fedora,
	}
}

// sambaMachine returns a machine of a release with what a controller runs there.
func sambaMachine(rel datagen.SambaRelease, recorded sambaRecording) *datagen.SystemIdentity {
	time, _ := datagen.ProgramOf(datagen.OSInfo{Name: rel.OSName}, datagen.ArchAMD64, datagen.ProgramTime)
	s := machineWith("debian", "DC01", []string{rel.Unit, time.Unit, recorded.ssh}, []string{datagen.AppSamba})
	if recorded.onDemand {
		s.Services[2].StartType = datagen.StartManual
	}
	s.OSInfo = datagen.OSInfo{Type: datagen.OSLinux, Name: rel.OSName, Version: rel.OSVersion}
	s.Role = datagen.RoleDC
	return s
}

// ofName returns the processes with a name.
func ofName(ps []reading, name string) []reading {
	return slices.DeleteFunc(slices.Clone(ps), func(p reading) bool { return p.name() != name })
}

// TestSambaProcesses pins what a controller of every release runs, each process started
// by the right one. What differs between the releases is as recorded.
func TestSambaProcesses(t *testing.T) {
	workers := func(task string) []string {
		return []string{task + "(0)", task + "(1)", task + "(2)", task + "(3)"}
	}
	recordings := sambaRecordings()
	require.Len(t, datagen.SambaReleases(), len(recordings))
	for _, rel := range datagen.SambaReleases() {
		t.Run(rel.OSName+" "+rel.OSVersion, func(t *testing.T) {
			want, ok := recordings[rel.OSName+" "+rel.OSVersion]
			require.True(t, ok)
			s := sambaMachine(rel, want)
			env := environmentOf(s)
			env.Domain = &datagen.DomainIdentity{NetBIOSName: "CORP"}
			r := newRig(t, env, s)
			ps := r.checkIDs(false)

			byPID := map[any]reading{}
			var samba []reading
			for _, p := range ps {
				byPID[p.pid()] = p
				if p.resource["process.cgroup"] == "0::/system.slice/"+rel.Unit+".service" {
					samba = append(samba, p)
				}
			}
			one := func(name string) reading {
				t.Helper()
				got := ofName(samba, name)
				require.Len(t, got, 1, name)
				return got[0]
			}
			parentOf := func(p reading) reading { return byPID[p.resource["process.parent_pid"]] }
			command := func(p reading, title string) {
				t.Helper()
				require.Equal(t, want.directory+"samba", p.resource["process.executable.path"])
				title = want.prefix + title
				if want.untitled {
					title = "/usr/sbin/samba --foreground --no-process-group"
				}
				require.Equal(t, title, p.resource["process.command_line"])
			}
			// startedBy goes over the process in between that only waits.
			startedBy := func(p reading) string {
				waiter := parentOf(p)
				require.Equal(t, fmt.Sprintf("tfork(%d)", p.pid()), waiter.name())
				command(waiter, fmt.Sprintf("tfork waiter process(%d)", p.pid()))
				return parentOf(waiter).name()
			}

			require.EqualValues(t, 1, one("samba").resource["process.parent_pid"])
			command(one("samba"), "root process")
			masters := []string{"s3fs", "rpc", "nbt", "wrepl", "ldap", "cldap", "kdc", "drepl", "winbindd", "ntp_signd", "kcc", "dnsupdate", "dns"}
			if want.scanner {
				masters = append(masters, "ft_scanner")
			}
			for _, task := range masters {
				p := one((task + "[master]")[:min(15, len(task)+8)])
				command(p, "task["+task+"] pre-fork master")
				require.Equal(t, "samba", startedBy(p))
			}
			for _, name := range slices.Concat(workers("rpc"), workers("ldap"), want.kdc) {
				p := one(name)
				if name == "krb5kdc" {
					require.Equal(t, "/usr/sbin/krb5kdc -n", p.resource["process.command_line"])
					require.Equal(t, want.directory+"krb5kdc", p.resource["process.executable.path"])
					require.Equal(t, "kdc[master]", startedBy(p))
					continue
				}
				task, worker, _ := strings.Cut(name, "(")
				command(p, "task["+task+"] pre-forked worker("+worker)
				require.Equal(t, task+"[master]", startedBy(p))
			}

			// The two servers, and the processes that each of them starts without a waiter.
			for _, server := range []struct {
				program, task string
				children      map[string]string
			}{{"smbd", "s3fs[master]", want.smbd}, {"winbindd", "winbindd[master", want.winbindd}} {
				path := want.directory + server.program
				mains := slices.DeleteFunc(ofName(samba, server.program), func(p reading) bool {
					return parentOf(p).name() == server.program
				})
				require.Len(t, mains, 1, server.program)
				require.Equal(t, server.task, startedBy(mains[0]))
				require.Equal(t, path, mains[0].resource["process.executable.path"])
				require.Equal(t, path+sambaOptions, mains[0].resource["process.command_line"])
				got := map[string]string{}
				for _, p := range samba {
					if parentOf(p).name() != server.program {
						continue
					}
					name := p.name()
					if got[name] != "" {
						name += " " // the second one of this name
					}
					got[name] = p.text("process.command_line")
					if name != "samba-bgqd" {
						require.Equal(t, path, p.resource["process.executable.path"])
					}
				}
				require.Equal(t, server.children, got)
			}

			waiters := len(masters) + 8 + len(want.kdc) + 2
			require.Len(t, samba, 1+2*waiters+len(want.smbd)+len(want.winbindd), "nothing else is there")
			for _, p := range samba {
				require.Equal(t, "root", p.resource["process.owner"])
				require.LessOrEqual(t, len(p.name()), 15, "the kernel keeps no more")
				_, files := p.values["process.open_file_descriptors"]
				require.Equal(t, want.partial, !files, "what nobody has recorded is missing")
			}
			if want.processes > 0 {
				files, resident := 0, 0.0
				for _, p := range r.machine.catalog.programs[datagen.AppSamba](r.machine.host, load{}) {
					files += p.files
					resident += p.residentMiB
				}
				require.Len(t, samba, want.processes)
				require.Equal(t, want.files, files)
				require.InDelta(t, want.residentMiB, resident, 3, "the values are rounded")
			}

			require.Contains(t, []string{"_chrony", "chrony"}, only(t, ps, "chronyd").resource["process.owner"])
			if want.onDemand {
				require.Empty(t, ofName(ps, "sshd"), "systemd starts it for a connection")
			} else {
				require.Equal(t, "0::/system.slice/"+want.ssh+".service", only(t, ps, "sshd").resource["process.cgroup"])
			}
		})
	}
}

// TestSambaFleet pins that the machines of a Samba domain have processes for all their
// software, apart from what starts on demand.
func TestSambaFleet(t *testing.T) {
	servers := map[int]bool{} // how many OpenSSH servers a controller has
	for seed := range int64(30) {
		seeds := datagen.NewSeedConfig()
		seeds.Shared = seed
		env, err := datagen.GenerateEnvironment(seeds, &datagen.EnvironmentOpts{SystemCount: 20, DomainType: datagen.DomainSamba, DomainName: "corp.example.com"})
		require.NoError(t, err)
		found := 0
		for _, s := range env.Systems {
			if s.Role != datagen.RoleDC {
				continue
			}
			found++
			r := newRig(t, env, s)
			ps := r.processes()
			running := 1
			for _, service := range s.Services {
				require.NotEmpty(t, r.machine.member(service.Name), service.Name)
				if service.StartType == datagen.StartManual {
					running--
				}
			}
			require.LessOrEqual(t, total(ps, func(p reading) float64 { return p.values["process.memory.usage"] }), 0.75*float64(s.MemoryMB)*miB, s.Hostname)
			require.Len(t, ofName(ps, "samba"), 1)
			require.Len(t, ofName(ps, "sshd"), running, s.OSInfo.Description)
			servers[running] = true
		}
		require.Positive(t, found)
	}
	require.Equal(t, map[int]bool{0: true, 1: true}, servers)
}

// TestSambaPathFollowsTheArchitecture pins the directory for libraries, whose name has the
// architecture on Debian and Ubuntu.
func TestSambaPathFollowsTheArchitecture(t *testing.T) {
	releases := datagen.SambaReleases()
	jammy := releases[slices.IndexFunc(releases, func(rel datagen.SambaRelease) bool { return rel.OSVersion == "22.04.5" })]
	for arch, want := range map[datagen.Arch]string{
		datagen.ArchAMD64: "/usr/lib/x86_64-linux-gnu/samba/samba-bgqd",
		datagen.ArchARM64: "/usr/lib/aarch64-linux-gnu/samba/samba-bgqd",
		datagen.ArchS390X: "/usr/lib/s390x-linux-gnu/samba/samba-bgqd",
		"mips":            "/usr/lib/x86_64-linux-gnu/samba/samba-bgqd", // not in the list
	} {
		s := sambaMachine(jammy, sambaRecordings()["Ubuntu 22.04.5"])
		s.Arch = arch
		printing := ofName(newRig(t, environmentOf(s), s).processes(), "samba-bgqd")
		require.Len(t, printing, 1)
		require.Equal(t, want, printing[0].resource["process.executable.path"])
		require.True(t, strings.HasPrefix(printing[0].text("process.command_line"), want+" --ready-signal-fd="), printing[0].text("process.command_line"))
	}
	for _, arch := range []datagen.Arch{datagen.ArchAMD64, datagen.ArchARM32, datagen.ArchARM64, datagen.ArchIA64, datagen.ArchPPC32, datagen.ArchPPC64, datagen.ArchS390X, datagen.ArchX86} {
		require.NotEmpty(t, debianLibraries[arch], arch)
	}
}

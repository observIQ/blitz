package hostmetrics

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/observiq/blitz/internal/datagen"
)

// sambaMachine returns a machine of a release with what a controller runs there.
func sambaMachine(rel datagen.SambaRelease) *datagen.SystemIdentity {
	s := machineWith("debian", "DC01", []string{rel.Unit, rel.TimeUnit, "sshd"}, []string{datagen.AppSamba})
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
	const options = " -D --option=server role check:inhibit=yes --foreground"
	workers := func(task string) []string {
		return []string{task + "(0)", task + "(1)", task + "(2)", task + "(3)"}
	}
	type build struct {
		kdc            []string // which serve Kerberos
		cleanup        string
		winbindd       []string // the children, as they show themselves
		printing       string   // the print queue process
		plain, partial bool
	}
	heimdal := build{kdc: workers("kdc"), cleanup: "cleanupd", winbindd: []string{"winbindd: domain child [CORP]"}}
	jammy := heimdal
	jammy.winbindd, jammy.printing = append(slices.Clone(jammy.winbindd), "winbindd: idmap child"), "samba-bgqd"
	bullseye := heimdal
	bullseye.printing = "lpqd"
	mit := build{kdc: []string{"krb5kdc"}, cleanup: "smbd-cleanupd", winbindd: []string{"wb[CORP]", "wb-idmap"}, plain: true, partial: true}
	fedora := mit
	fedora.partial = false
	builds := map[string]build{"4.13.13": bullseye, "4.15.13": jammy, "4.17.12": heimdal, "4.18.6": mit, "4.19.4": mit, "4.19.9": fedora}
	require.Len(t, datagen.SambaReleases(), len(builds))
	require.Len(t, sambaControllers, len(builds), "one table per release")

	for _, rel := range datagen.SambaReleases() {
		t.Run(rel.OSName+" "+rel.OSVersion, func(t *testing.T) {
			want := builds[rel.Version]
			s := sambaMachine(rel)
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
			// startedBy goes over the process in between that only waits.
			startedBy := func(p reading) string {
				waiter := parentOf(p)
				require.Equal(t, fmt.Sprintf("tfork(%d)", p.pid()), waiter.name())
				if !want.plain {
					require.Equal(t, fmt.Sprintf("samba: tfork waiter process(%d)", p.pid()), waiter.text("process.command_line"))
				}
				return parentOf(waiter).name()
			}
			command := func(p reading, title string) {
				t.Helper()
				require.Equal(t, "/usr/sbin/samba", p.resource["process.executable.path"])
				if want.plain {
					title = "/usr/sbin/samba --foreground --no-process-group"
				}
				require.Equal(t, title, p.resource["process.command_line"])
			}

			require.EqualValues(t, 1, one("samba").resource["process.parent_pid"])
			command(one("samba"), "samba: root process")
			for _, task := range []string{"s3fs", "rpc", "nbt", "wrepl", "ldap", "cldap", "kdc", "drepl", "winbindd", "ntp_signd", "kcc", "dnsupdate", "dns"} {
				p := one((task + "[master]")[:min(15, len(task)+8)])
				command(p, "samba: task["+task+"] pre-fork master")
				require.Equal(t, "samba", startedBy(p))
			}
			for _, name := range slices.Concat(workers("rpc"), workers("ldap"), want.kdc) {
				p := one(name)
				if name == "krb5kdc" {
					require.Equal(t, "/usr/sbin/krb5kdc -n", p.resource["process.command_line"])
					require.Equal(t, "kdc[master]", startedBy(p))
					continue
				}
				task, worker, _ := strings.Cut(name, "(")
				command(p, "samba: task["+task+"] pre-forked worker("+worker)
				require.Equal(t, task+"[master]", startedBy(p))
			}
			require.Equal(t, "s3fs[master]", startedBy(one("smbd")))
			for _, name := range []string{"smbd", "smbd-notifyd", want.cleanup} {
				require.Equal(t, "/usr/sbin/smbd"+options, one(name).resource["process.command_line"])
				require.Equal(t, "/usr/sbin/smbd", one(name).resource["process.executable.path"])
			}
			require.Equal(t, "smbd", parentOf(one(want.cleanup)).name())
			for _, child := range want.winbindd {
				p := named(samba, child)
				require.Len(t, p, 1, child)
				require.Equal(t, "winbindd", parentOf(p[0]).name())
				require.Equal(t, "/usr/sbin/winbindd", p[0].resource["process.executable.path"])
			}
			waiters := 13 + 8 + len(want.kdc) + 2
			others := 1 + 13 + 8 + len(want.kdc) + 4 + len(want.winbindd)
			if want.printing != "" {
				require.Equal(t, "smbd", parentOf(one(want.printing)).name())
				others++
			}
			require.Len(t, samba, others+waiters, "nothing else is there")
			for _, p := range samba {
				require.Equal(t, "root", p.resource["process.owner"])
				require.LessOrEqual(t, len(p.name()), 15, "the kernel keeps no more")
				_, files := p.values["process.open_file_descriptors"]
				require.Equal(t, want.partial, !files, "what nobody has recorded is missing")
			}
			require.Equal(t, rel.TimeAccount, only(t, ps, "chronyd").resource["process.owner"])
		})
	}
}

// TestSambaFleet pins that the machines of a Samba domain have processes for all their
// software.
func TestSambaFleet(t *testing.T) {
	seeds := datagen.NewSeedConfig()
	seeds.Shared = 3
	env, err := datagen.GenerateEnvironment(seeds, &datagen.EnvironmentOpts{SystemCount: 60, DomainType: datagen.DomainSamba, DomainName: "corp.example.com"})
	require.NoError(t, err)
	found := 0
	for _, s := range env.Systems {
		if s.Role != datagen.RoleDC {
			continue
		}
		found++
		r := newRig(t, env, s)
		ps := r.processes()
		for _, service := range s.Services {
			require.NotEmpty(t, r.machine.member(service.Name), service.Name)
		}
		require.LessOrEqual(t, total(ps, func(p reading) float64 { return p.values["process.memory.usage"] }), 0.75*float64(s.MemoryMB)*miB, s.Hostname)
		require.Len(t, ofName(ps, "samba"), 1)
	}
	require.Positive(t, found)
}

// TestSambaPathFollowsTheArchitecture pins the directory for libraries, whose name has the
// architecture on Debian and Ubuntu.
func TestSambaPathFollowsTheArchitecture(t *testing.T) {
	releases := datagen.SambaReleases()
	jammy := releases[slices.IndexFunc(releases, func(rel datagen.SambaRelease) bool { return rel.OSName == "Ubuntu" })]
	for arch, want := range map[datagen.Arch]string{
		datagen.ArchAMD64: "/usr/lib/x86_64-linux-gnu/samba/samba-bgqd",
		datagen.ArchARM64: "/usr/lib/aarch64-linux-gnu/samba/samba-bgqd",
		datagen.ArchS390X: "/usr/lib/s390x-linux-gnu/samba/samba-bgqd",
		"mips":            "/usr/lib/x86_64-linux-gnu/samba/samba-bgqd", // not in the list
	} {
		s := sambaMachine(jammy)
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

package datagen

import (
	"cmp"
	"fmt"
	"io/fs"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

// linuxProgramNames returns every program that a machine with Linux can have.
func linuxProgramNames() (applications, services []string) {
	for _, a := range slices.Concat(linuxServerApps, linuxWorkstationApps) {
		applications = append(applications, a.name)
	}
	services = slices.Concat(linuxServerServices, linuxWorkstationServices, openStackServices, []string{ProgramTime, ProgramSSH, ProgramBus})
	slices.Sort(services)
	return applications, slices.Compact(services)
}

// noBuild are the applications that a processor has on no release. Another one fails the
// tests, and a service cannot be here, since machines get all of theirs.
var noBuild = map[Arch][]string{ArchARM64: {AppSlack}}

// A new release in os_releases.json, or a program without a row for one, fails here.
func TestEveryReleaseHasEveryProgram(t *testing.T) {
	applications, services := linuxProgramNames()
	released := 0
	for _, f := range shippedOSReleases().Families {
		for _, rel := range f.Releases {
			o := OSInfo{Type: f.OS, Name: f.Name, Version: rel.ID}
			withVersion, withUnit := applications, append(slices.Clone(services), AppNginx, AppDocker, AppPostgreSQL)
			switch {
			case f.OS == OSLinux:
				require.NotZero(t, programOf(t, o, ArchAMD64, ProgramJournal).Major(), "systemd of %s %s", f.ID, rel.ID)
			case extendedServerApps[f.OS] == nil:
				continue
			default:
				withVersion, withUnit = nil, nil
				for _, a := range extendedServerApps[f.OS] {
					if a.version == "" {
						withVersion = append(withVersion, a.name)
					}
				}
			}
			for _, arch := range programArchs {
				if !f.runsOn(rel, arch) {
					continue
				}
				on := f.ID + " " + rel.ID + " " + string(arch)
				has := slices.DeleteFunc(slices.Clone(withVersion), func(name string) bool { return slices.Contains(noBuild[arch], name) })
				for _, name := range withVersion {
					_, ok := ProgramOf(o, arch, name)
					require.Equal(t, slices.Contains(has, name), ok, "%s on %s", name, on)
				}
				for _, name := range has {
					p := programOf(t, o, arch, name)
					require.NotEmpty(t, p.Version(), "version of %s on %s", name, on)
					require.NotEmpty(t, p.Path, "path of %s on %s", name, on)
					require.NotEmpty(t, p.Package+p.Compiled, "where %s on %s is from", name, on)
					require.NotEmpty(t, programs().vendors[name], "vendor of %s", name)
				}
				for _, name := range withUnit {
					p := programOf(t, o, arch, name)
					require.NotContains(t, []string{p.Unit, p.Description, p.Path, p.Account}, "", "%s on %s: %+v", name, on, p)
					require.NotEmpty(t, p.Package+p.Compiled, "where %s on %s is from", name, on)
				}
				for _, name := range slices.Concat(has, withUnit) {
					p := programOf(t, o, arch, name)
					require.NotContains(t, p.Path+p.Install+p.Data+p.Config, "{", "%s on %s", name, on)
					for i := range p.Versions[min(1, len(p.Versions)):] {
						require.Positive(t, compareVersions(t, p.Versions[i+1], p.Versions[i]), "%s on %s", name, on)
					}
				}
			}
			released++
		}
	}
	require.Greater(t, released, 40)
}

func programOf(t *testing.T, o OSInfo, arch Arch, name string) Program {
	t.Helper()
	p, ok := ProgramOf(o, arch, name)
	require.True(t, ok, "%s on %s %s %s", name, o.Name, o.Version, arch)
	return p
}

// Every file has a program that machines run.
func TestEveryProgramFileIsUsed(t *testing.T) {
	applications, services := linuxProgramNames()
	names, err := fs.Glob(programFiles, "programs/*.json")
	require.NoError(t, err)
	all := slices.Concat(applications, services)
	slices.Sort(all)
	require.Len(t, names, len(slices.Compact(all)))
}

// The values are those of the release, and not of the newest one.
func TestProgramsAreThoseOfTheRelease(t *testing.T) {
	for _, tc := range []struct {
		system, version, program string
		versions                 string
		path                     string
	}{
		{"Ubuntu", "20.04.6", AppPostgreSQL, "12.2 12.22", "/usr/lib/postgresql/12/bin/postgres"},
		{"Ubuntu", "22.04.5", ProgramJournal, "249.11", "/lib/systemd/systemd-journald"},
		{"Ubuntu", "24.04.4", AppNginx, "1.24.0", "/usr/sbin/nginx"},
		{"Ubuntu", "26.04.1", AppPostgreSQL, "18.3 18.7", "/usr/lib/postgresql/18/bin/postgres"},
		{"Debian GNU/Linux", "12", AppRedis, "7.0.15", "/usr/bin/redis-server"},
		{"Debian GNU/Linux", "12", AppDocker, "20.10.24", "/usr/sbin/dockerd"},
		{"Red Hat Enterprise Linux", "8.10", AppNginx, "1.14.1", "/usr/sbin/nginx"},
		{"Rocky Linux", "8.10", AppPostgreSQL, "10.23", "/usr/bin/postmaster"},
		{"Red Hat Enterprise Linux", "9.4", AppRedis, "6.2.7", "/usr/bin/redis-server"},
		{"AlmaLinux", "9.8", AppPostgreSQL, "13.23", "/usr/bin/postmaster"},
		{"AlmaLinux", "9.9", AppPostgreSQL, "13.23", "/usr/bin/postgres"},
		{"CentOS Linux", "8", AppPostgreSQL, "10.17", "/usr/bin/postmaster"},
		{"CentOS Linux", "8", AppMySQL, "8.0.26", "/usr/libexec/mysqld"},
		{"CentOS Linux", "8", AppDocker, "26.1.0 26.1.1 26.1.2 26.1.3", "/usr/bin/dockerd"},
		{"CentOS Linux", "8", AppOpenJDK, "17.0.1 17.0.2 17.0.3", "/usr/lib/jvm/temurin-17-jdk/bin/java"},
		{"CentOS Linux", "8", AppNginx, "1.14.1", "/usr/sbin/nginx"},
		{"CentOS Linux", "8", AppFirefox, "91.3.0 91.4.0", "/usr/lib64/firefox/firefox"},
		{"CentOS Linux", "8", AppThunderbird, "91.3.0 91.4.0", "/usr/lib64/thunderbird/thunderbird"},
		{"CentOS Linux", "8", AppLibreOffice, "6.4.7.2", "/usr/lib64/libreoffice/program/soffice"},
		{"CentOS Linux", "8", AppGIMP, "2.8.22", "/usr/bin/gimp"},
		{"CentOS Linux", "8", AppSlack, "4.50.143", "/usr/lib/slack/slack"},
		{"CentOS Linux", "8", ProgramBus, "", "/usr/bin/dbus-daemon"},
		{"Fedora Linux", "42", AppNginx, "1.26.3 1.30.1", "/usr/sbin/nginx"},
		{"Fedora Linux", "44", ProgramNetworkManager, "", "/usr/bin/NetworkManager"},
		{"FreeBSD", "14.4-RELEASE", AppPostgreSQL, "16.15 16.16", "/usr/local/bin/postgres"},
		{"OpenBSD", "7.7", AppNginx, "1.26.3", "/usr/local/sbin/nginx"},
		{"Oracle Solaris", "11.4", AppApacheHTTPServer, "2.4.58 2.4.59 2.4.61 2.4.62 2.4.63 2.4.65 2.4.66", "/usr/apache2/2.4/bin/httpd"},
		// Desktop applications. The distribution has the first five, and Slack needs a newer
		// C++ library than the older releases have.
		{"Ubuntu", "22.04.5", AppGIMP, "2.10.30", "/usr/bin/gimp"},
		{"Debian GNU/Linux", "13", AppThunderbird, "140.12.0 153.9.0", "/usr/lib/thunderbird/thunderbird"},
		{"Red Hat Enterprise Linux", "9.4", AppLibreOffice, "7.1.8.1", "/usr/lib64/libreoffice/program/soffice"},
		{"Fedora Linux", "44", AppFirefox, "150.0 162.0.2", "/usr/lib64/firefox/firefox"},
		{"Rocky Linux", "10.1", AppVLC, "3.0.23", "/usr/bin/vlc"},
		{"Ubuntu", "20.04.6", AppSlack, "4.50.143", "/usr/lib/slack/slack"},
		{"Debian GNU/Linux", "11", AppSlack, "4.50.143", "/usr/lib/slack/slack"},
		{"Rocky Linux", "8.10", AppSlack, "4.50.143", "/usr/lib/slack/slack"},
		{"Rocky Linux", "9.9", AppSlack, "4.53.292 4.53.304", "/usr/lib/slack/slack"},
		// The message bus.
		{"Ubuntu", "26.04.1", ProgramBus, "", "/usr/bin/dbus-daemon"},
		{"Ubuntu", "26.10", ProgramBus, "", "/usr/bin/dbus-broker-launch"},
		{"AlmaLinux", "8.10", ProgramBus, "", "/usr/bin/dbus-daemon"},
		{"AlmaLinux", "9.6", ProgramBus, "", "/usr/bin/dbus-broker-launch"},
		// One that is not in the data counts as the newest with the same major version, or
		// as the newest of its system.
		{"Rocky Linux", "9.4", AppPostgreSQL, "13.23", "/usr/bin/postgres"},
		{"Ubuntu", "24.10", AppNginx, "1.24.0", "/usr/sbin/nginx"},
		{"Ubuntu", "99.04", AppNginx, "1.28.3", "/usr/sbin/nginx"},
		{"Ubuntu", "", AppNginx, "1.28.3", "/usr/sbin/nginx"},
		{"Amazon Linux", "2023", AppNginx, "1.26.3", "/usr/sbin/nginx"},
		{"XCP-ng", "8.3", ProgramJournal, "239", "/usr/lib/systemd/systemd-journald"},
	} {
		p := programOf(t, OSInfo{Name: tc.system, Version: tc.version}, ArchAMD64, tc.program)
		require.Equal(t, tc.versions, strings.Join(p.Versions, " "), "%s on %s %s", tc.program, tc.system, tc.version)
		require.Equal(t, tc.path, p.Path, "%s on %s %s", tc.program, tc.system, tc.version)
	}
	_, ok := ProgramOf(OSInfo{Type: OSWindows, Name: "Windows Server 2025"}, ArchAMD64, AppNginx)
	require.False(t, ok)
	_, ok = ProgramOf(OSInfo{Type: OSSolaris, Name: "Oracle Solaris", Version: "11.4"}, ArchAMD64, AppNginx)
	require.False(t, ok)
}

// What is different on arm64. The version is the last one, and no version stands for a
// program that machines cannot have.
func TestProgramsOnARM64(t *testing.T) {
	for _, tc := range []struct {
		system, version, program string
		last, install            string
		compiled                 bool
	}{
		{"Ubuntu", "26.04.1", AppSlack, "", "", false},
		{"Fedora Linux", "45", AppSlack, "", "", false},
		{"Ubuntu", "26.04.1", AppThunderbird, "161.0", "/snap/thunderbird/current", false},
		{"Ubuntu", "22.04.5", AppThunderbird, "140.7.1", "/usr/lib/thunderbird", false},
		{"Debian GNU/Linux", "11", AppMySQL, "8.4.0", "", true},
		{"Debian GNU/Linux", "13", AppMySQL, "8.4.13", "", true},
		{"CentOS Linux", "8", AppLibreOffice, "26.8.4.1", "/var/lib/flatpak/app/org.libreoffice.LibreOffice", false},
		{"CentOS Linux", "8", AppFirefox, "91.4.0", "/usr/lib64/firefox", false},
		{"Ubuntu", "26.04.1", AppMySQL, "8.4.13.1", "", false},
		{"OpenBSD", "8.0", AppNginx, "1.30.9", "", true},
		{"OpenBSD", "7.9", AppPostgreSQL, "18.6", "", true},
		{"FreeBSD", "15.2-RELEASE", AppNginx, "1.30.9", "", false},
		{"Red Hat Enterprise Linux", "8.10", AppVLC, "3.0.24", "", false},
		{"Debian GNU/Linux", "13", AppOpenJDK, "17.0.21.1", "/usr/lib/jvm/temurin-17-jdk-arm64", false},
	} {
		p, ok := ProgramOf(OSInfo{Name: tc.system, Version: tc.version}, ArchARM64, tc.program)
		on := tc.program + " on " + tc.system + " " + tc.version
		require.Equal(t, tc.last != "", ok, on)
		if ok {
			require.Equal(t, tc.last, p.Versions[len(p.Versions)-1], on)
			require.Equal(t, tc.install, p.Install, on)
			require.Equal(t, tc.compiled, p.Compiled != "", on)
			require.Equal(t, tc.compiled, p.Package == "", on)
		}
	}
}

// A machine has what a machine with another processor has for the same seed, except for what
// has no build for its own.
func TestApplicationsFitTheProcessor(t *testing.T) {
	o := OSInfo{Type: OSLinux, Name: "Debian GNU/Linux", Version: "13"}
	left := 0
	for _, role := range []SystemRole{RoleServer, RoleWorkstation} {
		for seed := range int64(50) {
			installed := func(arch Arch) (out []string) {
				for _, a := range GenerateApplicationsForSystem(rand.New(rand.NewSource(seed)), o, arch, role, "h", nil) {
					out = append(out, a.Name+" "+a.Version+" "+a.InstallDate)
				}
				return out
			}
			amd := installed(ArchAMD64)
			want := slices.DeleteFunc(slices.Clone(amd), func(a string) bool { return strings.HasPrefix(a, AppSlack+" ") })
			require.Equal(t, want, installed(ArchARM64), "%s, seed %d", role, seed)
			left += len(amd) - len(want)
		}
	}
	require.Positive(t, left)
}

// Every machine has only programs that have a build for its release and processor.
func TestMachinesHaveNoProgramWithoutABuild(t *testing.T) {
	seen := map[Arch]int{}
	desktop := HostRequirement{OS: OSLinux, Roles: []SystemRole{RoleWorkstation}}
	eachSystem(t, EnvironmentOpts{RequiredHosts: slices.Repeat([]HostRequirement{desktop}, 20)}, func(s *SystemIdentity) {
		for _, a := range s.Applications {
			if programs().vendors[a.Name] == "" || s.OSInfo.Type == OSWindows || s.OSInfo.Type == OSMacOS {
				continue
			}
			p, ok := ProgramOf(s.OSInfo, s.Arch, a.Name)
			require.True(t, ok, "%s on %s %s", a.Name, s.OSInfo.Description, s.Arch)
			require.Contains(t, p.Versions, a.Version)
			require.Equal(t, cmp.Or(p.Install, p.Path), a.InstallPath)
			seen[s.Arch]++
		}
	})
	for _, arch := range programArchs {
		require.Positive(t, seen[arch], arch)
	}
}

// A host that has to run a program gets a processor that the program has a build for.
func TestARequiredProgramFindsAHost(t *testing.T) {
	req := HostRequirement{OS: OSLinux, Roles: []SystemRole{RoleWorkstation}, Applications: []string{AppSlack}}
	other := HostRequirement{OS: OSLinux, Roles: []SystemRole{RoleWorkstation}, Applications: []string{AppFirefox}}
	archs := map[Arch]int{}
	for seed := range int64(60) {
		seeds := NewSeedConfig()
		seeds.Shared = seed
		env, err := GenerateEnvironment(seeds, &EnvironmentOpts{SystemCount: 1, RequiredHosts: []HostRequirement{req, other}})
		require.NoError(t, err)
		s := env.SystemFor("k", 0, req)
		require.NotNil(t, s, "seed %d", seed)
		require.True(t, s.runs(AppSlack), "seed %d", seed)
		require.Equal(t, ArchAMD64, s.Arch, "seed %d", seed)
		archs[env.SystemFor("k", 0, other).Arch]++
	}
	require.Positive(t, archs[ArchARM64], "the others keep their processor")
}

// The same goes for a machine of a listed release.
func TestARequiredProgramOnAListedRelease(t *testing.T) {
	entries, err := parseOSMix([]OSShare{{OS: "centos", Version: "8"}}, 1)
	require.NoError(t, err)
	for app, want := range map[string]Arch{AppSlack: ArchAMD64, AppFirefox: ArchARM64} {
		q := osQuery{os: OSLinux, role: RoleWorkstation, listed: entries[0], apps: []string{app}}
		require.Equal(t, want, osPolicy{}.fitArch(q, ArchARM64), app)
	}
}

// A caller cannot change what the next one gets.
func TestProgramOfReturnsACopy(t *testing.T) {
	o := OSInfo{Name: "Ubuntu", Version: "26.04"}
	p := programOf(t, o, ArchAMD64, AppMySQL)
	p.Versions[0] = "0"
	require.Equal(t, "8.4.8", programOf(t, o, ArchAMD64, AppMySQL).Version())
}

// The web server of FreeBSD is a service too.
func TestFreeBSDRunsNginx(t *testing.T) {
	o := OSInfo{Type: OSFreeBSD, Name: "FreeBSD", Version: "15.2-RELEASE"}
	found := 0
	for seed := range int64(20) {
		for _, v := range GenerateServicesForSystem(rand.New(rand.NewSource(seed)), o, RoleServer, "h") {
			if v.Name == AppNginx {
				found++
				require.Equal(t, &ServiceIdentity{
					Name: "nginx", DisplayName: "nginx web server", BinaryPath: "/usr/local/sbin/nginx", StartType: StartAutomatic, Account: "www", SystemRef: "h",
				}, v)
			}
		}
	}
	require.Positive(t, found)
}

// programsIn reads files with the given rows, one file for each.
func programsIn(t *testing.T, contents ...string) (*programTable, error) {
	t.Helper()
	files := fstest.MapFS{"programs/README": {Data: []byte("no program")}}
	for i, data := range contents {
		files[fmt.Sprintf("programs/%d.json", i)] = &fstest.MapFile{Data: []byte(data)}
	}
	return readPrograms(files, shippedOSReleases())
}

func TestTheRowForTheFewestReleasesWins(t *testing.T) {
	table, err := programsIn(t, `{"name": "x", "vendor": "X Inc.", "rows": [
		{"for": ["redhat_family 9.4-9.6"], "account": "range", "sources": ["s"]},
		{"for": ["redhat_family"], "unit": "family", "path": "/{major}/{arch}", "description": "family", "account": "family", "sources": ["s"]},
		{"for": ["fedora"], "unit": "fedora", "sources": ["s"]},
		{"for": ["redhat_family 9"], "package": "p", "versions": ["9.1", "9.2"], "description": "nine", "sources": ["s"]},
		{"for": ["redhat_family 9.6"], "compiled": "c", "versions": ["9.6"], "sources": ["s"]},
		{"for": ["rhel 9.6"], "description": "rhel", "sources": ["s"]},
		{"for": ["ubuntu 22.10+", "debian 11-12"], "unit": "late", "on_demand": true, "sources": ["s"]},
		{"for": ["redhat_family 9"], "arch": "arm64", "unit": "arm", "compiled": "a", "sources": ["s"]},
		{"for": ["rocky"], "arch": "arm64", "missing": "m", "sources": ["s"]},
		{"for": ["rocky 9.6"], "arch": "arm64", "package": "q", "sources": ["s"]},
		{"for": ["debian"], "arch": "amd64", "unit": "amd", "sources": ["s"]}
	]}`)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"x": "X Inc."}, table.vendors)
	for _, tc := range []struct {
		system, release string
		arch            Arch
		want            string
	}{
		{"rhel", "9.6", ArchAMD64, "family rhel /9/{arch} range [9.6] c 4 false"},
		{"rocky", "9.6", ArchAMD64, "family nine /9/{arch} range [9.6] c 4 false"},
		{"rhel", "9.4", ArchAMD64, "family nine /9/{arch} range [9.1 9.2] p 3 false"},
		{"rhel", "9.7", ArchAMD64, "family nine /9/{arch} family [9.1 9.2] p 3 false"},
		{"rhel", "10.0", ArchAMD64, "family family /0/{arch} family []  0 false"},
		{"fedora", "45", ArchAMD64, "fedora family /0/{arch} family []  0 false"},
		{"ubuntu", "24.04", ArchAMD64, "late    []  0 true"},
		{"debian", "12", ArchAMD64, "amd    []  0 true"},
		{"ubuntu", "22.04", ArchAMD64, ""},
		{"debian", "13", ArchAMD64, "amd    []  0 false"},
		// A row for the processor goes before the others, whatever releases they are for.
		{"rhel", "9.6", ArchARM64, "arm rhel /9/{arch} range [9.6] a 4 false"},
		{"rhel", "10.0", ArchARM64, "family family /0/{arch} family []  0 false"},
		{"rocky", "10.0", ArchARM64, ""},
		{"rocky", "9.7", ArchARM64, "arm nine /9/{arch} family [9.1 9.2] a 3 false"},
		{"rocky", "9.6", ArchARM64, "arm nine /9/{arch} range [9.6] q 4 false"},
		{"debian", "12", ArchARM64, "late    []  0 true"},
		{"debian", "13", ArchARM64, ""},
	} {
		p, ok := table.programs[programKey{"x", tc.system, tc.release, tc.arch}]
		require.Equal(t, tc.want != "", ok, "%s %s %s", tc.system, tc.release, tc.arch)
		if ok {
			got := fmt.Sprint(p.Unit, " ", p.Description, " ", p.Path, " ", p.Account, " ", p.Versions, " ", p.Package+p.Compiled, " ", p.row, " ", p.OnDemand)
			require.Equal(t, tc.want, got, "%s %s %s", tc.system, tc.release, tc.arch)
		}
	}
}

func TestWrongProgramFiles(t *testing.T) {
	row := func(text string) string { return `{"name": "x", "rows": [` + text + `]}` }
	for _, tc := range []struct{ name, data, want string }{
		{"no JSON", `{`, "unexpected EOF"},
		{"unknown field", row(`{"for": ["rhel 9"], "sources": ["s"], "verison": "1"}`), `unknown field "verison"`},
		{"no name", `{"rows": [{"for": ["rhel"], "sources": ["s"]}]}`, "a program needs a name and rows"},
		{"no rows", `{"name": "x"}`, "a program needs a name and rows"},
		{"no place", row(`{"sources": ["s"]}`), `row 1: no place in "for"`},
		{"no sources", row(`{"for": ["rhel"]}`), "row 1: no sources"},
		{"versions from nowhere", row(`{"for": ["rhel 9"], "versions": ["1"], "sources": ["s"]}`), "versions need a package"},
		{"package and compiled", row(`{"for": ["rhel 9"], "package": "p", "compiled": "c", "sources": ["s"]}`), "not both"},
		{"package and missing", row(`{"for": ["rhel 9"], "arch": "arm64", "package": "p", "missing": "m", "sources": ["s"]}`), "not both"},
		{"missing everywhere", row(`{"for": ["rhel 9"], "missing": "m", "sources": ["s"]}`), `"missing" needs the processor in "arch"`},
		{"unknown processor", row(`{"for": ["rhel 9"], "arch": "aarch64", "sources": ["s"]}`), `no program is for the processor "aarch64"`},
		{"versions for later releases", row(`{"for": ["rhel"], "package": "p", "versions": ["1"], "sources": ["s"]}`), `"rhel" has releases that nobody has looked up yet`},
		{"versions without an end", row(`{"for": ["rhel 9+"], "package": "p", "versions": ["1"], "sources": ["s"]}`), `"rhel 9+" has releases`},
		{"compiled for later releases", row(`{"for": ["fedora"], "compiled": "c", "sources": ["s"]}`), `"fedora" has releases`},
		{"unknown system", row(`{"for": ["gentoo"], "sources": ["s"]}`), `no release is in "gentoo"`},
		{"unknown release", row(`{"for": ["rhel 7"], "sources": ["s"]}`), `no release is in "rhel 7"`},
		{"no number", row(`{"for": ["rhel nine"], "sources": ["s"]}`), `"rhel nine" is no place`},
		{"no number at the end", row(`{"for": ["rhel 9-x"], "sources": ["s"]}`), `"rhel 9-x" is no place`},
		{"backwards", row(`{"for": ["rhel 10-9"], "sources": ["s"]}`), `"rhel 10-9" is no place`},
		{"open with an end", row(`{"for": ["rhel 9+-10"], "sources": ["s"]}`), `"rhel 9+-10" is no place`},
		{"two rows", row(`{"for": ["rhel 9"], "unit": "a", "sources": ["s"]}, {"for": ["rhel 9", "fedora"], "unit": "b", "sources": ["s"]}`), `rhel 9.4 amd64: two rows for as many releases have "unit"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := programsIn(t, tc.data)
			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, "programs/0.json: ")
		})
	}
	good := row(`{"for": ["rhel"], "sources": ["s"]}`)
	_, err := programsIn(t, good, good)
	require.ErrorContains(t, err, `programs/1.json: another file has "x" too`)
	_, err = readPrograms(fstest.MapFS{"programs/x.json": {Mode: fs.ModeDir}}, shippedOSReleases())
	require.Error(t, err)
}

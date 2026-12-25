package datagen

import (
	"maps"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// eachSystem calls check with every machine of a few large environments.
func eachSystem(t *testing.T, opts EnvironmentOpts, check func(*SystemIdentity)) {
	t.Helper()
	opts.SystemCount = 200
	for seed := range int64(8) {
		for _, s := range clockEnvironment(t, sharedSeed(seed), opts).Systems {
			check(s)
		}
	}
}

// Kernel names carry the architecture, so it has to be that of the machine.
func TestKernelsFitTheArchitecture(t *testing.T) {
	foreign := map[Arch][]string{ArchAMD64: {"aarch64", "arm64"}, ArchARM64: {"x86_64", "amd64"}}
	arm := 0
	macs := HostRequirement{OS: OSMacOS}
	eachSystem(t, EnvironmentOpts{RequiredHosts: []HostRequirement{macs, macs, macs}}, func(s *SystemIdentity) {
		for _, name := range foreign[s.Arch] {
			require.NotContains(t, s.OSInfo.BuildID, name, "%s is %s", s.Hostname, s.Arch)
		}
		if s.Arch == ArchARM64 && strings.HasSuffix(s.OSInfo.BuildID, "aarch64") {
			arm++
		}
	})
	require.Positive(t, arm)
}

// Servers run Windows Server, which Microsoft sells for amd64 only, and workstations a
// desktop edition.
func TestWindowsEditionsFitTheRole(t *testing.T) {
	servers, desktops := 0, 0
	eachSystem(t, EnvironmentOpts{}, func(s *SystemIdentity) {
		if s.OSInfo.Type != OSWindows {
			return
		}
		server := strings.Contains(s.OSInfo.Name, "Windows Server")
		require.Equal(t, s.Role != RoleWorkstation, server, "a %s runs %s", s.Role, s.OSInfo.Name)
		if server {
			servers++
			require.Equal(t, ArchAMD64, s.Arch)
		} else {
			desktops++
		}
	})
	require.Positive(t, servers)
	require.Positive(t, desktops)
}

// The parts of Windows have the build of the Windows that they are in, whichever that is.
func TestWindowsRolesHaveTheBuildOfTheMachine(t *testing.T) {
	builds := map[string]bool{}
	for _, release := range []string{"2019", "2025"} {
		c := fixedOSCatalog(t)
		endAt(c, "windows_server", release)
		useOSReleases(t, c)
		eachSystem(t, EnvironmentOpts{
			DomainType:    DomainWindows,
			RequiredHosts: []HostRequirement{{OS: OSWindows, Roles: []SystemRole{RoleServer}, Applications: []string{"Internet Information Services"}}},
		}, func(s *SystemIdentity) {
			for _, a := range s.Applications {
				if strings.HasPrefix(a.Version, "10.0.") {
					require.Equal(t, "10.0."+s.OSInfo.BuildID, a.Version, "%s on %s", a.Name, s.OSInfo.Name)
					builds[a.Version] = true
				}
			}
		})
	}
	require.Subset(t, slices.Collect(maps.Keys(builds)), []string{"10.0.17763", "10.0.26100"})
}

// The products run only on the systems that their vendors support them on, and on every one
// of those.
func TestServerProductsFitTheSystem(t *testing.T) {
	for _, tc := range []struct {
		family, release string
		missing         []string // products of its kind of machine that it does not have
	}{
		{"windows_server", "2016", []string{appExchange, appSharePoint}},
		{"windows_server", "2019", nil},
		{"windows_server", "2022", nil},
		{"windows_server", "2025", nil},
		{"ubuntu", "26.04", nil},
		{"debian", "13", nil},
		{"rhel", "10.3", nil},
		{"rocky", "10.3", nil},
		{"almalinux", "10.3", nil},
		{"fedora", "45", nil},
	} {
		t.Run(tc.family+" "+tc.release, func(t *testing.T) {
			c := fixedOSCatalog(t)
			endAt(c, tc.family, tc.release)
			f := c.family(tc.family)
			if f.OS == OSLinux {
				c.Families = slices.DeleteFunc(c.Families, func(other *osFamily) bool { return other.OS == OSLinux && other != f })
			}
			useOSReleases(t, c)
			seen := map[string]bool{}
			eachSystem(t, EnvironmentOpts{DomainType: DomainWindows}, func(s *SystemIdentity) {
				if s.OSInfo.Type != f.OS || s.Role != RoleServer {
					return
				}
				_, runs := osRow(t, s)
				require.Equal(t, tc.release, runs.ID)
				for _, a := range s.Applications {
					seen[a.Name] = true
				}
			})
			for _, app := range appTemplates(f.OS, RoleServer) {
				require.Equal(t, !slices.Contains(tc.missing, app.name), seen[app.name], app.name)
			}
		})
	}
}

// Software is installed before the date of the data, and not before its version was out.
func TestInstallDates(t *testing.T) {
	asOf := osReleases().AsOf.Time
	dates := map[string]bool{}
	for seed := range int64(200) {
		date := installDate(rand.New(rand.NewSource(seed))) // #nosec G404
		day, err := time.Parse(time.DateOnly, date)
		require.NoError(t, err)
		require.True(t, day.Before(asOf), date)
		require.True(t, day.After(asOf.AddDate(0, 0, -35)), date)
		dates[date] = true
	}
	require.Len(t, dates, 12)
}

// Microsoft does not support Exchange and SharePoint on one machine. A machine that was
// drawn with both keeps Exchange, and one that is asked for has what was asked for.
func TestExchangeAndSharePointAreOnDifferentMachines(t *testing.T) {
	t.Parallel()
	exchange := HostRequirement{OS: OSWindows, Roles: []SystemRole{RoleServer}, Applications: []string{appExchange}}
	sharePoint := HostRequirement{OS: OSWindows, Roles: []SystemRole{RoleServer}, Applications: []string{appSharePoint}}
	for name, required := range map[string][]HostRequirement{
		"drawn":     nil,
		"asked for": slices.Repeat([]HostRequirement{exchange, sharePoint}, 30),
	} {
		t.Run(name, func(t *testing.T) {
			seen := map[string]int{}
			eachSystem(t, EnvironmentOpts{DomainType: DomainWindows, RequiredHosts: required}, func(s *SystemIdentity) {
				require.False(t, s.runs(appExchange) && s.runs(appSharePoint), s.Hostname)
				for _, a := range s.Applications {
					seen[a.Name]++
				}
			})
			// A drawn machine that fits is one of those asked for, so there need not be more.
			require.GreaterOrEqual(t, seen[appExchange], max(1, 8*len(required)/2))
			require.GreaterOrEqual(t, seen[appSharePoint], max(1, 8*len(required)/2))
		})
	}

	_, err := exchange.Merge(sharePoint)
	require.EqualError(t, err, "no windows server runs "+appExchange+" and "+appSharePoint)
}

// The services and applications of a Linux machine are those of its distribution: names,
// paths, accounts and versions.
func TestLinuxProgramsFitTheDistribution(t *testing.T) {
	const (
		automatic = "Automatic"
		exporter  = "prometheus-node-exporter | Prometheus exporter for machine metrics | /usr/bin/prometheus-node-exporter | prometheus | Automatic"
		journal   = "systemd-journald | Journal Service | /usr/lib/systemd/systemd-journald | root | Automatic"
		network   = "NetworkManager | Network Manager | /usr/sbin/NetworkManager | root | Automatic"
		libvirt   = "libvirtd | libvirt legacy monolithic daemon | /usr/sbin/libvirtd | root | Automatic"
		rsyslog   = "rsyslog | System Logging Service | /usr/sbin/rsyslogd | root | Automatic"
		docker    = "docker | Docker Application Container Engine | /usr/bin/dockerd | root | Automatic"
		cron      = "cron | Regular background program processing daemon | /usr/sbin/cron | root | Automatic"
		debianSSH = "ssh | OpenBSD Secure Shell server | /usr/sbin/sshd | root | "
		chrony    = "chrony | chrony, an NTP client/server | /usr/sbin/chronyd | _chrony | Automatic"
		debianWeb = "nginx | A high performance web server and a reverse proxy server | /usr/sbin/nginx | www-data | Automatic"
		node      = "Node.js 20.10.0 /usr/bin/node"
	)
	redHat := []string{
		exporter, journal, network, libvirt, rsyslog, docker,
		"sshd | OpenSSH server daemon | /usr/sbin/sshd | root | Automatic",
		"crond | Command Scheduler | /usr/sbin/crond | root | Automatic",
		"chronyd | NTP client/server | /usr/sbin/chronyd | chrony | Automatic",
		"nginx | The nginx HTTP and reverse proxy server | /usr/sbin/nginx | nginx | Automatic",
		"postgresql | PostgreSQL database server | /usr/bin/postgres | postgres | Automatic",
		"openstack-nova-compute | OpenStack Nova Compute Server | /usr/bin/nova-compute | nova | Automatic",
		"neutron-openvswitch-agent | OpenStack Neutron Open vSwitch Agent | /usr/bin/neutron-openvswitch-agent | neutron | Automatic",
	}
	el10 := []string{
		"nginx 1.26.3 /usr/sbin/nginx", "Apache HTTP Server 2.4.63 /usr/sbin/httpd", "PostgreSQL 16.15 /usr/bin/postgres",
		"MySQL 8.4.11 /usr/libexec/mysqld", "Redis 8.8.0 /usr/bin/redis-server", "Docker Engine 29.8.2 /usr/bin/docker",
		"OpenJDK Runtime Environment 17.0.21 /usr/lib/jvm/java-17-temurin-jdk", node,
	}
	fedora := slices.Concat([]string{"nginx 1.30.5 /usr/sbin/nginx", "Apache HTTP Server 2.4.68 /usr/sbin/httpd", "PostgreSQL 18.3 /usr/bin/postgres", "Docker Engine 29.7.2 /usr/bin/docker"}, el10[3:5], el10[6:])
	ubuntuServices := func(start string) []string {
		return []string{
			exporter, journal, network, libvirt, docker, cron, debianSSH + start, chrony, debianWeb,
			"rsyslog | System Logging Service | /usr/sbin/rsyslogd | syslog | Automatic",
			"postgresql | PostgreSQL RDBMS | /usr/lib/postgresql/18/bin/postgres | postgres | Automatic",
			"nova-compute | OpenStack Compute | /usr/bin/nova-compute | nova | Automatic",
			"neutron-openvswitch-agent | Openstack Neutron Open vSwitch Plugin Agent | /usr/bin/neutron-openvswitch-agent | neutron | Automatic",
		}
	}
	ubuntuApps := []string{
		"nginx 1.28.3 /usr/sbin/nginx", "Apache HTTP Server 2.4.66 /usr/sbin/apache2", "PostgreSQL 18.3 /usr/lib/postgresql/18",
		"MySQL 8.4.8 /usr/sbin/mysqld", "Redis 8.0.5 /usr/bin/redis-server", "Docker Engine 29.1.3 /usr/bin/docker",
		"OpenJDK Runtime Environment 17.0.21 /usr/lib/jvm/temurin-17-jdk-amd64", "OpenJDK Runtime Environment 17.0.21 /usr/lib/jvm/temurin-17-jdk-arm64", node,
	}
	// with returns list with the versions, paths and descriptions that another release has.
	with := func(list []string, oldnew ...string) []string {
		list = slices.Clone(list)
		for i := range list {
			list[i] = strings.NewReplacer(oldnew...).Replace(list[i])
		}
		return list
	}
	// The products are in the order of ubuntuApps and el10.
	versions := func(list []string, versions ...string) []string {
		list = slices.Clone(list)
		for i, v := range versions {
			fields := strings.Fields(list[i])
			fields[len(fields)-2] = v
			list[i] = strings.Join(fields, " ")
		}
		return list
	}
	early := []string{"/usr/lib/systemd/", "/lib/systemd/", "libvirt legacy monolithic daemon", "Virtualization daemon"}
	for _, tc := range []struct {
		family, release string
		services, apps  []string
	}{
		{"ubuntu", "20.04", with(ubuntuServices(automatic), append(early, "/18/", "/12/")...),
			with(versions(ubuntuApps, "1.17.10", "2.4.41", "12.2", "8.0.19", "5.0.7", "19.03.8"), "postgresql/18", "postgresql/12")},
		{"ubuntu", "22.04", with(ubuntuServices(automatic), append(early, "/18/", "/14/")...),
			with(versions(ubuntuApps, "1.18.0", "2.4.52", "14.2", "8.0.28", "6.0.16", "20.10.12"), "postgresql/18", "postgresql/14")},
		{"ubuntu", "24.04", with(ubuntuServices("Manual"), "/18/", "/16/"),
			with(versions(ubuntuApps, "1.24.0", "2.4.58", "16.2", "8.0.36", "7.0.15", "24.0.7"), "postgresql/18", "postgresql/16")},
		{"ubuntu", "26.04", ubuntuServices("Manual"), ubuntuApps},
		{"debian", "13", []string{
			exporter, journal, network, libvirt, rsyslog, cron, debianSSH + automatic, chrony, debianWeb,
			"docker | Docker Application Container Engine | /usr/sbin/dockerd | root | Automatic",
			"postgresql | PostgreSQL RDBMS | /usr/lib/postgresql/17/bin/postgres | postgres | Automatic",
			"nova-compute | OpenStack Nova Compute (nova-compute) | /usr/bin/nova-compute | nova | Automatic",
			"neutron-openvswitch-agent | Openstack Neutron OpenVSwitch Agent (neutron-openvswitch-agent) | /usr/bin/neutron-openvswitch-agent | neutron | Automatic",
		}, append([]string{
			"nginx 1.26.3 /usr/sbin/nginx", "Apache HTTP Server 2.4.71 /usr/sbin/apache2", "PostgreSQL 17.12 /usr/lib/postgresql/17",
			"MySQL 8.4.11 /usr/sbin/mysqld", "Redis 8.0.2 /usr/bin/redis-server", "Docker Engine 26.1.5 /usr/bin/docker",
		}, ubuntuApps[6:]...)},
		{"rhel", "9.6", with(redHat, "/usr/bin/postgres ", "/usr/bin/postmaster "),
			with(versions(el10, "1.20.1", "2.4.62", "13.20", "8.0.41", "6.2.18"), "/usr/bin/postgres", "/usr/bin/postmaster")},
		{"rhel", "10.3", redHat, el10},
		{"rocky", "10.3", redHat, el10},
		{"almalinux", "10.3", redHat, el10},
		{"fedora", "45", with(redHat, "/usr/sbin/NetworkManager", "/usr/bin/NetworkManager", "/usr/sbin/libvirtd", "/usr/bin/libvirtd"), fedora},
	} {
		t.Run(tc.family+" "+tc.release, func(t *testing.T) {
			c := fixedOSCatalog(t)
			endAt(c, tc.family, tc.release)
			c.Families = slices.DeleteFunc(c.Families, func(f *osFamily) bool { return f.OS == OSLinux && f.ID != tc.family })
			useOSReleases(t, c)
			services, apps := map[string]bool{}, map[string]bool{}
			eachSystem(t, EnvironmentOpts{DomainType: DomainWindows, RequiredHosts: []HostRequirement{{OS: OSOpenStackKVM}, {OS: OSLinux, Roles: []SystemRole{RoleWorkstation}}}}, func(s *SystemIdentity) {
				if s.OSInfo.Type != OSLinux && s.OSInfo.Type != OSOpenStackKVM {
					return
				}
				for _, v := range s.Services {
					services[strings.Join([]string{v.Name, v.DisplayName, v.BinaryPath, v.Account, string(v.StartType)}, " | ")] = true
				}
				if s.Role == RoleWorkstation {
					return
				}
				for _, a := range s.Applications {
					apps[a.Name+" "+a.Version+" "+a.InstallPath] = true
				}
			})
			require.ElementsMatch(t, tc.services, slices.Collect(maps.Keys(services)))
			require.ElementsMatch(t, tc.apps, slices.Collect(maps.Keys(apps)))
		})
	}
}

// The desktop applications of a workstation are those of its release too: a package of the
// distribution, a snap on Ubuntu, a flatpak on Red Hat 10, or a package of the vendor.
func TestDesktopApplicationsFitTheRelease(t *testing.T) {
	const flatpak = "/var/lib/flatpak/app/"
	vendors := []string{"Google Chrome 158.0.8127.36 /opt/google/chrome", "Visual Studio Code 1.147.0 /usr/share/code"}
	slack, oldSlack := "Slack 4.53.292 /usr/lib/slack", "Slack 4.50.143 /usr/lib/slack"
	redHat10 := []string{
		"Mozilla Firefox 153.6.0 /usr/lib64/firefox", "Thunderbird 153.6.0 /usr/lib64/thunderbird", "VLC media player 3.0.24 /usr/bin/vlc",
		"LibreOffice 26.8.3.1 " + flatpak + "org.libreoffice.LibreOffice", "GIMP 3.2.8 " + flatpak + "org.gimp.GIMP", slack,
	}
	for _, tc := range []struct {
		system, version string
		want            []string
	}{
		{"Ubuntu", "20.04.6", []string{
			"Mozilla Firefox 75.0 /usr/lib/firefox", "Thunderbird 68.7.0 /usr/lib/thunderbird", "VLC media player 3.0.9.2 /usr/bin/vlc",
			"LibreOffice 6.4.2 /usr/lib/libreoffice", "GIMP 2.10.18 /usr/bin/gimp", oldSlack,
		}},
		{"Ubuntu", "22.04.5", []string{
			"Mozilla Firefox 160.0.1 /snap/firefox/current", "Thunderbird 91.8.0 /usr/lib/thunderbird", "VLC media player 3.0.16 /usr/bin/vlc",
			"LibreOffice 7.3.2 /usr/lib/libreoffice", "GIMP 2.10.30 /usr/bin/gimp", slack,
		}},
		{"Ubuntu", "26.04.1", []string{
			"Mozilla Firefox 160.0.1 /snap/firefox/current", "Thunderbird 160.0 /snap/thunderbird/current", "VLC media player 3.0.23 /usr/bin/vlc",
			"LibreOffice 26.2.2.2 /usr/lib/libreoffice", "GIMP 3.2.2 /usr/bin/gimp", slack,
		}},
		{"Debian GNU/Linux", "13", []string{
			"Mozilla Firefox 153.5.1 /usr/lib/firefox-esr", "Thunderbird 140.12.0 /usr/lib/thunderbird", "VLC media player 3.0.24 /usr/bin/vlc",
			"LibreOffice 25.2.3 /usr/lib/libreoffice", "GIMP 3.0.4 /usr/bin/gimp", slack,
		}},
		{"Red Hat Enterprise Linux", "8.10", []string{
			"Mozilla Firefox 115.10.0 /usr/lib64/firefox", "Thunderbird 115.10.0 /usr/lib64/thunderbird", "VLC media player 3.0.24 /usr/bin/vlc",
			"LibreOffice 6.4.7.2 /usr/lib64/libreoffice", "GIMP 2.8.22 /usr/bin/gimp", oldSlack,
		}},
		{"Red Hat Enterprise Linux", "10.3", redHat10},
		{"Rocky Linux", "10.3", redHat10},
		{"AlmaLinux", "10.3", redHat10},
		{"Fedora Linux", "45", []string{
			"Mozilla Firefox 158.0.1 /usr/lib64/firefox", "Thunderbird 156.0 /usr/lib64/thunderbird", "VLC media player 3.0.24 /usr/bin/vlc",
			"LibreOffice 26.8.1.1 /usr/lib64/libreoffice", "GIMP 3.2.6 /usr/bin/gimp", slack,
		}},
	} {
		t.Run(tc.system+" "+tc.version, func(t *testing.T) {
			got := map[string]bool{}
			for seed := range int64(20) {
				o := OSInfo{Type: OSLinux, Name: tc.system, Version: tc.version}
				for _, a := range GenerateApplicationsForSystem(rand.New(rand.NewSource(seed)), o, ArchAMD64, RoleWorkstation, "h", nil) {
					got[a.Name+" "+a.Version+" "+a.InstallPath] = true
					require.NotEmpty(t, a.Vendor, a.Name)
				}
			}
			require.ElementsMatch(t, slices.Concat(vendors, tc.want), slices.Collect(maps.Keys(got)))
		})
	}
}

// A path with a version in it has the version of the product on the machine.
func TestPathsHaveTheVersionOfTheProduct(t *testing.T) {
	instance := map[string]string{"Microsoft SQL Server 2019": `\MSSQL15.`, "Microsoft SQL Server 2022": `\MSSQL16.`}
	found := map[string]bool{}
	eachSystem(t, EnvironmentOpts{DomainType: DomainWindows, RequiredHosts: everyOS()}, func(s *SystemIdentity) {
		products := map[string]string{}
		for _, a := range s.Applications {
			major, _, _ := strings.Cut(a.Version, ".")
			products[a.Name] = major
			switch a.Name {
			case AppPostgreSQL:
				if s.OSInfo.Name == "Ubuntu" || s.OSInfo.Name == "Debian GNU/Linux" {
					require.Equal(t, "/usr/lib/postgresql/"+major, a.InstallPath)
					found[a.Name] = true
				}
			case "OpenJDK Runtime Environment", "IBM Java", "IBM Db2", appOracle:
				require.Contains(t, a.InstallPath, major, a.Name)
				found[a.Name] = true
			}
		}
		for _, v := range s.Services {
			switch v.Name {
			case serviceSQLServer:
				// It is there without the application too. All of them have the one product.
				require.Contains(t, v.BinaryPath, instance[appSQLServer])
				found[v.Name] = true
			case "postgresql":
				if major := products[AppPostgreSQL]; major != "" && strings.Contains(v.BinaryPath, "/postgresql/") {
					require.Contains(t, v.BinaryPath, "/"+major+"/")
					found[v.Name] = true
				}
			}
		}
	})
	require.Len(t, found, 7, "%v", found)
}

// A machine that says no architecture has the paths of amd64.
func TestProgramOfAnUnknownArchitecture(t *testing.T) {
	p, ok := ProgramOf(OSInfo{Name: "Ubuntu"}, "", AppOpenJDK)
	require.True(t, ok)
	require.Equal(t, "/usr/lib/jvm/temurin-17-jdk-amd64/bin/java", p.Path)
	_, ok = ProgramOf(OSInfo{Name: "Ubuntu"}, "", "no such program")
	require.False(t, ok)
}

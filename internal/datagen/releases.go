package datagen

import (
	"slices"
	"strconv"
	"strings"
)

// productReleases are releases of a product that came out after the one its
// template in applications.go installs, oldest first, from the same line that
// the vendor supports in place. Each is on the vendor's own release list. A
// product that is not here gets no upgrade, because a version nobody released
// must not appear.
type productReleases struct {
	app, installed string
	later          []string
}

// position is the place of version in the order of the releases, or -1 for one that is
// not in the list.
func (p productReleases) position(version string) int {
	return slices.Index(append([]string{p.installed}, p.later...), version)
}

var laterReleases = []productReleases{
	// nginx.org/en/CHANGES-1.26, the stable line after 1.24.
	{AppNginx, "1.24.0", []string{"1.26.0", "1.26.1", "1.26.2", "1.26.3"}},
	// archive.apache.org/dist/httpd.
	{AppApacheHTTPServer, "2.4.58", []string{"2.4.59", "2.4.61", "2.4.62", "2.4.63", "2.4.65", "2.4.66"}},
	// postgresql.org/docs/release.
	{AppPostgreSQL, "16.1", []string{"16.2", "16.3", "16.4", "16.6", "16.8", "16.9", "16.10"}},
	// docs.oracle.com/cd/E17952_01/mysql-8.0-relnotes-en.
	{appMySQL, "8.0.35", []string{"8.0.36", "8.0.37", "8.0.39", "8.0.40", "8.0.41", "8.0.42"}},
	// docs.docker.com/engine/release-notes/24.0.
	{"Docker Engine", "24.0.7", []string{"24.0.8", "24.0.9"}},
	// adoptium.net/temurin/releases, version 17.
	{appOpenJDK, "17.0.9", []string{"17.0.10", "17.0.11", "17.0.12", "17.0.13", "17.0.14", "17.0.15", "17.0.16"}},
	// nodejs.org/dist, version 20.
	{appNodeJS, "20.10.0", []string{"20.11.1", "20.12.2", "20.14.0", "20.16.0", "20.18.1", "20.18.3", "20.19.2"}},
	// github.com/redis/redis, 00-RELEASENOTES of 7.2.
	{appRedis, "7.2.3", []string{"7.2.4", "7.2.5", "7.2.6", "7.2.7", "7.2.8"}},
	// learn.microsoft.com, "SQL Server 2019 build versions": CU25 to CU31.
	{appSQLServer, "15.0.4322.2", []string{"15.0.4355.3", "15.0.4365.2", "15.0.4375.4", "15.0.4385.2", "15.0.4405.4", "15.0.4415.2", "15.0.4420.2"}},
	// github.com/dotnet/core, release-notes/8.0.
	{appDotNET, "8.0.1", []string{"8.0.4", "8.0.6", "8.0.8", "8.0.10", "8.0.11", "8.0.13", "8.0.15"}},
	// learn.microsoft.com, "Exchange Server build numbers": CU13 to CU15.
	{appExchange, "15.2.1118.40", []string{"15.2.1258.28", "15.2.1258.34", "15.2.1544.4", "15.2.1544.11", "15.2.1544.14", "15.2.1748.10", "15.2.1748.24"}},
	// learn.microsoft.com/officeupdates/sharepoint-updates.
	{appSharePoint, "16.0.10396.20000", []string{"16.0.10397.20002", "16.0.10398.20000", "16.0.10399.20005", "16.0.10400.20008", "16.0.10401.20025", "16.0.10402.20016"}},
}

// linuxKernelUpdates are the kernels that each distribution released after the one in
// linuxReleases, by os.name and os.version, oldest first.
var linuxKernelUpdates = map[[2]string][]string{
	// launchpad.net/ubuntu/jammy/+source/linux.
	{"Ubuntu", "22.04.5"}: {"5.15.0-122-generic", "5.15.0-124-generic", "5.15.0-130-generic", "5.15.0-134-generic", "5.15.0-136-generic", "5.15.0-139-generic", "5.15.0-141-generic", "5.15.0-143-generic"},
	// snapshot.debian.org/package/linux-signed-amd64.
	{"Debian GNU/Linux", "12"}: {"6.1.0-20-amd64", "6.1.0-21-amd64", "6.1.0-22-amd64", "6.1.0-23-amd64", "6.1.0-25-amd64", "6.1.0-26-amd64", "6.1.0-28-amd64", "6.1.0-31-amd64"},
	{"Debian GNU/Linux", "11"}: {"5.10.0-28-amd64", "5.10.0-29-amd64", "5.10.0-30-amd64", "5.10.0-31-amd64", "5.10.0-32-amd64", "5.10.0-33-amd64"},
	// Red Hat errata RHSA-2023:7749, RHSA-2024:0461 and RHSA-2024:1248.
	{"Red Hat Enterprise Linux", "9.3"}: {"5.14.0-362.13.1.el9_3.x86_64", "5.14.0-362.18.1.el9_3.x86_64", "5.14.0-362.24.1.el9_3.x86_64"},
}

// nextOSRelease returns the release that a patch brings a machine to: the next
// one of the same product and major version. It returns false when this package
// knows none.
func nextOSRelease(o OSInfo) (OSInfo, bool) {
	switch o.Type {
	case OSWindows:
		for _, rel := range windowsReleases {
			if rel.name != o.Name {
				continue
			}
			// The build can be one of another release, which has no next one here.
			ubr, _ := strings.CutPrefix(o.Version, "10.0."+rel.build+".")
			at, err := strconv.Atoi(ubr)
			if err != nil {
				return OSInfo{}, false
			}
			for _, ubr := range rel.ubrs {
				if ubr > at {
					return buildWindowsOSInfo(rel, ubr), true
				}
			}
		}
	case OSMacOS:
		for i, rel := range macReleases[:len(macReleases)-1] {
			if rel.version == o.Version {
				return buildMacOSInfo(macReleases[i+1]), true
			}
		}
	case OSLinux:
		kernels := linuxKernelUpdates[[2]string{o.Name, o.Version}]
		next := slices.Index(kernels, o.BuildID) + 1
		// The kernel before all of these is the one in linuxReleases. Nobody knows what
		// comes after any other.
		if next == 0 && !slices.ContainsFunc(linuxReleases, func(rel linuxRelease) bool {
			return rel.name == o.Name && rel.version == o.Version && rel.kernel == o.BuildID
		}) {
			return OSInfo{}, false
		}
		if next < len(kernels) {
			o.BuildID = kernels[next]
			return o, true
		}
	default:
		pool := extendedReleases[o.Type]
		for i, rel := range pool {
			if buildExtendedOSInfo(o.Type, rel) != o {
				continue
			}
			if i+1 < len(pool) && pool[i+1].name == rel.name && majorVersion(pool[i+1].version) == majorVersion(rel.version) {
				return buildExtendedOSInfo(o.Type, pool[i+1]), true
			}
		}
	}
	return OSInfo{}, false
}

func majorVersion(version string) string {
	major, _, _ := strings.Cut(version, ".")
	return major
}

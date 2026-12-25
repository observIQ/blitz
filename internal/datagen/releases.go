package datagen

import "slices"

// productReleases are releases of a product, oldest first, from the same line that the
// vendor supports in place. A product that has none gets no upgrade, because a version
// nobody released must not appear.
type productReleases struct {
	app      string
	versions []string // the first one is what applications.go installs
}

// position is the place of version in the order of the releases, or -1 for one that is
// not in the list.
func (p productReleases) position(version string) int {
	return slices.Index(p.versions, version)
}

// upgradesOf returns the releases of an application for a machine with o on arch. Machines
// with the same ones have the same row.
func upgradesOf(app string, o OSInfo, arch Arch) (releases productReleases, row int) {
	for _, p := range windowsReleases {
		if p.app == app {
			return p, 0
		}
	}
	p, _ := ProgramOf(o, arch, app)
	return productReleases{app, p.Versions}, p.row
}

// upgradable returns the applications that can have later releases.
func upgradable() []string {
	var out []string
	for _, a := range linuxServerApps {
		out = append(out, a.name)
	}
	for _, p := range windowsReleases {
		out = append(out, p.app)
	}
	return out
}

// windowsReleases are those of the products for Windows. Each is on the vendor's own release
// list. The files in programs have those of the others.
var windowsReleases = []productReleases{
	// learn.microsoft.com, "SQL Server 2019 build versions": CU25 to CU31.
	{appSQLServer, []string{"15.0.4322.2", "15.0.4355.3", "15.0.4365.2", "15.0.4375.4", "15.0.4385.2", "15.0.4405.4", "15.0.4415.2", "15.0.4420.2"}},
	// github.com/dotnet/core, release-notes/8.0.
	{appDotNET, []string{"8.0.1", "8.0.4", "8.0.6", "8.0.8", "8.0.10", "8.0.11", "8.0.13", "8.0.15"}},
	// learn.microsoft.com, "Exchange Server build numbers and release dates": updates of the
	// RTM version, and then CU1.
	{appExchange, []string{"15.2.2562.17", "15.2.2562.20", "15.2.2562.27", "15.2.2562.29", "15.2.2562.35", "15.2.2562.37", "15.2.2562.41", "15.2.2562.43", "15.2.2562.45", "15.2.2562.46", "15.2.2562.49", "15.2.2562.53", "15.2.2562.56", "15.2.2562.57", "15.2.2562.58", "15.2.2956.4", "15.2.2956.6"}},
	// learn.microsoft.com/officeupdates/sharepoint-updates.
	{appSharePoint, []string{"16.0.19127.20100", "16.0.19127.20262", "16.0.19127.20338", "16.0.19127.20378", "16.0.19127.20442", "16.0.19127.20518", "16.0.19725.20076", "16.0.19725.20210", "16.0.19725.20280", "16.0.19725.20384", "16.0.19725.20434", "16.0.19725.20522", "16.0.20326.20136", "16.0.20326.20190", "16.0.20326.20278", "16.0.20326.20440"}},
}

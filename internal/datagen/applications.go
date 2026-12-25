package datagen

import (
	"math/rand"
	"slices"

	"go.uber.org/zap"
)

// ApplicationIdentity represents installed software on a system.
type ApplicationIdentity struct {
	Name        string // "Microsoft SQL Server 2019"
	Version     string // "15.0.4322.2"
	Vendor      string // "Microsoft Corporation"
	InstallPath string // "C:\Program Files\Microsoft SQL Server"
	InstallDate string // "2024-06-15"
	SystemRef   string // back-reference: hostname of owning system
}

// Names of applications that other code asks for, as the tables of applications spell
// them. Generators bind to all but Samba.
const (
	AppNginx            = "nginx"
	AppApacheHTTPServer = "Apache HTTP Server"
	AppPostgreSQL       = "PostgreSQL"
	AppSamba            = "Samba"
)

// appTemplate defines an application template.
type appTemplate struct {
	name        string
	version     string
	vendor      string
	installPath string
}

var windowsServerApps = []appTemplate{
	{"Internet Information Services", "10.0.20348", "Microsoft Corporation", `C:\Windows\System32\inetsrv`},
	{"Microsoft SQL Server 2019", "15.0.4322.2", "Microsoft Corporation", `C:\Program Files\Microsoft SQL Server`},
	{".NET Runtime 8.0", "8.0.1", "Microsoft Corporation", `C:\Program Files\dotnet`},
	{"Microsoft Exchange Server 2019", "15.2.1118.40", "Microsoft Corporation", `C:\Program Files\Microsoft\Exchange Server`},
	{"Microsoft SharePoint Server 2019", "16.0.10396.20000", "Microsoft Corporation", `C:\Program Files\Microsoft Office Servers`},
	{"Windows Server Backup", "10.0.20348", "Microsoft Corporation", `C:\Windows\System32`},
	{"Microsoft Visual C++ 2019 Redistributable", "14.29.30133", "Microsoft Corporation", `C:\Program Files\Microsoft Visual Studio`},
}

var linuxServerApps = []appTemplate{
	{AppNginx, "1.24.0", "Nginx Inc.", "/usr/sbin/nginx"},
	{AppApacheHTTPServer, "2.4.58", "Apache Software Foundation", "/usr/sbin/apache2"},
	{AppPostgreSQL, "16.1", "PostgreSQL Global Development Group", "/usr/lib/postgresql/16"},
	{"MySQL", "8.0.35", "Oracle Corporation", "/usr/sbin/mysqld"},
	{"Docker Engine", "24.0.7", "Docker Inc.", "/usr/bin/docker"},
	{"OpenJDK Runtime Environment", "17.0.9", "Eclipse Adoptium", "/usr/lib/jvm/java-17-openjdk"},
	{"Node.js", "20.10.0", "OpenJS Foundation", "/usr/bin/node"},
	{"Redis", "7.2.3", "Redis Ltd.", "/usr/bin/redis-server"},
}

var windowsWorkstationApps = []appTemplate{
	{"Microsoft Office 365 ProPlus", "16.0.17126.20132", "Microsoft Corporation", `C:\Program Files\Microsoft Office`},
	{"Google Chrome", "120.0.6099.130", "Google LLC", `C:\Program Files\Google\Chrome`},
	{"Mozilla Firefox", "121.0", "Mozilla Foundation", `C:\Program Files\Mozilla Firefox`},
	{"Visual Studio Code", "1.85.1", "Microsoft Corporation", `C:\Users\AppData\Local\Programs\Microsoft VS Code`},
	{"Slack", "4.35.126", "Slack Technologies", `C:\Users\AppData\Local\slack`},
	{"Microsoft Teams", "1.6.00.36062", "Microsoft Corporation", `C:\Users\AppData\Local\Microsoft\Teams`},
	{"Zoom Workplace", "5.17.0", "Zoom Video Communications", `C:\Program Files\Zoom`},
	{"Adobe Acrobat Reader", "23.008.20470", "Adobe Inc.", `C:\Program Files\Adobe\Acrobat Reader DC`},
}

var linuxWorkstationApps = []appTemplate{
	{"Mozilla Firefox", "121.0", "Mozilla Foundation", "/usr/lib/firefox"},
	{"Google Chrome", "120.0.6099.130", "Google LLC", "/opt/google/chrome"},
	{"LibreOffice", "7.6.4", "The Document Foundation", "/usr/lib/libreoffice"},
	{"Visual Studio Code", "1.85.1", "Microsoft Corporation", "/usr/share/code"},
	{"Slack", "4.35.126", "Slack Technologies", "/usr/lib/slack"},
	{"GIMP", "2.10.36", "The GIMP Team", "/usr/bin/gimp"},
	{"VLC media player", "3.0.20", "VideoLAN", "/usr/bin/vlc"},
	{"Thunderbird", "115.6.0", "Mozilla Foundation", "/usr/lib/thunderbird"},
}

var macosWorkstationApps = []appTemplate{
	{"Safari", "17.2.1", "Apple Inc.", "/Applications/Safari.app"},
	{"Google Chrome", "120.0.6099.130", "Google LLC", "/Applications/Google Chrome.app"},
	{"Microsoft Office 365", "16.80", "Microsoft Corporation", "/Applications/Microsoft 365"},
	{"Visual Studio Code", "1.85.1", "Microsoft Corporation", "/Applications/Visual Studio Code.app"},
	{"Slack", "4.35.126", "Slack Technologies", "/Applications/Slack.app"},
	{"Zoom Workplace", "5.17.0", "Zoom Video Communications", "/Applications/zoom.us.app"},
	{"Xcode", "15.2", "Apple Inc.", "/Applications/Xcode.app"},
	{"Homebrew", "4.2.0", "Homebrew", "/opt/homebrew"},
}

// extendedServerApps holds the application stacks for the Unix
// servers. Hypervisor hosts (ESXi and the hypervisor-host Linux flavors) run
// no applications beyond the platform, so they have no entry.
var extendedServerApps = map[OSType][]appTemplate{
	OSAIX: {
		{"IBM Db2", "11.5.9.0", "IBM", "/opt/IBM/db2/V11.5"},
		{"IBM Java", "8.0.8.15", "IBM", "/usr/java8_64"},
	},
	OSSolaris: {
		{"Oracle Database 19c", "19.3.0.0.0", "Oracle Corporation", "/u01/app/oracle/product/19.0.0/dbhome_1"},
		{AppApacheHTTPServer, "2.4.58", "Apache Software Foundation", "/usr/apache2/2.4"},
	},
	OSFreeBSD: {
		{AppNginx, "1.24.0", "Nginx Inc.", "/usr/local/sbin/nginx"},
		{AppPostgreSQL, "16.1", "PostgreSQL Global Development Group", "/usr/local/bin/postgres"},
	},
	OSOpenBSD: {
		{AppNginx, "1.24.0", "Nginx Inc.", "/usr/local/sbin/nginx"},
		{AppPostgreSQL, "16.1", "PostgreSQL Global Development Group", "/usr/local/bin/postgres"},
	},
}

var dcApps = []appTemplate{
	{"Active Directory Domain Services", "10.0.20348", "Microsoft Corporation", `C:\Windows\System32`},
	{"Active Directory Certificate Services", "10.0.20348", "Microsoft Corporation", `C:\Windows\System32\certsrv`},
	{"DNS Server", "10.0.20348", "Microsoft Corporation", `C:\Windows\System32\dns.exe`},
	{"DHCP Server", "10.0.20348", "Microsoft Corporation", `C:\Windows\System32`},
	{"Remote Server Administration Tools", "10.0.20348", "Microsoft Corporation", `C:\Windows\System32`},
	{"Group Policy Management Console", "10.0.20348", "Microsoft Corporation", `C:\Windows\System32`},
}

// installDates provides deterministic install date strings.
var installDates = NewPool(
	"2024-01-15", "2024-02-20", "2024-03-10", "2024-04-05",
	"2024-05-18", "2024-06-22", "2024-07-30", "2024-08-14",
	"2024-09-01", "2024-10-12", "2024-11-25", "2024-12-03",
)

// appTemplates is the application set an os/role host runs, or nil when that
// combination runs none.
func appTemplates(os OSType, role SystemRole) []appTemplate {
	switch {
	case role == RoleDC && os == OSLinux:
		return []appTemplate{sambaApp(sambaReleases[0])} // only its name counts: every controller has its own
	case role == RoleDC:
		return dcApps
	case os == OSWindows && role == RoleServer:
		return windowsServerApps
	case os == OSWindows && role == RoleWorkstation:
		return windowsWorkstationApps
	case os == OSLinux && (role == RoleServer || role == RoleRouter):
		return linuxServerApps
	case os == OSLinux && role == RoleWorkstation:
		return linuxWorkstationApps
	case os == OSMacOS && role == RoleWorkstation:
		return macosWorkstationApps
	case role == RoleServer && extendedServerApps[os] != nil:
		return extendedServerApps[os]
	}
	// ESXi and the hypervisor-host Linux flavors run no applications: the
	// platform is the only software.
	return nil
}

// GenerateApplicationsForSystem returns applications appropriate for the given OS and role.
//
// Supported combinations:
//   - OSLinux + RoleDC → Samba.
//   - Any other OS + RoleDC → Windows domain controller applications.
//   - OSWindows + RoleServer → Windows server applications.
//   - OSWindows + RoleWorkstation → Windows workstation applications.
//   - OSLinux + (RoleServer | RoleRouter) → Linux server applications.
//   - OSLinux + RoleWorkstation → Linux workstation applications.
//   - OSMacOS + RoleWorkstation → macOS workstation applications.
//   - AIX, Solaris, FreeBSD, or OpenBSD + RoleServer → that platform's stack.
//   - ESXi or a hypervisor-host Linux flavor + RoleServer → none, by design.
//
// Any other (os, role) combination is unsupported: the function returns an
// empty slice and emits a Warn on the injected logger so misconfigurations
// surface in logs without panicking the caller. A nil logger disables the
// warning (no global-logger fallback), per the embed-contract logging rules.
func GenerateApplicationsForSystem(r *rand.Rand, os OSType, role SystemRole, hostname string, logger *zap.Logger) []*ApplicationIdentity {
	if logger == nil {
		logger = zap.NewNop()
	}
	if role == RoleServer && (os == OSESXi || hypervisorHostLinux[os]) {
		return []*ApplicationIdentity{} // the platform is the only software
	}
	templates := appTemplates(os, role)
	if len(templates) == 0 {
		logger.Warn("GenerateApplicationsForSystem: unsupported os/role combination — returning empty application set",
			zap.String("os", string(os)),
			zap.String("role", string(role)),
			zap.String("hostname", hostname),
		)
		return []*ApplicationIdentity{}
	}

	// Pick a random subset (at least 2, up to all)
	count := len(templates)
	if count > 3 {
		count = 2 + r.Intn(count-1) // #nosec G404
		if count > len(templates) {
			count = len(templates)
		}
	}

	indices := r.Perm(len(templates))
	apps := make([]*ApplicationIdentity, count)
	for i := 0; i < count; i++ {
		apps[i] = templates[indices[i]].install(r, hostname)
	}

	return apps
}

// install returns the application as installed on hostname, on a date from r.
func (t appTemplate) install(r *rand.Rand, hostname string) *ApplicationIdentity {
	return &ApplicationIdentity{
		Name:        t.name,
		Version:     t.version,
		Vendor:      t.vendor,
		InstallPath: t.installPath,
		InstallDate: installDates.Random(r),
		SystemRef:   hostname,
	}
}

// installApplications adds the named applications s lacks. A name its OS and
// role cannot run is left out.
func installApplications(r *rand.Rand, s *SystemIdentity, names []string) {
	for _, t := range appTemplates(s.OSInfo.Type, s.Role) {
		if slices.Contains(names, t.name) && !s.runs(t.name) {
			s.Applications = append(s.Applications, t.install(r, s.Hostname))
		}
	}
}

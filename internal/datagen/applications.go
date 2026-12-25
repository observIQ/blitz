package datagen

import (
	"cmp"
	"math/rand"
	"slices"
	"time"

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
// them. Generators bind to the first three.
const (
	AppNginx            = "nginx"
	AppApacheHTTPServer = "Apache HTTP Server"
	AppPostgreSQL       = "PostgreSQL"
	AppSamba            = "Samba"
	AppMySQL            = "MySQL"
	AppRedis            = "Redis"
	AppDocker           = "Docker Engine"
	AppOpenJDK          = "OpenJDK Runtime Environment"
	AppNodeJS           = "Node.js"

	// Of the workstations with Linux.
	AppFirefox          = "Mozilla Firefox"
	AppChrome           = "Google Chrome"
	AppLibreOffice      = "LibreOffice"
	AppVisualStudioCode = "Visual Studio Code"
	AppSlack            = "Slack"
	AppGIMP             = "GIMP"
	AppVLC              = "VLC media player"
	AppThunderbird      = "Thunderbird"
)

// windowsBuild is the version of a part of Windows, which is that of the machine.
const windowsBuild = "10.0."

// The path of Homebrew depends on the processor: https://docs.brew.sh/Installation
const (
	homebrewIntel = "/usr/local"
	homebrewApple = "/opt/homebrew"
)

// appTemplate defines an application template.
type appTemplate struct {
	name        string
	version     string // "" when a file in programs has it, and the two below
	vendor      string
	installPath string
}

var windowsServerApps = []appTemplate{
	{"Internet Information Services", windowsBuild, "Microsoft Corporation", `C:\Windows\System32\inetsrv`},
	{"Microsoft SQL Server 2019", "15.0.4322.2", "Microsoft Corporation", `C:\Program Files\Microsoft SQL Server`},
	{".NET Runtime 8.0", "8.0.1", "Microsoft Corporation", `C:\Program Files\dotnet`},
	{appExchange, "15.2.2562.17", "Microsoft Corporation", `C:\Program Files\Microsoft\Exchange Server`},
	{appSharePoint, "16.0.19127.20100", "Microsoft Corporation", `C:\Program Files\Microsoft Office Servers`},
	{"Windows Server Backup", windowsBuild, "Microsoft Corporation", `C:\Windows\System32`},
	{"Microsoft Visual C++ 2019 Redistributable", "14.29.30133", "Microsoft Corporation", `C:\Program Files\Microsoft Visual Studio`},
}

// The files in programs have the vendors, versions and paths of these and of the workstation
// applications, since each release of a distribution has its own.
var linuxServerApps = []appTemplate{
	{name: AppNginx},
	{name: AppApacheHTTPServer},
	{name: AppPostgreSQL},
	{name: AppMySQL},
	{name: AppDocker},
	{name: AppOpenJDK},
	{name: AppNodeJS},
	{name: AppRedis},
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
	{name: AppFirefox},
	{name: AppChrome},
	{name: AppLibreOffice},
	{name: AppVisualStudioCode},
	{name: AppSlack},
	{name: AppGIMP},
	{name: AppVLC},
	{name: AppThunderbird},
}

var macosWorkstationApps = []appTemplate{
	{"Safari", "17.2.1", "Apple Inc.", "/Applications/Safari.app"},
	{"Google Chrome", "120.0.6099.130", "Google LLC", "/Applications/Google Chrome.app"},
	{"Microsoft Office 365", "16.80", "Microsoft Corporation", "/Applications/Microsoft 365"},
	{"Visual Studio Code", "1.85.1", "Microsoft Corporation", "/Applications/Visual Studio Code.app"},
	{"Slack", "4.35.126", "Slack Technologies", "/Applications/Slack.app"},
	{"Zoom Workplace", "5.17.0", "Zoom Video Communications", "/Applications/zoom.us.app"},
	{"Xcode", "15.2", "Apple Inc.", "/Applications/Xcode.app"},
	{"Homebrew", "4.2.0", "Homebrew", homebrewIntel},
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
		{name: AppApacheHTTPServer}, // from the files in programs, as those below
	},
	OSFreeBSD: {
		{name: AppNginx},
		{name: AppPostgreSQL},
	},
	OSOpenBSD: {
		{name: AppNginx},
		{name: AppPostgreSQL},
	},
}

var dcApps = []appTemplate{
	{"Active Directory Domain Services", windowsBuild, "Microsoft Corporation", `C:\Windows\System32`},
	{"Active Directory Certificate Services", windowsBuild, "Microsoft Corporation", `C:\Windows\System32\certsrv`},
	{"DNS Server", windowsBuild, "Microsoft Corporation", `C:\Windows\System32\dns.exe`},
	{"DHCP Server", windowsBuild, "Microsoft Corporation", `C:\Windows\System32`},
	{"Remote Server Administration Tools", windowsBuild, "Microsoft Corporation", `C:\Windows\System32`},
	{"Group Policy Management Console", windowsBuild, "Microsoft Corporation", `C:\Windows\System32`},
}

// installDate returns a day in the weeks before the date of the OS releases. The versions
// above and the newest OS releases were out then.
func installDate(r *rand.Rand) string {
	const dates, every = 12, 3
	return osReleases().AsOf.AddDate(0, 0, -1-every*r.Intn(dates)).Format(time.DateOnly) // #nosec G404
}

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
// Parts of Windows have the build of o.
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
func GenerateApplicationsForSystem(r *rand.Rand, o OSInfo, arch Arch, role SystemRole, hostname string, logger *zap.Logger) []*ApplicationIdentity {
	os := o.Type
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
	apps := make([]*ApplicationIdentity, 0, count)
	for _, i := range indices[:count] {
		// One without a build is left out here, so the others are the same on every processor.
		if app := templates[i].install(r, o, arch, hostname); app != nil {
			apps = append(apps, app)
		}
	}

	return apps
}

// install returns the application as installed on hostname, which runs o on arch, or nil
// when it has no build for that. It takes a date from r either way.
func (t appTemplate) install(r *rand.Rand, o OSInfo, arch Arch, hostname string) *ApplicationIdentity {
	date := installDate(r)
	if t.version == windowsBuild {
		t.version += o.BuildID
	}
	if t.installPath == homebrewIntel && arch == ArchARM64 {
		t.installPath = homebrewApple
	}
	if t.version == "" {
		p, ok := ProgramOf(o, arch, t.name)
		if !ok {
			return nil
		}
		t.version, t.vendor, t.installPath = p.Version(), programs().vendors[t.name], cmp.Or(p.Install, p.Path)
	}
	return &ApplicationIdentity{
		Name:        t.name,
		Version:     t.version,
		Vendor:      t.vendor,
		InstallPath: t.installPath,
		InstallDate: date,
		SystemRef:   hostname,
	}
}

// installApplications adds the named applications s lacks. A name its OS, role
// and processor cannot run is left out. An application that cannot be beside a new one goes.
func installApplications(r *rand.Rand, s *SystemIdentity, names []string) {
	for _, t := range appTemplates(s.OSInfo.Type, s.Role) {
		if slices.Contains(names, t.name) && !s.runs(t.name) {
			if app := t.install(r, s.OSInfo, s.Arch, s.Hostname); app != nil {
				s.uninstall(notBeside[t.name])
				s.Applications = append(s.Applications, app)
			}
		}
	}
}

// runOn reports whether the named applications have a build for a machine with o on arch.
func runOn(o OSInfo, arch Arch, role SystemRole, names []string) bool {
	return !slices.ContainsFunc(appTemplates(o.Type, role), func(t appTemplate) bool {
		if t.version != "" || !slices.Contains(names, t.name) {
			return false
		}
		_, ok := ProgramOf(o, arch, t.name)
		return !ok
	})
}

// uninstall removes the named application, if s has it.
func (s *SystemIdentity) uninstall(name string) {
	s.Applications = slices.DeleteFunc(s.Applications, func(a *ApplicationIdentity) bool { return a.Name == name })
}

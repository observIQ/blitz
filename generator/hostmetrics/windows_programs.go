package hostmetrics

import (
	"cmp"
	"regexp"
	"strings"

	"github.com/observiq/blitz/internal/datagen"
)

const (
	system32  = `C:\Windows\System32\`
	exchange  = `C:\Program Files\Microsoft\Exchange Server\V15\Bin\`
	ntSystem  = `NT AUTHORITY\SYSTEM`
	ntLocal   = `NT AUTHORITY\LOCAL SERVICE`
	ntNetwork = `NT AUTHORITY\NETWORK SERVICE`
)

// svchostGroup is the service host group of a service, and its account.
type svchostGroup struct{ name, owner string }

var svchostGroups = map[string]svchostGroup{
	"EventLog": {"LocalServiceNetworkRestricted", ntLocal},
	"AudioSrv": {"LocalServiceNetworkRestricted", ntLocal},
	"W32Time":  {"LocalService", ntLocal},
	"CryptSvc": {"NetworkService", ntNetwork},
	"WinRM":    {"NetworkService", ntNetwork},
	"wuauserv": {"netsvcs", ntSystem},
	"Themes":   {"netsvcs", ntSystem},
	"Schedule": {"netsvcs", ntSystem},
}

// windowsCatalog leaves out what Windows starts on demand, such as BITS.
var windowsCatalog = &catalog{
	system:     []string{"windows"},
	standalone: []string{"EventLog", "CryptSvc", "Schedule", "Spooler", "W32Time", "WinDefend"},
	programs: map[string]program{
		"windows": windowsProcesses,
		"Spooler": windowsService(processSpec{path: system32 + "spoolsv.exe", owner: ntSystem, residentMiB: 9, virtualMiB: 7, threads: 9, files: 390, idle: work{user: 1e-6, system: 2e-6}}),
		"WinDefend": windowsService(processSpec{
			// A protected process: its command line cannot be read.
			path: `C:\Program Files\Windows Defender\MsMpEng.exe`, noCommand: true, owner: ntSystem,
			residentMiB: 165, virtualMiB: 210, threads: 28, files: 740, idle: work{user: 4e-3, system: 2e-3, read: 9000, write: 700},
		}),
		"DNS": windowsService(processSpec{path: system32 + "dns.exe", owner: ntSystem, residentMiB: 95, virtualMiB: 100, threads: 24, files: 5300, idle: work{user: 3e-4, system: 3e-4, write: 40}}),
		"DFS": windowsService(processSpec{
			path: system32 + "dfsrs.exe", owner: ntSystem, residentMiB: 22, virtualMiB: 26, threads: 15, files: 420,
			idle: work{user: 1e-4, system: 1e-4, read: 60, write: 120},
		}),
		"CertSvc":         windowsService(processSpec{path: system32 + "certsrv.exe", owner: ntSystem, residentMiB: 19, virtualMiB: 15, threads: 15, files: 450, idle: work{user: 1e-5, system: 1e-5}}),
		"W3SVC":           iisProcesses,
		"SQL Server":      sqlServerProcess,
		"Exchange Server": exchangeProcesses,
		".NET": func(*host, load) []processSpec {
			// The name of the application is the one in Microsoft's hosting guide.
			return []processSpec{{
				path: `C:\Program Files\dotnet\dotnet.exe`, commandLine: `"C:\Program Files\dotnet\dotnet.exe" helloapp.dll`, args: []string{"helloapp.dll"},
				owner: ntSystem, residentMiB: 88, virtualMiB: 64, threads: 24, files: 480,
				idle: work{user: 6e-4, system: 3e-4}, each: work{user: 7e-4, system: 2e-4, write: 380},
			}}
		},
		"otelcol-contrib": func(*host, load) []processSpec {
			// The arguments of the service are the installer's to choose.
			return []processSpec{collectorProcess(processSpec{path: `C:\Program Files\OpenTelemetry Collector\otelcol-contrib.exe`, noCommand: true, owner: ntSystem})}
		},
		"SharePoint": windowsService(processSpec{
			// It runs as the farm account, which the environment does not have.
			path:      `C:\Program Files\Common Files\Microsoft Shared\Web Server Extensions\16\BIN\OWSTIMER.EXE`,
			noCommand: true, residentMiB: 240, virtualMiB: 420, threads: 48, files: 1500, idle: work{user: 3e-3, system: 1e-3, write: 900},
		}),
	},
	aliases: map[string]string{
		"MSSQLSERVER":                           "SQL Server",
		"Microsoft SQL Server 2019":             "SQL Server",
		"Microsoft Exchange Server 2019":        "Exchange Server",
		"Microsoft SharePoint Server 2019":      "SharePoint",
		".NET Runtime 8.0":                      ".NET",
		"DNS Server":                            "DNS",
		"Internet Information Services":         "W3SVC",
		"Active Directory Certificate Services": "CertSvc",
		// These run inside lsass.exe.
		"NTDS": "windows", "KDC": "windows", "Netlogon": "windows", "Active Directory Domain Services": "windows",
	},
	groups:    svchostGroups,
	manager:   "services.exe",
	runtimes:  []string{".NET"},
	collector: "otelcol-contrib",
}

func windowsService(p processSpec) program {
	return func(*host, load) []processSpec { return []processSpec{p} }
}

// windowsProcesses returns what runs on every Windows system. The command lines
// of protected processes cannot be read.
func windowsProcesses(h *host, _ load) []processSpec {
	lsass := processSpec{
		path: system32 + "lsass.exe", commandLine: `C:\Windows\system32\lsass.exe`, owner: ntSystem, parent: 3,
		residentMiB: 17, virtualMiB: 9, threads: 9, files: 1350, idle: work{user: 2e-4, system: 2e-4, write: 20},
	}
	if h.id.Role == datagen.RoleDC {
		// Active Directory and the Kerberos service run in it.
		lsass.residentMiB, lsass.share, lsass.virtualMiB = 90, 0.08, 110
		lsass.threads, lsass.files = 42, 1950
		lsass.idle = work{user: 4e-3, system: 1.5e-3, read: 1500, write: 2500}
	}
	csrss := processSpec{
		path: system32 + "csrss.exe", noCommand: true, owner: ntSystem, orphan: true,
		residentMiB: 5, virtualMiB: 2, threads: 11, files: 480, idle: work{user: 1e-5, system: 6e-5},
	}
	console := csrss
	console.files = 180
	return []processSpec{
		{path: system32 + "smss.exe", underKernel: true, noCommand: true, owner: ntSystem, residentMiB: 0.9, virtualMiB: 1.1, threads: 2, files: 53},
		csrss,
		{path: system32 + "wininit.exe", noCommand: true, owner: ntSystem, orphan: true, residentMiB: 6, virtualMiB: 1.6, threads: 2, files: 160},
		console,
		{path: system32 + "winlogon.exe", commandLine: "winlogon.exe", owner: ntSystem, orphan: true, residentMiB: 9, virtualMiB: 2.6, threads: 4, files: 240},
		{path: system32 + "services.exe", noCommand: true, owner: ntSystem, parent: 3, residentMiB: 9, virtualMiB: 5, threads: 7, files: 640, idle: work{user: 5e-5, system: 1.2e-4}},
		lsass,
	}
}

// svchost returns the host process of the services in group. A desktop edition
// gives every service its own process and names the service.
func svchost(h *host, g svchostGroup, service string) processSpec {
	line := `C:\Windows\System32\svchost.exe -k ` + g.name
	args := []string{"-k", g.name}
	if !strings.HasSuffix(h.id.OSInfo.Name, "Server 2016") {
		line, args = line+" -p", append(args, "-p")
	}
	if h.splitsServices() {
		line, args = line+" -s "+service, append(args, "-s", service)
	}
	p := processSpec{
		path: system32 + "svchost.exe", commandLine: line, args: args, owner: g.owner,
		residentMiB: 14, virtualMiB: 8, threads: 9, files: 330, idle: work{user: 4e-5, system: 4e-5, write: 30},
	}
	if g == svchostGroups["EventLog"] {
		p.each = work{user: 8e-5, system: 6e-5, write: 900}
	}
	return p
}

// iisProcesses returns the publishing service and the worker process of the
// default application pool.
func iisProcesses(*host, load) []processSpec {
	return []processSpec{
		{
			path: system32 + "svchost.exe", commandLine: `C:\Windows\system32\svchost.exe -k iissvcs`, args: []string{"-k", "iissvcs"}, owner: ntSystem,
			residentMiB: 13, virtualMiB: 8, threads: 10, files: 360, idle: work{user: 2e-5, system: 3e-5},
		},
		{
			path: system32 + `inetsrv\w3wp.exe`, noCommand: true, owner: `IIS APPPOOL\DefaultAppPool`, parent: 1,
			residentMiB: 110, virtualMiB: 150, threads: 32, files: 900,
			idle: work{user: 7e-4, system: 3e-4, write: 60}, each: work{user: 3e-4, system: 1.5e-4, read: 512, write: 300},
		},
	}
}

// splitsServices reports a desktop edition of Windows, 10 or 11.
func (h *host) splitsServices() bool { return !strings.Contains(h.id.OSInfo.Name, "Server") }

// serviceCommand is what Windows stores for a service: the path, in quotes or not, and
// maybe arguments.
var serviceCommand = regexp.MustCompile(`(?i)^\s*(?:"([^"]+)"|(.+?\.exe)(?:\s|$))`)

// executableOf returns the path in the command of a service, or "" for none.
func executableOf(command string) string {
	m := serviceCommand.FindStringSubmatch(command)
	if m == nil {
		return ""
	}
	return cmp.Or(m[1], m[2])
}

func sqlServerProcess(h *host, l load) []processSpec {
	const limit = 32767 // user connections
	path := `C:\Program Files\Microsoft SQL Server\MSSQL15.MSSQLSERVER\MSSQL\Binn\sqlservr.exe`
	if !h.runs("Microsoft SQL Server 2019") {
		for _, s := range h.id.Services {
			if s.Name == "MSSQLSERVER" {
				path = cmp.Or(executableOf(s.BinaryPath), path)
			}
		}
	}
	return []processSpec{{
		path: path, commandLine: `"` + path + `" -sMSSQLSERVER`, args: []string{"-sMSSQLSERVER"}, owner: `NT SERVICE\MSSQLSERVER`,
		residentMiB: 420, share: 0.3, virtualMiB: 700, threads: 70 + l.accepted(limit), files: 900, maxClients: limit,
		idle: work{user: 4e-3, system: 1.2e-3, read: 900, write: 1800}, each: work{user: 6e-4, system: 1.5e-4, read: 4096, write: 8192},
	}}
}

// runs reports whether the machine lists an application.
func (h *host) runs(application string) bool {
	for _, a := range h.id.Applications {
		if a.Name == application {
			return true
		}
	}
	return false
}

// exchangeProcesses returns the main services of a mailbox server and the
// worker processes that they start.
func exchangeProcesses(*host, load) []processSpec {
	service := func(exe, owner string, parent int, resident float64, idle work) processSpec {
		return processSpec{
			path: exchange + exe, noCommand: true, owner: owner, parent: parent,
			residentMiB: resident, virtualMiB: resident * 1.4, threads: 34, files: 1100, idle: idle,
		}
	}
	return []processSpec{
		service("Microsoft.Exchange.Directory.TopologyService.exe", ntSystem, 0, 130, work{user: 9e-4, system: 3e-4, write: 60}),
		service("Microsoft.Exchange.Store.Service.exe", ntSystem, 0, 70, work{user: 5e-4, system: 3e-4}),
		service("Microsoft.Exchange.Store.Worker.exe", ntSystem, 2, 900, work{user: 6e-3, system: 2e-3, read: 9000, write: 14000}),
		service("MSExchangeTransport.exe", ntNetwork, 0, 55, work{user: 2e-4, system: 1e-4}),
		service("EdgeTransport.exe", ntNetwork, 4, 520, work{user: 4e-3, system: 1.4e-3, read: 900, write: 7000}),
		service("MSExchangeFrontendTransport.exe", ntSystem, 0, 170, work{user: 1e-3, system: 4e-4, write: 300}),
		service("MSExchangeMailboxAssistants.exe", ntSystem, 0, 260, work{user: 2e-3, system: 6e-4, write: 400}),
		service("MSExchangeRepl.exe", ntSystem, 0, 190, work{user: 1.4e-3, system: 5e-4, write: 300}),
		service("MSExchangeHMHost.exe", ntSystem, 0, 60, work{user: 3e-4, system: 1e-4}),
		service("MSExchangeHMWorker.exe", ntSystem, 9, 480, work{user: 7e-3, system: 2e-3, write: 2500}),
	}
}

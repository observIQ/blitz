package catalog

import (
	"cmp"
	"fmt"
	"math/rand"
	"slices"
)

// commandLines are those of Sysmon events.
var commandLines = []string{
	`C:\Windows\System32\svchost.exe -k netsvcs -p`,
	`C:\Windows\System32\cmd.exe /c dir`,
	`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe -NoProfile -Command "Get-Process"`,
	`C:\Program Files\Company\app.exe --config config.yml`,
	`C:\Windows\System32\taskhostw.exe`,
	`C:\Windows\System32\conhost.exe 0x4`,
	`"C:\Program Files\Windows Defender\MsMpEng.exe"`,
	`C:\Windows\explorer.exe`,
	`C:\Windows\System32\wbem\WmiPrvSE.exe -secured -Embedding`,
}

func init() {
	registerSecurity(
		EventDefinition{EventID: 4688, Version: 2, Task: taskProcessCreation, Generate: generateProcessCreated},
		EventDefinition{EventID: 4689, Task: taskProcessTermination, Generate: generateProcessExited},
		EventDefinition{EventID: 4697, Task: taskSecuritySystemExt, Generate: generateServiceInstalled},
	)
}

// program is a program with a command line, the program that starts it, and the account of
// services that it runs as, or empty for a user.
type program struct {
	path, commandLine, parent, runsAs string
}

const (
	serviceControl = `C:\Windows\System32\services.exe`
	explorer       = `C:\Windows\explorer.exe`
	commandPrompt  = `C:\Windows\System32\cmd.exe`
)

// programs are ones from the recordings of 4688 at https://github.com/OTRF/Security-Datasets,
// and a made-up app.exe. Userinit starts explorer.exe:
// https://learn.microsoft.com/en-us/windows/win32/secauthn/winlogon-and-gina
var programs = []program{
	{serviceHost, `C:\Windows\system32\svchost.exe -k netsvcs -p -s BITS`, serviceControl, systemAccount},
	{serviceHost, `C:\Windows\system32\svchost.exe -k netsvcs -p -s wuauserv`, serviceControl, systemAccount},
	{serviceHost, `C:\Windows\system32\svchost.exe -k LocalSystemNetworkRestricted -p -s PcaSvc`, serviceControl, systemAccount},
	{serviceHost, `C:\Windows\system32\svchost.exe -k LocalServiceNetworkRestricted -p -s EventLog`, serviceControl, localService},
	{serviceHost, `C:\Windows\system32\svchost.exe -k NetworkService -p -s DoSvc`, serviceControl, networkService},
	{`C:\Program Files\Windows Defender\MsMpEng.exe`, `"C:\Program Files\Windows Defender\MsMpEng.exe"`, serviceControl, systemAccount},
	{wmiProvider, `C:\Windows\system32\wbem\wmiprvse.exe -secured -Embedding`, serviceHost, systemAccount},
	{`C:\Windows\System32\gpupdate.exe`, `gpupdate.exe /target:computer`, serviceHost, systemAccount},
	{consoleHost, consoleCommand, commandPrompt, systemAccount},
	{explorer, explorer, `C:\Windows\System32\userinit.exe`, ""},
	{`C:\Windows\System32\taskhostw.exe`, `taskhostw.exe`, serviceHost, ""},
	{`C:\Windows\System32\RuntimeBroker.exe`, `C:\Windows\System32\RuntimeBroker.exe -Embedding`, serviceHost, ""},
	{commandPrompt, `"C:\Windows\system32\cmd.exe" /c dir`, explorer, ""},
	{powershell, powershell + ` -NoProfile -Command "Get-Process"`, commandPrompt, ""},
	{consoleHost, consoleCommand, powershell, ""},
	{`C:\Program Files\Company\app.exe`, `"C:\Program Files\Company\app.exe" --config config.yml`, explorer, ""},
}

const (
	wmiProvider    = `C:\Windows\System32\wbem\WmiPrvSE.exe`
	consoleHost    = `C:\Windows\System32\conhost.exe`
	consoleCommand = `\??\C:\Windows\system32\conhost.exe 0xffffffff -ForceV1`
)

// drawProgram draws a program that a runs.
func drawProgram(r *rand.Rand, a account) program {
	runsAs := ""
	for name, service := range serviceAccounts {
		if service.sid == a.sid {
			runsAs = name
		}
	}
	own := slices.DeleteFunc(slices.Clone(programs), func(p program) bool { return p.runsAs != runsAs })
	return own[r.Intn(len(own))] // #nosec G404
}

// The type of a token, and the integrity level that belongs to it.
const (
	fullToken, elevatedToken, limitedToken          = "%%1936", "%%1937", "%%1938"
	mediumIntegrity, highIntegrity, systemIntegrity = "S-1-16-8192", "S-1-16-12288", "S-1-16-16384"
)

// drawToken draws the token of p when a runs it, and its integrity level. Services and the
// built-in administrator have a full token. Windows starts its own programs for a user with a
// limited one, and users choose for the others.
func drawToken(r *rand.Rand, a account, p program) (elevation, label string) {
	switch {
	case a.logonID != "":
		return fullToken, systemIntegrity
	case a.name == administrator:
		return fullToken, highIntegrity
	case p.path == explorer || p.parent == serviceHost || r.Intn(2) == 0: // #nosec G404
		return limitedToken, mediumIntegrity
	default:
		return elevatedToken, highIntegrity
	}
}

func generateProcessCreated(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	name := PickUsername(r, opts.Usernames)
	newPID := RandomProcessID(r)
	runner := opts.subject(name, opts.userSID(name), anyService...)
	p := drawProgram(r, runner)
	elevation, label := drawToken(r, runner, p)
	runner.logonID = cmp.Or(runner.logonID, RandomLogonID(r))

	// The computer starts services, programs for users, and what they run as administrator.
	// A program starts any other in its own logon, and then the event has no target.
	creator, target := runner, nobody()
	if p.parent == serviceControl || p.parent == serviceHost || p.parent == explorer && elevation == elevatedToken {
		creator = opts.computer()
		if runner.sid != creator.sid {
			target = runner
		}
	}
	if opts.State != nil {
		opts.State.addProcess(TrackedProcess{ProcessID: newPID, ProcessName: p.path, Username: name, sid: runner.sid, logonID: runner.logonID})
	}
	data := append(creator.fields(""),
		EventDataField{Name: "NewProcessId", Value: newPID},
		EventDataField{Name: "NewProcessName", Value: p.path},
		EventDataField{Name: "TokenElevationType", Value: elevation},
		EventDataField{Name: "ProcessId", Value: RandomProcessID(r)},
		EventDataField{Name: "CommandLine", Value: p.commandLine},
		EventDataField{Name: "TargetUserSid", Value: target.sid},
		EventDataField{Name: "TargetUserName", Value: target.name},
		EventDataField{Name: "TargetDomainName", Value: target.domain},
		EventDataField{Name: "TargetLogonId", Value: target.logonID},
		EventDataField{Name: "ParentProcessName", Value: p.parent},
		EventDataField{Name: "MandatoryLabel", Value: label},
	)

	msg := fmt.Sprintf("A new process has been created.\n\nCreator Subject:\n\tAccount Name:\t\t%s\n\nProcess Information:\n\tNew Process ID:\t\t%s\n\tNew Process Name:\t%s\n\tCommand Line:\t\t%s",
		data[1].Value, newPID, p.path, p.commandLine)
	return data, msg
}

func generateProcessExited(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	name := PickUsername(r, opts.Usernames)
	proc := TrackedProcess{ProcessID: RandomProcessID(r), Username: name}
	proc.ProcessName = drawProgram(r, opts.subject(name, opts.userSID(name), anyService...)).path

	// The subject is whoever ran the process, when a 4688 began it.
	if opts.State != nil {
		if p, ok := opts.State.endProcess(); ok {
			proc = p
		}
	}

	runner := opts.subject(proc.Username, cmp.Or(proc.sid, opts.userSID(proc.Username)), anyService...)
	data := append(runner.fields(cmp.Or(proc.logonID, RandomLogonID(r))),
		EventDataField{Name: "Status", Value: "0x0"},
		EventDataField{Name: "ProcessId", Value: proc.ProcessID},
		EventDataField{Name: "ProcessName", Value: proc.ProcessName},
	)

	msg := fmt.Sprintf("A process has exited.\n\nSubject:\n\tAccount Name:\t\t%s\n\nProcess Information:\n\tProcess ID:\t\t%s\n\tProcess Name:\t\t%s",
		data[1].Value, proc.ProcessID, proc.ProcessName)
	return data, msg
}

// The types of a service, and how it starts.
const (
	ownProcess, sharedProcess, interactiveProcess = "0x10", "0x20", "0x110"
	startsItself, startsOnDemand                  = "2", "3" // decimal, unlike the type
)

// services are Windows services as Windows sets them up, and PSEXESVC as in the recordings at
// https://github.com/OTRF/Security-Datasets.
var services = []struct{ name, file, kind, start, account string }{
	{"BITS", serviceHost + " -k netsvcs -p", sharedProcess, startsOnDemand, systemAccount},
	{"wuauserv", serviceHost + " -k netsvcs -p", sharedProcess, startsOnDemand, systemAccount},
	{"Spooler", `C:\Windows\System32\spoolsv.exe`, interactiveProcess, startsItself, systemAccount},
	{"CryptSvc", serviceHost + " -k NetworkService -p", sharedProcess, startsItself, networkService},
	{"WinRM", serviceHost + " -k NetworkService -p", sharedProcess, startsItself, networkService},
	{"W32Time", serviceHost + " -k LocalService", sharedProcess, startsOnDemand, localService},
	{"WinDefend", `"C:\Program Files\Windows Defender\MsMpEng.exe"`, ownProcess, startsItself, systemAccount},
	{"PSEXESVC", `%SystemRoot%\PSEXESVC.exe`, ownProcess, startsOnDemand, systemAccount},
	{"Company", `"C:\Program Files\Company\app.exe" --config config.yml`, ownProcess, startsItself, ""}, // any account
}

func generateServiceInstalled(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	svc := services[r.Intn(len(services))] // #nosec G404
	runsAs := opts.pickServiceStart(r)
	if svc.account != "" {
		runsAs = serviceAccounts[svc.account].startName
	}
	data := append(subjectFields(r, opts, systemAccount),
		EventDataField{Name: "ServiceName", Value: svc.name},
		EventDataField{Name: "ServiceFileName", Value: svc.file},
		EventDataField{Name: "ServiceType", Value: svc.kind},
		EventDataField{Name: "ServiceStartType", Value: svc.start},
		EventDataField{Name: "ServiceAccount", Value: runsAs},
	)

	msg := fmt.Sprintf("A service was installed in the system.\n\nSubject:\n\tAccount Name:\t\t%s\n\nService Information:\n\tService Name:\t\t%s\n\tService File Name:\t%s",
		data[1].Value, svc.name, svc.file)
	return data, msg
}

package catalog

import (
	"cmp"
	"fmt"
	"math/rand"
	"time"
)

func init() {
	registerSecurity(
		// The event log itself logs 1102, in a format of its own:
		// https://learn.microsoft.com/en-us/previous-versions/windows/it-pro/windows-10/security/threat-protection/auditing/event-1102
		EventDefinition{
			Provider: "Microsoft-Windows-Eventlog", ProviderGUID: "{fc65ddd8-d6ef-4962-83d5-6e5cfe9ce148}",
			EventID: 1102, Level: LevelInformation, Task: 104, TaskName: "Log clear", Keywords: keywordsLogCleared,
			UserData: "LogFileCleared", UserDataNamespace: "http://manifests.microsoft.com/win/2004/08/windows/eventlog",
			Generate: generateAuditLogCleared,
		},
		EventDefinition{EventID: 4608, Task: taskSecurityStateChange, Generate: generateWindowsStarting},
		EventDefinition{EventID: 4610, Task: taskSecuritySystemExt, Generate: generateAuthPackageLoaded},
		EventDefinition{EventID: 4611, Task: taskSecuritySystemExt, Generate: generateTrustedLogonProcess},
		EventDefinition{EventID: 4616, Version: 1, Task: taskSecurityStateChange, Generate: generateSystemTimeChanged},
		EventDefinition{EventID: 4622, Task: taskSecuritySystemExt, Generate: generateSecurityPackageLoaded},
		EventDefinition{EventID: 5024, Task: taskOtherSystem, Generate: generateFirewallStarted},
		EventDefinition{EventID: 5025, Task: taskOtherSystem, Generate: generateFirewallStopped},
		EventDefinition{EventID: 5156, Version: 1, Task: taskFilteringConnection, Generate: generateWFPConnectionAllowed},
		EventDefinition{EventID: 5157, Version: 1, Task: taskFilteringConnection, Keywords: keywordsAuditFailure, Generate: generateWFPConnectionBlocked},
	)
}

func generateAuditLogCleared(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	data := subjectFields(r, opts, systemAccount)
	msg := fmt.Sprintf("The audit log was cleared.\n\nSubject:\n\tAccount Name:\t\t%s", data[1].Value)
	return data, msg
}

func generateWindowsStarting(_ *rand.Rand, _ *GenerateOpts) ([]EventDataField, string) {
	return nil, "Windows is starting up."
}

func generateAuthPackageLoaded(_ *rand.Rand, _ *GenerateOpts) ([]EventDataField, string) {
	const pkg = `C:\Windows\system32\msv1_0.DLL : MICROSOFT_AUTHENTICATION_PACKAGE_V1_0`
	return []EventDataField{{Name: "AuthenticationPackageName", Value: pkg}},
		"An authentication package has been loaded by the Local Security Authority.\n\nAuthentication Package Name:\t" + pkg
}

func generateTrustedLogonProcess(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	processes := []string{"User32", "Winlogon", "Advapi", "SCM"}
	proc := processes[r.Intn(len(processes))] // #nosec G404
	// It is always the computer that registers one.
	data := append(opts.computer().fields(""), EventDataField{Name: "LogonProcessName", Value: proc})
	msg := fmt.Sprintf("A trusted logon process has been registered with the Local Security Authority.\n\nSubject:\n\tAccount Name:\t\t%s\n\nLogon Process Name:\t%s",
		data[1].Value, proc)
	return data, msg
}

func generateSystemTimeChanged(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	// The time service runs as LOCAL SERVICE. A user has the program on Microsoft's page.
	subject := subjectFields(r, opts, systemAccount, localService)
	data := append(subject,
		EventDataField{Name: "PreviousTime", Value: SystemTime(opts.Time.Add(-1500 * time.Millisecond))},
		EventDataField{Name: "NewTime", Value: SystemTime(opts.Time)},
		EventDataField{Name: "ProcessId", Value: RandomProcessID(r)},
		EventDataField{Name: "ProcessName", Value: programOf(subject, `C:\Windows\System32\dllhost.exe`)},
	)
	msg := fmt.Sprintf("The system time was changed.\n\nSubject:\n\tAccount Name:\t\t%s", data[1].Value)
	return data, msg
}

// securityPackages are some of those that Microsoft's page on 4622 lists.
var securityPackages = []string{
	`C:\Windows\system32\schannel.DLL : Schannel`,
	`C:\Windows\system32\kerberos.DLL : Kerberos`,
	`C:\Windows\system32\msv1_0.DLL : NTLM`,
	`C:\Windows\system32\wdigest.DLL : WDigest`,
	`C:\Windows\system32\tspkg.DLL : TSSSP`,
	`C:\Windows\system32\pku2u.DLL : pku2u`,
	`C:\Windows\system32\cloudAP.DLL : CloudAP`,
	`C:\Windows\system32\negoexts.DLL : NegoExtender`,
	`C:\Windows\system32\lsasrv.dll : Negotiate`,
}

func generateSecurityPackageLoaded(r *rand.Rand, _ *GenerateOpts) ([]EventDataField, string) {
	pkg := securityPackages[r.Intn(len(securityPackages))] // #nosec G404
	return []EventDataField{{Name: "SecurityPackageName", Value: pkg}},
		"A security package has been loaded by the Local Security Authority.\n\nSecurity Package Name:\t" + pkg
}

func generateFirewallStarted(_ *rand.Rand, _ *GenerateOpts) ([]EventDataField, string) {
	return nil, "The Windows Firewall Service has started successfully."
}

func generateFirewallStopped(_ *rand.Rand, _ *GenerateOpts) ([]EventDataField, string) {
	return nil, "The Windows Firewall Service has been stopped."
}

// connection is a connection that the Windows Filtering Platform decides on.
type connection struct {
	inbound  bool
	protocol string // 6 is TCP, and 17 is UDP
	port     string // of the destination, or empty for any
}

// allowedConnections are those of svchost.exe in the recordings of 5156 at
// https://github.com/OTRF/Security-Datasets: RPC, DNS, and others that it opens.
var allowedConnections = []connection{{true, "6", "135"}, {false, "17", "53"}, {false, "6", ""}}

// connectionFields are the fields of both events about a connection. The source is whoever
// opens it, as in all of those recordings, which are of Windows 10 and Windows Server 2019.
// Older versions, like the one in the examples of Microsoft's pages, always have the address
// of the host as the source. Each direction has a layer, whose ID is its place in this list:
// https://learn.microsoft.com/en-us/windows/win32/api/fwpsu/ne-fwpsu-fwps_builtin_layers
func connectionFields(r *rand.Rand, opts *GenerateOpts, application string, c connection) []EventDataField {
	source, destination := PickIP(r, opts.IPs), RandomIPv4(r)
	direction, layer, layerID := "%%14593", "%%14611", "48" // outbound, Connect
	if c.inbound {
		source, destination = destination, source
		direction, layer, layerID = "%%14592", "%%14610", "44" // inbound, Receive/Accept
	}
	return []EventDataField{
		{Name: "ProcessID", Value: fmt.Sprint(4 * (r.Intn(4000) + 1))}, // decimal, unlike in other events, #nosec G404
		{Name: "Application", Value: application},
		{Name: "Direction", Value: direction},
		{Name: "SourceAddress", Value: source},
		{Name: "SourcePort", Value: RandomPort(r)},
		{Name: "DestAddress", Value: destination},
		{Name: "DestPort", Value: cmp.Or(c.port, RandomPort(r))},
		{Name: "Protocol", Value: c.protocol},
		{Name: "FilterRTID", Value: fmt.Sprintf("%d", r.Intn(100000)+10000)}, // #nosec G404
		{Name: "LayerName", Value: layer},
		{Name: "LayerRTID", Value: layerID},
		{Name: "RemoteUserID", Value: "S-1-0-0"},
		{Name: "RemoteMachineID", Value: "S-1-0-0"},
	}
}

func connectionMessage(text string, data []EventDataField) string {
	return fmt.Sprintf("The Windows Filtering Platform has %s a connection.\n\nSource Address:\t%s\nDestination Address:\t%s",
		text, fieldValue(data, "SourceAddress"), fieldValue(data, "DestAddress"))
}

func generateWFPConnectionAllowed(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	c := allowedConnections[r.Intn(len(allowedConnections))] // #nosec G404
	data := connectionFields(r, opts, `\device\harddiskvolume2\windows\system32\svchost.exe`, c)
	return data, connectionMessage("permitted", data)
}

func generateWFPConnectionBlocked(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	c := connection{inbound: r.Intn(2) == 0, protocol: "6"} // #nosec G404
	data := connectionFields(r, opts, `\device\harddiskvolume2\program files\unknown\app.exe`, c)
	return data, connectionMessage("blocked", data)
}

package catalog

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
)

// filePaths are the files and programs of Sysmon events.
var filePaths = []string{
	`C:\Windows\System32\config\SAM`,
	`C:\Windows\System32\drivers\etc\hosts`,
	`C:\Users\Public\Documents\report.docx`,
	`C:\Program Files\Company\app.exe`,
	`C:\Windows\Temp\setup.log`,
	`\\?\GLOBALROOT\Device\HarddiskVolume2\Windows\System32\svchost.exe`,
}

// objectUse is what somebody asks for when they open an object, and what they then use. They
// use nothing that Windows audits when used is empty.
type objectUse struct{ asked, used access }

// deletes tells whether somebody opens an object to delete it.
func (u objectUse) deletes() bool { return slices.Contains(u.used, rightDelete) }

// object is an object that a program opens: its type, its name, how it is opened, and the
// programs of a user and of a service that open it. Without a program, they do not.
type object struct {
	kind, name    string
	uses          []objectUse
	user, service string
}

var (
	readFile = []objectUse{
		{access{rightReadData}, access{rightReadData}},
		{access{rightSynchronize, rightReadData, rightReadAttributes}, access{rightReadData}},
		{access{rightReadControl, rightSynchronize, rightReadData, rightReadAttributes}, access{rightReadData}},
	}
	writeFile  = objectUse{access{rightWriteData, rightAppendData}, access{rightWriteData, rightAppendData}}
	deleteFile = objectUse{access{rightDelete}, access{rightDelete}}
	anyFileUse = append(slices.Clone(readFile), writeFile, deleteFile)

	// These are the ways to open a registry key, a process and a mutant in the recordings of
	// 4656, 4663 and 4674 at https://github.com/OTRF/Security-Datasets.
	anyKeyUse = []objectUse{
		{access{rightReadControl, rightQueryValue, rightEnumerateKeys, rightNotifyKeys}, access{rightQueryValue}},
		{access{rightQueryValue}, access{rightQueryValue}},
		{access{rightSetValue}, access{rightSetValue}},
	}
	readProcess = []objectUse{{access{rightReadMemory, rightQueryProcess, rightLimitedQuery}, access{rightReadMemory}}}
	openMutant  = []objectUse{{asked: access{rightDelete, rightReadControl, rightWriteDAC, rightWriteOwner, rightSynchronize, rightQueryMutant}}}
)

var objects = []object{
	{"File", `C:\Windows\System32\config\SAM`, readFile, commandPrompt, serviceHost},
	{"File", `C:\Windows\System32\drivers\etc\hosts`, append(slices.Clone(readFile), writeFile), `C:\Windows\System32\notepad.exe`, serviceHost},
	{"File", `C:\Users\Public\Documents\report.docx`, anyFileUse, explorer, ""},
	{"File", `C:\Program Files\Company\app.exe`, anyFileUse, explorer, ""},
	{"File", `C:\Windows\Temp\setup.log`, anyFileUse, commandPrompt, serviceHost},
	{"Key", `\REGISTRY\MACHINE\SOFTWARE\Microsoft\Windows\CurrentVersion\Run`, anyKeyUse, registryEditor, serviceHost},
	{"Key", `\REGISTRY\MACHINE\SYSTEM\ControlSet001\Services`, anyKeyUse, registryEditor, serviceHost},
	{"Process", `\Device\HarddiskVolume2\Windows\System32\lsass.exe`, readProcess, `C:\Windows\System32\Taskmgr.exe`, wmiProvider},
	{"Mutant", `\BaseNamedObjects\RasPbFile`, openMutant, powershell, ""},
}

const registryEditor = `C:\Windows\regedit.exe`

// program returns the program that the subject opens the object with, or an empty string.
func (o object) program(subject []EventDataField) string {
	if isService(subject) {
		return o.service
	}
	return o.user
}

// share is a share of a host, with its path, files in it, and how clients open those. The
// DNS name of the domain replaces <domain>.
type share struct {
	name, path string
	files      []string
	uses       []objectUse
}

var shares = []share{
	{`\\*\ADMIN$`, `\??\C:\Windows`, []string{`System32\drivers\etc\hosts`}, anyFileUse},
	{`\\*\C$`, `\??\C:\`, []string{`Users\Public\Documents\report.docx`}, anyFileUse},
	{ipcShare, ``, []string{"srvsvc", "samr", "lsarpc"}, []objectUse{{asked: access{ // named pipes
		rightReadControl, rightSynchronize, rightReadData, rightWriteData, rightAppendData, rightReadEA, rightWriteEA, rightReadAttributes, rightWriteAttribute,
	}}}},
	{`\\*\NETLOGON`, `\??\C:\Windows\SYSVOL\sysvol\<domain>\SCRIPTS`, []string{`logon.cmd`}, readFile},
	// The default domain policy has the same name everywhere.
	{`\\*\SYSVOL`, `\??\C:\Windows\SYSVOL\sysvol`, []string{`<domain>\Policies\{31B2F340-016D-11D2-945F-00C04FB984F9}\gpt.ini`}, readFile},
	{`\\*\SharedDocs`, `\??\D:\SharedDocs`, []string{`report.docx`}, anyFileUse},
	{`\\*\Software`, `\??\D:\Software`, []string{`setup.exe`}, readFile},
}

const ipcShare = `\\*\IPC$`

func init() {
	registerSecurity(
		EventDefinition{EventID: 4656, Version: 1, Task: taskFileSystem, TaskOf: objectTask, Generate: generateHandleRequested},
		EventDefinition{EventID: 4657, Task: taskRegistry, Generate: generateRegistryValueModified},
		EventDefinition{EventID: 4658, Task: taskFileSystem, Generate: generateHandleClosed},
		EventDefinition{EventID: 4660, Task: taskFileSystem, Generate: generateObjectDeleted},
		EventDefinition{EventID: 4663, Version: 1, Task: taskFileSystem, TaskOf: objectTask, Generate: generateObjectAccess},
		EventDefinition{EventID: 4670, Task: taskAuthorizationPolicy, Generate: generatePermissionsChanged},
		EventDefinition{EventID: 5140, Version: 1, Task: taskFileShare, Generate: generateNetworkShareAccessed},
		EventDefinition{EventID: 5145, Task: taskDetailedFileShare, Generate: generateDetailedFileShare},
	)
}

// objectTask is the subcategory for the type of an object.
func objectTask(data []EventDataField) int {
	switch fieldValue(data, "ObjectType") {
	case "", "File":
		return taskFileSystem
	case "Key":
		return taskRegistry
	default:
		return taskKernelObject
	}
}

// drawHandle draws a handle to an object that is opened in a way that fits. Events about an
// earlier handle take one like it, so they name each object as often as 4656 does. SYSTEM is
// the only account of services that has all these rights.
func drawHandle(r *rand.Rand, opts *GenerateOpts, fits func(object, objectUse) bool) openHandle {
	h := openHandle{subject: subjectFields(r, opts, systemAccount), id: randomHandle(r), processID: RandomProcessID(r)}
	n := 0
	for _, o := range objects {
		for _, u := range o.uses {
			if o.program(h.subject) == "" || !fits(o, u) {
				continue
			}
			n++                 // the n-th one replaces the earlier ones once in n times
			if r.Intn(n) == 0 { // #nosec G404
				h.object, h.use = o, u
			}
		}
	}
	return h
}

// opener are the fields of the program that opened a handle.
func (h openHandle) opener() []EventDataField {
	return []EventDataField{
		{Name: "ProcessId", Value: h.processID},
		{Name: "ProcessName", Value: h.object.program(h.subject)},
	}
}

func anyUse(object, objectUse) bool { return true }

// isFile fits the events 4658 and 4660, which are about files: they do not name the type of
// the object, and have the task of files.
func isFile(o object, _ objectUse) bool { return o.kind == "File" }

func generateHandleRequested(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	h := drawHandle(r, opts, anyUse)
	if opts.State != nil && len(h.use.used) > 0 { // no later event is about the others
		opts.State.addHandle(h)
	}
	reasons := "-"
	if isFile(h.object, h.use) {
		reasons = h.use.asked.reasons()
	}
	data := slices.Concat(h.subject, []EventDataField{
		{Name: "ObjectServer", Value: "Security"},
		{Name: "ObjectType", Value: h.object.kind},
		{Name: "ObjectName", Value: h.object.name},
		{Name: "HandleId", Value: h.id},
		{Name: "TransactionId", Value: noGUID},
		{Name: "AccessList", Value: h.use.asked.list()},
		{Name: "AccessReason", Value: reasons},
		{Name: "AccessMask", Value: h.use.asked.mask()},
		noPrivileges,
		{Name: "RestrictedSidCount", Value: "0"},
	}, h.opener(), []EventDataField{{Name: "ResourceAttributes", Value: "-"}})
	msg := fmt.Sprintf("A handle to an object was requested.\n\nSubject:\n\tAccount Name:\t\t%s\n\nObject:\n\tObject Type:\t\t%s\n\tObject Name:\t\t%s",
		data[1].Value, h.object.kind, h.object.name)
	return data, msg
}

// registryChanges are changes of a value in the registry. The first two are in the recordings
// of 4657 at https://github.com/OTRF/Security-Datasets. Without an old value, the value is new.
var registryChanges = []struct{ key, name, kind, before, after string }{
	{`\REGISTRY\MACHINE\SYSTEM\ControlSet001\Services\EventLog`, "Start", registryNumber, "2", "4"},
	{`\REGISTRY\MACHINE\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System\Audit`, "ProcessCreationIncludeCmdLine_Enabled", registryNumber, "1", "0"},
	{`\REGISTRY\MACHINE\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate\AU`, "NoAutoUpdate", registryNumber, "0", "1"},
	{`\REGISTRY\MACHINE\SOFTWARE\Microsoft\Windows\CurrentVersion\Run`, "Company", registryText, "", `"C:\Program Files\Company\app.exe"`},
	{`\REGISTRY\USER\<user>\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`, "Hidden", registryNumber, "2", "1"},
}

// The types of a value, from the page on 4657.
const (
	registryText   = "%%1873"
	registryNumber = "%%1876"
)

func generateRegistryValueModified(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	subject := subjectFields(r, opts, systemAccount)
	c := registryChanges[r.Intn(len(registryChanges))] // #nosec G404
	key := strings.Replace(c.key, "<user>", subject[0].Value, 1)
	operation, oldKind, before := "%%1905", c.kind, c.before // an existing value was modified
	if c.before == "" {
		operation, oldKind, before = "%%1904", "-", "-" // a new one was created
	}
	data := append(subject,
		EventDataField{Name: "ObjectName", Value: key},
		EventDataField{Name: "ObjectValueName", Value: c.name},
		EventDataField{Name: "HandleId", Value: randomHandle(r)},
		EventDataField{Name: "OperationType", Value: operation},
		EventDataField{Name: "OldValueType", Value: oldKind},
		EventDataField{Name: "OldValue", Value: before},
		EventDataField{Name: "NewValueType", Value: c.kind},
		EventDataField{Name: "NewValue", Value: c.after},
		EventDataField{Name: "ProcessId", Value: RandomProcessID(r)},
		EventDataField{Name: "ProcessName", Value: programOf(subject, registryEditor)},
	)
	msg := fmt.Sprintf("A registry value was modified.\n\nSubject:\n\tAccount Name:\t\t%s\n\nObject:\n\tObject Name:\t\t%s",
		data[1].Value, key)
	return data, msg
}

func generateHandleClosed(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	h := drawHandle(r, opts, isFile)
	if opts.State != nil {
		if open, ok := opts.State.closeHandle(h); ok {
			h = open
		}
	}
	data := slices.Concat(h.subject, []EventDataField{
		{Name: "ObjectServer", Value: "Security"},
		{Name: "HandleId", Value: h.id},
	}, h.opener())
	msg := fmt.Sprintf("The handle to an object was closed.\n\nSubject:\n\tAccount Name:\t\t%s", data[1].Value)
	return data, msg
}

func generateObjectDeleted(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	h := drawHandle(r, opts, func(o object, u objectUse) bool { return isFile(o, u) && u.deletes() })
	if opts.State != nil {
		if open, ok := opts.State.deleteByHandle(h); ok {
			h = open
		}
	}
	data := slices.Concat(h.subject, []EventDataField{
		{Name: "ObjectServer", Value: "Security"},
		{Name: "HandleId", Value: h.id},
	}, h.opener(), []EventDataField{{Name: "TransactionId", Value: noGUID}})
	msg := fmt.Sprintf("An object was deleted.\n\nSubject:\n\tAccount Name:\t\t%s", data[1].Value)
	return data, msg
}

func generateObjectAccess(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	h := drawHandle(r, opts, func(_ object, u objectUse) bool { return len(u.used) > 0 })
	if opts.State != nil {
		if open, ok := opts.State.useHandle(h); ok {
			h = open
		}
	}
	attributes := "-"
	if isFile(h.object, h.use) { // as in the recordings, unlike in 4656
		attributes = "S:AI"
	}
	data := slices.Concat(h.subject, []EventDataField{
		{Name: "ObjectServer", Value: "Security"},
		{Name: "ObjectType", Value: h.object.kind},
		{Name: "ObjectName", Value: h.object.name},
		{Name: "HandleId", Value: h.id},
		{Name: "AccessList", Value: h.use.used.list()},
		{Name: "AccessMask", Value: h.use.used.mask()},
	}, h.opener(), []EventDataField{{Name: "ResourceAttributes", Value: attributes}})
	msg := fmt.Sprintf("An attempt was made to access an object.\n\nSubject:\n\tAccount Name:\t\t%s\n\nObject:\n\tObject Name:\t\t%s",
		data[1].Value, h.object.name)
	return data, msg
}

// generatePermissionsChanged generates the event of a user who lets others read a file, or of
// Windows, which gives the token of a service to that service. The second one is in the
// recordings at https://github.com/OTRF/Security-Datasets.
func generatePermissionsChanged(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	subject := subjectFields(r, opts, systemAccount)
	o := objects[2+r.Intn(3)] // a document, a program and a log, #nosec G404
	kind, name, program := o.kind, o.name, programOf(subject, `C:\Windows\System32\dllhost.exe`)
	before, after := "D:(A;;FA;;;BA)", "D:(A;;FA;;;BA)(A;;0x1200a9;;;BU)"
	if subject[0].Value == serviceAccounts[systemAccount].sid && r.Intn(2) == 0 { // #nosec G404
		kind, name, program = "Token", "-", serviceControl
		before = "D:(A;;GA;;;SY)(A;;GA;;;NS)"
		after = "D:(A;;GA;;;SY)(A;;RC;;;OW)(A;;GA;;;S-1-5-80-123231216-2592883651-3715271367-3753151631-4175906628)"
	}
	data := append(subject,
		EventDataField{Name: "ObjectServer", Value: "Security"},
		EventDataField{Name: "ObjectType", Value: kind},
		EventDataField{Name: "ObjectName", Value: name},
		EventDataField{Name: "HandleId", Value: randomHandle(r)},
		EventDataField{Name: "OldSd", Value: before},
		EventDataField{Name: "NewSd", Value: after},
		EventDataField{Name: "ProcessId", Value: RandomProcessID(r)},
		EventDataField{Name: "ProcessName", Value: program},
	)
	msg := fmt.Sprintf("Permissions on an object were changed.\n\nSubject:\n\tAccount Name:\t\t%s\n\nObject:\n\tObject Name:\t\t%s",
		data[1].Value, name)
	return data, msg
}

// shareFields draws a share, and returns the fields that both events about one have, a file
// in it, and what a client asks for. Only a domain controller has NETLOGON and SYSVOL.
func (o *GenerateOpts) shareFields(r *rand.Rand) (data []EventDataField, file string, asked access) {
	own := slices.Clone(shares)
	if !o.controlsDomain() {
		own = slices.DeleteFunc(own, func(s share) bool { return s.name == `\\*\NETLOGON` || s.name == `\\*\SYSVOL` })
	}
	s := own[r.Intn(len(own))] // #nosec G404
	inDomain := strings.NewReplacer("<domain>", o.dnsDomain())
	return append(subjectFields(r, o),
		EventDataField{Name: "ObjectType", Value: "File"},
		EventDataField{Name: "IpAddress", Value: PickIP(r, o.IPs)},
		EventDataField{Name: "IpPort", Value: RandomPort(r)},
		EventDataField{Name: "ShareName", Value: s.name},
		EventDataField{Name: "ShareLocalPath", Value: inDomain.Replace(s.path)},
	), inDomain.Replace(s.files[r.Intn(len(s.files))]), s.uses[r.Intn(len(s.uses))].asked // #nosec G404
}

func generateNetworkShareAccessed(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	data, _, _ := opts.shareFields(r)
	asked := access{rightReadData} // Microsoft: always
	data = append(data,
		EventDataField{Name: "AccessMask", Value: asked.mask()},
		EventDataField{Name: "AccessList", Value: asked.list()},
	)
	msg := fmt.Sprintf("A network share object was accessed.\n\nSubject:\n\tAccount Name:\t\t%s\n\nShare Information:\n\tShare Name:\t\t%s",
		data[1].Value, fieldValue(data, "ShareName"))
	return data, msg
}

func generateDetailedFileShare(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	data, file, asked := opts.shareFields(r)
	name, reasons := fieldValue(data, "ShareName"), asked.reasons()
	if name == ipcShare { // as in the recordings, Windows gives none for a named pipe
		reasons = "-"
	}
	data = append(data,
		EventDataField{Name: "RelativeTargetName", Value: file},
		EventDataField{Name: "AccessMask", Value: asked.mask()},
		EventDataField{Name: "AccessList", Value: asked.list()},
		EventDataField{Name: "AccessReason", Value: reasons},
	)
	msg := fmt.Sprintf("A network share object was checked to see whether client can be granted desired access.\n\nSubject:\n\tAccount Name:\t\t%s\n\nShare Information:\n\tShare Name:\t\t%s\n\tRelative Target Name:\t%s",
		data[1].Value, name, file)
	return data, msg
}

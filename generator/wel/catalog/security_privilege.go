package catalog

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
)

func init() {
	registerSecurity(
		EventDefinition{EventID: 4672, Task: taskSpecialLogon, Generate: generateSpecialPrivilegesAssigned},
		EventDefinition{EventID: 4673, Task: taskSensitivePrivilege, Generate: generatePrivilegedServiceCalled},
		EventDefinition{EventID: 4674, Task: taskSensitivePrivilege, Generate: generatePrivilegedObjectOperation},
	)
}

// The special privileges of an account, as in the recordings of 4672 at
// https://github.com/OTRF/Security-Datasets. Microsoft's page on user rights gives the last
// two of Administrators to Backup Operators too.
var (
	systemPrivileges = []string{
		"SeAssignPrimaryTokenPrivilege", "SeTcbPrivilege", "SeSecurityPrivilege", "SeTakeOwnershipPrivilege", "SeLoadDriverPrivilege",
		"SeBackupPrivilege", "SeRestorePrivilege", "SeDebugPrivilege", "SeAuditPrivilege", "SeSystemEnvironmentPrivilege",
		"SeImpersonatePrivilege", "SeDelegateSessionUserImpersonatePrivilege",
	}
	servicePrivileges       = []string{"SeAssignPrimaryTokenPrivilege", "SeAuditPrivilege", "SeImpersonatePrivilege"}
	administratorPrivileges = []string{
		"SeSecurityPrivilege", "SeTakeOwnershipPrivilege", "SeLoadDriverPrivilege", "SeBackupPrivilege", "SeRestorePrivilege",
		"SeDebugPrivilege", "SeSystemEnvironmentPrivilege", "SeImpersonatePrivilege", "SeDelegateSessionUserImpersonatePrivilege",
	}
	backupPrivileges = []string{"SeBackupPrivilege", "SeRestorePrivilege"}
)

func generateSpecialPrivilegesAssigned(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	user := PickUsername(r, opts.Usernames)
	subject := opts.account(user, opts.userSID(user), anyService...)
	var privileges []string
	switch {
	case subject.name == systemAccount:
		privileges = systemPrivileges
	case subject.logonID != "":
		privileges = servicePrivileges
	default:
		// A 4624 comes before it, which began a session with an elevated token.
		if opts.State != nil {
			if s, ok := opts.State.useLogonSession(
				func(s *LogonSession) bool { return s.elevated && !s.listed && !s.leaving },
				func(s *LogonSession) { s.listed = true },
			); ok {
				subject = account{sid: s.sid, name: s.Username, domain: s.DomainName, logonID: s.LogonID}
			}
		}
		privileges = administratorPrivileges
		if opts.controlsDomain() { // where administrators can also do this
			privileges = append(slices.Clone(privileges), "SeEnableDelegationPrivilege")
		}
		if subject.name != administrator && r.Intn(4) == 0 { // #nosec G404
			privileges = backupPrivileges
		}
	}
	data := append(subject.fields(RandomLogonID(r)), EventDataField{Name: "PrivilegeList", Value: strings.Join(privileges, "\n\t\t\t")})
	msg := fmt.Sprintf("Special privileges assigned to new logon.\n\nSubject:\n\tAccount Name:\t\t%s\n\nPrivileges:\t\t%s",
		subject.name, data[4].Value)
	return data, msg
}

// servicesCalled are successful calls of a privileged service in the recordings of 4673 at
// https://github.com/OTRF/Security-Datasets. Windows logs them all as sensitive there, also
// the one with SeCreateGlobalPrivilege.
var servicesCalled = []struct {
	byUser                              bool
	server, service, privilege, program string
}{
	{false, "NT Local Security Authority / Authentication Service", "LsaRegisterLogonProcess()", "SeTcbPrivilege", securityAuthority},
	{false, "Security Account Manager", "Security Account Manager", "SeTcbPrivilege", securityAuthority},
	{true, "Security", "-", "SeCreateGlobalPrivilege", powershell},
	{true, "Security", "-", "SeCreateGlobalPrivilege", `C:\Windows\System32\notepad.exe`},
}

func generatePrivilegedServiceCalled(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	subject := subjectFields(r, opts, systemAccount)
	c := servicesCalled[r.Intn(2)] // #nosec G404
	if !isService(subject) {
		c = servicesCalled[2+r.Intn(2)] // #nosec G404
	}
	data := append(subject,
		EventDataField{Name: "ObjectServer", Value: c.server},
		EventDataField{Name: "Service", Value: c.service},
		EventDataField{Name: "PrivilegeList", Value: c.privilege},
		EventDataField{Name: "ProcessId", Value: RandomProcessID(r)},
		EventDataField{Name: "ProcessName", Value: c.program},
	)
	return data, fmt.Sprintf("A privileged service was called.\n\nSubject:\n\tAccount Name:\t\t%s", data[1].Value)
}

// objectOperations are uses of a privilege with an object, each with its access mask. That
// is a decimal number, or a list of rights when the object has a type, as in all recordings. The
// first is on Microsoft's page on 4674, and anybody causes it. Users do the others: the next
// four are in the recordings at https://github.com/OTRF/Security-Datasets, and robocopy /B
// copies files with the privileges of a backup.
var objectOperations = []struct {
	server, kind, name string
	mask               string
	privilege, program string
}{
	{"LSA", "-", "-", "16777216", "SeSecurityPrivilege", securityAuthority}, // read or set the audit entries
	{"Security", "-", "-", "983103", "SeTakeOwnershipPrivilege", powershell},
	{"Security", "-", "-", "917510", "SeTakeOwnershipPrivilege", `C:\Program Files\Internet Explorer\iexplore.exe`},
	{"Security", "-", "-", "2031617", "SeTakeOwnershipPrivilege", consoleHost},
	{"Security", "-", "-", "2031617", "SeTakeOwnershipPrivilege", `C:\Program Files (x86)\Microsoft Office\root\Office16\EXCEL.EXE`},
	{"Security", "File", `C:\Windows\System32\config\SAM`, access{rightReadData}.list(), "SeBackupPrivilege", `C:\Windows\System32\Robocopy.exe`},
	{"Security", "File", `C:\Users\Public\Documents\report.docx`, access{rightWriteData}.list(), "SeRestorePrivilege", `C:\Windows\System32\Robocopy.exe`},
}

func generatePrivilegedObjectOperation(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	subject := subjectFields(r, opts, anyService...)
	op, handle := objectOperations[0], randomHandle(r)
	if !isService(subject) {
		op = objectOperations[r.Intn(len(objectOperations))] // #nosec G404
	}
	if op.server == "LSA" {
		handle = "0x0"
	}
	data := append(subject,
		EventDataField{Name: "ObjectServer", Value: op.server},
		EventDataField{Name: "ObjectType", Value: op.kind},
		EventDataField{Name: "ObjectName", Value: op.name},
		EventDataField{Name: "HandleId", Value: handle},
		EventDataField{Name: "AccessMask", Value: op.mask},
		EventDataField{Name: "PrivilegeList", Value: op.privilege},
		EventDataField{Name: "ProcessId", Value: RandomProcessID(r)},
		EventDataField{Name: "ProcessName", Value: op.program},
	)
	msg := fmt.Sprintf("An operation was attempted on a privileged object.\n\nSubject:\n\tAccount Name:\t\t%s\n\nObject:\n\tObject Name:\t\t%s",
		data[1].Value, op.name)
	return data, msg
}

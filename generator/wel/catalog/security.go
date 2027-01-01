package catalog

import (
	"fmt"
	"math/rand"
	"strings"
)

// Security events follow Microsoft's page on each of them, with its example and the
// versions of the event:
// https://learn.microsoft.com/en-us/previous-versions/windows/it-pro/windows-10/security/threat-protection/auditing/event-4624
// We write the newest version that Windows Server 2016 and later log.
const (
	securityProvider     = "Microsoft-Windows-Security-Auditing"
	securityProviderGUID = "{54849625-5478-4994-a5ba-3e3b0328c30d}"

	keywordsAuditSuccess uint64 = 0x8020000000000000
	keywordsAuditFailure uint64 = 0x8010000000000000
	// keywordsLogCleared is an audit success too. Only event 1102 has it.
	keywordsLogCleared uint64 = 0x4020000000000000
)

// The task of a Security event is its audit subcategory.
const (
	taskSecurityStateChange  = 12288
	taskSecuritySystemExt    = 12289
	taskOtherSystem          = 12292
	taskLogon                = 12544
	taskLogoff               = 12545
	taskAccountLockout       = 12546
	taskSpecialLogon         = 12548
	taskOtherLogon           = 12551
	taskFileSystem           = 12800
	taskRegistry             = 12801
	taskKernelObject         = 12802
	taskHandleManipulation   = 12807
	taskFileShare            = 12808
	taskFilteringConnection  = 12810
	taskDetailedFileShare    = 12811
	taskSensitivePrivilege   = 13056
	taskProcessCreation      = 13312
	taskProcessTermination   = 13313
	taskAuditPolicyChange    = 13568
	taskAuthenticationPolicy = 13569
	taskAuthorizationPolicy  = 13570
	taskFirewallRuleChange   = 13571
	taskUserAccount          = 13824
	taskSecurityGroup        = 13826
	taskDSAccess             = 14080
	taskDSChanges            = 14081
	taskCredentialValidation = 14336
	taskKerberosTicket       = 14337
	taskKerberosAuth         = 14339
)

// auditSubcategories has the names of the tasks, as in Microsoft's table of them:
// https://github.com/Azure/Azure-Sentinel/blob/master/Tools/ParameterizedFunction/AuditEventDataLookup_Func.ps1
var auditSubcategories = map[int]string{
	taskSecurityStateChange:  "Security State Change",
	taskSecuritySystemExt:    "Security System Extension",
	taskOtherSystem:          "Other System Events",
	taskLogon:                "Logon",
	taskLogoff:               "Logoff",
	taskAccountLockout:       "Account Lockout",
	taskSpecialLogon:         "Special Logon",
	taskOtherLogon:           "Other Logon/Logoff Events",
	taskFileSystem:           "File System",
	taskRegistry:             "Registry",
	taskKernelObject:         "Kernel Object",
	taskHandleManipulation:   "Handle Manipulation",
	taskFileShare:            "File Share",
	taskFilteringConnection:  "Filtering Platform Connection",
	taskDetailedFileShare:    "Detailed File Share",
	taskSensitivePrivilege:   "Sensitive Privilege Use",
	taskProcessCreation:      "Process Creation",
	taskProcessTermination:   "Process Termination",
	taskAuditPolicyChange:    "Audit Policy Change",
	taskAuthenticationPolicy: "Authentication Policy Change",
	taskAuthorizationPolicy:  "Authorization Policy Change",
	taskFirewallRuleChange:   "MPSSVC Rule-Level Policy Change",
	taskUserAccount:          "User Account Management",
	taskSecurityGroup:        "Security Group Management",
	taskDSAccess:             "Directory Service Access",
	taskDSChanges:            "Directory Service Changes",
	taskCredentialValidation: "Credential Validation",
	taskKerberosTicket:       "Kerberos Service Ticket Operations",
	taskKerberosAuth:         "Kerberos Authentication Service",
}

type generateFunc = func(*rand.Rand, *GenerateOpts) ([]EventDataField, string)

// registerSecurity registers events of the Security channel, and fills in what they have
// in common. Without keywords, an event is an audit success, and without a role, every
// host logs it.
func registerSecurity(defs ...EventDefinition) {
	for _, d := range defs {
		d.Channel, d.OpcodeName = "Security", "Info"
		if d.Provider == "" {
			d.Provider, d.ProviderGUID = securityProvider, securityProviderGUID
			d.TaskName = auditSubcategories[d.Task]
		}
		if d.Keywords == 0 {
			d.Keywords = keywordsAuditSuccess
		}
		d.KeywordNames = keywordNames(d.Keywords)
		if d.MinRole == "" {
			d.MinRole = RoleWorkstation
		}
		Register(d)
	}
}

func keywordNames(kw uint64) []string {
	switch kw {
	case keywordsAuditSuccess, keywordsLogCleared:
		return []string{"Audit Success"}
	case keywordsAuditFailure:
		return []string{"Audit Failure"}
	default:
		return nil
	}
}

// fieldValue returns the value of a field, or an empty string when there is no such field.
func fieldValue(data []EventDataField, name string) string {
	for _, f := range data {
		if f.Name == name {
			return f.Value
		}
	}
	return ""
}

// noGUID stands for no logon and no transaction to refer to.
const noGUID = "{00000000-0000-0000-0000-000000000000}"

// randomHandle draws the handle of an open object.
func randomHandle(r *rand.Rand) string {
	return fmt.Sprintf("0x%x", 4*(r.Intn(0x2000)+1)) // #nosec G404
}

// The programs of services and of users that many events name.
const (
	serviceHost       = `C:\Windows\System32\svchost.exe`
	securityAuthority = `C:\Windows\System32\lsass.exe`
	powershell        = `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
)

// isService tells whether the subject of an event is an account of services.
func isService(subject []EventDataField) bool {
	switch fieldValue(subject, "SubjectUserSid") {
	case serviceAccounts[systemAccount].sid, serviceAccounts[localService].sid, serviceAccounts[networkService].sid:
		return true
	}
	return false
}

// programOf returns the program that the subject of an event ran: that of a user, or the
// host of services, since a service opens no window.
func programOf(subject []EventDataField, user string) string {
	if isService(subject) {
		return serviceHost
	}
	return user
}

// accessRight is a right to an object: its code in a list of rights, and its bit.
type accessRight struct {
	code string
	bit  uint32
}

// The rights that the pages on 4656 and 4662 list, and for the registry, a process and a
// mutant those in the recordings of 4656 and 4674 at
// https://github.com/OTRF/Security-Datasets.
var (
	rightDelete         = accessRight{"%%1537", 0x10000}
	rightReadControl    = accessRight{"%%1538", 0x20000}
	rightWriteDAC       = accessRight{"%%1539", 0x40000}
	rightWriteOwner     = accessRight{"%%1540", 0x80000}
	rightSynchronize    = accessRight{"%%1541", 0x100000}
	rightReadData       = accessRight{"%%4416", 0x1}
	rightWriteData      = accessRight{"%%4417", 0x2}
	rightAppendData     = accessRight{"%%4418", 0x4}
	rightReadEA         = accessRight{"%%4419", 0x8}
	rightWriteEA        = accessRight{"%%4420", 0x10}
	rightReadAttributes = accessRight{"%%4423", 0x80}
	rightWriteAttribute = accessRight{"%%4424", 0x100}
	rightQueryValue     = accessRight{"%%4432", 0x1}
	rightSetValue       = accessRight{"%%4433", 0x2}
	rightEnumerateKeys  = accessRight{"%%4435", 0x8}
	rightNotifyKeys     = accessRight{"%%4436", 0x10}
	rightQueryMutant    = accessRight{"%%4448", 0x1}
	rightReadMemory     = accessRight{"%%4484", 0x10}
	rightQueryProcess   = accessRight{"%%4490", 0x400}
	rightLimitedQuery   = accessRight{"%%4492", 0x1000}
	rightWriteProperty  = accessRight{"%%7685", 0x20}
	rightControlAccess  = accessRight{"%%7688", 0x100}
)

// access is what somebody asks for at once.
type access []accessRight

func pickAccess(r *rand.Rand, from []access) access { return from[r.Intn(len(from))] } // #nosec G404

func (a access) bits() uint32 {
	var bits uint32
	for _, right := range a {
		bits |= right.bit
	}
	return bits
}

func (a access) mask() string { return fmt.Sprintf("0x%x", a.bits()) }

// endOfRight follows each right in a list of them, also the last one, in all recordings at
// https://github.com/OTRF/Security-Datasets.
const endOfRight = "\n\t\t\t\t"

func (a access) list() string {
	var list strings.Builder
	for _, right := range a {
		list.WriteString(right.code + endOfRight)
	}
	return list.String()
}

// reasons says for each right that an entry in the access list of the object grants it.
func (a access) reasons() string {
	var list strings.Builder
	for _, right := range a {
		list.WriteString(right.code + ":\t%%1801\tD:(A;;FA;;;WD)" + endOfRight) // granted by, full access for everyone
	}
	return list.String()
}

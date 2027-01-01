package catalog

import (
	"fmt"
	"math/rand"
	"slices"
)

func init() {
	registerSecurity(
		EventDefinition{EventID: 4703, Task: taskAuthorizationPolicy, Generate: generateTokenRightAdjusted},
		EventDefinition{EventID: 4704, Task: taskAuthorizationPolicy, Generate: userRightEvent("A user right was assigned.", "New Right")},
		EventDefinition{EventID: 4705, Task: taskAuthorizationPolicy, Generate: userRightEvent("A user right was removed.", "Removed Right")},
		EventDefinition{EventID: 4719, Task: taskAuditPolicyChange, Generate: generateAuditPolicyChanged},
		EventDefinition{EventID: 4739, Task: taskAuthenticationPolicy, Generate: generateDomainPolicyChanged},
		EventDefinition{EventID: 4946, Task: taskFirewallRuleChange, Generate: generateFirewallRuleAdded},
		EventDefinition{EventID: 4947, Task: taskFirewallRuleChange, Generate: generateFirewallRuleModified},
		EventDefinition{EventID: 4948, Task: taskFirewallRuleChange, Generate: generateFirewallRuleDeleted},
	)
}

func generateTokenRightAdjusted(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	enabledPrivs := opts.privilegeList(r)
	subject := subjectFields(r, opts, anyService...)
	program := programOf(subject, powershell)
	// A process adjusts its own token.
	data := append(subject,
		EventDataField{Name: "TargetUserSid", Value: subject[0].Value},
		EventDataField{Name: "TargetUserName", Value: subject[1].Value},
		EventDataField{Name: "TargetDomainName", Value: subject[2].Value},
		EventDataField{Name: "TargetLogonId", Value: subject[3].Value},
		EventDataField{Name: "ProcessName", Value: program},
		EventDataField{Name: "ProcessId", Value: RandomProcessID(r)},
		EventDataField{Name: "EnabledPrivilegeList", Value: enabledPrivs},
		EventDataField{Name: "DisabledPrivilegeList", Value: "-"},
	)
	msg := fmt.Sprintf("A token right was adjusted.\n\nSubject:\n\tAccount Name:\t\t%s\n\nProcess:\n\tProcess Name:\t%s",
		data[1].Value, program)
	return data, msg
}

// userRightEvent generates an event about a right of an account, which has only the SID
// of that account.
func userRightEvent(text, heading string) generateFunc {
	return func(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
		name := PickUsername(r, opts.Usernames)
		priv := opts.pickPrivilege(r)
		subject := subjectFields(r, opts, systemAccount)
		target := opts.account(name, opts.userSID(name), anyService...)
		data := append(subject,
			EventDataField{Name: "TargetSid", Value: target.sid},
			EventDataField{Name: "PrivilegeList", Value: priv},
		)
		return data, fmt.Sprintf("%s\n\nSubject:\n\tAccount Name:\t\t%s\n\nTarget Account:\n\tAccount Name:\t\t%s\n\n%s:\n\tUser Right:\t\t%s",
			text, data[1].Value, target.sid, heading, priv)
	}
}

// auditPolicies are subcategories that an audit policy can turn on and off: the category
// by number and name, the task, and the GUID that Windows gives the subcategory:
// https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-gpac/77878370-0712-47cd-997d-b07053429f6d
var auditPolicies = []struct {
	categoryID, category string
	task                 int
	guid                 string
}{
	{"%%8272", "System", taskSecurityStateChange, "{0CCE9210-69AE-11D9-BED3-505054503030}"},
	{"%%8273", "Logon/Logoff", taskLogon, "{0CCE9215-69AE-11D9-BED3-505054503030}"},
	{"%%8273", "Logon/Logoff", taskLogoff, "{0CCE9216-69AE-11D9-BED3-505054503030}"},
	{"%%8274", "Object Access", taskFileSystem, "{0CCE921D-69AE-11D9-BED3-505054503030}"},
	{"%%8274", "Object Access", taskHandleManipulation, "{0CCE9223-69AE-11D9-BED3-505054503030}"},
	{"%%8275", "Privilege Use", taskSensitivePrivilege, "{0CCE9228-69AE-11D9-BED3-505054503030}"},
	{"%%8276", "Detailed Tracking", taskProcessCreation, "{0CCE922B-69AE-11D9-BED3-505054503030}"},
	{"%%8277", "Policy Change", taskAuditPolicyChange, "{0CCE922F-69AE-11D9-BED3-505054503030}"},
	{"%%8278", "Account Management", taskUserAccount, "{0CCE9235-69AE-11D9-BED3-505054503030}"},
	{"%%8279", "DS Access", taskDSChanges, "{0CCE923C-69AE-11D9-BED3-505054503030}"},
	{"%%8280", "Account Logon", taskCredentialValidation, "{0CCE923F-69AE-11D9-BED3-505054503030}"},
	{"%%8280", "Account Logon", taskKerberosAuth, "{0CCE9242-69AE-11D9-BED3-505054503030}"},
}

// auditPolicyChanges are success or failure removed, success or failure added, and both.
var auditPolicyChanges = []string{"%%8448", "%%8450", "%%8449", "%%8451", "%%8448, %%8450", "%%8449, %%8451"}

func generateAuditPolicyChanged(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	policy := auditPolicies[r.Intn(len(auditPolicies))]            // #nosec G404
	changes := auditPolicyChanges[r.Intn(len(auditPolicyChanges))] // #nosec G404

	data := append(subjectFields(r, opts, systemAccount),
		EventDataField{Name: "CategoryId", Value: policy.categoryID},
		EventDataField{Name: "SubcategoryId", Value: fmt.Sprintf("%%%%%d", policy.task)},
		EventDataField{Name: "SubcategoryGuid", Value: policy.guid},
		EventDataField{Name: "AuditPolicyChanges", Value: changes},
	)
	msg := fmt.Sprintf("System audit policy was changed.\n\nSubject:\n\tAccount Name:\t\t%s\n\nAudit Policy Change:\n\tCategory:\t\t%s\n\tSubcategory:\t\t%s",
		data[1].Value, policy.category, auditSubcategories[policy.task])
	return data, msg
}

// domainPolicyChange is one attribute of a domain policy that somebody changed.
type domainPolicyChange struct{ policy, attribute, value string }

// domainPolicyChanges has only values whose form Microsoft's page tells.
var domainPolicyChanges = []domainPolicyChange{
	{"Password Policy", "PasswordProperties", "1"},
	{"Password Policy", "MinPasswordLength", "8"},
	{"Password Policy", "PasswordHistoryLength", "24"},
	{"Lockout Policy", "LockoutThreshold", "5"},
}

func generateDomainPolicyChanged(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	changes := domainPolicyChanges
	if opts.controlsDomain() { // an attribute of the domain belongs to no policy
		changes = append(slices.Clone(changes), domainPolicyChange{"-", "MachineAccountQuota", "10"})
	}
	change := changes[r.Intn(len(changes))] // #nosec G404
	data := slices.Concat([]EventDataField{
		{Name: "DomainPolicyChanged", Value: change.policy},
		{Name: "DomainName", Value: opts.localDomain()},
		{Name: "DomainSid", Value: opts.domainSID(opts.localDomain())},
	}, subjectFields(r, opts, systemAccount), []EventDataField{noPrivileges})
	for _, attribute := range []string{
		"MinPasswordAge", "MaxPasswordAge", "ForceLogoff", "LockoutThreshold", "LockoutObservationWindow",
		"LockoutDuration", "PasswordProperties", "MinPasswordLength", "PasswordHistoryLength",
		"MachineAccountQuota", "MixedDomainMode", "DomainBehaviorVersion", "OemInformation",
	} {
		value := "-" // not changed
		if attribute == change.attribute {
			value = change.value
		}
		data = append(data, EventDataField{Name: attribute, Value: value})
	}
	msg := fmt.Sprintf("Domain Policy was changed.\n\nChange Type:\t\t%s modified\n\nSubject:\n\tAccount Name:\t\t%s\n\nDomain:\t%s",
		change.policy, fieldValue(data, "SubjectUserName"), opts.localDomain())
	return data, msg
}

func generateFirewallRuleAdded(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	ruleName := fmt.Sprintf("Allow-%s-In", []string{"HTTP", "HTTPS", "RDP", "SMB", "DNS", "WinRM"}[r.Intn(6)]) // #nosec G404
	data := []EventDataField{
		{Name: "ProfileChanged", Value: "All"},
		{Name: "RuleId", Value: RandomGUID(r)},
		{Name: "RuleName", Value: ruleName},
	}
	msg := fmt.Sprintf("A rule was added to the Windows Firewall exception list.\n\nRule Name:\t%s", ruleName)
	return data, msg
}

func generateFirewallRuleModified(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	ruleName := fmt.Sprintf("Allow-%s-In", []string{"HTTP", "HTTPS", "RDP", "SMB"}[r.Intn(4)]) // #nosec G404
	data := []EventDataField{
		{Name: "ProfileChanged", Value: "Domain"},
		{Name: "RuleId", Value: RandomGUID(r)},
		{Name: "RuleName", Value: ruleName},
	}
	msg := fmt.Sprintf("A rule was modified in the Windows Firewall exception list.\n\nRule Name:\t%s", ruleName)
	return data, msg
}

func generateFirewallRuleDeleted(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	ruleName := fmt.Sprintf("Allow-%s-In", []string{"HTTP", "HTTPS", "RDP"}[r.Intn(3)]) // #nosec G404
	data := []EventDataField{
		{Name: "ProfileChanged", Value: "All"},
		{Name: "RuleId", Value: RandomGUID(r)},
		{Name: "RuleName", Value: ruleName},
	}
	msg := fmt.Sprintf("A rule was deleted from the Windows Firewall exception list.\n\nRule Name:\t%s", ruleName)
	return data, msg
}

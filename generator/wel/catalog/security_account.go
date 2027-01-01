package catalog

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
)

func init() {
	registerSecurity(
		EventDefinition{EventID: 4720, Task: taskUserAccount, Generate: generateUserAccountCreated},
		EventDefinition{EventID: 4722, Task: taskUserAccount, Generate: accountEvent("A user account was enabled.")},
		EventDefinition{EventID: 4723, Task: taskUserAccount, Generate: generatePasswordChange},
		EventDefinition{EventID: 4724, Task: taskUserAccount, Generate: accountEvent("An attempt was made to reset an account's password.")},
		EventDefinition{EventID: 4725, Task: taskUserAccount, Generate: accountEvent("A user account was disabled.")},
		EventDefinition{EventID: 4726, Task: taskUserAccount, Generate: accountEvent("A user account was deleted.", noPrivileges)},
		EventDefinition{EventID: 4738, Task: taskUserAccount, Generate: generateUserAccountChanged},
		EventDefinition{EventID: 4740, Task: taskUserAccount, Generate: generateAccountLockedOut},
		EventDefinition{EventID: 4767, Task: taskUserAccount, Generate: accountEvent("A user account was unlocked.")},
		EventDefinition{EventID: 4781, Task: taskUserAccount, Generate: generateAccountNameChanged},
		EventDefinition{EventID: 4798, Task: taskUserAccount, Generate: generateGroupMembershipEnum},
		EventDefinition{EventID: 4799, Task: taskSecurityGroup, Generate: generateLocalGroupMembershipEnum},
	)

	// Each event about a local group has a twin about a global one, with the same fields:
	// https://learn.microsoft.com/en-us/previous-versions/windows/it-pro/windows-10/security/threat-protection/auditing/audit-security-group-management
	for _, ev := range []struct {
		local, global int
		text, heading string
		member        bool // tells who was added or removed
		attributes    bool // tells the attributes of the group
	}{
		{4731, 4727, "A security-enabled %s group was created.", "New Group", false, true},
		{4732, 4728, "A member was added to a security-enabled %s group.", "Group", true, false},
		{4733, 4729, "A member was removed from a security-enabled %s group.", "Group", true, false},
		{4734, 4730, "A security-enabled %s group was deleted.", "Group", false, false},
		{4735, 4737, "A security-enabled %s group was changed.", "Group", false, true},
	} {
		registerSecurity(
			EventDefinition{
				EventID: ev.local, Task: taskSecurityGroup,
				Generate: groupEvent(fmt.Sprintf(ev.text, "local"), ev.heading, false, ev.member, ev.attributes),
			},
			EventDefinition{
				EventID: ev.global, Task: taskSecurityGroup,
				NeedsDomain: true, // Microsoft: "generates only for domain groups"
				Generate:    groupEvent(fmt.Sprintf(ev.text, "global"), ev.heading, true, ev.member, ev.attributes),
			},
		)
	}
}

// noPrivileges says that no privilege was needed.
var noPrivileges = EventDataField{Name: "PrivilegeList", Value: "-"}

// targetFields are the fields of the account or group that an event is about.
func targetFields(name, domain, sid string) []EventDataField {
	return []EventDataField{
		{Name: "TargetUserName", Value: name},
		{Name: "TargetDomainName", Value: domain},
		{Name: "TargetSid", Value: sid},
	}
}

func accountMessage(text, heading string, data []EventDataField) string {
	return fmt.Sprintf("%s\n\nSubject:\n\tAccount Name:\t\t%s\n\n%s:\n\tAccount Name:\t\t%s",
		text, fieldValue(data, "SubjectUserName"), heading, fieldValue(data, "TargetUserName"))
}

// accountEvent generates an event that only tells who did something to an account.
func accountEvent(text string, more ...EventDataField) generateFunc {
	return func(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
		target := opts.pickUser(r)
		subject := subjectFields(r, opts, systemAccount)
		data := slices.Concat(targetFields(target, opts.localDomain(), opts.accountSID(opts.localDomain(), target)), subject, more)
		return data, accountMessage(text, "Target Account", data)
	}
}

// Texts that the attributes of an account have instead of a value.
const (
	valueNotSet = "%%1793"
	valueNever  = "%%1794"
	valueAll    = "%%1797"
)

func generateUserAccountCreated(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	target := opts.pickUser(r)
	subject := subjectFields(r, opts, systemAccount)
	// A domain leaves out what nobody set, and a host says so for its local accounts.
	displayName, unset, logonHours := target, "-", valueNotSet
	if !opts.controlsDomain() {
		displayName, unset, logonHours = valueNotSet, valueNotSet, valueAll
	}
	data := slices.Concat(targetFields(target, opts.localDomain(), opts.accountSID(opts.localDomain(), target)), subject, []EventDataField{
		noPrivileges,
		{Name: "SamAccountName", Value: target},
		{Name: "DisplayName", Value: displayName},
		{Name: "UserPrincipalName", Value: opts.principalName(target)},
		{Name: "HomeDirectory", Value: unset},
		{Name: "HomePath", Value: unset},
		{Name: "ScriptPath", Value: unset},
		{Name: "ProfilePath", Value: unset},
		{Name: "UserWorkstations", Value: unset},
		{Name: "PasswordLastSet", Value: valueNever},
		{Name: "AccountExpires", Value: valueNever},
		{Name: "PrimaryGroupId", Value: "513"},
		{Name: "AllowedToDelegateTo", Value: "-"},
		{Name: "OldUacValue", Value: "0x0"},
		{Name: "NewUacValue", Value: "0x15"},
		{Name: "UserAccountControl", Value: "\n\t\t%%2080\n\t\t%%2082\n\t\t%%2084"},
		{Name: "UserParameters", Value: unset},
		{Name: "SidHistory", Value: "-"},
		{Name: "LogonHours", Value: logonHours},
	})
	return data, accountMessage("A user account was created.", "New Account", data)
}

func generatePasswordChange(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	target := opts.pickUser(r)
	// Users change their own password. An administrator resets it, which is 4724.
	sid := opts.accountSID(opts.localDomain(), target)
	data := slices.Concat(targetFields(target, opts.localDomain(), sid),
		account{sid: sid, name: target, domain: opts.localDomain()}.fields(RandomLogonID(r)),
		[]EventDataField{noPrivileges})
	return data, accountMessage("An attempt was made to change an account's password.", "Target Account", data)
}

// generateUserAccountChanged makes an account need a password, which then never expires.
func generateUserAccountChanged(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	target := opts.pickUser(r)
	subject := subjectFields(r, opts, systemAccount)
	sid := opts.accountSID(opts.localDomain(), target)
	// A domain tells only what changed. A host repeats the other attributes of a local
	// account.
	same := func(value string) string {
		if opts.controlsDomain() {
			return "-"
		}
		return value
	}
	data := slices.Concat([]EventDataField{{Name: "Dummy", Value: "-"}}, targetFields(target, opts.localDomain(), sid), subject, []EventDataField{
		noPrivileges,
		{Name: "SamAccountName", Value: same(target)},
		{Name: "DisplayName", Value: same(valueNotSet)},
		{Name: "UserPrincipalName", Value: "-"},
		{Name: "HomeDirectory", Value: same(valueNotSet)},
		{Name: "HomePath", Value: same(valueNotSet)},
		{Name: "ScriptPath", Value: same(valueNotSet)},
		{Name: "ProfilePath", Value: same(valueNotSet)},
		{Name: "UserWorkstations", Value: same(valueNotSet)},
		{Name: "PasswordLastSet", Value: same(valueNever)},
		{Name: "AccountExpires", Value: same(valueNever)},
		{Name: "PrimaryGroupId", Value: same("513")},
		{Name: "AllowedToDelegateTo", Value: "-"},
		{Name: "OldUacValue", Value: "0x15"},
		{Name: "NewUacValue", Value: "0x211"},
		{Name: "UserAccountControl", Value: "\n\t\t%%2050\n\t\t%%2089"},
		{Name: "UserParameters", Value: same(valueNotSet)},
		{Name: "SidHistory", Value: "-"},
		{Name: "LogonHours", Value: same(valueAll)},
	})
	return data, accountMessage("A user account was changed.", "Target Account", data)
}

func generateAccountLockedOut(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	target := opts.pickUser(r)
	// Windows writes the computer that the failed logons came from as the domain.
	// Like those logons, they come from any computer, which can be the host itself. It is
	// always the computer that locks an account out.
	data := append(targetFields(target, PickHostname(r, opts.Hostnames), opts.accountSID(opts.localDomain(), target)),
		opts.computer().fields("")...)
	return data, accountMessage("A user account was locked out.", "Account That Was Locked Out", data)
}

func generateAccountNameChanged(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	oldName, newName := opts.pickUser(r), opts.pickUser(r)
	if newName == oldName {
		newName += "2"
	}
	data := slices.Concat([]EventDataField{
		{Name: "OldTargetUserName", Value: oldName},
		{Name: "NewTargetUserName", Value: newName},
		{Name: "TargetDomainName", Value: opts.localDomain()},
		{Name: "TargetSid", Value: opts.accountSID(opts.localDomain(), oldName)},
	}, subjectFields(r, opts, systemAccount), []EventDataField{noPrivileges})
	msg := fmt.Sprintf("The name of an account was changed.\n\nSubject:\n\tAccount Name:\t\t%s\n\nTarget Account:\n\tOld Account Name:\t%s\n\tNew Account Name:\t%s",
		fieldValue(data, "SubjectUserName"), oldName, newName)
	return data, msg
}

func generateGroupMembershipEnum(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	target := opts.pickUser(r)
	data := enumeration(r, opts, targetFields(target, opts.localDomain(), opts.accountSID(opts.localDomain(), target)))
	return data, accountMessage("A user's local group membership was enumerated.", "User", data)
}

func generateLocalGroupMembershipEnum(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	data := enumeration(r, opts, targetFields("Administrators", "Builtin", "S-1-5-32-544"))
	return data, accountMessage("A security-enabled local group membership was enumerated.", "Group", data)
}

// enumeration returns the fields of an event about a program that lists the groups or the
// members of target.
func enumeration(r *rand.Rand, opts *GenerateOpts, target []EventDataField) []EventDataField {
	subject := subjectFields(r, opts, anyService...)
	return slices.Concat(target, subject, []EventDataField{
		{Name: "CallerProcessId", Value: RandomProcessID(r)},
		{Name: "CallerProcessName", Value: programOf(subject, `C:\Windows\System32\mmc.exe`)},
	})
}

// groupEvent generates an event about a group, which is one of the domain when it is
// global, and one of the host when it is not.
func groupEvent(text, heading string, global, member, attributes bool) generateFunc {
	return func(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
		name := fmt.Sprintf("Group-%d", r.Intn(100)) // #nosec G404
		subject := subjectFields(r, opts, systemAccount)
		domain, memberName := opts.localDomain(), opts.localMember
		if global {
			domain, memberName = opts.DomainName, opts.userDN
		}

		var msg strings.Builder
		fmt.Fprintf(&msg, "%s\n\nSubject:\n\tAccount Name:\t\t%s\n\n", text, fieldValue(subject, "SubjectUserName"))
		var data []EventDataField
		if member {
			user := opts.pickUser(r)
			who, whoSID := memberName(user), opts.userSID(user)
			data = append(data, EventDataField{Name: "MemberName", Value: who}, EventDataField{Name: "MemberSid", Value: whoSID})
			fmt.Fprintf(&msg, "Member:\n\tSecurity ID:\t\t%s\n\tAccount Name:\t\t%s\n\n", whoSID, who)
		}
		data = slices.Concat(data, targetFields(name, domain, opts.accountSID(domain, name)), subject, []EventDataField{noPrivileges})
		fmt.Fprintf(&msg, "%s:\n\tGroup Name:\t\t%s", heading, name)
		if attributes {
			data = append(data, EventDataField{Name: "SamAccountName", Value: name}, EventDataField{Name: "SidHistory", Value: "-"})
		}
		return data, msg.String()
	}
}

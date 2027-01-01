package catalog

import (
	"cmp"
	"fmt"
	"math/rand"
	"slices"
)

func init() {
	registerSecurity(
		EventDefinition{EventID: 4624, Version: 2, Task: taskLogon, Generate: generateLogonSuccess},
		EventDefinition{EventID: 4625, Task: taskLogon, TaskOf: logonFailureTask, Keywords: keywordsAuditFailure, Generate: generateLogonFailure},
		EventDefinition{EventID: 4634, Task: taskLogoff, Generate: generateLogoff},
		EventDefinition{EventID: 4647, Task: taskLogoff, Generate: generateUserLogoff},
		EventDefinition{EventID: 4648, Task: taskLogon, Generate: generateExplicitCredLogon},
		EventDefinition{EventID: 4778, Task: taskOtherLogon, Generate: generateSessionReconnected},
		EventDefinition{EventID: 4779, Task: taskOtherLogon, Generate: generateSessionDisconnected},
		EventDefinition{EventID: 4800, Task: taskOtherLogon, Generate: desktopEvent("The workstation was locked.")},
		EventDefinition{EventID: 4801, Task: taskOtherLogon, Generate: desktopEvent("The workstation was unlocked.")},
		EventDefinition{EventID: 4802, Task: taskOtherLogon, Generate: desktopEvent("The screen saver was invoked.")},
		EventDefinition{EventID: 4803, Task: taskOtherLogon, Generate: desktopEvent("The screen saver was dismissed.")},
	)
}

// statusLockedOut is STATUS_ACCOUNT_LOCKED_OUT.
const statusLockedOut = "0xc0000234"

// logonFailureTask is the subcategory of a logon that failed. Only one to an account that
// is locked out belongs to Account Lockout:
// https://learn.microsoft.com/en-us/previous-versions/windows/it-pro/windows-10/security/threat-protection/auditing/audit-account-lockout
func logonFailureTask(data []EventDataField) int {
	if fieldValue(data, "Status") == statusLockedOut {
		return taskAccountLockout
	}
	return taskLogon
}

// logonSource says where a logon comes from: the workstation, the address and the port that
// Windows writes for it.
type logonSource int

const (
	fromNowhere  logonSource = iota // only dashes
	fromConsole                     // this host, its loopback address, and port 0
	fromLoopback                    // the loopback address of IPv6, and port 0
	fromDesktop                     // this host, the address of the client, and port 0
	fromNetwork                     // the address and the port of the client
	fromNTLM                        // the same, and the name of the client, which NTLM sends
)

// logonWay is a way to log on. Windows always writes these values together.
type logonWay struct {
	logonType, process, pkg string
	source                  logonSource
	// program is the one on this host that asked for the logon. There is none when a
	// client did it over the network.
	program string
	// ticket is set when a Kerberos ticket belongs to the logon on a host in a domain.
	ticket bool
}

// logonWays are the ways to log on. The values are those in recordings of Windows 10 and
// Windows Server 2016 and 2019 at https://github.com/OTRF/Security-Datasets, and on
// Microsoft's page on 4624. No recording has types 4 and 8. Like the logons of type 2 that
// have the process Advapi, they come from a program that calls LogonUser, so they have the
// values of those: a task of the Task Scheduler, and a web server with Basic authentication.
// The blanks at the end of some names are in all recordings.
var logonWays = []logonWay{
	{"2", "User32 ", "Negotiate", fromConsole, serviceHost, false},
	{"3", "Kerberos", "Kerberos", fromNetwork, "-", true},
	{"3", "NtLmSsp ", "NTLM", fromNTLM, "-", false},
	{"4", "Advapi  ", "Negotiate", fromNowhere, serviceHost, false},
	{"5", "Advapi  ", "Negotiate", fromNowhere, `C:\Windows\System32\services.exe`, false},
	{"7", "User32 ", "Negotiate", fromConsole, serviceHost, false},
	{"8", "Advapi  ", "Negotiate", fromNowhere, `C:\Windows\System32\inetsrv\w3wp.exe`, false},
	{"9", "seclogo", "Negotiate", fromLoopback, serviceHost, false},
	{"10", "User32 ", "Negotiate", fromDesktop, serviceHost, true},
	{"11", "User32 ", "Negotiate", fromConsole, serviceHost, false},
}

// pickLogonWay draws a way to log on that the host has and fits allows.
func (o *GenerateOpts) pickLogonWay(r *rand.Rand, fits func(logonWay) bool) logonWay {
	ways := slices.DeleteFunc(slices.Clone(logonWays), func(w logonWay) bool {
		switch {
		case w.pkg == "Kerberos" && o.Workgroup != "":
			return true
		// A cached logon is one of a domain account while no domain controller can be
		// reached, so a controller has none.
		case w.logonType == "11" && (o.Workgroup != "" || o.controlsDomain()):
			return true
		}
		return !fits(w)
	})
	return ways[r.Intn(len(ways))] // #nosec G404
}

// origin returns the workstation, the address and the port of a logon.
func (w logonWay) origin(r *rand.Rand, opts *GenerateOpts) (host, ip, port string) {
	switch w.source {
	case fromConsole:
		return opts.Computer, "127.0.0.1", "0"
	case fromLoopback:
		return "-", "::1", "0"
	case fromDesktop:
		return opts.Computer, PickIP(r, opts.IPs), "0"
	case fromNetwork:
		return "-", PickIP(r, opts.IPs), RandomPort(r)
	case fromNTLM:
		return PickHostname(r, opts.Hostnames), PickIP(r, opts.IPs), RandomPort(r)
	default:
		return "-", "-", "-"
	}
}

// nobody is the subject of an event that no account on this host caused.
func nobody() account { return account{sid: "S-1-0-0", name: "-", domain: "-", logonID: "0x0"} }

// asker returns who asks for the logon of target, and the process that does it.
func (w logonWay) asker(r *rand.Rand, opts *GenerateOpts, target account) (subject []EventDataField, pid string) {
	switch {
	case w.program == "-":
		return nobody().fields(""), "0x0"
	case w.logonType == "9": // users add credentials to their own session
		return target.fields(RandomLogonID(r)), RandomProcessID(r)
	}
	return opts.computer().fields(""), RandomProcessID(r)
}

// elevated tells whether the token of a logon is elevated. User Account Control gives users
// who sit at the host a token without the rights of an administrator. It does not apply to
// services and the built-in administrator.
func (w logonWay) elevated(r *rand.Rand, target account) bool {
	switch {
	case target.logonID != "" || target.name == administrator:
		return true
	case slices.Contains(desktopLogons, w.logonType) || w.logonType == "7":
		return false
	}
	return r.Intn(2) == 0 // #nosec G404
}

func generateLogonSuccess(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	user := PickUsername(r, opts.Usernames)
	logonID := RandomLogonID(r)
	way := opts.pickLogonWay(r, func(logonWay) bool { return true })

	// Windows logs the accounts of services on as a service, and never off.
	var services []string
	if way.logonType == "5" {
		services = anyService
	}
	target := opts.account(user, opts.userSID(user), services...)
	isElevated := way.elevated(r, target)
	if target.logonID != "" {
		logonID = target.logonID
	} else if opts.State != nil {
		opts.State.addLogonSession(LogonSession{
			LogonID: logonID, Username: target.name, DomainName: target.domain,
			sid: target.sid, logonType: way.logonType, number: randomSessionNumber(r), elevated: isElevated,
		})
	}

	lmPackage, keyLength := "-", "0"
	if way.pkg == "NTLM" { // only NTLM has them
		lmPackage, keyLength = "NTLM V2", "128"
	}
	guid := noGUID
	if way.ticket {
		guid = opts.logonGUID(r)
	}
	impersonation := "%%1833" // impersonation, which only a client can change
	if way.logonType == "3" {
		impersonation = RandomImpersonationLevel(r)
	}
	elevated := "%%1843" // no
	if isElevated {
		elevated = "%%1842" // yes
	}
	restricted := "-"
	if way.logonType == "10" { // only a remote desktop session tells
		restricted = "%%1843"
	}
	outboundUser, outboundDomain := "-", "-"
	if way.logonType == "9" { // new credentials for the network
		outboundUser, outboundDomain = opts.pickUser(r), opts.DomainName
	}
	host, ip, port := way.origin(r, opts)
	subject, pid := way.asker(r, opts, target)

	data := append(subject,
		EventDataField{Name: "TargetUserSid", Value: target.sid},
		EventDataField{Name: "TargetUserName", Value: target.name},
		EventDataField{Name: "TargetDomainName", Value: target.domain},
		EventDataField{Name: "TargetLogonId", Value: logonID},
		EventDataField{Name: "LogonType", Value: way.logonType},
		EventDataField{Name: "LogonProcessName", Value: way.process},
		EventDataField{Name: "AuthenticationPackageName", Value: way.pkg},
		EventDataField{Name: "WorkstationName", Value: host},
		EventDataField{Name: "LogonGuid", Value: guid},
		EventDataField{Name: "TransmittedServices", Value: "-"},
		EventDataField{Name: "LmPackageName", Value: lmPackage},
		EventDataField{Name: "KeyLength", Value: keyLength},
		EventDataField{Name: "ProcessId", Value: pid},
		EventDataField{Name: "ProcessName", Value: way.program},
		EventDataField{Name: "IpAddress", Value: ip},
		EventDataField{Name: "IpPort", Value: port},
		EventDataField{Name: "ImpersonationLevel", Value: impersonation},
		EventDataField{Name: "RestrictedAdminMode", Value: restricted},
		EventDataField{Name: "TargetOutboundUserName", Value: outboundUser},
		EventDataField{Name: "TargetOutboundDomainName", Value: outboundDomain},
		EventDataField{Name: "VirtualAccount", Value: "%%1843"},
		EventDataField{Name: "TargetLinkedLogonId", Value: "0x0"},
		EventDataField{Name: "ElevatedToken", Value: elevated},
	)

	msg := fmt.Sprintf("An account was successfully logged on.\n\nSubject:\n\tSecurity ID:\t\t%s\n\tAccount Name:\t\t%s\n\tLogon Type:\t\t%s\n\nNew Logon:\n\tSecurity ID:\t\t%s\n\tAccount Name:\t\t%s",
		data[0].Value, data[1].Value, way.logonType, target.sid, target.name)

	return data, msg
}

func generateLogonFailure(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	user := opts.pickUser(r)
	// Nobody checks new credentials for the network when they are given, so that never fails.
	way := opts.pickLogonWay(r, func(w logonWay) bool { return w.logonType != "9" && w.pkg != "Kerberos" })

	// The reason is a message of Windows, which the event names by its number.
	statusCodes := []struct{ status, subStatus, reasonCode, reason string }{
		{"0xc000006d", "0xc000006a", "%%2313", "Unknown user name or bad password."},
		{"0xc000006d", "0xc0000064", "%%2313", "Unknown user name or bad password."},
		{statusLockedOut, "0x0", "%%2307", "Account locked out."},
		{"0xc0000072", "0x0", "%%2310", "Account currently disabled."},
		{"0xc000006f", "0x0", "%%2311", "Account logon time restriction violation."},
		{"0xc0000071", "0x0", "%%2309", "The specified account's password has expired."},
	}
	s := statusCodes[r.Intn(len(statusCodes))] // #nosec G404
	host, ip, port := way.origin(r, opts)
	subject, pid := way.asker(r, opts, account{})

	data := append(subject,
		EventDataField{Name: "TargetUserSid", Value: "S-1-0-0"},
		EventDataField{Name: "TargetUserName", Value: user},
		EventDataField{Name: "TargetDomainName", Value: opts.DomainName},
		EventDataField{Name: "Status", Value: s.status},
		EventDataField{Name: "FailureReason", Value: s.reasonCode},
		EventDataField{Name: "SubStatus", Value: s.subStatus},
		EventDataField{Name: "LogonType", Value: way.logonType},
		EventDataField{Name: "LogonProcessName", Value: way.process},
		EventDataField{Name: "AuthenticationPackageName", Value: way.pkg},
		EventDataField{Name: "WorkstationName", Value: host},
		EventDataField{Name: "TransmittedServices", Value: "-"},
		EventDataField{Name: "LmPackageName", Value: "-"},
		EventDataField{Name: "KeyLength", Value: "0"},
		EventDataField{Name: "ProcessId", Value: pid},
		EventDataField{Name: "ProcessName", Value: way.program},
		EventDataField{Name: "IpAddress", Value: ip},
		EventDataField{Name: "IpPort", Value: port},
	)

	msg := fmt.Sprintf("An account failed to log on.\n\nSubject:\n\tAccount Name:\t\t%s\n\tLogon Type:\t\t%s\n\nAccount For Which Logon Failed:\n\tAccount Name:\t\t%s\n\nFailure Information:\n\tFailure Reason:\t\t%s",
		data[1].Value, way.logonType, user, s.reason)

	return data, msg
}

// desktopLogons are the types of a logon that somebody sits at: interactive, remote
// interactive, and cached interactive. Microsoft's page on 4647 names the first two.
var desktopLogons = []string{"2", "10", "11"}

// randomSessionNumber draws the number of a desktop session.
func randomSessionNumber(r *rand.Rand) string { return fmt.Sprintf("%d", r.Intn(10)+1) } // #nosec G404

// drawSession draws a logon session of one of types from before the log begins.
func (o *GenerateOpts) drawSession(r *rand.Rand, types ...string) LogonSession {
	user := o.pickUser(r)
	way := o.pickLogonWay(r, func(w logonWay) bool { return len(types) == 0 || slices.Contains(types, w.logonType) })
	return LogonSession{
		LogonID: RandomLogonID(r), Username: user, DomainName: o.DomainName,
		sid: o.userSID(user), logonType: way.logonType, number: randomSessionNumber(r),
	}
}

// isOpenLike tells whether other has the type of s, and its user is not logging off.
func (s *LogonSession) isOpenLike(other *LogonSession) bool {
	return other.logonType == s.logonType && !other.leaving
}

// useSession returns a logon session of one of types. It is one that an earlier 4624 began,
// when there is such a one.
func (o *GenerateOpts) useSession(r *rand.Rand, types ...string) LogonSession {
	session := o.drawSession(r, types...)
	if o.State != nil {
		if s, ok := o.State.useLogonSession(session.isOpenLike, func(*LogonSession) {}); ok {
			return s
		}
	}
	return session
}

// isOver tells whether nothing but its end is missing in a session: the user of a desktop is
// logging off, and 4672 has listed the privileges of an elevated token.
func (s *LogonSession) isOver() bool {
	if slices.Contains(desktopLogons, s.logonType) {
		return s.leaving
	}
	return s.listed || !s.elevated
}

// targetLogon are the fields of the session that an event is about.
func targetLogon(s LogonSession) []EventDataField {
	return []EventDataField{
		{Name: "TargetUserSid", Value: s.sid},
		{Name: "TargetUserName", Value: s.Username},
		{Name: "TargetDomainName", Value: s.DomainName},
		{Name: "TargetLogonId", Value: s.LogonID},
	}
}

func generateLogoff(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	session := opts.drawSession(r)
	if opts.State != nil {
		if s, ok := opts.State.endLogonSession((*LogonSession).isOver); ok {
			s.sid, s.logonType = cmp.Or(s.sid, opts.userSID(s.Username)), cmp.Or(s.logonType, session.logonType)
			session = s
		}
	}
	data := append(targetLogon(session), EventDataField{Name: "LogonType", Value: session.logonType})
	msg := fmt.Sprintf("An account was logged off.\n\nSubject:\n\tAccount Name:\t\t%s\n\tLogon ID:\t\t%s",
		session.Username, session.LogonID)
	return data, msg
}

// generateUserLogoff generates the event of a user who begins to log off. The session is
// still there until the 4634 that follows.
func generateUserLogoff(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	session := opts.drawSession(r, desktopLogons...)
	if opts.State != nil {
		if s, ok := opts.State.leaveLogonSession(session.isOpenLike); ok {
			session = s
		}
	}
	msg := fmt.Sprintf("User initiated logoff:\n\nSubject:\n\tAccount Name:\t\t%s\n\tLogon ID:\t\t%s",
		session.Username, session.LogonID)
	return targetLogon(session), msg
}

// credentialUse is a use of explicit credentials: by the computer or by a user, for this
// host or for another one, in which program, and where the client is.
type credentialUse struct {
	byUser, remote bool
	program        string
	source         logonSource
}

// credentialUses are those in the recordings (see logonWays), and for a user the one on
// Microsoft's page on 4648.
var credentialUses = []credentialUse{
	{false, false, serviceHost, fromNowhere},
	{false, false, serviceHost, fromDesktop},
	{false, false, `C:\Windows\System32\winlogon.exe`, fromNowhere},
	{false, true, `C:\Windows\System32\taskhostw.exe`, fromNowhere},
	{true, false, serviceHost, fromLoopback}, // runas
	{true, true, powershell, fromNowhere},
}

func generateExplicitCredLogon(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	subject := subjectFields(r, opts, systemAccount)
	targetUser := opts.pickUser(r)
	byUser := !isService(subject)
	uses := slices.DeleteFunc(slices.Clone(credentialUses), func(u credentialUse) bool { return u.byUser != byUser })
	u := uses[r.Intn(len(uses))] // #nosec G404
	server := "localhost"
	if u.remote {
		server = PickHostname(r, opts.Hostnames)
	}
	_, ip, port := logonWay{source: u.source}.origin(r, opts)
	data := append(subject,
		EventDataField{Name: "LogonGuid", Value: noGUID}, // as on the page
		EventDataField{Name: "TargetUserName", Value: targetUser},
		EventDataField{Name: "TargetDomainName", Value: opts.DomainName},
		EventDataField{Name: "TargetLogonGuid", Value: opts.logonGUID(r)},
		EventDataField{Name: "TargetServerName", Value: server},
		EventDataField{Name: "TargetInfo", Value: server},
		EventDataField{Name: "ProcessId", Value: RandomProcessID(r)},
		EventDataField{Name: "ProcessName", Value: u.program},
		EventDataField{Name: "IpAddress", Value: ip},
		EventDataField{Name: "IpPort", Value: port},
	)

	msg := fmt.Sprintf("A logon was attempted using explicit credentials.\n\nSubject:\n\tAccount Name:\t\t%s\n\nAccount Whose Credentials Were Used:\n\tAccount Name:\t\t%s",
		data[1].Value, targetUser)

	return data, msg
}

// remoteSessionFields are the fields of an event about a remote desktop session.
func remoteSessionFields(r *rand.Rand, opts *GenerateOpts) []EventDataField {
	session := opts.useSession(r, "10")
	return []EventDataField{
		{Name: "AccountName", Value: session.Username},
		{Name: "AccountDomain", Value: session.DomainName},
		{Name: "LogonID", Value: session.LogonID},
		{Name: "SessionName", Value: fmt.Sprintf("RDP-Tcp#%d", r.Intn(100))}, // #nosec G404
		{Name: "ClientName", Value: PickHostname(r, opts.Hostnames)},
		{Name: "ClientAddress", Value: PickIP(r, opts.IPs)},
	}
}

func generateSessionReconnected(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	data := remoteSessionFields(r, opts)
	return data, fmt.Sprintf("A session was reconnected to a Window Station.\n\nAccount Name:\t%s\nSession Name:\t%s",
		data[0].Value, data[3].Value)
}

func generateSessionDisconnected(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	data := remoteSessionFields(r, opts)
	return data, fmt.Sprintf("A session was disconnected from a Window Station.\n\nAccount Name:\t%s\nSession Name:\t%s",
		data[0].Value, data[3].Value)
}

// desktopEvent generates an event about the desktop of a user.
func desktopEvent(text string) generateFunc {
	return func(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
		session := opts.useSession(r, desktopLogons...)
		data := append(targetLogon(session), EventDataField{Name: "SessionId", Value: session.number})
		return data, fmt.Sprintf("%s\n\nSubject:\n\tAccount Name:\t\t%s", text, session.Username)
	}
}

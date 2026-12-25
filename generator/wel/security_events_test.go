package wel

import (
	"encoding/xml"
	"math/rand"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/generator/wel/catalog"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

const subjectNames = "SubjectUserSid SubjectUserName SubjectDomainName SubjectLogonId"

// securityEvents has the version, the task and the fields in the example on Microsoft's
// page about each event. SUBJECT stands for subjectNames:
// https://learn.microsoft.com/en-us/previous-versions/windows/it-pro/windows-10/security/threat-protection/auditing/event-4624
// 4727 to 4730 and 4737 have no page. They have "all event fields, XML, and recommendations"
// of 4731 to 4735:
// https://learn.microsoft.com/en-us/previous-versions/windows/it-pro/windows-10/security/threat-protection/auditing/audit-security-group-management
var securityEvents = []struct {
	id, version, task int
	fields            string
}{
	{1102, 0, 104, "SUBJECT"},
	{4608, 0, 12288, ""},
	{4610, 0, 12289, "AuthenticationPackageName"},
	{4611, 0, 12289, "SUBJECT LogonProcessName"},
	{4616, 1, 12288, "SUBJECT PreviousTime NewTime ProcessId ProcessName"},
	{4622, 0, 12289, "SecurityPackageName"},
	{4624, 2, 12544, "SUBJECT TargetUserSid TargetUserName TargetDomainName TargetLogonId LogonType LogonProcessName " +
		"AuthenticationPackageName WorkstationName LogonGuid TransmittedServices LmPackageName KeyLength ProcessId " +
		"ProcessName IpAddress IpPort ImpersonationLevel RestrictedAdminMode TargetOutboundUserName " +
		"TargetOutboundDomainName VirtualAccount TargetLinkedLogonId ElevatedToken"},
	{4625, 0, 12546, "SUBJECT TargetUserSid TargetUserName TargetDomainName Status FailureReason SubStatus LogonType " +
		"LogonProcessName AuthenticationPackageName WorkstationName TransmittedServices LmPackageName KeyLength " +
		"ProcessId ProcessName IpAddress IpPort"},
	{4634, 0, 12545, "TargetUserSid TargetUserName TargetDomainName TargetLogonId LogonType"},
	{4647, 0, 12545, "TargetUserSid TargetUserName TargetDomainName TargetLogonId"},
	{4648, 0, 12544, "SUBJECT LogonGuid TargetUserName TargetDomainName TargetLogonGuid TargetServerName TargetInfo ProcessId " +
		"ProcessName IpAddress IpPort"},
	{4656, 1, 12800, "SUBJECT ObjectServer ObjectType ObjectName HandleId TransactionId AccessList AccessReason AccessMask " +
		"PrivilegeList RestrictedSidCount ProcessId ProcessName ResourceAttributes"},
	{4657, 0, 12801, "SUBJECT ObjectName ObjectValueName HandleId OperationType OldValueType OldValue NewValueType NewValue ProcessId " +
		"ProcessName"},
	{4658, 0, 12800, "SUBJECT ObjectServer HandleId ProcessId ProcessName"},
	{4660, 0, 12800, "SUBJECT ObjectServer HandleId ProcessId ProcessName TransactionId"},
	{4662, 0, 14080, "SUBJECT ObjectServer ObjectType ObjectName OperationType HandleId AccessList AccessMask Properties " +
		"AdditionalInfo AdditionalInfo2"},
	{4663, 1, 12800, "SUBJECT ObjectServer ObjectType ObjectName HandleId AccessList AccessMask ProcessId ProcessName " +
		"ResourceAttributes"},
	{4670, 0, 13570, "SUBJECT ObjectServer ObjectType ObjectName HandleId OldSd NewSd ProcessId ProcessName"},
	{4672, 0, 12548, "SUBJECT PrivilegeList"},
	{4673, 0, 13056, "SUBJECT ObjectServer Service PrivilegeList ProcessId ProcessName"},
	{4674, 0, 13056, "SUBJECT ObjectServer ObjectType ObjectName HandleId AccessMask PrivilegeList ProcessId ProcessName"},
	{4688, 2, 13312, "SUBJECT NewProcessId NewProcessName TokenElevationType ProcessId CommandLine TargetUserSid TargetUserName " +
		"TargetDomainName TargetLogonId ParentProcessName MandatoryLabel"},
	{4689, 0, 13313, "SUBJECT Status ProcessId ProcessName"},
	{4697, 0, 12289, "SUBJECT ServiceName ServiceFileName ServiceType ServiceStartType ServiceAccount"},
	{4703, 0, 13570, "SUBJECT TargetUserSid TargetUserName TargetDomainName TargetLogonId ProcessName ProcessId " +
		"EnabledPrivilegeList DisabledPrivilegeList"},
	{4704, 0, 13570, "SUBJECT TargetSid PrivilegeList"},
	{4705, 0, 13570, "SUBJECT TargetSid PrivilegeList"},
	{4719, 0, 13568, "SUBJECT CategoryId SubcategoryId SubcategoryGuid AuditPolicyChanges"},
	{4720, 0, 13824, "TargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList SamAccountName DisplayName " +
		"UserPrincipalName HomeDirectory HomePath ScriptPath ProfilePath UserWorkstations PasswordLastSet " +
		"AccountExpires PrimaryGroupId AllowedToDelegateTo OldUacValue NewUacValue UserAccountControl " +
		"UserParameters SidHistory LogonHours"},
	{4722, 0, 13824, "TargetUserName TargetDomainName TargetSid SUBJECT"},
	{4723, 0, 13824, "TargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList"},
	{4724, 0, 13824, "TargetUserName TargetDomainName TargetSid SUBJECT"},
	{4725, 0, 13824, "TargetUserName TargetDomainName TargetSid SUBJECT"},
	{4726, 0, 13824, "TargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList"},
	{4727, 0, 13826, "TargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList SamAccountName SidHistory"},
	{4728, 0, 13826, "MemberName MemberSid TargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList"},
	{4729, 0, 13826, "MemberName MemberSid TargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList"},
	{4730, 0, 13826, "TargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList"},
	{4731, 0, 13826, "TargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList SamAccountName SidHistory"},
	{4732, 0, 13826, "MemberName MemberSid TargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList"},
	{4733, 0, 13826, "MemberName MemberSid TargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList"},
	{4734, 0, 13826, "TargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList"},
	{4735, 0, 13826, "TargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList SamAccountName SidHistory"},
	{4737, 0, 13826, "TargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList SamAccountName SidHistory"},
	{4738, 0, 13824, "Dummy TargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList SamAccountName DisplayName " +
		"UserPrincipalName HomeDirectory HomePath ScriptPath ProfilePath UserWorkstations PasswordLastSet " +
		"AccountExpires PrimaryGroupId AllowedToDelegateTo OldUacValue NewUacValue UserAccountControl " +
		"UserParameters SidHistory LogonHours"},
	{4739, 0, 13569, "DomainPolicyChanged DomainName DomainSid SUBJECT PrivilegeList MinPasswordAge MaxPasswordAge ForceLogoff " +
		"LockoutThreshold LockoutObservationWindow LockoutDuration PasswordProperties MinPasswordLength " +
		"PasswordHistoryLength MachineAccountQuota MixedDomainMode DomainBehaviorVersion OemInformation"},
	{4740, 0, 13824, "TargetUserName TargetDomainName TargetSid SUBJECT"},
	{4767, 0, 13824, "TargetUserName TargetDomainName TargetSid SUBJECT"},
	{4768, 2, 14339, "TargetUserName TargetDomainName TargetSid ServiceName ServiceSid TicketOptions Status TicketEncryptionType " +
		"PreAuthType IpAddress IpPort CertIssuerName CertSerialNumber CertThumbprint ResponseTicket " +
		"AccountSupportedEncryptionTypes AccountAvailableKeys " +
		"ServiceSupportedEncryptionTypes ServiceAvailableKeys DCSupportedEncryptionTypes DCAvailableKeys " +
		"ClientAdvertizedEncryptionTypes SessionKeyEncryptionType PreAuthEncryptionType"},
	{4769, 2, 14337, "TargetUserName TargetDomainName ServiceName ServiceSid TicketOptions TicketEncryptionType IpAddress IpPort " +
		"Status LogonGuid TransmittedServices RequestTicketHash ResponseTicketHash AccountSupportedEncryptionTypes " +
		"AccountAvailableKeys ServiceSupportedEncryptionTypes ServiceAvailableKeys DCSupportedEncryptionTypes " +
		"DCAvailableKeys ClientAdvertizedEncryptionTypes SessionKeyEncryptionType"},
	{4770, 0, 14337, "TargetUserName TargetDomainName ServiceName ServiceSid TicketOptions TicketEncryptionType IpAddress IpPort"},
	{4771, 0, 14339, "TargetUserName TargetSid ServiceName TicketOptions Status PreAuthType IpAddress IpPort CertIssuerName CertSerialNumber CertThumbprint"},
	{4776, 0, 14336, "PackageName TargetUserName Workstation Status"},
	{4778, 0, 12551, "AccountName AccountDomain LogonID SessionName ClientName ClientAddress"},
	{4779, 0, 12551, "AccountName AccountDomain LogonID SessionName ClientName ClientAddress"},
	{4781, 0, 13824, "OldTargetUserName NewTargetUserName TargetDomainName TargetSid SUBJECT PrivilegeList"},
	{4798, 0, 13824, "TargetUserName TargetDomainName TargetSid SUBJECT CallerProcessId CallerProcessName"},
	{4799, 0, 13826, "TargetUserName TargetDomainName TargetSid SUBJECT CallerProcessId CallerProcessName"},
	{4800, 0, 12551, "TargetUserSid TargetUserName TargetDomainName TargetLogonId SessionId"},
	{4801, 0, 12551, "TargetUserSid TargetUserName TargetDomainName TargetLogonId SessionId"},
	{4802, 0, 12551, "TargetUserSid TargetUserName TargetDomainName TargetLogonId SessionId"},
	{4803, 0, 12551, "TargetUserSid TargetUserName TargetDomainName TargetLogonId SessionId"},
	{4946, 0, 13571, "ProfileChanged RuleId RuleName"},
	{4947, 0, 13571, "ProfileChanged RuleId RuleName"},
	{4948, 0, 13571, "ProfileChanged RuleId RuleName"},
	{5024, 0, 12292, ""},
	{5025, 0, 12292, ""},
	{5136, 0, 14081, "OpCorrelationID AppCorrelationID SUBJECT DSName DSType ObjectDN ObjectGUID ObjectClass " +
		"AttributeLDAPDisplayName AttributeSyntaxOID AttributeValue OperationType"},
	{5137, 0, 14081, "OpCorrelationID AppCorrelationID SUBJECT DSName DSType ObjectDN ObjectGUID ObjectClass"},
	{5139, 0, 14081, "OpCorrelationID AppCorrelationID SUBJECT DSName DSType OldObjectDN NewObjectDN ObjectGUID ObjectClass"},
	{5140, 1, 12808, "SUBJECT ObjectType IpAddress IpPort ShareName ShareLocalPath AccessMask AccessList"},
	{5141, 0, 14081, "OpCorrelationID AppCorrelationID SUBJECT DSName DSType ObjectDN ObjectGUID ObjectClass TreeDelete"},
	{5145, 0, 12811, "SUBJECT ObjectType IpAddress IpPort ShareName ShareLocalPath RelativeTargetName AccessMask AccessList " +
		"AccessReason"},
	{5156, 1, 12810, "ProcessID Application Direction SourceAddress SourcePort DestAddress DestPort Protocol FilterRTID " +
		"LayerName LayerRTID RemoteUserID RemoteMachineID"},
	{5157, 1, 12810, "ProcessID Application Direction SourceAddress SourcePort DestAddress DestPort Protocol FilterRTID " +
		"LayerName LayerRTID RemoteUserID RemoteMachineID"},
}

// A few events belong to one of several audit subcategories.
var otherTasks = map[int][]int{
	4625: {12544},        // Logon, for an account that is not locked out
	4656: {12801, 12802}, // Registry and Kernel Object
	4663: {12801, 12802},
}

// The events that are a failure, and those that can be one, which their status tells.
var (
	failedEvents = []int{4625, 4771, 5157}
	eitherResult = []int{4768, 4769, 4776}
)

// parsedEvent is an event as its reader sees it.
type parsedEvent struct {
	System struct {
		Provider struct {
			Name string `xml:"Name,attr"`
			GUID string `xml:"Guid,attr"`
		}
		EventID, Version, Level, Task, Opcode int
		Keywords                              string
	}
	EventData *struct {
		Data []struct {
			Name  string `xml:"Name,attr"`
			Value string `xml:",chardata"`
		}
	}
	UserData *struct {
		Elements []struct {
			XMLName xml.Name
			Fields  []struct {
				XMLName xml.Name
				Value   string `xml:",chardata"`
			} `xml:",any"`
		} `xml:",any"`
	}
	RenderingInfo struct{ Message, Level, Task, Opcode string }

	names  []string
	fields map[string]string
}

// securityHosts are the hosts that the tests look at.
var securityHosts = map[string]Config{
	"controller":   {Domain: "corp.example.com", Role: catalog.RoleDC},
	"member":       {Domain: "corp.example.com", Role: catalog.RoleMember},
	"workgroup":    {Domain: "WORKGROUP", Role: catalog.RoleWorkstation},
	"some service": {Domain: "corp.example.com", Role: catalog.RoleDC, Usernames: []string{"SYSTEM", "LOCAL SERVICE", "ann", "bob"}},
}

// eachSecurityEvent draws every Security event of a host many times, writes it as XML, and
// calls check with what a reader gets.
func eachSecurityEvent(t *testing.T, host Config, check func(e *parsedEvent)) {
	t.Helper()
	host.Logger, host.Workers, host.Rate, host.Computer, host.Consumer = zap.NewNop(), 1, time.Second, "WIN-01", &mockConsumer{}
	g, err := New(host)
	require.NoError(t, err)
	r := rand.New(rand.NewSource(1)) // #nosec G404
	for _, d := range g.registry.EventsForChannel("Security") {
		for range 200 {
			e := &parsedEvent{fields: map[string]string{}}
			require.NoError(t, xml.Unmarshal([]byte(GenerateRecord(r, d, g.opts, 1).ToXML()), e))
			add := func(name, value string) { e.names, e.fields[name] = append(e.names, name), value }
			if e.EventData != nil {
				for _, f := range e.EventData.Data {
					add(f.Name, f.Value)
				}
			}
			if e.UserData != nil {
				for _, f := range e.UserData.Elements[0].Fields {
					add(f.XMLName.Local, f.Value)
				}
			}
			check(e)
		}
	}
}

// The header and the fields of each Security event are those on Microsoft's page.
func TestSecurityEventsFollowTheirPages(t *testing.T) {
	seen := map[int]bool{}
	wrong := map[int][2]any{} // what we want and what we get
	for _, host := range securityHosts {
		eachSecurityEvent(t, host, func(e *parsedEvent) {
			type header struct {
				provider, guid               string
				version, level, task, opcode int
				keywords, fields             string
			}
			s := e.System
			got := header{s.Provider.Name, strings.ToLower(s.Provider.GUID), s.Version, s.Level, s.Task, s.Opcode, strings.ToLower(s.Keywords), strings.Join(e.names, " ")}
			want := header{provider: "Microsoft-Windows-Security-Auditing", guid: "{54849625-5478-4994-a5ba-3e3b0328c30d}", keywords: "0x8020000000000000"}
			i := slices.IndexFunc(securityEvents, func(p struct {
				id, version, task int
				fields            string
			}) bool {
				return p.id == s.EventID
			})
			require.GreaterOrEqual(t, i, 0, "%d is not in the table", s.EventID)
			page := securityEvents[i]
			want.version, want.task, want.fields = page.version, page.task, strings.Replace(page.fields, "SUBJECT", subjectNames, 1)
			if slices.Contains(otherTasks[s.EventID], s.Task) {
				want.task = s.Task
			}
			if slices.Contains(failedEvents, s.EventID) || slices.Contains(eitherResult, s.EventID) && e.fields["Status"] != "0x0" {
				want.keywords = "0x8010000000000000"
			}
			if s.EventID == 1102 {
				want.provider, want.guid = "Microsoft-Windows-Eventlog", "{fc65ddd8-d6ef-4962-83d5-6e5cfe9ce148}"
				want.level, want.keywords = 4, "0x4020000000000000"
			}
			seen[s.EventID] = true
			if got != want {
				wrong[s.EventID] = [2]any{want, got}
			}
		})
	}
	for id, w := range wrong {
		t.Errorf("%d:\n want %+v\n have %+v", id, w[0], w[1])
	}
	require.Len(t, seen, len(securityEvents))
}

// 1102 comes from the event log itself, which writes its fields in a format of its own.
func TestLogClearedIsInUserData(t *testing.T) {
	eachSecurityEvent(t, securityHosts["controller"], func(e *parsedEvent) {
		if e.System.EventID != 1102 {
			require.Nil(t, e.UserData)
			return
		}
		require.Nil(t, e.EventData)
		require.Len(t, e.UserData.Elements, 1)
		require.Equal(t, xml.Name{Space: "http://manifests.microsoft.com/win/2004/08/windows/eventlog", Local: "LogFileCleared"}, e.UserData.Elements[0].XMLName)
		require.Equal(t, "Log clear", e.RenderingInfo.Task)
		require.Contains(t, e.RenderingInfo.Message, e.fields["SubjectUserName"])
	})
}

// accessBits has the bit of each right in an access mask, from the pages on 4656, 4662 and
// 4663.
var accessBits = map[string]uint64{
	"%%4416": 0x1, "%%4417": 0x2, "%%4418": 0x4, "%%4419": 0x8, "%%4420": 0x10, "%%4421": 0x20, "%%4422": 0x40, "%%4423": 0x80, "%%4424": 0x100,
	"%%1537": 0x10000, "%%1538": 0x20000, "%%1539": 0x40000, "%%1540": 0x80000, "%%1541": 0x100000, "%%1542": 0x1000000,
	"%%4432": 0x1, "%%4433": 0x2, "%%4435": 0x8, "%%4436": 0x10, "%%4448": 0x1, "%%4484": 0x10, "%%4490": 0x400, "%%4492": 0x1000,
	"%%7685": 0x20, "%%7688": 0x100,
}

var shapeCache = map[string]*regexp.Regexp{}

func matches(shape, value string) bool {
	if shapeCache[shape] == nil {
		shapeCache[shape] = regexp.MustCompile(shape)
	}
	return shapeCache[shape].MatchString(value)
}

// The values in one event fit each other where its page ties them, and have the form that
// it shows.
func TestSecurityEventValuesFitEachOther(t *testing.T) {
	hex := `^0x[0-9a-f]+$`
	guid := `^\{[0-9A-Fa-f-]{36}\}$`
	shapes := map[string]string{
		"ProcessId": hex, "HandleId": `^0x(0|[1-9a-f][0-9a-f]*)$`, "CallerProcessId": hex, "NewProcessId": hex, "AccessMask": hex,
		"Status": `^0x[0-9a-f]+$`, "SubStatus": `^0x[0-9a-f]+$`, "OpCorrelationID": guid, "ObjectGUID": guid, "TransactionId": guid,
		"4674/AccessMask": `^([0-9]+|(%%\d+\n\t\t\t\t)+)$`, "4697/ServiceStartType": `^[0-4]$`, "4697/ServiceType": `^0x(10|20|110)$`,
		"5156/ProcessID": `^[0-9]+$`, "5157/ProcessID": `^[0-9]+$`,
		"4662/ObjectType": `^%\{[0-9a-f-]{36}\}$`, "4662/ObjectName": `^%\{[0-9a-f-]{36}\}$`,
		"4657/ObjectName":                `^\\REGISTRY\\`,
		"4610/AuthenticationPackageName": `^C:\\.*\.DLL : \w+$`, "4622/SecurityPackageName": `^(?i)C:\\.*\.DLL : \w+$`,
		"5140/ShareName": `^\\\\\*\\`, "5145/ShareName": `^\\\\\*\\`,
		"4625/FailureReason": `^%%23\d\d$`, "4719/CategoryId": `^%%82[78]\d$`, "4719/SubcategoryId": `^%%1[234]\d{3}$`,
		"4770/TicketOptions": `^0x2$`,
	}
	shapes["5140/ShareLocalPath"] = `^(\\\?\?\\[A-Z]:\\.*)?$`
	shapes["5145/ShareLocalPath"] = shapes["5140/ShareLocalPath"]
	services := map[string]bool{"S-1-5-18": true, "S-1-5-19": true, "S-1-5-20": true}
	people := []string{`mmc.exe`, `regedit.exe`, `cmd.exe`, `explorer.exe`, `powershell.exe`}
	reasons := map[string]string{ // the status of a failed logon and the reason for it
		"0xc000006d": "%%2313", "0xc0000234": "%%2307", "0xc0000072": "%%2310", "0xc000006f": "%%2311", "0xc0000071": "%%2309",
	}
	sensitive := "SeAssignPrimaryTokenPrivilege SeAuditPrivilege SeBackupPrivilege SeCreateTokenPrivilege SeDebugPrivilege SeDelegateSessionUserImpersonatePrivilege " +
		"SeEnableDelegationPrivilege SeImpersonatePrivilege SeLoadDriverPrivilege SeRestorePrivilege SeSecurityPrivilege " +
		"SeSystemEnvironmentPrivilege SeTakeOwnershipPrivilege SeTcbPrivilege"
	seen := map[string]bool{}
	wrong := map[string]string{}
	for _, host := range securityHosts {
		eachSecurityEvent(t, host, func(e *parsedEvent) {
			f, id := e.fields, strconv.Itoa(e.System.EventID)
			check := func(ok bool, what string, values ...string) {
				if !ok {
					wrong[id+" "+what] = strings.Join(values, " | ")
				}
			}
			for name, value := range f {
				if shape := shapes[id+"/"+name]; shape != "" {
					check(matches(shape, value), name, value)
				} else if shape := shapes[name]; shape != "" && (value != "-" || name == "HandleId") {
					check(matches(shape, value), name, value)
				}
			}
			if list, ok := f["AccessList"]; ok {
				var bits uint64
				for _, right := range strings.Fields(list) {
					check(accessBits[right] != 0, "right", right)
					bits |= accessBits[right]
				}
				check(f["AccessMask"] == "0x"+strconv.FormatUint(bits, 16), "AccessMask", list, f["AccessMask"])
				if why := f["AccessReason"]; why != "" && why != "-" {
					check(strings.Count(why, "%%1801") == len(strings.Fields(list)), "AccessReason", why)
				}
			}
			if services[f["SubjectUserSid"]] {
				for _, name := range []string{"ProcessName", "CallerProcessName"} {
					for _, program := range people {
						check(!strings.HasSuffix(f[name], program), name+" of a service", f["SubjectUserName"], f[name])
					}
				}
			}
			switch id {
			case "4624", "4625":
				ntlm := f["AuthenticationPackageName"] == "NTLM"
				if id == "4624" {
					check((f["KeyLength"] == "128") == ntlm && (f["LmPackageName"] == "NTLM V2") == ntlm, "NTLM", f["LmPackageName"], f["KeyLength"])
					check((f["TargetOutboundUserName"] != "-") == (f["LogonType"] == "9"), "outbound", f["LogonType"], f["TargetOutboundUserName"])
					check((f["RestrictedAdminMode"] != "-") == (f["LogonType"] == "10"), "restricted", f["LogonType"], f["RestrictedAdminMode"])
					check(slices.Contains([]string{"%%1842", "%%1843"}, f["ElevatedToken"]), "ElevatedToken", f["ElevatedToken"])
					check(slices.Contains([]string{"%%1832", "%%1833", "%%1840"}, f["ImpersonationLevel"]), "ImpersonationLevel", f["ImpersonationLevel"])
				} else {
					check(reasons[f["Status"]] == f["FailureReason"], "FailureReason", f["Status"], f["FailureReason"])
					check((f["Status"] == "0xc0000234") == (e.System.Task == 12546), "Task", f["Status"], strconv.Itoa(e.System.Task))
				}
				if slices.Contains([]string{"2", "7", "11"}, f["LogonType"]) {
					seen["console"] = true
					check(f["IpAddress"] == "127.0.0.1" && f["IpPort"] == "0" && f["WorkstationName"] == "WIN-01", "console", f["IpAddress"], f["IpPort"], f["WorkstationName"])
				}
			case "4656", "4663":
				want := 12802 // any other type is a kernel object
				switch f["ObjectType"] {
				case "File":
					want = 12800
				case "Key":
					want = 12801
				}
				check(e.System.Task == want, "Task", f["ObjectType"])
			case "4672", "4674":
				list := strings.Fields(f["PrivilegeList"])
				slices.Sort(list)
				check(len(slices.Compact(slices.Clone(list))) == len(list), "twice", list...)
				for _, p := range list {
					check(slices.Contains(strings.Fields(sensitive), p), "PrivilegeList", p)
				}
			case "4688":
				label := map[string]string{"%%1936": "S-1-16-16384", "%%1937": "S-1-16-12288", "%%1938": "S-1-16-8192"}[f["TokenElevationType"]]
				if f["TokenElevationType"] == "%%1936" && !services[f["TargetUserSid"]] && !services[f["SubjectUserSid"]] {
					label = "S-1-16-12288" // the full token of the built-in administrator
				}
				if f["TargetUserName"] == "Administrator" {
					label = "S-1-16-12288"
				}
				check(f["MandatoryLabel"] == label, "MandatoryLabel", f["TokenElevationType"], f["MandatoryLabel"])
			case "4703":
				for _, name := range []string{"UserSid", "UserName", "DomainName", "LogonId"} {
					check(f["Subject"+name] == f["Target"+name], "Target"+name, f["Target"+name])
				}
			case "4739":
				changed := 0
				for _, name := range e.names[8:] {
					if f[name] != "-" {
						changed++
					}
				}
				check(changed == 1, "changes")
			case "4781":
				check(f["OldTargetUserName"] != f["NewTargetUserName"], "names", f["OldTargetUserName"])
			case "4798", "4799":
				want := `C:\Windows\System32\mmc.exe`
				if services[f["SubjectUserSid"]] {
					want = `C:\Windows\System32\svchost.exe`
				}
				check(f["CallerProcessName"] == want, "CallerProcessName", f["SubjectUserName"], f["CallerProcessName"])
				seen[id+want] = true
			case "5136":
				member := f["AttributeLDAPDisplayName"] == "member"
				check(member == (f["AttributeSyntaxOID"] == "2.5.5.1"), "syntax", f["AttributeSyntaxOID"])
				check(!member || f["ObjectClass"] == "group", "class", f["ObjectClass"])
			case "5156", "5157":
				layer := f["Direction"] + " " + f["LayerName"] + " " + f["LayerRTID"]
				check(layer == "%%14592 %%14610 44" || layer == "%%14593 %%14611 48", "layer", layer)
				seen[layer] = true
			}
		})
	}
	require.Empty(t, wrong)
	for _, want := range []string{
		"console", "%%14592 %%14610 44", "%%14593 %%14611 48",
		`4798C:\Windows\System32\mmc.exe`, `4798C:\Windows\System32\svchost.exe`,
		`4799C:\Windows\System32\mmc.exe`, `4799C:\Windows\System32\svchost.exe`,
	} {
		require.True(t, seen[want], want)
	}
}

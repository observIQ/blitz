package wel

import (
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/generator/wel/catalog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

const (
	zeroGUID = "{00000000-0000-0000-0000-000000000000}"
	system32 = `C:\Windows\System32\`
)

var serviceSIDs = []string{"S-1-5-18", "S-1-5-19", "S-1-5-20"}

// drawSecurity draws n events of a host, each one of ids or any without ids, and calls check with the fields.
// So an event comes after any other, as in a real log. It returns what was wrong, by kind.
func drawSecurity(t *testing.T, host Config, n int, ids []int, check func(id int, f map[string]string, fail func(what string, values ...string))) {
	t.Helper()
	host.Logger, host.Workers, host.Rate, host.Computer, host.Consumer = zap.NewNop(), 1, time.Second, "WIN-01", &mockConsumer{}
	g, err := New(host)
	require.NoError(t, err)
	r := rand.New(rand.NewSource(1)) // #nosec G404
	var defs []*catalog.EventDefinition
	for _, d := range g.registry.EventsForChannel("Security") {
		if ids == nil || slices.Contains(ids, d.EventID) {
			defs = append(defs, d)
		}
	}
	require.NotEmpty(t, defs)
	wrong := map[string]string{}
	for range n {
		d := defs[r.Intn(len(defs))]
		f := map[string]string{}
		for _, field := range GenerateRecord(r, d, g.opts, 1).Data {
			f[field.Name] = field.Value
		}
		check(d.EventID, f, func(what string, values ...string) {
			wrong[fmt.Sprintf("%d %s", d.EventID, what)] = strings.Join(values, " | ")
		})
	}
	require.Empty(t, wrong)
}

// The ways to log on that real hosts log, from the recordings of Windows 10 and Windows Server
// 2016 and 2019 at https://github.com/OTRF/Security-Datasets and Microsoft's pages on 4624 and
// 4625: type, process, package, NTLM version, key length, workstation, address, port, program,
// who asks, and whether a Kerberos ticket belongs to it.
// An underscore stands for a blank: Windows fills some process names up with them.
// Types 4 and 8 have no recording. They call LogonUser, whose logons of type 2 are in them.
const (
	wayConsole   = "User32_ Negotiate - 0 own 127.0.0.1 0 svchost.exe computer"
	wayService   = "5 Advapi__ Negotiate - 0 - - - services.exe computer"
	wayBatch     = "4 Advapi__ Negotiate - 0 - - - svchost.exe computer"
	wayCleartext = "8 Advapi__ Negotiate - 0 - - - w3wp.exe computer"
	wayDesktop   = "10 User32_ Negotiate - 0 own client 0 svchost.exe computer"
)

func wayOf(f map[string]string) string {
	kind := func(value string, fixed ...string) string {
		if slices.Contains(fixed, value) {
			return value
		}
		return "client"
	}
	host := kind(f["WorkstationName"], "-")
	if f["WorkstationName"] == "WIN-01" {
		host = "own"
	}
	port := f["IpPort"]
	if port != "-" && port != "0" {
		port = "port"
	}
	by := "somebody"
	switch {
	case f["SubjectUserSid"] == "S-1-5-18" && f["SubjectUserName"] == "WIN-01$" && f["SubjectLogonId"] == "0x3e7":
		by = "computer"
	case f["SubjectUserSid"] == "S-1-0-0" && f["SubjectUserName"] == "-" && f["SubjectDomainName"] == "-" && f["SubjectLogonId"] == "0x0":
		by = "nobody"
	case f["SubjectUserName"] == f["TargetUserName"] && f["SubjectDomainName"] == f["TargetDomainName"] && f["SubjectLogonId"] != f["TargetLogonId"]:
		by = "self"
	}
	program := f["ProcessName"][strings.LastIndex(f["ProcessName"], `\`)+1:]
	return strings.Join([]string{
		f["LogonType"], strings.ReplaceAll(f["LogonProcessName"], " ", "_"), f["AuthenticationPackageName"], strings.ReplaceAll(f["LmPackageName"], " ", "_"), f["KeyLength"],
		host, kind(f["IpAddress"], "-", "127.0.0.1", "::1"), port, program, by,
	}, " ")
}

func TestLogonsAreOnesThatWindowsLogs(t *testing.T) {
	for name, host := range securityHosts {
		joined := host.Domain != "WORKGROUP"
		client := joined && host.Role != catalog.RoleDC
		want := map[int]map[string]bool{
			4624: {
				"2 " + wayConsole: true, "7 " + wayConsole: true, wayService: true, wayBatch: true, wayCleartext: true, wayDesktop: true,
				"3 NtLmSsp_ NTLM NTLM_V2 128 client client port - nobody": true,
				"3 Kerberos Kerberos - 0 - client port - nobody":          joined,
				"9 seclogo Negotiate - 0 - ::1 0 svchost.exe self":        true,
				"11 " + wayConsole: client,
			},
			4625: {
				"2 " + wayConsole: true, "7 " + wayConsole: true, wayService: true, wayBatch: true, wayCleartext: true, wayDesktop: true,
				"3 NtLmSsp_ NTLM - 0 client client port - nobody": true,
				"11 " + wayConsole: client,
			},
		}
		seen := map[int]map[string]bool{4624: {}, 4625: {}}
		drawSecurity(t, host, 4000, []int{4624, 4625}, func(id int, f map[string]string, fail func(string, ...string)) {
			way := wayOf(f)
			seen[id][way] = true
			if !want[id][way] {
				fail("way to log on, type "+f["LogonType"], way)
			}
			if (f["ProcessName"] == "-") != (f["ProcessId"] == "0x0") {
				fail("program", f["ProcessName"], f["ProcessId"])
			}
			if id == 4625 {
				return
			}
			ticket := joined && (f["AuthenticationPackageName"] == "Kerberos" || f["LogonType"] == "10")
			if (f["LogonGuid"] != zeroGUID) != ticket {
				fail("LogonGuid of "+f["AuthenticationPackageName"]+", type "+f["LogonType"], f["LogonGuid"])
			}
			if (slices.Contains(serviceSIDs, f["TargetUserSid"]) || f["TargetUserName"] == "Administrator") && f["ElevatedToken"] != "%%1842" {
				fail("ElevatedToken of "+f["TargetUserName"], f["ElevatedToken"])
			}
			if f["LogonType"] != "3" && f["ImpersonationLevel"] != "%%1833" {
				fail("ImpersonationLevel of type "+f["LogonType"], f["ImpersonationLevel"])
			}
			seen[id][f["ElevatedToken"]] = true
		})
		require.True(t, seen[4624]["%%1842"] && seen[4624]["%%1843"])
		for id, ways := range want {
			for way, possible := range ways {
				require.Equal(t, possible, seen[id][way], "%d on a %s: %s", id, name, way)
			}
		}
	}
}

// Whatever ends or uses a session is about the user and the type of the logon that began it.
func TestEventsOfASessionFitItsLogon(t *testing.T) {
	ids := []int{4624, 4624, 4634, 4647, 4672, 4778, 4779, 4800, 4801, 4802, 4803}
	types := map[int][]string{4647: {"2", "10", "11"}, 4778: {"10"}, 4779: {"10"}}
	for _, id := range []int{4800, 4801, 4802, 4803} {
		types[id] = []string{"2", "10", "11"}
	}
	for _, host := range securityHosts {
		began, ended, leaving, listed := map[string]map[string]string{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
		numbers, seen := map[string]string{}, map[string]int{}
		drawSecurity(t, host, 12000, ids, func(id int, f map[string]string, fail func(string, ...string)) {
			if id == 4624 {
				began[f["TargetLogonId"]] = f
				return
			}
			got := []string{f["TargetUserSid"], f["TargetUserName"], f["TargetDomainName"]}
			logon := f["TargetLogonId"]
			switch id {
			case 4672:
				logon, got = f["SubjectLogonId"], []string{f["SubjectUserSid"], f["SubjectUserName"], f["SubjectDomainName"]}
			case 4778, 4779:
				logon, got = f["LogonID"], []string{"", f["AccountName"], f["AccountDomain"]}
			}
			of := began[logon]
			if of == nil {
				return // from before the log begins
			}
			seen[strconv.Itoa(id)]++
			want := []string{of["TargetUserSid"], of["TargetUserName"], of["TargetDomainName"]}
			if got[0] == "" {
				want[0] = ""
			}
			if !slices.Equal(got, want) {
				fail("user", fmt.Sprint(got, want))
			}
			if ended[logon] {
				fail("after the end", logon)
			}
			if allowed := types[id]; allowed != nil && !slices.Contains(allowed, of["LogonType"]) {
				fail("type", of["LogonType"])
			}
			if n := f["SessionId"]; n != "" {
				if numbers[logon] != "" && numbers[logon] != n {
					fail("SessionId", numbers[logon], n)
				}
				numbers[logon] = n
			}
			switch id {
			case 4634:
				ended[logon] = true
				if leaving[logon] {
					seen["both"]++
				}
				if f["LogonType"] != of["LogonType"] {
					fail("LogonType", f["LogonType"], of["LogonType"])
				}
			case 4647:
				if leaving[logon] {
					fail("twice", logon)
				}
				leaving[logon] = true
			case 4672:
				if listed[logon] && !slices.Contains(serviceSIDs, got[0]) {
					fail("twice", logon)
				}
				listed[logon] = true
				if of["ElevatedToken"] != "%%1842" {
					fail("ElevatedToken", of["ElevatedToken"])
				}
			}
		})
		for _, what := range []string{"4634", "4647", "both", "4672", "4778", "4779", "4800", "4801", "4802", "4803"} {
			require.NotZero(t, seen[what], what)
		}
	}
}

// Windows gives SIDs to accounts, so one account has one, and no two have the same.
func TestAnAccountHasOneSID(t *testing.T) {
	for name, host := range securityHosts {
		sids, accounts := map[string]string{}, map[string]string{}
		own := "WIN-01" // the domain of the accounts that the host can lock out
		if host.Role == catalog.RoleDC {
			own = "CORP"
		}
		drawSecurity(t, host, 12000, nil, func(id int, f map[string]string, fail func(string, ...string)) {
			for _, who := range []struct{ domain, name, sid string }{
				{f["SubjectDomainName"], f["SubjectUserName"], f["SubjectUserSid"]},
				{f["TargetDomainName"], f["TargetUserName"] + f["OldTargetUserName"], f["TargetUserSid"] + f["TargetSid"]},
			} {
				if id == 4740 && who.sid == f["TargetSid"] {
					who.domain = own // a computer is there
				}
				// Kerberos names the realm or none, and a failed logon has no SID.
				if who.domain == "" || who.sid == "" || who.sid == "S-1-0-0" || strings.Contains(who.domain, ".") || who.domain == "-" {
					continue
				}
				account := who.domain + `\` + who.name
				if sids[account] == "" {
					sids[account] = who.sid
				}
				if accounts[who.sid] == "" {
					accounts[who.sid] = account
				}
				if sids[account] != who.sid {
					fail("SID of "+account, sids[account], who.sid)
				}
				if !slices.Contains(serviceSIDs, who.sid) && accounts[who.sid] != account { // SYSTEM has two names
					fail("account of "+who.sid, accounts[who.sid], account)
				}
			}
		})
		require.Greater(t, len(sids), 3, name)
	}
}

// programs are those that 4688 names, each with its parents and what runs it. They and their
// command lines are in the recordings at https://github.com/OTRF/Security-Datasets, except
// explorer.exe, whose parent is in Microsoft's description of userinit.exe, and the made-up
// app.exe.
var programs = map[string]struct {
	parents []string
	service bool // only services run it
	command string
}{
	system32 + "svchost.exe":                           {[]string{"services.exe"}, true, ` -k \w+ -p -s \w+$`},
	system32 + `wbem\WmiPrvSE.exe`:                     {[]string{"svchost.exe"}, true, ` -secured -Embedding$`},
	system32 + "gpupdate.exe":                          {[]string{"svchost.exe"}, true, `^gpupdate\.exe /target:computer$`},
	system32 + "conhost.exe":                           {[]string{"cmd.exe", "powershell.exe"}, false, `^\\\?\?\\C:\\Windows\\system32\\conhost\.exe 0xffffffff -ForceV1$`},
	system32 + "taskhostw.exe":                         {[]string{"svchost.exe"}, false, `^taskhostw\.exe$`},
	system32 + "RuntimeBroker.exe":                     {[]string{"svchost.exe"}, false, ` -Embedding$`},
	system32 + "cmd.exe":                               {[]string{"explorer.exe"}, false, ``},
	system32 + `WindowsPowerShell\v1.0\powershell.exe`: {[]string{"cmd.exe", "explorer.exe"}, false, ``},
	`C:\Windows\explorer.exe`:                          {[]string{"userinit.exe"}, false, ``},
	`C:\Program Files\Company\app.exe`:                 {[]string{"explorer.exe"}, false, ` --config config\.yml$`},
	`C:\Program Files\Windows Defender\MsMpEng.exe`:    {[]string{"services.exe"}, true, ``},
}

func TestProcessesFitTheirProgram(t *testing.T) {
	for name, host := range securityHosts {
		type process struct{ runner, program string }
		running, seen := map[string]process{}, map[string]bool{}
		drawSecurity(t, host, 8000, []int{4688, 4689}, func(id int, f map[string]string, fail func(string, ...string)) {
			subject := strings.Join([]string{f["SubjectUserSid"], f["SubjectUserName"], f["SubjectDomainName"], f["SubjectLogonId"]}, " ")
			if id == 4689 {
				if p, ok := running[f["ProcessId"]]; ok {
					seen["ended"] = true
					if want := (process{subject, f["ProcessName"]}); p != want {
						fail("process", fmt.Sprint(p, want))
					}
					delete(running, f["ProcessId"])
				}
				return
			}
			target := strings.Join([]string{f["TargetUserSid"], f["TargetUserName"], f["TargetDomainName"], f["TargetLogonId"]}, " ")
			runner, sid, user := target, f["TargetUserSid"], f["TargetUserName"]
			if target == "S-1-0-0 - - 0x0" {
				runner, sid, user = subject, f["SubjectUserSid"], f["SubjectUserName"]
				seen["same logon"] = true
			} else {
				seen["another logon"] = true
			}
			if target == subject {
				fail("target of the same logon", target)
			}
			running[f["NewProcessId"]] = process{runner, f["NewProcessName"]}

			path := f["NewProcessName"]
			base := path[strings.LastIndex(path, `\`)+1:]
			p, ok := programs[path]
			if !ok {
				fail("program", path)
				return
			}
			seen[path] = true
			if !strings.Contains(strings.ToLower(f["CommandLine"]), strings.ToLower(base)) || !matches(p.command, f["CommandLine"]) {
				fail("CommandLine", path, f["CommandLine"])
			}
			parent := f["ParentProcessName"][strings.LastIndex(f["ParentProcessName"], `\`)+1:]
			if !slices.Contains(p.parents, parent) {
				fail("parent", path, parent)
			}
			service := slices.Contains(serviceSIDs, sid)
			if p.service != service && (p.service || base != "conhost.exe") {
				fail("user", path, user)
			}
			if (parent == "services.exe" || parent == "svchost.exe") && f["SubjectUserSid"] != "S-1-5-18" {
				fail("creator", parent, f["SubjectUserName"])
			}
			token := f["TokenElevationType"] + " " + f["MandatoryLabel"]
			switch {
			case service:
				ok = token == "%%1936 S-1-16-16384"
			case user == "Administrator":
				ok = token == "%%1936 S-1-16-12288"
			case parent == "userinit.exe" || parent == "svchost.exe":
				ok = token == "%%1938 S-1-16-8192"
			default:
				ok = token == "%%1937 S-1-16-12288" || token == "%%1938 S-1-16-8192"
			}
			if !ok {
				fail("token of "+parent, user, token)
			}
			if !service {
				seen[f["TokenElevationType"]] = true
			}
		})
		for path := range programs {
			require.True(t, seen[path], "%s on a %s", path, name)
		}
		for _, what := range []string{"ended", "same logon", "another logon", "%%1937", "%%1938"} {
			require.True(t, seen[what], what)
		}
	}
}

// Rights that only some types of object have, from the recordings of 4656.
var objectRights = map[string]string{
	"File":    `^(%%1537|%%1538|%%1539|%%1541|%%44(16|17|18|19|2\d))$`,
	"Key":     `^(%%1537|%%1538|%%44(3[2-7]))$`,
	"Process": `^(%%4484|%%4490|%%4492)$`,
	"Mutant":  `^(%%1537|%%1538|%%1539|%%1540|%%1541|%%4448)$`,
}

var objectNames = map[string]string{
	"File":    `^C:\\.+(\.\w+|\\config\\SAM|\\etc\\hosts)$`,
	"Key":     `^\\REGISTRY\\(MACHINE|USER)\\`,
	"Process": `^\\Device\\HarddiskVolume\d+\\.+\.exe$`,
	"Mutant":  `^\\BaseNamedObjects\\`,
}

// An object has the rights and the name of its type, and a handle is the same in every event
// about it.
func TestHandlesStayTheSame(t *testing.T) {
	for _, host := range securityHosts {
		open, closed, deleted := map[string]map[string]string{}, map[string]bool{}, map[string]bool{}
		seen := map[string]bool{}
		drawSecurity(t, host, 12000, []int{4656, 4656, 4658, 4660, 4663, 4663}, func(id int, f map[string]string, fail func(string, ...string)) {
			key := f["ProcessId"] + " " + f["HandleId"]
			rights := strings.Fields(f["AccessList"])
			if kind := f["ObjectType"]; kind != "" {
				seen[strconv.Itoa(id)+kind] = true
				if objectNames[kind] == "" || !matches(objectNames[kind], f["ObjectName"]) {
					fail("name of a "+kind, f["ObjectName"])
				}
				for _, right := range rights {
					if objectRights[kind] == "" || !matches(objectRights[kind], right) {
						fail("right to a "+kind, right)
					}
				}
			}
			if id == 4656 {
				open[key] = f
				delete(closed, key)
				delete(deleted, key)
				return
			}
			of := open[key]
			if of == nil {
				return // opened before the log begins
			}
			seen[strconv.Itoa(id)+"of"] = true
			for _, field := range []string{"SubjectUserSid", "SubjectUserName", "SubjectDomainName", "SubjectLogonId", "ObjectServer", "ObjectType", "ObjectName", "ProcessName"} {
				if value, ok := f[field]; ok && value != of[field] {
					fail(field, value, of[field])
				}
			}
			if closed[key] {
				fail("after it was closed", key)
			}
			asked := strings.Fields(of["AccessList"])
			for _, right := range rights {
				if !slices.Contains(asked, right) {
					fail("right that nobody asked for", right)
				}
			}
			if id != 4663 && of["ObjectType"] != "File" {
				fail("Task", of["ObjectType"]) // the events have the task of files
			}
			switch id {
			case 4658:
				closed[key] = true
			case 4660:
				if !slices.Contains(asked, "%%1537") || deleted[key] {
					fail("deleted", f["AccessList"])
				}
				deleted[key] = true
			case 4663:
				if deleted[key] {
					fail("after it was deleted", key)
				}
			}
		})
		for _, what := range []string{"4656File", "4656Key", "4656Process", "4656Mutant", "4663File", "4663Key", "4663Process", "4658of", "4660of", "4663of"} {
			require.True(t, seen[what], what)
		}
	}
}

// The programs in events about objects, privileges and settings are ones that the subject runs.
func TestSubjectsRunTheirOwnPrograms(t *testing.T) {
	// What no person runs: services.exe starts it, or there is only one, which SYSTEM runs.
	ofServices := []string{"svchost.exe", "services.exe", "lsass.exe", "WmiPrvSE.exe"}
	ids := []int{4616, 4656, 4657, 4658, 4660, 4663, 4670, 4673, 4674, 4703, 4798, 4799}
	for _, host := range securityHosts {
		seen := map[string]bool{}
		drawSecurity(t, host, 12000, ids, func(id int, f map[string]string, fail func(string, ...string)) {
			path := f["ProcessName"] + f["CallerProcessName"]
			program := path[strings.LastIndex(path, `\`)+1:]
			service := slices.Contains(serviceSIDs, f["SubjectUserSid"])
			seen[fmt.Sprint(id, service)] = true
			// The security authority opens its own objects in the name of whoever asks it.
			if id == 4674 && f["ObjectServer"] == "LSA" {
				service = true
			}
			if slices.Contains(ofServices, program) != service {
				fail("program", f["SubjectUserName"], path)
			}
			switch id {
			case 4616: // the time service runs as LOCAL SERVICE
				if f["SubjectUserName"] == "NETWORK SERVICE" {
					fail("subject", f["SubjectUserName"])
				}
			case 4673:
				way := strings.Join([]string{f["ObjectServer"], f["Service"], f["PrivilegeList"], program}, " | ")
				if service && way != "NT Local Security Authority / Authentication Service | LsaRegisterLogonProcess() | SeTcbPrivilege | lsass.exe" &&
					way != "Security Account Manager | Security Account Manager | SeTcbPrivilege | lsass.exe" ||
					!service && way != "Security | - | SeCreateGlobalPrivilege | "+program {
					fail("way", way)
				}
				if service && f["SubjectUserSid"] != "S-1-5-18" {
					fail("subject", f["SubjectUserName"])
				}
			case 4674:
				if f["ObjectServer"] == "LSA" {
					if way := f["ObjectType"] + f["ObjectName"] + f["HandleId"] + f["AccessMask"] + f["PrivilegeList"]; way != "--0x016777216SeSecurityPrivilege" {
						fail("way", way)
					}
				}
				if (f["ObjectType"] == "-") != (f["ObjectName"] == "-") {
					fail("name", f["ObjectType"], f["ObjectName"])
				}
				// An object with a type has a list of rights there in all recordings, and one
				// without has a decimal number.
				var ok bool
				if f["ObjectType"] == "-" {
					mask, err := strconv.ParseUint(f["AccessMask"], 10, 32)
					bit := map[string]uint64{"SeSecurityPrivilege": 0x1000000, "SeTakeOwnershipPrivilege": 0x80000}[f["PrivilegeList"]]
					ok = err == nil && mask&bit != 0
				} else {
					ok = f["AccessMask"] == map[string]string{"SeBackupPrivilege": "%%4416\n\t\t\t\t", "SeRestorePrivilege": "%%4417\n\t\t\t\t"}[f["PrivilegeList"]]
				}
				if !ok {
					fail("AccessMask", f["PrivilegeList"], f["AccessMask"])
				}
				seen[f["PrivilegeList"]] = true
			}
		})
		for _, id := range ids {
			require.True(t, seen[fmt.Sprint(id, false)], "%d by a person", id)
			if id != 4674 {
				require.True(t, seen[fmt.Sprint(id, true)], "%d by a service", id)
			}
		}
		for _, p := range []string{"SeSecurityPrivilege", "SeTakeOwnershipPrivilege", "SeBackupPrivilege", "SeRestorePrivilege"} {
			require.True(t, seen[p], p)
		}
	}
}

// A user has the special privileges of a group, and services have their own.
func TestSpecialPrivilegesFitTheAccount(t *testing.T) {
	onlyServices := []string{"SeTcbPrivilege", "SeAuditPrivilege", "SeAssignPrimaryTokenPrivilege"}
	for _, host := range securityHosts {
		drawSecurity(t, host, 2000, []int{4672}, func(_ int, f map[string]string, fail func(string, ...string)) {
			list := strings.Fields(f["PrivilegeList"])
			service := slices.Contains(serviceSIDs, f["SubjectUserSid"])
			for _, p := range list {
				if slices.Contains(onlyServices, p) && !service {
					fail("privilege of a user", p)
				}
			}
			if service && !slices.Contains(list, "SeImpersonatePrivilege") {
				fail("privileges of "+f["SubjectUserName"], list...)
			}
			if (f["SubjectUserSid"] == "S-1-5-18") != slices.Contains(list, "SeTcbPrivilege") {
				fail("SeTcbPrivilege of "+f["SubjectUserName"], list...)
			}
		})
	}
}

// A service, a registry value, and a file in a share have the values that belong together.
func TestValuesBelongToWhatTheyAreOf(t *testing.T) {
	// The type, start and account of each service on a real host.
	services := map[string]string{
		"BITS":      `svchost.exe -k netsvcs -p|0x20|3|LocalSystem`,
		"wuauserv":  `svchost.exe -k netsvcs -p|0x20|3|LocalSystem`,
		"Spooler":   `spoolsv.exe|0x110|2|LocalSystem`,
		"CryptSvc":  `svchost.exe -k NetworkService -p|0x20|2|NT AUTHORITY\NetworkService`,
		"WinRM":     `svchost.exe -k NetworkService -p|0x20|2|NT AUTHORITY\NetworkService`,
		"W32Time":   `svchost.exe -k LocalService|0x20|3|NT AUTHORITY\LocalService`,
		"WinDefend": `"C:\Program Files\Windows Defender\MsMpEng.exe"|0x10|2|LocalSystem`,
		"PSEXESVC":  `%SystemRoot%\PSEXESVC.exe|0x10|3|LocalSystem`,
	}
	inShare := map[string]string{
		`\\*\IPC$`: `^(srvsvc|samr|lsarpc)$`, `\\*\ADMIN$`: `^System32\\`, `\\*\C$`: `^Users\\`,
		`\\*\SYSVOL`: `^corp\.example\.com\\Policies\\\{[0-9A-F-]{36}\}\\`, `\\*\NETLOGON`: `^[^\\]+\.cmd$`,
		`\\*\SharedDocs`: `\.docx$`, `\\*\Software`: `\.(exe|msi)$`,
	}
	for _, host := range securityHosts {
		seen := map[string]bool{}
		drawSecurity(t, host, 6000, []int{4657, 4670, 4697, 5140, 5145, 5156, 5157}, func(id int, f map[string]string, fail func(string, ...string)) {
			switch id {
			case 4697:
				seen[f["ServiceName"]] = true
				got := strings.Join([]string{strings.TrimPrefix(f["ServiceFileName"], system32), f["ServiceType"], f["ServiceStartType"], f["ServiceAccount"]}, "|")
				if want := services[f["ServiceName"]]; want != got && f["ServiceName"] != "Company" {
					fail("service "+f["ServiceName"], got)
				}
			case 4657:
				seen[f["OperationType"]] = true
				if f["ObjectValueName"] == "TestValue" {
					fail("name", f["ObjectValueName"])
				}
				if f["OperationType"] == "%%1904" != (f["OldValueType"] == "-" && f["OldValue"] == "-") {
					fail("old value of a new one", f["OldValueType"], f["OldValue"])
				}
				if f["OldValueType"] != "-" && f["OldValueType"] != f["NewValueType"] || f["OldValue"] == f["NewValue"] {
					fail("values", f["OldValueType"], f["NewValueType"], f["OldValue"], f["NewValue"])
				}
				if _, err := strconv.ParseUint(f["NewValue"], 0, 32); (err == nil) != (f["NewValueType"] == "%%1876") {
					fail("type", f["NewValueType"], f["NewValue"])
				}
			case 4670:
				seen[f["ObjectType"]] = true
				if f["ObjectType"] == "Token" != (f["ObjectName"] == "-") {
					fail("name of a "+f["ObjectType"], f["ObjectName"])
				}
				if f["ObjectType"] == "Token" && f["SubjectUserSid"] != "S-1-5-18" {
					fail("subject", f["SubjectUserName"])
				}
				if f["ObjectType"] == "File" && !matches(objectNames["File"], f["ObjectName"]) {
					fail("name of a File", f["ObjectName"])
				}
			case 5145:
				if !matches(inShare[f["ShareName"]], f["RelativeTargetName"]) {
					fail("file in "+f["ShareName"], f["RelativeTargetName"])
				}
				if pipe := f["ShareName"] == `\\*\IPC$`; pipe != (f["AccessReason"] == "-") || pipe && f["AccessMask"] != "0x12019f" {
					fail("access to "+f["ShareName"], f["AccessMask"], f["AccessReason"])
				}
				fallthrough
			case 5140:
				if scripts := strings.HasSuffix(f["ShareLocalPath"], `\corp.example.com\SCRIPTS`); scripts != (f["ShareName"] == `\\*\NETLOGON`) {
					fail("path of "+f["ShareName"], f["ShareLocalPath"])
				}
			case 5156:
				// Ports that belong to a service, as recorded: RPC in, and DNS out.
				if f["DestPort"] == "135" != (f["Direction"] == "%%14592") || f["DestPort"] == "53" && f["Protocol"] != "17" {
					fail("port", f["Direction"], f["Protocol"], f["DestPort"])
				}
				seen["to "+f["DestPort"]] = true
			}
		})
		for name := range services {
			require.True(t, seen[name], name)
		}
		for _, what := range []string{"Company", "%%1904", "%%1905", "File", "Token", "to 135", "to 53"} {
			require.True(t, seen[what], what)
		}
	}
}

// The source of a connection is who opens it, as in the recordings of 5156 and 5157 of
// Windows 10 and Windows Server 2019. The host is the destination of an inbound one there.
func TestTheSourceOfAConnectionOpensIt(t *testing.T) {
	for _, host := range securityHosts {
		host.IPs = []string{"203.0.113.7"}
		seen := map[string]bool{}
		drawSecurity(t, host, 1000, []int{5156, 5157}, func(_ int, f map[string]string, fail func(string, ...string)) {
			own, other := f["DestAddress"], f["SourceAddress"]
			if f["Direction"] == "%%14593" { // outbound
				own, other = other, own
			}
			if own != "203.0.113.7" || other == own {
				fail("addresses", f["Direction"], f["SourceAddress"], f["DestAddress"])
			}
			seen[f["Direction"]] = true
		})
		require.Len(t, seen, 2)
	}
}

// A service ticket is asked for with a ticket-granting ticket that the controller gave out.
// Microsoft's pages on 4768 and 4769 tie the two by the hash of that ticket.
func TestServiceTicketsFollowALogon(t *testing.T) {
	const forwarded = 0x20000000 // RFC 4120
	given, seen := map[string]map[string]string{}, map[string]bool{}
	drawSecurity(t, securityHosts["controller"], 6000, []int{4768, 4769, 4770, 4771}, func(id int, f map[string]string, fail func(string, ...string)) {
		options, err := strconv.ParseUint(f["TicketOptions"], 0, 32)
		require.NoError(t, err)
		switch id {
		case 4768:
			given[f["ResponseTicket"]] = f
			fallthrough
		case 4771:
			if options&forwarded != 0 {
				fail("TicketOptions", f["TicketOptions"])
			}
		case 4769:
			if (options&forwarded != 0) != (f["ServiceName"] == "krbtgt") || f["ServiceName"] == "krbtgt" && !strings.HasSuffix(f["ServiceSid"], "-502") {
				fail("service of a forwarded ticket", f["TicketOptions"], f["ServiceName"], f["ServiceSid"])
			}
			seen[f["ServiceName"]] = true
			of := given[f["RequestTicketHash"]]
			if of == nil {
				return
			}
			seen["pair"] = true
			if f["TargetUserName"] != of["TargetUserName"]+"@"+of["TargetDomainName"] || f["IpAddress"] != of["IpAddress"] {
				fail("client", f["TargetUserName"], f["IpAddress"], of["TargetUserName"], of["IpAddress"])
			}
		}
	})
	require.True(t, seen["pair"] && seen["krbtgt"])
}

// 4648 is about this host and its programs, or about another server.
func TestExplicitCredentialsFitTheirServer(t *testing.T) {
	for name, host := range securityHosts {
		seen := map[string]bool{}
		drawSecurity(t, host, 2000, []int{4648}, func(_ int, f map[string]string, fail func(string, ...string)) {
			service := slices.Contains(serviceSIDs, f["SubjectUserSid"])
			program := f["ProcessName"][strings.LastIndex(f["ProcessName"], `\`)+1:]
			local, address := f["TargetServerName"] == "localhost", f["IpAddress"]+" "+f["IpPort"]
			var ok bool
			switch {
			case !local:
				ok = address == "- -" && program == map[bool]string{true: "taskhostw.exe", false: "powershell.exe"}[service]
			case service:
				ok = program == "svchost.exe" && (address == "- -" || strings.HasSuffix(address, " 0")) || program == "winlogon.exe" && address == "- -"
			default: // runas, as on the page
				ok = program == "svchost.exe" && address == "::1 0"
			}
			if !ok || f["TargetInfo"] != f["TargetServerName"] || service && f["SubjectUserSid"] != "S-1-5-18" {
				fail("way", f["SubjectUserName"], f["TargetServerName"], f["TargetInfo"], program, address)
			}
			if f["LogonGuid"] != zeroGUID {
				fail("LogonGuid", f["LogonGuid"])
			}
			seen[fmt.Sprint(local, service)] = true
		})
		require.Len(t, seen, 4, name)
	}
}

// Windows writes a line break and four tabs after every right, and 4663 has the resource
// attributes of a file, in all recordings at https://github.com/OTRF/Security-Datasets.
func TestRightsAreWrittenAsInRecordings(t *testing.T) {
	const end = `\n\t\t\t\t`
	shapes := map[string]string{
		"AccessList":   `^(%%\d+` + end + `)+$`,
		"AccessReason": `^(-|(%%\d+:\t%%1801\tD:\(A;;FA;;;WD\)` + end + `)+)$`,
		"Properties":   `^%%\d+\n\t\{[0-9a-f-]{36}\}\n$`,
	}
	drawSecurity(t, securityHosts["controller"], 3000, []int{4656, 4662, 4663, 5140, 5145}, func(id int, f map[string]string, fail func(string, ...string)) {
		for name, shape := range shapes {
			if value, ok := f[name]; ok && !matches(shape, value) {
				fail(name, strconv.Quote(value))
			}
		}
		if value, ok := f["ResourceAttributes"]; ok && (value == "S:AI") != (id == 4663 && f["ObjectType"] == "File") {
			fail("ResourceAttributes", f["ObjectType"], value)
		}
	})
}

// Later events still follow a first one after a long time, and are still about everything that
// the first ones are about. The sessions, processes, handles and tickets of a host neither run
// out nor pile up.
func TestALongLogKeepsItsPairs(t *testing.T) {
	const warmUp, draws = 50_000, 200_000
	// The least share of each event that has a first one. 4634 and 4689 are as frequent as the
	// events that they follow, so now and then there is none. The other low ones happen once to
	// something that begins less often: 2 or 3 in 10 logons are at a desktop, about 4 in 10 users
	// log on with an elevated token, 7 in 10 handles are to files, and 1 in 10 can delete one.
	least := map[int]float64{
		4634: 0.95, 4647: 0.2, 4672: 0.5, 4778: 0.99, 4779: 0.99, 4800: 0.99, 4801: 0.99, 4802: 0.99, 4803: 0.99,
		4689: 0.95, 4658: 0.68, 4660: 0.09, 4663: 0.99, 4769: 0.99, 4770: 0.99,
	}
	for _, role := range []catalog.MachineRole{catalog.RoleDC, catalog.RoleMember, catalog.RoleWorkstation} {
		for _, domain := range []string{"corp.example.com", "WORKGROUP"} {
			t.Run(string(role)+" "+domain, func(t *testing.T) {
				t.Parallel()
				n := 0
				first, all, tied := map[string]bool{}, map[int]float64{}, map[int]float64{}
				about := map[int]map[string]float64{4656: {}, 4663: {}, 4624: {}, 4634: {}}
				drawSecurity(t, Config{Domain: domain, Role: role}, draws, nil, func(id int, f map[string]string, _ func(string, ...string)) {
					n++
					var key, what string
					done := false // nothing follows any more
					switch id {
					case 4624:
						first["logon "+f["TargetLogonId"]] = true
						what = f["LogonType"]
					case 4688:
						first["process "+f["NewProcessId"]] = true
					case 4656:
						first["handle "+f["ProcessId"]+" "+f["HandleId"]] = true
						what = f["ObjectType"] + " " + f["ObjectName"]
					case 4768:
						first["ticket "+f["ResponseTicket"]] = true
						first["client "+f["TargetUserName"]+"@"+f["TargetDomainName"]+" "+f["IpAddress"]] = true
					case 4634:
						key, done, what = "logon "+f["TargetLogonId"], true, f["LogonType"]
					case 4647, 4800, 4801, 4802, 4803:
						key = "logon " + f["TargetLogonId"]
					case 4672:
						if !slices.Contains(serviceSIDs, f["SubjectUserSid"]) { // they log on once
							key = "logon " + f["SubjectLogonId"]
						}
					case 4778, 4779:
						key = "logon " + f["LogonID"]
					case 4689:
						key, done = "process "+f["ProcessId"], true
					case 4658:
						key, done = "handle "+f["ProcessId"]+" "+f["HandleId"], true
					case 4660:
						key = "handle " + f["ProcessId"] + " " + f["HandleId"]
					case 4663:
						key = "handle " + f["ProcessId"] + " " + f["HandleId"]
						what = f["ObjectType"] + " " + f["ObjectName"]
					case 4769:
						key = "ticket " + f["RequestTicketHash"]
					case 4770:
						key = "client " + f["TargetUserName"] + " " + f["IpAddress"]
					}
					if n > warmUp && what != "" && f["ObjectType"] != "Mutant" { // nobody uses a mutant
						about[id][what]++
						if strings.TrimSpace(f["AccessList"]) == "%%1537" {
							about[id]["deletes"]++
						}
						about[id]["all"]++
					}
					if key == "" {
						return
					}
					if n > warmUp {
						all[id]++
						if first[key] {
							tied[id]++
						}
					}
					if done {
						delete(first, key)
					}
				})
				for _, id := range slices.Sorted(maps.Keys(least)) {
					if all[id] == 0 {
						require.True(t, (role != catalog.RoleDC || domain == "WORKGROUP") && (id == 4769 || id == 4770), "%d", id)
						continue
					}
					t.Logf("%d has a first event in %.3f of %.0f", id, tied[id]/all[id], all[id])
					assert.GreaterOrEqual(t, tied[id]/all[id], least[id], "%d with a first event", id)
				}
				for id, of := range map[int]int{4663: 4656, 4634: 4624} {
					for what, count := range about[of] {
						want, got := count/about[of]["all"], about[id][what]/about[id]["all"]
						t.Logf("%d about %s: %.3f, and %d: %.3f", id, what, got, of, want)
						assert.InDelta(t, want, got, 0.05, "%d about %s", id, what)
					}
				}
			})
		}
	}
}

package wel

import (
	"fmt"
	"math/rand"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/generator/wel/catalog"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// namesOf draws every event that a host can log many times, and calls check with the
// fields of each. Its key is "channel/ID", with only the ID for the Security channel.
func namesOf(t *testing.T, domain string, role catalog.MachineRole, users []string, check func(id string, fields map[string]string, message string)) {
	t.Helper()
	g, err := New(Config{Logger: zap.NewNop(), Workers: 1, Rate: time.Second, Computer: "WIN-01", Domain: domain, Role: role, Usernames: users, Consumer: &mockConsumer{}})
	require.NoError(t, err)
	r := rand.New(rand.NewSource(1)) // #nosec G404
	for _, channel := range g.registry.Channels() {
		for _, d := range g.registry.EventsForChannel(channel) {
			for range 200 {
				data, message := d.Generate(r, g.opts)
				fields := map[string]string{}
				for _, f := range data {
					fields[f.Name] = f.Value
				}
				id := fmt.Sprintf("%s/%d", channel, d.EventID)
				check(strings.TrimPrefix(id, "Security/"), fields, message)
			}
		}
	}
}

var (
	anyDN        = regexp.MustCompile(`DC=[\w-]*(?:,DC=[\w-]*)*`)
	anyPrincipal = regexp.MustCompile(`[\w$.-]+@([\w.-]+)`)
)

// Each field has the form of the domain's name that Microsoft documents for it.
func TestEventsNameTheHostsDomain(t *testing.T) {
	both := map[string]string{ // on every host in the domain
		"4611/SubjectDomainName": "CORP", "4625/TargetDomainName": "CORP", "4647/TargetDomainName": "CORP",
		"4728/TargetDomainName": "CORP",
		"4799/TargetDomainName": "Builtin", "4799/TargetUserName": "Administrators", "4799/TargetSid": "S-1-5-32-544",
	}
	controller := map[string]string{
		"4739/DomainName": "CORP", "4720/TargetDomainName": "CORP", "4731/TargetDomainName": "CORP", "4732/TargetDomainName": "CORP", "4798/TargetDomainName": "CORP",
		"4768/TargetDomainName": "CORP.EXAMPLE.COM", "4769/TargetDomainName": "CORP.EXAMPLE.COM", "4770/TargetDomainName": "CORP.EXAMPLE.COM",
		"4768/ServiceName": "krbtgt", "4771/ServiceName": "krbtgt/CORP.EXAMPLE.COM",
		"5136/DSName": "corp.example.com", "5137/DSName": "corp.example.com", "5139/DSName": "corp.example.com", "5141/DSName": "corp.example.com",
	}
	// Accounts and local groups of any other host are its own.
	member := map[string]string{
		"4739/DomainName": "WIN-01", "4720/TargetDomainName": "WIN-01", "4731/TargetDomainName": "WIN-01", "4732/TargetDomainName": "WIN-01", "4798/TargetDomainName": "WIN-01",
		"4720/UserPrincipalName": "-", "4738/UserPrincipalName": "-", "4732/MemberName": "-", "4733/MemberName": "-",
	}
	shapes := map[string]string{ // on a domain controller
		"4720/UserPrincipalName": `^\w+@corp\.example\.com$`,
		"4728/MemberName":        `^CN=\w+,CN=Users,DC=corp,DC=example,DC=com$`,
		"4732/MemberName":        `^CN=\w+,CN=Users,DC=corp,DC=example,DC=com$`,
		"4769/TargetUserName":    `^\w+@CORP\.EXAMPLE\.COM$`,
		"4769/ServiceName":       `^([A-Z0-9-]+\$|krbtgt)$`,
		"4770/TargetUserName":    `^\w+@CORP\.EXAMPLE\.COM$`,
		"5139/NewObjectDN":       `^CN=[\w ]+,OU=Moved,DC=corp,DC=example,DC=com$`,
	}
	for role, own := range map[catalog.MachineRole]map[string]string{catalog.RoleDC: controller, catalog.RoleMember: member, catalog.RoleWorkstation: member} {
		seen := map[string]bool{}
		namesOf(t, "corp.example.com", role, nil, func(id string, fields map[string]string, message string) {
			text := message
			for name, value := range fields {
				key := id + "/" + name
				seen[key] = true
				for _, want := range []map[string]string{both, own} {
					if w, ok := want[key]; ok {
						require.Equal(t, w, value, "%s on a %s", key, role)
					}
				}
				if shape, ok := shapes[key]; ok && role == catalog.RoleDC {
					require.Regexp(t, shape, value, key)
				}
				text += "\n" + value
			}
			for _, dn := range anyDN.FindAllString(text, -1) {
				require.Equal(t, "DC=corp,DC=example,DC=com", dn, id)
			}
			for _, p := range anyPrincipal.FindAllStringSubmatch(text, -1) {
				require.Equal(t, "corp.example.com", strings.ToLower(p[1]), id)
			}
			// A script may well fetch something from another company.
			if !strings.HasSuffix(id, "PowerShell/Operational/4104") {
				require.NotRegexp(t, `(?i)contoso(\W|$)`, text, id)
			}
		})
		for _, want := range []map[string]string{both, own} {
			for key := range want {
				require.True(t, seen[key], "%s on a %s", key, role)
			}
		}
	}
}

// What only a domain controller, only its clients, or only a desktop has is on no other host.
func TestEventsFitTheRole(t *testing.T) {
	const controller, client, desktop = "controller", "client", "desktop"
	where := map[string]string{
		`5140/ShareName=\\*\SYSVOL`: controller, `5140/ShareName=\\*\NETLOGON`: controller,
		`5145/ShareName=\\*\SYSVOL`: controller, `5145/ShareName=\\*\NETLOGON`: controller,
		`Application/326/DatabaseName=C:\Windows\system32\ESE\DomainController.dit`: controller,
		"4739/MachineAccountQuota=10":                  controller,
		"4704/PrivilegeList=SeMachineAccountPrivilege": controller, "4705/PrivilegeList=SeMachineAccountPrivilege": controller,
		"4624/LogonType=11": client, "4625/LogonType=11": client, "4634/LogonType=11": client,
		`Microsoft-Windows-TaskScheduler/Operational/100/TaskName=\Microsoft\Windows\SystemRestore\SR`:   desktop,
		`Microsoft-Windows-TaskScheduler/Operational/141/TaskName=\Microsoft\Windows\Maintenance\WinSAT`: desktop,
	}
	// The same in any other event and in the messages.
	texts := map[string]string{
		"SYSVOL": controller, "NETLOGON": controller, "DomainController.dit": controller, "SeMachineAccountPrivilege": controller,
		`SystemRestore\SR`: desktop, "WinSAT": desktop,
	}
	for _, domain := range []string{"corp.example.com", "WORKGROUP"} {
		for _, role := range []catalog.MachineRole{catalog.RoleDC, catalog.RoleMember, catalog.RoleWorkstation} {
			joined := domain != "WORKGROUP"
			is := map[string]bool{
				controller: joined && role == catalog.RoleDC,
				client:     joined && role != catalog.RoleDC,
				desktop:    role == catalog.RoleWorkstation,
			}
			seen, wrong := map[string]bool{}, map[string]string{}
			namesOf(t, domain, role, nil, func(id string, fields map[string]string, message string) {
				text := message
				for name, value := range fields {
					seen[id+"/"+name+"="+value] = true
					text += "\n" + value
				}
				for hint, of := range texts {
					if strings.Contains(text, hint) && !is[of] {
						wrong[id+" "+hint] = of
					}
				}
			})
			require.Empty(t, wrong, "%s in %s", role, domain)
			for value, of := range where {
				require.Equal(t, is[of], seen[value], "%s on a %s in %s", value, role, domain)
			}
		}
	}
}

// The accounts of services are the same everywhere, and are only where they can be.
func TestEventsNameServiceAccounts(t *testing.T) {
	sids := map[string]string{"SYSTEM": "S-1-5-18", "LOCAL SERVICE": "S-1-5-19", "NETWORK SERVICE": "S-1-5-20"}
	logons := map[string]string{"S-1-5-18": "0x3e7", "S-1-5-19": "0x3e5", "S-1-5-20": "0x3e4"}
	bare := regexp.MustCompile(`\b(SYSTEM|LOCAL SERVICE|NETWORK SERVICE)\b`)
	prefixed := regexp.MustCompile(`([\w -]+)\\(SYSTEM|LOCAL SERVICE|NETWORK SERVICE)\b`)
	// Users only: in an account that is made, changed or put in a group, a session that
	// somebody sits at, a ticket, and access from another computer.
	users := []string{
		"4625", "4634", "4647", "4778", "4779", "4800", "4801", "4802", "4803", "4723", "5140", "5145",
		"4768", "4769", "4770", "4771", "4776", "Application/18453", "Application/1530",
	}
	targets := []string{
		"4648", "4720", "4722", "4724", "4725", "4726", "4738", "4740", "4767", "4781", "4798", "4728", "4729", "4732", "4733",
	}
	for domain, role := range map[string]catalog.MachineRole{"corp.example.com": catalog.RoleDC, "CORP": catalog.RoleMember, "WORKGROUP": catalog.RoleWorkstation} {
		for _, names := range [][]string{nil, {"ann", "SYSTEM", "NETWORK SERVICE", "bob"}, {"LOCAL SERVICE"}} {
			seen := map[string]bool{}
			namesOf(t, domain, role, names, func(id string, fields map[string]string, message string) {
				text := message
				for name, value := range fields {
					text += "\n" + value
					if name == "MemberName" || name == "UserPrincipalName" {
						require.NotRegexp(t, bare, value, id)
					}
				}
				for _, m := range prefixed.FindAllStringSubmatch(text, -1) {
					if !strings.HasSuffix(m[1], "HKLM") && m[1] != "MACHINE" && !strings.HasSuffix(m[1], "NT AUTHORITY") {
						t.Fatalf("%s: %s", id, m[0])
					}
				}
				if slices.Contains(users, id) || strings.HasPrefix(id, "Microsoft-Windows-TerminalServices") {
					require.NotRegexp(t, bare, text, id)
				}
				if slices.Contains(targets, id) {
					require.NotContains(t, sids, fields["TargetUserName"], id)
					require.NotContains(t, sids, fields["NewTargetUserName"], id)
				}
				for _, who := range []string{"Subject", "Target"} {
					name, sid := fields[who+"UserName"], fields[who+"UserSid"]
					if who == "Target" && sid == "" {
						sid = fields["TargetSid"]
					}
					if want, ok := sids[name]; ok {
						seen[id] = true
						require.Equal(t, want, sid, id)
						require.Equal(t, "NT AUTHORITY", fields[who+"DomainName"], id)
					}
					if want, ok := logons[sid]; ok && fields[who+"LogonId"] != "" {
						require.Equal(t, want, fields[who+"LogonId"], id)
						if name != "WIN-01$" {
							require.Contains(t, sids, name, id)
						}
					}
				}
				if _, ok := sids[fields["TargetUserName"]]; ok && id == "4624" {
					require.Equal(t, "5", fields["LogonType"])
				}
			})
			if names == nil {
				require.True(t, seen["4624"], "a service logs on")
				require.True(t, seen["4672"])
			}
		}
	}
}

// An event names whoever acts once, so its message, its fields, and any earlier event
// about the same thing agree.
func TestEventsAgreeOnTheSubject(t *testing.T) {
	subject := regexp.MustCompile(`Subject:\n(?:\t[^\n]*\n)*?\tAccount Name:\t\t([^\n]*)`)
	who := func(fields map[string]string, as string) [4]string {
		return [4]string{fields[as+"UserSid"], fields[as+"UserName"], fields[as+"DomainName"], fields[as+"LogonId"]}
	}
	for domain, role := range map[string]catalog.MachineRole{"corp.example.com": catalog.RoleDC, "CORP": catalog.RoleMember, "WORKGROUP": catalog.RoleWorkstation} {
		wrong, seen := map[string]string{}, map[string]bool{}
		started := map[string][4]string{} // who runs a process, by its ID
		namesOf(t, domain, role, nil, func(id string, fields map[string]string, message string) {
			if m := subject.FindStringSubmatch(message); m != nil {
				// A logoff and the events of a session have only a target.
				want, ok := fields["SubjectUserName"]
				if !ok {
					want = fields["TargetUserName"]
				}
				seen[id] = true
				if m[1] != want {
					wrong[id] = fmt.Sprintf("the message has %q, the fields %q", m[1], want)
				}
			}
			switch id {
			case "4688":
				as := "Target"
				if fields["TargetUserSid"] == "S-1-0-0" { // the same logon as the creator
					as = "Subject"
				}
				started[fields["NewProcessId"]] = who(fields, as)
			case "4689":
				if want, ok := started[fields["ProcessId"]]; ok {
					seen["4688 and 4689"] = true
					if got := who(fields, "Subject"); got != want {
						wrong["4688 and 4689"] = fmt.Sprintf("%v ends the process of %v", got, want)
					}
				}
			case "4723": // users change their own password
				if fields["SubjectUserSid"] != fields["TargetSid"] || fields["SubjectUserName"] != fields["TargetUserName"] || fields["SubjectDomainName"] != fields["TargetDomainName"] {
					wrong["4723 target"] = fmt.Sprintf("%v changes the password of %s", who(fields, "Subject"), fields["TargetUserName"])
				}
			case "4740": // the computer locks an account out
				if got := who(fields, "Subject"); got != [4]string{"S-1-5-18", "WIN-01$", strings.ToUpper(strings.TrimSuffix(domain, ".example.com")), "0x3e7"} {
					wrong["4740 subject"] = fmt.Sprint(got)
				}
			}
		})
		require.Empty(t, wrong, "%s in %s", role, domain)
		for _, id := range []string{"4624", "4625", "4634", "4656", "4688", "4688 and 4689", "4689", "4703", "4740", "4800", "5140"} {
			require.True(t, seen[id], id)
		}
	}
}

// The domain of a host is one label when the user gives only a NetBIOS name.
func TestEventsOfASingleLabelDomain(t *testing.T) {
	seen := map[string]bool{}
	namesOf(t, "CORP", catalog.RoleDC, []string{"ann"}, func(id string, fields map[string]string, _ string) {
		for name, value := range fields {
			seen[id+"/"+name+"="+value] = true
		}
	})
	for _, want := range []string{
		"4720/TargetDomainName=CORP", "4720/UserPrincipalName=ann@corp", "4728/MemberName=CN=ann,CN=Users,DC=corp",
		"4768/TargetDomainName=CORP", "4771/ServiceName=krbtgt/CORP", "5136/DSName=corp",
	} {
		require.True(t, seen[want], want)
	}
}

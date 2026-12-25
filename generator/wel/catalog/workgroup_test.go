package catalog

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const zeroGUID = "{00000000-0000-0000-0000-000000000000}"

func workgroupOpts(role MachineRole) *GenerateOpts {
	return &GenerateOpts{Computer: "WIN-01", DomainName: "WIN-01", Workgroup: "WORKGROUP", Role: role, State: NewStateTracker(10)}
}

func joinedOpts(role MachineRole) *GenerateOpts {
	return &GenerateOpts{Computer: "WIN-01", FQDN: "WIN-01.contoso.local", DomainName: "CONTOSO", DNSDomain: "contoso.local", Role: role, State: NewStateTracker(10)}
}

// eventIDs lists what a registry holds, as "channel/ID".
func eventIDs(r *Registry) map[string]bool {
	out := map[string]bool{}
	for _, c := range r.Channels() {
		for _, d := range r.EventsForChannel(c) {
			out[fmt.Sprintf("%s/%d", c, d.EventID)] = true
		}
	}
	return out
}

// A host in no domain never logs what only a domain controller or a member does.
func TestRegistryWithoutDomain(t *testing.T) {
	member := eventIDs(DefaultRegistry(RoleMember))
	for _, role := range []MachineRole{RoleDC, RoleMember} {
		got := eventIDs(DefaultRegistry(role).WithoutDomain())
		for id := range got {
			require.True(t, member[id], "%s is a domain controller's", id)
		}
		// Microsoft: these "generate only for domain groups".
		for _, id := range []int{4727, 4728, 4729, 4730, 4737} {
			require.True(t, member[fmt.Sprintf("Security/%d", id)])
			require.False(t, got[fmt.Sprintf("Security/%d", id)], "%d is about a domain group", id)
		}
		require.False(t, got["System/134"], "its message names a domain peer")
		require.Len(t, got, len(member)-6, "the other events stay")
	}
	require.NotNil(t, DefaultRegistry(RoleWorkstation).WithoutDomain().RandomEvent(rand.New(rand.NewSource(1)))) // #nosec G404
}

// Nothing that a host in no domain writes hints at one.
func TestWorkgroupEventsNameNoDomain(t *testing.T) {
	r := rand.New(rand.NewSource(1)) // #nosec G404
	opts := workgroupOpts(RoleMember)
	reg := DefaultRegistry(RoleDC).WithoutDomain()
	for _, c := range reg.Channels() {
		for _, d := range reg.EventsForChannel(c) {
			for range 300 {
				data, message := d.Generate(r, opts)
				text := message
				for _, f := range data {
					text += "\n" + f.Name + "=" + f.Value
					switch f.Name {
					case "LogonGuid", "TargetLogonGuid":
						if c == "Security" { // Sysmon makes its own
							require.Equal(t, zeroGUID, f.Value, "%s/%d", c, d.EventID)
						}
					case "AuthenticationPackageName", "LogonProcessName":
						// 4610 and 4611 tell what is loaded, not what is used.
						if d.EventID != 4610 && d.EventID != 4611 {
							require.NotEqual(t, "Kerberos", f.Value, "%s/%d", c, d.EventID)
						}
					case "LogonType":
						require.NotEqual(t, "11", f.Value, "a cached logon is one of a domain account")
					case "UserPrincipalName", "MemberName", "MixedDomainMode", "DomainBehaviorVersion", "MachineAccountQuota":
						require.Equal(t, "-", f.Value, "%s/%d: %s", c, d.EventID, f.Name)
					}
				}
				for _, hint := range []string{"DC=", "dc01.", "DomainController", "domain peer", "SYSVOL", "NETLOGON", `WORKGROUP\`} {
					require.NotContains(t, text, hint, "%s/%d", c, d.EventID)
				}
			}
		}
	}
}

// The users of a host in no domain are its own.
func TestWorkgroupUsersAreLocal(t *testing.T) {
	r := rand.New(rand.NewSource(1)) // #nosec G404
	for opts, want := range map[*GenerateOpts][2]string{
		workgroupOpts(RoleMember): {"WORKGROUP", "WIN-01"},
		joinedOpts(RoleMember):    {"CONTOSO", "CONTOSO"},
	} {
		fields := map[string]string{}
		for fields["SubjectUserSid"] != "S-1-5-18" { // until the computer asks for the logon
			data, _ := generateLogonSuccess(r, opts)
			for _, f := range data {
				fields[f.Name] = f.Value
			}
		}
		require.Equal(t, want, [2]string{fields["SubjectDomainName"], fields["TargetDomainName"]})
	}
}

// A host in a domain writes what only a domain has.
func TestJoinedEventsKeepTheirDomain(t *testing.T) {
	r := rand.New(rand.NewSource(1)) // #nosec G404
	seen := map[string]bool{}
	for range 300 {
		for _, gen := range []func(*rand.Rand, *GenerateOpts) ([]EventDataField, string){
			generateLogonSuccess, groupEvent("", "", false, true, false),
			generateExplicitCredLogon, generateNetworkShareAccessed, generateDomainPolicyChanged, generateSysmonDNSQuery,
		} {
			data, _ := gen(r, joinedOpts(RoleDC))
			for _, f := range data {
				if f.Name == "MemberName" {
					require.True(t, strings.HasPrefix(f.Value, "CN="))
				}
				seen[f.Name+"="+f.Value] = true
			}
		}
		require.False(t, seen["LogonType=11"], "a controller needs no other one")
	}
	for range 300 {
		data, _ := generateLogonSuccess(r, joinedOpts(RoleMember))
		for _, f := range data {
			seen[f.Name+"="+f.Value] = true
		}
	}
	for _, want := range []string{
		"AuthenticationPackageName=Kerberos", "LogonProcessName=Kerberos", "LogonType=11", `ShareName=\\*\SYSVOL`,
		"MachineAccountQuota=10", "QueryName=dc01.contoso.local",
	} {
		require.True(t, seen[want], want)
	}
}

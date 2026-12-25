package catalog

import (
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The Security events that Microsoft lists as failures. Each of the others is a success
// in what we generate. Its page on an event has the result after the ID, such as
// "4740(S)" or "4776(S, F)", and the keywords in the example:
// https://learn.microsoft.com/en-us/previous-versions/windows/it-pro/windows-10/security/threat-protection/auditing/event-4740
var failureEvents = []int{4625, 4771, 5157}

// draws returns events of the definition, as a host in the domain logs them.
func draws(t *testing.T, id int) (*EventDefinition, []map[string]string) {
	t.Helper()
	defs := DefaultRegistry(RoleDC).EventsForChannel("Security")
	i := slices.IndexFunc(defs, func(d *EventDefinition) bool { return d.EventID == id })
	require.GreaterOrEqual(t, i, 0, id)
	opts := &GenerateOpts{
		Computer: "DC01", FQDN: "DC01.corp.com", DomainName: "CORP", DNSDomain: "corp.com", Role: RoleDC,
		Usernames: []string{"ann", "bob"}, Hostnames: []string{"DC01", "WS01", "WS02"}, IPs: []string{"192.0.2.7"},
		State: NewStateTracker(10),
	}
	r := rand.New(rand.NewSource(1))
	var out []map[string]string
	for range 300 {
		fields := map[string]string{}
		data, _ := defs[i].Generate(r, opts)
		for _, f := range data {
			fields[f.Name] = f.Value
		}
		out = append(out, fields)
	}
	return defs[i], out
}

func values(events []map[string]string, field string) []string {
	var out []string
	for _, e := range events {
		out = append(out, e[field])
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestSecurityEventsHaveTheirAuditResult(t *testing.T) {
	for _, d := range DefaultRegistry(RoleDC).EventsForChannel("Security") {
		want, name := uint64(0x8020000000000000), "Audit Success"
		switch {
		case slices.Contains(failureEvents, d.EventID):
			want, name = 0x8010000000000000, "Audit Failure"
		case d.EventID == 1102:
			want = 0x4020000000000000
		}
		keywords, names := d.Result(nil)
		require.Equal(t, want, keywords, "%d", d.EventID)
		require.Equal(t, []string{name}, names, "%d", d.EventID)
	}
}

// 4776 is logged for both results, and its status tells which one it is.
func TestCredentialValidationResult(t *testing.T) {
	def, events := draws(t, 4776)
	require.Equal(t, []string{"0x0", "0xc000006a", "0xc000006d"}, values(events, "Status"))
	for status, want := range map[string]string{"0x0": "Audit Success", "0xc000006a": "Audit Failure"} {
		keywords, names := def.Result([]EventDataField{{Name: "Status", Value: status}})
		require.Equal(t, []string{want}, names)
		require.Equal(t, want == "Audit Failure", keywords == keywordsAuditFailure)
	}
	require.Equal(t, []string{"MICROSOFT_AUTHENTICATION_PACKAGE_V1_0"}, values(events, "PackageName"))
	require.Equal(t, []string{"ann", "bob"}, values(events, "TargetUserName"))
	require.Equal(t, []string{"DC01", "WS01", "WS02"}, values(events, "Workstation"))
	require.Len(t, events[0], 4)
}

// A pre-authentication that failed has the code of a failure.
func TestPreAuthenticationFailsForAReason(t *testing.T) {
	_, events := draws(t, 4771)
	require.NotContains(t, values(events, "Status"), "0x0")
}

// The fields that say where an event came from, as on Microsoft's pages.
func TestSecurityEventsNameTheirCaller(t *testing.T) {
	_, events := draws(t, 4740)
	require.Equal(t, []string{"DC01", "WS01", "WS02"}, values(events, "TargetDomainName"), "the computer that the failed logons came from")

	for _, id := range []int{4798, 4799} {
		_, events = draws(t, id)
		for _, e := range events {
			require.NotContains(t, e, "CallerWorkstation")
			require.True(t, strings.HasPrefix(e["CallerProcessId"], "0x"), "%d: %v", id, e)
		}
	}

	// The source is whoever opens the connection, so the host is the destination of an
	// inbound one.
	for _, id := range []int{5156, 5157} {
		_, events = draws(t, id)
		for _, e := range events {
			own := map[string]string{"%%14592": "DestAddress", "%%14593": "SourceAddress"}[e["Direction"]]
			require.Equal(t, "192.0.2.7", e[own], id)
		}
		require.Greater(t, len(values(events, "DestAddress")), 50, id)
	}
}

package datagen

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/scaletest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dropSecurity removes what assignSecurity adds.
func dropSecurity(env *Environment) {
	env.Directory, env.ServiceAccounts, env.Credentials = nil, nil, nil
	env.Certificates, env.AccessRoles, env.AccessPolicies = nil, nil, nil
}

func securityOf(env *Environment) []any {
	return []any{env.Directory, env.ServiceAccounts, env.Credentials, env.Certificates, env.AccessRoles, env.AccessPolicies}
}

func systemsByName(env *Environment) map[string]*SystemIdentity {
	out := map[string]*SystemIdentity{}
	for _, s := range env.Systems {
		out[s.Hostname] = s
	}
	return out
}

func usernames(env *Environment) map[string]*UserIdentity {
	out := map[string]*UserIdentity{}
	for _, u := range env.Users {
		out[u.Username] = u
	}
	return out
}

func TestEverySystemHasAComputerAccount(t *testing.T) {
	validName := regexp.MustCompile(`^[A-Z0-9](?:[A-Z0-9-]{0,13}[A-Z0-9])?\$$`)
	fleets(t, func(t *testing.T, env *Environment) {
		require.NotNil(t, env.Directory)
		require.Len(t, env.Directory.ComputerAccounts, len(env.Systems))
		names, spns := map[string]bool{}, map[string]bool{}
		for i, a := range env.Directory.ComputerAccounts {
			s := env.Systems[i]
			require.Equal(t, s.Hostname, a.Hostname)
			require.Regexp(t, validName, a.SAMAccountName)
			require.False(t, names[a.SAMAccountName], "%s is there twice", a.SAMAccountName)
			names[a.SAMAccountName] = true
			name := strings.TrimSuffix(a.SAMAccountName, "$")
			if len(s.Hostname) <= 15 {
				require.Equal(t, strings.ToUpper(s.Hostname), name)
			}
			require.Equal(t, "CN="+name+","+s.OUPath, a.DN)
			require.Contains(t, a.ServicePrincipalNames, "HOST/"+name)
			require.Contains(t, a.ServicePrincipalNames, "HOST/"+s.FQDN)
			for _, spn := range a.ServicePrincipalNames {
				require.False(t, spns[spn], "%s is there twice", spn)
				spns[spn] = true
			}
			if s.Role == RoleDC {
				require.Equal(t, 532480, a.UserAccountControl)
				require.Equal(t, 516, a.PrimaryGroupID)
			} else {
				require.Equal(t, 4096, a.UserAccountControl)
				require.Equal(t, 515, a.PrimaryGroupID)
			}
		}
	})
}

// A SID that the user or group generator can produce would be ambiguous.
func TestNewSIDsAreUnique(t *testing.T) {
	fleets(t, func(t *testing.T, env *Environment) {
		require.NotNil(t, env.Directory)
		taken := map[string]bool{}
		for _, u := range env.Users {
			require.False(t, taken[u.SID], "%s has the SID %s of another", u.Username, u.SID)
			taken[u.SID] = true
		}
		for _, g := range env.Groups {
			require.False(t, taken[g.SID], "%s has the SID %s of another", g.Name, g.SID)
			taken[g.SID] = true
		}
		add := func(name, sid string) {
			require.False(t, taken[sid], "%s has the SID %s of another", name, sid)
			taken[sid] = true
			var rid int
			_, err := fmt.Sscanf(strings.TrimPrefix(sid, env.Domain.DomainSID), "-%d", &rid)
			require.NoError(t, err, sid)
			// 1000 to 50999 belong to users, in a large domain up to 99999. The
			// built-in ones are below.
			require.True(t, rid == 502 || rid >= 51000 && rid < 1<<30, "%s has RID %d", name, rid)
		}
		for _, a := range env.Directory.ComputerAccounts {
			add(a.SAMAccountName, a.SID)
		}
		for _, a := range env.ServiceAccounts {
			if a.Kind == ServiceAccountDomainUser || a.Kind == ServiceAccountGroupManaged {
				add(a.Name, a.SID)
			}
		}
	})
}

// Default members and scopes are from Microsoft's list of Active Directory security
// groups. An enterprise CA adds its computer to Cert Publishers when it is installed.
func TestGroupsOfComputersListThem(t *testing.T) {
	t.Parallel()
	fleets(t, func(t *testing.T, env *Environment) {
		groups := map[string]*GroupIdentity{}
		for _, g := range env.Groups {
			require.Nil(t, groups[g.SID], "%s is there twice", g.SID)
			groups[g.SID] = g
		}
		want := map[int][]string{}
		for _, a := range env.Directory.ComputerAccounts {
			g := groups[fmt.Sprintf("%s-%d", env.Domain.DomainSID, a.PrimaryGroupID)]
			require.NotNil(t, g, "no group has the RID %d", a.PrimaryGroupID)
			require.Contains(t, g.MemberSIDs, a.SID)
			want[a.PrimaryGroupID] = append(want[a.PrimaryGroupID], a.SID)
			if a.Hostname == env.Directory.CAHost {
				want[517] = []string{a.SID}
			}
		}
		for rid, group := range map[int]struct {
			name  string
			scope GroupScope
		}{515: {"Domain Computers", GroupScopeGlobal}, 516: {"Domain Controllers", GroupScopeGlobal}, 517: {"Cert Publishers", GroupScopeLocal}} {
			g := groups[fmt.Sprintf("%s-%d", env.Domain.DomainSID, rid)]
			require.NotNil(t, g, group.name)
			require.Equal(t, group.name, g.Name)
			require.Equal(t, group.scope, g.Scope)
			require.Equal(t, GroupTypeSecurity, g.Type)
			require.Equal(t, "CN="+group.name+",CN=Users,"+domainToDC(env.Domain.Name), g.DN)
			require.Equal(t, want[rid], g.MemberSIDs, g.Name)
		}
	})
}

func TestDomainControllersMatchTheFleet(t *testing.T) {
	several := false
	fleets(t, func(t *testing.T, env *Environment) {
		require.NotNil(t, env.Directory)
		var want []string
		for _, s := range env.Systems {
			if s.Role == RoleDC {
				want = append(want, s.Hostname)
			}
		}
		systems := systemsByName(env)
		timeServers := map[string]bool{}
		for _, s := range env.TimeServers {
			timeServers[s.Hostname] = true
		}
		var got []string
		sites, guids := map[string]string{}, map[string]bool{}
		for i, dc := range env.Directory.DomainControllers {
			got = append(got, dc.Hostname)
			require.True(t, dc.GlobalCatalog)
			require.Contains(t, env.Domain.Sites, dc.Site)
			place := systems[dc.Hostname].Location.Site
			if other, ok := sites[place]; ok {
				require.Equal(t, other, dc.Site, "controllers in one place are in one directory site")
			}
			sites[place] = dc.Site
			require.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`, dc.DSAGUID, "a random UUID")
			require.False(t, guids[dc.DSAGUID])
			guids[dc.DSAGUID] = true
			if i == 0 {
				require.ElementsMatch(t, []FSMORole{
					FSMOSchemaMaster, FSMODomainNamingMaster, FSMORIDMaster, FSMOPDCEmulator, FSMOInfrastructureMaster,
				}, dc.FSMORoles)
				require.Equal(t, dc.Hostname, env.Directory.CAHost)
			} else {
				require.Empty(t, dc.FSMORoles)
			}
			// The PDC emulator is the controller that follows an outside clock.
			require.Equal(t, slices.Contains(dc.FSMORoles, FSMOPDCEmulator), timeServers[systems[dc.Hostname].Clock.Upstream])
		}
		require.Equal(t, want, got)
		for _, s := range env.Systems {
			ca := s.Hostname == env.Directory.CAHost
			require.Equal(t, ca, s.runsService("CertSvc"), s.Hostname)
			require.Equal(t, ca, s.runs("Active Directory Certificate Services"), s.Hostname)
			for _, app := range s.Applications {
				require.Equal(t, s.Hostname, app.SystemRef)
			}
		}
		several = several || len(got) > 1
		if len(got) == 0 {
			require.Empty(t, env.Directory.CAHost)
		}
	})
	require.True(t, several, "no fleet has two domain controllers")
}

// The names a domain controller registers, as in the setspn documentation.
func TestDomainControllerServicePrincipalNames(t *testing.T) {
	env := securityEnvironment(&SystemIdentity{Hostname: "ZEUS-DC01", FQDN: "ZEUS-DC01.contoso.com", Role: RoleDC, OUPath: "OU=Domain Controllers,DC=contoso,DC=com"})
	require.NotNil(t, env.Directory)
	require.Len(t, env.Directory.DomainControllers, 1)
	guid := env.Directory.DomainControllers[0].DSAGUID
	require.NotEmpty(t, guid)
	assert.ElementsMatch(t, []string{
		"HOST/ZEUS-DC01",
		"HOST/ZEUS-DC01.contoso.com",
		"HOST/ZEUS-DC01.contoso.com/CONTOSO",
		"HOST/ZEUS-DC01.contoso.com/contoso.com",
		"ldap/ZEUS-DC01",
		"ldap/ZEUS-DC01/CONTOSO",
		"ldap/ZEUS-DC01.contoso.com",
		"ldap/ZEUS-DC01.contoso.com/CONTOSO",
		"ldap/ZEUS-DC01.contoso.com/contoso.com",
		"ldap/" + guid + "._msdcs.contoso.com",
		"GC/ZEUS-DC01.contoso.com/contoso.com",
		"E3514235-4B06-11D1-AB04-00C04FC2DCD2/" + guid + "/contoso.com",
	}, env.Directory.ComputerAccounts[0].ServicePrincipalNames)
}

func TestOrganizationalUnitsHoldTheAccounts(t *testing.T) {
	fleets(t, func(t *testing.T, env *Environment) {
		require.NotNil(t, env.Directory)
		want := map[string]bool{"OU=Domain Controllers," + domainToDC(env.Domain.Name): true}
		parent := func(dn string) {
			if _, in, _ := strings.Cut(dn, ","); strings.HasPrefix(in, "OU=") {
				want[in] = true
			}
		}
		for _, u := range env.Users {
			parent(u.DN)
		}
		for _, g := range env.Groups {
			parent(g.DN)
		}
		for _, a := range env.Directory.ComputerAccounts {
			parent(a.DN)
		}
		got := map[string]bool{}
		for _, ou := range env.Directory.OrganizationalUnits {
			require.False(t, got[ou.DN])
			got[ou.DN] = true
			require.Equal(t, "OU="+ou.Name+","+domainToDC(env.Domain.Name), ou.DN)
		}
		require.Equal(t, want, got)
	})
}

// securityEnvironment is a small contoso.com with the given systems.
func securityEnvironment(systems ...*SystemIdentity) *Environment {
	env := &Environment{
		Domain:       GenerateDomainIdentity(1, "contoso.com", clockNow),
		Users:        []*UserIdentity{{Username: "asmith", Department: "Sales", DN: "CN=A Smith,OU=Sales,DC=contoso,DC=com"}},
		Systems:      systems,
		ObjectStores: []*ObjectStoreIdentity{{Hostname: "ibm-obj-01", FQDN: "ibm-obj-01.contoso.com", Buckets: 1}},
	}
	assignSecurity(env, 7, clockNow)
	return env
}

func TestDirectorySitesFollowThePhysicalOnes(t *testing.T) {
	dc := func(n int, site string) *SystemIdentity {
		name := fmt.Sprintf("ZEUS-DC%02d", n)
		return &SystemIdentity{Hostname: name, FQDN: name + ".contoso.com", Role: RoleDC, Location: &PhysicalLocation{Site: site}}
	}
	for _, sites := range [][]string{{"Default-First-Site-Name"}, {"Default-First-Site-Name", "Branch-Office-01"}} {
		env := &Environment{
			Domain:  &DomainIdentity{Name: "contoso.com", Sites: sites, CA: &CertAuthority{}},
			Systems: []*SystemIdentity{dc(1, "site-01"), dc(2, "site-02"), dc(3, "site-01"), dc(4, "site-03")},
		}
		assignSecurity(env, 7, clockNow)
		require.NotNil(t, env.Directory)
		var got []string
		for _, c := range env.Directory.DomainControllers {
			got = append(got, c.Site)
		}
		other := sites[len(sites)-1]
		assert.Equal(t, []string{sites[0], other, sites[0], other}, got)
	}
}

func TestComputerNamesFitNetBIOS(t *testing.T) {
	env := securityEnvironment(
		&SystemIdentity{Hostname: "heimdall-monitoring-01"},
		&SystemIdentity{Hostname: "heimdall-monitoring-02"},
		&SystemIdentity{Hostname: "heimdall-monitoring-03"},
		&SystemIdentity{Hostname: "hephaestus-app-01"},
	)
	require.NotNil(t, env.Directory)
	var got []string
	for _, a := range env.Directory.ComputerAccounts {
		got = append(got, a.SAMAccountName)
	}
	// The last one would end in a hyphen after 15 characters.
	assert.Equal(t, []string{"HEIMDALL-MONITO$", "HEIMDALL-MONIT2$", "HEIMDALL-MONIT3$", "HEPHAESTUS-APP$"}, got)
}

// The example in Microsoft's MS-LSAT specification.
func TestServiceSID(t *testing.T) {
	assert.Equal(t, "S-1-5-80-2387347252-3645287876-2469496166-3824418187-3586569773", serviceSID("ALG"))
	assert.Equal(t, serviceSID("ALG"), serviceSID("alg"), "service names ignore case")
}

func TestServiceAccountsBelongToSoftwareThatRuns(t *testing.T) {
	t.Parallel()
	builtIn := []string{"root", "LocalSystem", `NT AUTHORITY\LOCAL SERVICE`, `NT AUTHORITY\NETWORK SERVICE`}
	kinds := map[ServiceAccountKind]bool{}
	fleets(t, func(t *testing.T, env *Environment) {
		systems, users := systemsByName(env), usernames(env)
		stores := map[string]bool{}
		for _, o := range env.ObjectStores {
			stores[o.Hostname] = true
		}
		runAs := map[[3]string]bool{} // host, service, account
		seen := map[string]bool{}
		for _, a := range env.ServiceAccounts {
			kinds[a.Kind] = true
			id := a.Name
			require.NotEmpty(t, a.Hosts, a.Name)
			require.NotEmpty(t, slices.Concat(a.Services, a.Applications), a.Name)
			for _, host := range a.Hosts {
				s := systems[host]
				require.NotNil(t, s, "%s is used on %s", a.Name, host)
				for _, name := range a.Services {
					require.True(t, s.runsService(name), "%s runs no %s", host, name)
					runAs[[3]string{host, name, a.Name}] = true
				}
				for _, name := range a.Applications {
					require.True(t, s.runs(name), "%s runs no %s", host, name)
				}
			}
			directory := a.DN != "" && a.UserAccountControl != 0
			switch a.Kind {
			case ServiceAccountDomainUser:
				require.True(t, directory)
				require.LessOrEqual(t, len(a.Name), 20)
				require.Equal(t, "CN="+a.Name+",CN=Users,"+domainToDC(env.Domain.Name), a.DN)
				if a.Name == "krbtgt" {
					require.Equal(t, env.Domain.DomainSID+"-502", a.SID)
					require.Equal(t, 514, a.UserAccountControl)
					require.Len(t, a.Hosts, len(env.Directory.DomainControllers))
				} else {
					require.Equal(t, 512, a.UserAccountControl)
					require.NotNil(t, users[a.Owner])
				}
			case ServiceAccountGroupManaged:
				require.True(t, directory)
				name, ok := strings.CutSuffix(a.Name, "$")
				require.True(t, ok)
				require.LessOrEqual(t, len(a.Name), 15)
				require.Equal(t, "CN="+name+",CN=Managed Service Accounts,"+domainToDC(env.Domain.Name), a.DN)
				require.Equal(t, 4096, a.UserAccountControl)
				require.NotNil(t, users[a.Owner])
				for _, host := range a.Hosts {
					require.Contains(t, a.ServicePrincipalNames, "HTTP/"+systems[host].FQDN)
				}
				require.Len(t, a.ServicePrincipalNames, 2*len(a.Hosts))
			case ServiceAccountVirtual:
				require.Equal(t, serviceSID(strings.TrimPrefix(a.Name, `NT SERVICE\`)), a.SID)
				require.Len(t, a.Hosts, 1)
				require.False(t, directory)
			case ServiceAccountLocal:
				require.Empty(t, a.SID)
				require.Len(t, a.Hosts, 1)
				require.False(t, directory)
			case ServiceAccountObjectStore:
				require.Empty(t, a.SID)
				require.False(t, directory)
				require.NotNil(t, users[a.Owner])
			default:
				require.Fail(t, "unknown kind", a.Kind)
			}
			require.Equal(t, a.Kind == ServiceAccountObjectStore, stores[a.ObjectStore], a.Name)
			if a.Kind == ServiceAccountVirtual || a.Kind == ServiceAccountLocal {
				id += "@" + a.Hosts[0]
			} else {
				require.Nil(t, users[a.Name], "%s is a person's name too", a.Name)
				if a.Name != "krbtgt" {
					for _, host := range a.Hosts {
						require.Equal(t, systems[a.Hosts[0]].Tier, systems[host].Tier, "%s is used in one tier", a.Name)
					}
				}
			}
			require.False(t, seen[id], "%s is there twice", id)
			seen[id] = true
		}
		for _, s := range env.Systems {
			for _, v := range s.Services {
				if !slices.Contains(builtIn, v.Account) {
					require.True(t, runAs[[3]string{s.Hostname, v.Name, v.Account}], "%s on %s runs as %s, which is not listed", v.Name, s.Hostname, v.Account)
				}
			}
			listed := func(app string, kind ServiceAccountKind) bool {
				return slices.ContainsFunc(env.ServiceAccounts, func(a *ServiceAccount) bool {
					return a.Kind == kind && slices.Contains(a.Applications, app) && slices.Contains(a.Hosts, s.Hostname)
				})
			}
			for app, kind := range map[string]ServiceAccountKind{
				"Internet Information Services": ServiceAccountGroupManaged, "Microsoft SharePoint Server 2019": ServiceAccountDomainUser,
				"Microsoft SQL Server 2019": ServiceAccountVirtual, "MySQL": ServiceAccountLocal,
				"Node.js": ServiceAccountObjectStore, "OpenJDK Runtime Environment": ServiceAccountObjectStore,
			} {
				require.Equal(t, s.runs(app), listed(app, kind), "%s on %s", app, s.Hostname)
			}
		}
	})
	require.Len(t, kinds, 5)
}

// Software on Unix runs as the user that its packages create, or that the vendor's
// documentation tells to create.
func TestSoftwareOnUnixHasItsAccount(t *testing.T) {
	debian := map[string]string{
		AppNginx: "www-data", AppApacheHTTPServer: "www-data", AppPostgreSQL: "postgres", "MySQL": "mysql", "Redis": "redis",
	}
	redHat := map[string]string{
		AppNginx: "nginx", AppApacheHTTPServer: "apache", AppPostgreSQL: "postgres", "MySQL": "mysql", "Redis": "redis",
	}
	want := map[OSInfo]map[string]string{
		{Type: OSLinux, Name: "Ubuntu"}:                   debian,
		{Type: OSLinux, Name: "Debian GNU/Linux"}:         debian,
		{Type: OSLinux, Name: "Red Hat Enterprise Linux"}: redHat,
		{Type: OSLinux, Name: "Fedora Linux"}:             redHat,
		{Type: OSFreeBSD}:                                 {AppNginx: "www", AppPostgreSQL: "postgres"},
		{Type: OSOpenBSD}:                                 {AppNginx: "www", AppPostgreSQL: "_postgresql"},
		{Type: OSSolaris}:                                 {AppApacheHTTPServer: "webservd", "Oracle Database 19c": "oracle"},
		{Type: OSAIX}:                                     {"IBM Db2": "db2inst1"},
	}
	for _, release := range linuxReleases {
		require.Contains(t, want, OSInfo{Type: OSLinux, Name: release.name})
	}
	for os, accounts := range want {
		for app, account := range accounts {
			env := securityEnvironment(&SystemIdentity{
				Hostname: "thor-web-01", Tier: TierProd, OSInfo: os, Applications: []*ApplicationIdentity{{Name: app}},
			})
			require.Len(t, env.ServiceAccounts, 1, "%s on %v", app, os)
			require.Equal(t, &ServiceAccount{
				Name: account, Kind: ServiceAccountLocal, Hosts: []string{"thor-web-01"}, Applications: []string{app},
			}, env.ServiceAccounts[0])
		}
	}
}

// The service and the application of one web server run as the same user.
func TestNginxHasOneAccount(t *testing.T) {
	accounts := map[string]bool{}
	fleets(t, func(t *testing.T, env *Environment) {
		for _, s := range env.Systems {
			if s.OSInfo.Type != OSLinux || !s.runs(AppNginx) {
				continue
			}
			for _, v := range s.Services {
				if v.Name == "nginx" {
					i := slices.IndexFunc(env.ServiceAccounts, func(a *ServiceAccount) bool {
						return a.Hosts[0] == s.Hostname && slices.Contains(a.Applications, AppNginx)
					})
					require.Equal(t, v.Account, env.ServiceAccounts[i].Name, s.OSInfo.Name)
					require.Contains(t, env.ServiceAccounts[i].Services, "nginx")
					accounts[v.Account] = true
				}
			}
		}
	})
	require.Equal(t, map[string]bool{"www-data": true, "nginx": true}, accounts)
}

// Active Directory puts every new user in Domain Users, krbtgt too.
func TestDomainUsersHasTheServiceAccounts(t *testing.T) {
	names := map[string]bool{}
	fleets(t, func(t *testing.T, env *Environment) {
		var want []string
		for _, u := range env.Users {
			want = append(want, u.SID)
		}
		for _, a := range env.ServiceAccounts {
			if a.Kind == ServiceAccountDomainUser {
				want = append(want, a.SID)
				names[a.Name[:3]] = true
			}
		}
		i := slices.IndexFunc(env.Groups, func(g *GroupIdentity) bool { return g.Name == "Domain Users" })
		require.Equal(t, want, env.Groups[i].MemberSIDs)
	})
	require.Equal(t, map[string]bool{"krb": true, "svc": true}, names)
}

// SQL Server's virtual account acts as the machine on the network, so the
// machine's account has its service principal names.
func TestSQLServerNamesAreOnTheComputerAccount(t *testing.T) {
	found := false
	fleets(t, func(t *testing.T, env *Environment) {
		require.NotNil(t, env.Directory)
		for i, s := range env.Systems {
			sql := s.runs("Microsoft SQL Server 2019") || s.runsService("MSSQLSERVER")
			spns := env.Directory.ComputerAccounts[i].ServicePrincipalNames
			require.Equal(t, sql, slices.Contains(spns, "MSSQLSvc/"+s.FQDN+":1433"))
			require.Equal(t, sql, slices.Contains(spns, "MSSQLSvc/"+s.FQDN))
			found = found || sql
		}
	})
	require.True(t, found)
}

func TestEveryAccountHasACredential(t *testing.T) {
	const day = 24 * time.Hour
	fleets(t, func(t *testing.T, env *Environment) {
		require.NotNil(t, env.Directory)
		var want []string
		for _, u := range env.Users {
			want = append(want, string(CredentialUserPassword)+"/"+u.Username)
		}
		for _, a := range env.Directory.ComputerAccounts {
			want = append(want, string(CredentialComputerPassword)+"/"+a.SAMAccountName)
		}
		kindOf := map[string]ServiceAccountKind{}
		for _, a := range env.ServiceAccounts {
			kindOf[a.Name] = a.Kind
			switch a.Kind {
			case ServiceAccountDomainUser, ServiceAccountGroupManaged:
				want = append(want, string(CredentialServiceAccountPassword)+"/"+a.Name)
			case ServiceAccountObjectStore:
				want = append(want, string(CredentialAccessKey)+"/"+a.Name)
			}
		}
		var got []string
		ids := map[string]bool{}
		for _, c := range env.Credentials {
			got = append(got, string(c.Kind)+"/"+c.Account)
			require.False(t, ids[c.ID])
			ids[c.ID] = true
			require.False(t, c.SetAt.After(clockNow))
			require.True(t, c.SetAt.After(clockNow.Add(-366*day)))
			require.Zero(t, c.SetAt.Nanosecond())
			lifetime := time.Duration(0)
			switch {
			case c.Kind == CredentialAccessKey:
				require.Regexp(t, `^[a-z][A-Za-z0-9]{19}$`, c.ID)
			case c.Account == "krbtgt":
			case c.Kind == CredentialComputerPassword, kindOf[c.Account] == ServiceAccountGroupManaged:
				lifetime = 30 * day
			default:
				lifetime = 42 * day
			}
			if c.Kind != CredentialAccessKey {
				require.Equal(t, string(c.Kind)+"/"+c.Account, c.ID)
			}
			if lifetime == 0 {
				require.Zero(t, c.DueAt)
				continue
			}
			require.Equal(t, lifetime, c.DueAt.Sub(c.SetAt))
			require.False(t, c.DueAt.Before(clockNow), "%s has expired", c.ID)
		}
		require.ElementsMatch(t, want, got)
	})
}

func TestCertificatesChainToTheCA(t *testing.T) {
	templates := map[string]bool{}
	fleets(t, func(t *testing.T, env *Environment) {
		machines := map[string]Machine{}
		for _, m := range env.Machines() {
			machines[m.ID] = m
		}
		users := usernames(env)
		var want, got []string
		for _, m := range env.Machines() {
			switch id := m.Identity.(type) {
			case *ObjectStoreIdentity:
				want = append(want, m.ID+" ")
			case *SystemIdentity:
				if id.Role == RoleDC {
					want = append(want, m.ID+" KDC")
				}
				for _, app := range []string{"Internet Information Services", AppNginx, AppApacheHTTPServer} {
					if id.runs(app) {
						want = append(want, m.ID+" "+app)
					}
				}
			}
		}
		serials := map[string]bool{env.Domain.CA.SerialNumber: true}
		for _, s := range env.Systems {
			serials[s.Cert.SerialNumber] = true
		}
		for _, c := range env.Certificates {
			got = append(got, c.MachineID+" "+c.Service+c.Application)
			templates[c.Template] = true
			require.NotNil(t, users[c.Owner])
			fqdn := ""
			switch id := machines[c.MachineID].Identity.(type) {
			case *SystemIdentity:
				fqdn = id.FQDN
			case *ObjectStoreIdentity:
				fqdn = id.FQDN
				require.Equal(t, id.S3Endpoint, "https://"+c.Cert.SubjectCN)
			}
			require.NotEmpty(t, fqdn)
			require.Equal(t, fqdn, c.Cert.SubjectCN)
			sans := []string{fqdn}
			if c.Service == "KDC" {
				sans = append(sans, env.Domain.Name, env.Domain.NetBIOSName)
			}
			require.Equal(t, sans, c.Cert.SANs)
			require.Equal(t, env.Domain.CA.CommonName, c.Cert.Issuer)
			// RFC 5280: a positive number of at most 20 octets.
			require.Regexp(t, `^[0-7][0-9a-f]{15}$`, c.Cert.SerialNumber)
			require.NotRegexp(t, `^00`, c.Cert.SerialNumber)
			require.False(t, serials[c.Cert.SerialNumber])
			serials[c.Cert.SerialNumber] = true
			require.Regexp(t, `^[0-9a-f]{40}$`, c.Cert.Thumbprint)
			require.False(t, c.Cert.ValidFrom.After(clockNow))
			require.True(t, c.Cert.ValidTo.After(clockNow))
			require.Equal(t, c.Cert.ValidFrom.AddDate(1, 0, 0), c.Cert.ValidTo)
			require.Zero(t, c.Cert.ValidFrom.Nanosecond())
			require.True(t, c.Cert.ValidFrom.After(env.Domain.CA.ValidFrom) && c.Cert.ValidTo.Before(env.Domain.CA.ValidTo))
		}
		require.ElementsMatch(t, want, got)
	})
	require.Equal(t, map[string]bool{"Web Server": true, "Kerberos Authentication": true}, templates)
}

// In a fleet that renews its certificates each year, one in twelve is due within a
// month.
func TestSomeCertificatesAreDueSoon(t *testing.T) {
	t.Parallel()
	all, soon := 0, 0
	for seed := range int64(100) {
		env, err := GenerateEnvironment(sharedSeed(seed), &EnvironmentOpts{DomainType: DomainWindows, Now: clockNow})
		require.NoError(t, err)
		for _, c := range env.Certificates {
			left := c.Cert.ValidTo.Sub(clockNow)
			require.GreaterOrEqual(t, left, days(1), "it is valid at the start")
			all++
			if left < days(30) {
				soon++
			}
		}
	}
	require.InDelta(t, 1.0/12, float64(soon)/float64(all), 0.02)
}

func TestObjectStoreAccess(t *testing.T) {
	permissions := map[AccessPermission]bool{}
	fleets(t, func(t *testing.T, env *Environment) {
		users := usernames(env)
		stores := map[string]*ObjectStoreIdentity{}
		roles := map[string][]string{}
		for _, o := range env.ObjectStores {
			stores[o.Hostname] = o
		}
		for _, r := range env.AccessRoles {
			require.NotNil(t, stores[r.ObjectStore])
			roles[r.ObjectStore] = append(roles[r.ObjectStore], r.Name)
			require.NotEmpty(t, r.Members)
			require.Len(t, slices.Compact(slices.Sorted(slices.Values(r.Members))), len(r.Members))
			department := map[string]string{"Security Officer": "Security", "Operator": "Operations"}[r.Name]
			if department == "" {
				department = "IT"
			}
			staffed := slices.ContainsFunc(env.Users, func(u *UserIdentity) bool { return u.Department == department })
			for _, m := range r.Members {
				require.NotNil(t, users[m], "%s is not a user", m)
				require.True(t, !staffed || users[m].Department == department, "%s has the role %s", m, r.Name)
			}
		}
		require.Len(t, roles, len(stores))
		for _, names := range roles {
			require.ElementsMatch(t, []string{"Super User", "System Administrator", "Security Officer", "Operator", "Vault Provisioner"}, names)
		}

		on := map[string]string{}
		for _, a := range env.ServiceAccounts {
			if a.Kind == ServiceAccountObjectStore {
				on[a.Name] = a.ObjectStore
			}
		}
		vaults, writes := map[string][]string{}, map[string]int{}
		for _, p := range env.AccessPolicies {
			require.NotContains(t, vaults[p.ObjectStore], p.Vault)
			vaults[p.ObjectStore] = append(vaults[p.ObjectStore], p.Vault)
			require.Regexp(t, `^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`, p.Vault)
			granted := map[string]bool{}
			for _, g := range p.Grants {
				require.Equal(t, p.ObjectStore, on[g.Account], "%s has no account on the store", g.Account)
				require.False(t, granted[g.Account])
				granted[g.Account] = true
				permissions[g.Permission] = true
				if g.Permission == AccessReadWrite {
					writes[g.Account]++
				}
			}
		}
		for host, names := range vaults {
			require.LessOrEqual(t, len(names), stores[host].Buckets)
		}
		require.Len(t, writes, len(on))
		for name, n := range writes {
			require.Equal(t, 1, n, name)
		}
	})
	require.Equal(t, map[AccessPermission]bool{AccessReadWrite: true, AccessReadOnly: true}, permissions)
}

// A store has at least one bucket, which is then all there is to share.
func TestAccountsShareTheVaultsThereAre(t *testing.T) {
	node := func(n int, tier DeploymentTier) *SystemIdentity {
		return &SystemIdentity{Hostname: fmt.Sprintf("thor-web-%02d", n), Tier: tier, Applications: []*ApplicationIdentity{{Name: "Node.js"}}}
	}
	env := securityEnvironment(node(1, TierProd), node(2, TierProd), node(3, TierDev))
	require.Len(t, env.ServiceAccounts, 2)
	assert.Equal(t, []string{"thor-web-01", "thor-web-02"}, env.ServiceAccounts[0].Hosts)
	require.Len(t, env.AccessPolicies, 1)
	assert.Equal(t, &AccessPolicy{ObjectStore: "ibm-obj-01", Vault: "node-prod", Grants: []AccessGrant{
		{"svc-node-prod", AccessReadWrite}, {"svc-node-dev", AccessReadWrite},
	}}, env.AccessPolicies[0])
	// Nobody works in IT here, so someone else does the job.
	assert.Equal(t, "asmith", env.ServiceAccounts[0].Owner)
	require.NotEmpty(t, env.AccessRoles)
	assert.Equal(t, []string{"asmith"}, env.AccessRoles[0].Members)
}

func TestPostgreSQLAccountFollowsTheOS(t *testing.T) {
	for os, want := range map[OSType]string{OSLinux: "postgres", OSFreeBSD: "postgres", OSOpenBSD: "_postgresql"} {
		env := securityEnvironment(&SystemIdentity{Hostname: "db-01", OSInfo: OSInfo{Type: os}, Applications: []*ApplicationIdentity{{Name: AppPostgreSQL}}})
		require.Len(t, env.ServiceAccounts, 1)
		assert.Equal(t, want, env.ServiceAccounts[0].Name, os)
	}
}

func TestNoObjectStoreMeansNoAccountOnOne(t *testing.T) {
	env := &Environment{
		Domain:  GenerateDomainIdentity(1, "contoso.com", clockNow),
		Systems: []*SystemIdentity{{Hostname: "thor-web-01", Tier: TierProd, Applications: []*ApplicationIdentity{{Name: "Node.js"}}}},
	}
	assignSecurity(env, 7, clockNow)
	require.Len(t, env.Directory.ComputerAccounts, 1)
	assert.Empty(t, env.ServiceAccounts, "there is no object store")
	require.NoError(t, ValidateSecurity(env))
}

func TestSecurityFollowsItsSeed(t *testing.T) {
	at := func(shared, security int64) *Environment {
		seeds := sharedSeed(shared)
		seeds.Security = security
		return clockEnvironment(t, seeds, EnvironmentOpts{SystemCount: 60})
	}
	first, same, other := at(3, 5), at(3, 5), at(3, 6)
	require.NotNil(t, first.Directory)
	assert.Equal(t, first, same)
	assert.NotEqual(t, first.Credentials, other.Credentials)
	assert.NotEqual(t, first.Certificates, other.Certificates)
	assert.NotEqual(t, first.AccessRoles, other.AccessRoles)
	assert.Equal(t, securityOf(at(3, -1)), securityOf(at(3, 3)), "unset, it falls back to the shared seed")
	dropSecurity(first)
	dropSecurity(other)
	assert.Equal(t, first, other, "the security seed changes nothing else")
}

// Hosts that generators require are added after the drawn ones. The identities
// of those must stay as they were.
func TestMoreHostsKeepTheSecurityOfTheOthers(t *testing.T) {
	t.Parallel()
	for seed := range int64(30) {
		before := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{})
		after := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{RequiredHosts: []HostRequirement{
			{Applications: []string{AppNginx}}, {Applications: []string{AppNginx}}, {Applications: []string{AppPostgreSQL}}, {Applications: []string{AppPostgreSQL}},
			{OS: OSMacOS}, {OS: OSAIX}, {Roles: []SystemRole{RoleDC}}, {Roles: []SystemRole{RoleDC}}, {Roles: []SystemRole{RoleDC}},
		}})
		require.NotNil(t, before.Directory)
		require.Greater(t, len(after.Systems), len(before.Systems))
		require.Equal(t, before.Directory.ComputerAccounts, after.Directory.ComputerAccounts[:len(before.Systems)])
		for i, dc := range before.Directory.DomainControllers {
			require.Equal(t, dc, after.Directory.DomainControllers[i])
		}
		if before.Directory.CAHost != "" {
			require.Equal(t, before.Directory.CAHost, after.Directory.CAHost)
		}
		type key struct{ name, host string }
		accounts, credentials, certificates := map[key]*ServiceAccount{}, map[string]*Credential{}, map[string]*ServerCertificate{}
		for _, a := range after.ServiceAccounts {
			accounts[key{a.Name, a.Hosts[0]}] = a
		}
		for _, a := range before.ServiceAccounts {
			got := accounts[key{a.Name, a.Hosts[0]}]
			require.NotNil(t, got, a.Name)
			require.Equal(t, a.SID, got.SID)
			require.Equal(t, a.Owner, got.Owner)
			require.Equal(t, a.ObjectStore, got.ObjectStore)
			require.Equal(t, a.Hosts, got.Hosts[:len(a.Hosts)])
		}
		for _, c := range after.Credentials {
			credentials[c.ID] = c
		}
		for _, c := range before.Credentials {
			require.Equal(t, c, credentials[c.ID])
		}
		for _, c := range after.Certificates {
			certificates[c.MachineID+c.Service+c.Application] = c
		}
		for _, c := range before.Certificates {
			require.Equal(t, c, certificates[c.MachineID+c.Service+c.Application])
		}
		require.Equal(t, before.AccessRoles, after.AccessRoles)
	}
}

// Nothing in the security identities may look like a secret to a scanner.
func TestNoSecretIsModeled(t *testing.T) {
	t.Parallel()
	env := clockEnvironment(t, sharedSeed(1), EnvironmentOpts{SystemCount: 200})
	require.NotEmpty(t, env.Credentials)
	b, err := json.Marshal(securityOf(env))
	require.NoError(t, err)
	for _, pattern := range []string{
		`(AKIA|ASIA|AROA|AIDA)[A-Z0-9]{16}`, `-----BEGIN`, `eyJ[A-Za-z0-9_-]{10,}`, `(ghp|gho|xox[bp]|sk)[_-]`,
		`(?i)"[^"]*(secret|privatekey|token|passwd|hash)[^"]*":`,
		`"[A-Za-z0-9/+]{40}"`, // an S3 secret access key, unless it is a thumbprint
	} {
		for _, match := range regexp.MustCompile(pattern).FindAllString(string(b), -1) {
			assert.Regexp(t, `^"[0-9a-f]{40}"$`, match, "pattern %s", pattern)
		}
	}
}

func TestValidateSecurity(t *testing.T) {
	fleets(t, func(t *testing.T, env *Environment) {
		require.NoError(t, ValidateSecurity(env))
	})
	require.NoError(t, ValidateSecurity(&Environment{}))
	require.NoError(t, ValidateSecurity(&Environment{Credentials: []*Credential{{Kind: "kerberos_keytab", Account: "x"}}}), "a later kind")

	for name, tc := range map[string]struct {
		change func(env *Environment)
		want   string
	}{
		"computer of no system":   {func(e *Environment) { e.Directory.ComputerAccounts[0].Hostname = "nobody" }, `"nobody"`},
		"controller of no system": {func(e *Environment) { e.Directory.DomainControllers[0].Hostname = "nobody" }, `"nobody"`},
		"controller is a member":  {func(e *Environment) { e.Directory.DomainControllers[0].Hostname = "thor-web-01" }, "not a domain controller"},
		"unknown directory site":  {func(e *Environment) { e.Directory.DomainControllers[0].Site = "nowhere" }, `"nowhere"`},
		"CA on no system":         {func(e *Environment) { e.Directory.CAHost = "nobody" }, `"nobody"`},
		"account on no system":    {func(e *Environment) { e.ServiceAccounts[0].Hosts = []string{"nobody"} }, `"nobody"`},
		"account of no user":      {func(e *Environment) { e.ServiceAccounts[1].Owner = "nobody" }, `"nobody"`},
		"account on no store":     {func(e *Environment) { e.ServiceAccounts[1].ObjectStore = "nobody" }, `"nobody"`},
		"password of no user":     {func(e *Environment) { credential(e, CredentialUserPassword).Account = "nobody" }, `"nobody"`},
		"password of no computer": {func(e *Environment) { credential(e, CredentialComputerPassword).Account = "nobody" }, `"nobody"`},
		"password of no account":  {func(e *Environment) { credential(e, CredentialServiceAccountPassword).Account = "nobody" }, `"nobody"`},
		"key of no account":       {func(e *Environment) { credential(e, CredentialAccessKey).Account = "krbtgt" }, `"krbtgt"`},
		"certificate of nothing":  {func(e *Environment) { e.Certificates[0].MachineID = "nobody" }, `"nobody"`},
		"certificate of no owner": {func(e *Environment) { e.Certificates[0].Owner = "nobody" }, `"nobody"`},
		"another issuer":          {func(e *Environment) { e.Certificates[0].Cert.Issuer = "nobody" }, `"nobody"`},
		"no CA":                   {func(e *Environment) { e.Domain.CA = nil }, "contoso-ROOT-CA"},
		"no domain":               {func(e *Environment) { e.Domain, e.Directory, e.Credentials, e.Groups = nil, nil, nil, nil }, "contoso-ROOT-CA"},
		"role on no store":        {func(e *Environment) { e.AccessRoles[0].ObjectStore = "nobody" }, `"nobody"`},
		"role of no user":         {func(e *Environment) { e.AccessRoles[0].Members[0] = "nobody" }, `"nobody"`},
		"policy on no store":      {func(e *Environment) { e.AccessPolicies[0].ObjectStore = "nobody" }, `"nobody"`},
		"grant to no account":     {func(e *Environment) { e.AccessPolicies[0].Grants[0].Account = "nobody" }, `"nobody"`},
		"grant on another store": {func(e *Environment) {
			e.ObjectStores = append(e.ObjectStores, &ObjectStoreIdentity{Hostname: "other"})
			e.AccessPolicies[0].ObjectStore = "other"
		}, `"other"`},
		"account of no service":         {func(e *Environment) { e.ServiceAccounts[0].Services = []string{"nothing"} }, `"nothing"`},
		"account of no application":     {func(e *Environment) { e.ServiceAccounts[1].Applications = []string{"nothing"} }, `"nothing"`},
		"certificate of no service":     {func(e *Environment) { e.Certificates[0].Service = "nothing" }, `"nothing"`},
		"certificate of no application": {func(e *Environment) { e.Certificates[0].Application = "nothing" }, `"nothing"`},
		"member of no account":          {func(e *Environment) { e.Groups[0].MemberSIDs = []string{"S-1-5-21-9"} }, `"S-1-5-21-9"`},
	} {
		t.Run(name, func(t *testing.T) {
			env := securityEnvironment(
				&SystemIdentity{Hostname: "ZEUS-DC01", Role: RoleDC, Services: []*ServiceIdentity{{Name: "KDC", Account: "LocalSystem"}}},
				&SystemIdentity{Hostname: "thor-web-01", Tier: TierProd, Applications: []*ApplicationIdentity{{Name: "Node.js"}}},
			)
			require.NotNil(t, env.Directory)
			require.NoError(t, ValidateSecurity(env))
			tc.change(env)
			require.ErrorContains(t, ValidateSecurity(env), tc.want)
		})
	}
}

func credential(env *Environment, kind CredentialKind) *Credential {
	return env.Credentials[slices.IndexFunc(env.Credentials, func(c *Credential) bool { return c.Kind == kind })]
}

// Every certificate has an owner, and there can be as many users as machines.
func TestTheStaffIsListedOnce(t *testing.T) {
	a := &securityAssigner{env: clockEnvironment(t, sharedSeed(42), EnvironmentOpts{UserCount: 1000})}
	r := seededRNG(1, "owner")
	a.owner(r)
	assert.Zero(t, testing.AllocsPerRun(10, func() { a.owner(r) }))
	assert.Subset(t, a.staff(""), a.staff("IT"))
	assert.Len(t, a.staff(""), len(a.env.Users))
}

func TestValidatingDirectorySitesTakesLinearTime(t *testing.T) {
	scaletest.RequireLinear(t, 5000, func(controllers int) func() {
		env := &Environment{Domain: &DomainIdentity{}, Directory: &Directory{}}
		for i := range controllers {
			host, site := fmt.Sprintf("dc-%06d", i), fmt.Sprintf("site-%06d", i)
			env.Domain.Sites = append(env.Domain.Sites, site)
			env.Systems = append(env.Systems, &SystemIdentity{Hostname: host, Role: RoleDC})
			env.Directory.DomainControllers = append(env.Directory.DomainControllers, &DomainController{Hostname: host, Site: site})
		}
		return func() { require.NoError(t, ValidateSecurity(env)) }
	})
}

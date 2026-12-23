package datagen

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// domainRoles are requirements of the generators whose hosts a domain changes.
var (
	anyWindows   = HostRequirement{OS: OSWindows, Roles: []SystemRole{RoleDC, RoleServer, RoleWorkstation}}
	aController  = HostRequirement{OS: OSWindows, Roles: []SystemRole{RoleDC}}
	aWorkstation = HostRequirement{OS: OSWindows, Roles: []SystemRole{RoleWorkstation}}
)

func TestParseDomainType(t *testing.T) {
	for _, want := range DomainTypes() {
		for _, s := range []string{string(want), strings.ToUpper(string(want)), " " + string(want) + " "} {
			got, err := ParseDomainType(s)
			require.NoError(t, err)
			require.Equal(t, want, got)
		}
	}
	require.Equal(t, DomainWindows, DomainTypes()[0], "what a domain is when nobody says")
	for _, s := range []string{"", "freeipa", "ad"} {
		_, err := ParseDomainType(s)
		require.ErrorContains(t, err, "domain type must be one of: windows")
	}
}

func TestNeedsController(t *testing.T) {
	require.True(t, aController.NeedsController())
	for _, r := range []HostRequirement{{}, anyWindows, aWorkstation, {OS: OSWindows}} {
		require.False(t, r.NeedsController(), "%v", r)
	}
}

// withoutDomain builds an environment that nobody asked a domain for.
func withoutDomain(t *testing.T, seed int64, opts EnvironmentOpts) *Environment {
	t.Helper()
	opts.Now = clockNow
	env, err := GenerateEnvironment(sharedSeed(seed), &opts)
	require.NoError(t, err)
	return env
}

// requireNoDomain checks that nothing in env comes from a domain.
func requireNoDomain(t *testing.T, env *Environment) {
	t.Helper()
	require.Nil(t, env.Domain)
	require.Nil(t, env.Directory)
	require.Empty(t, env.Groups)
	require.Empty(t, env.Certificates)

	names := map[string]bool{}
	for _, s := range env.Systems {
		require.False(t, names[s.Hostname], "%s is there twice", s.Hostname)
		names[s.Hostname] = true
		require.NotEqual(t, RoleDC, s.Role, s.Hostname)
		require.NotContains(t, s.Hostname, "-DC")
		require.Empty(t, s.Domain)
		require.Empty(t, s.OUPath)
		require.Nil(t, s.Cert, "no authority issued one")
		require.Equal(t, s.Hostname+"."+env.DNSSuffix, s.FQDN)
		for _, name := range []string{"NTDS", serviceKDC, "Netlogon", "CertSvc", "DNS"} {
			require.False(t, s.runsService(name), "%s runs %s", s.Hostname, name)
		}
		for _, name := range []string{appExchange, appSharePoint, "Active Directory Domain Services", "Group Policy Management Console"} {
			require.False(t, s.runs(name), "%s runs %s", s.Hostname, name)
		}
		for _, a := range s.Applications {
			require.Equal(t, s.Hostname, a.SystemRef)
		}
		for _, v := range s.Services {
			require.Equal(t, s.Hostname, v.SystemRef)
		}
		if s.OSInfo.Type == OSWindows {
			require.Equal(t, workgroupClock.step, s.Clock.StepMicros)
			require.Contains(t, []string{"ntp-03", "ntp-04"}, s.Clock.Upstream)
		}
	}
	for _, u := range env.Users {
		require.NotEmpty(t, u.Username)
		require.NotEmpty(t, u.DisplayName)
		require.NotEmpty(t, u.Email)
		require.NotEmpty(t, u.Department)
		require.Empty(t, u.SID+u.UPN+u.DN)
		require.Empty(t, u.GroupSIDs)
	}
	for _, a := range env.ServiceAccounts {
		require.NotEqual(t, accountKRBTGT, a.Name)
		require.NotContains(t, []ServiceAccountKind{ServiceAccountDomainUser, ServiceAccountGroupManaged}, a.Kind)
		require.Empty(t, a.DN)
		require.Empty(t, a.ServicePrincipalNames)
	}
	for _, c := range env.Credentials {
		require.Equal(t, CredentialAccessKey, c.Kind)
	}
	for _, n := range env.NetworkSystems {
		require.Equal(t, n.Hostname+"."+env.DNSSuffix, n.FQDN)
	}

	graph, err := env.RelationshipGraph()
	require.NoError(t, err)
	for _, m := range env.Machines() {
		for r := range graph.From(m.ID, TalksTo) {
			require.NotContains(t, []string{"kerberos", "ldap", "dns"}, r.Protocol)
		}
		for r := range graph.From(m.ID, DependsOn) {
			require.NotEqual(t, RequirementDirectory, r.Requirement)
		}
	}
	require.NoError(t, ValidateSecurity(env))
}

// Nobody gets a domain without asking, whatever else the environment has.
func TestNoDomainUnlessRequested(t *testing.T) {
	t.Parallel()
	iis := 0
	for seed := range int64(60) {
		for _, opts := range []EnvironmentOpts{
			{},
			{SystemCount: 1, RequiredHosts: []HostRequirement{anyWindows, anyWindows, aWorkstation, {OS: OSMacOS}}},
			{SystemCount: 60, RequiredHosts: []HostRequirement{anyWindows}, DomainName: "corp.example.com", Traffic: true},
			{SystemCount: 4, RequiredHosts: []HostRequirement{anyWindows, anyWindows}, Partitions: instanceNames(3)},
		} {
			opts.Changes = ChangeOpts{Duration: 10 * time.Minute, Period: month}
			env := withoutDomain(t, seed, opts)
			requireNoDomain(t, env)
			for _, e := range env.ChangeEvents {
				require.NotContains(t, []ChangeKind{ChangeCredentialRotation, ChangeCertificateRenewal}, e.Kind)
			}
			for _, a := range env.ServiceAccounts {
				if a.Name == accountAppPool {
					iis++
					require.Equal(t, ServiceAccountVirtual, a.Kind)
					// The SID that every Windows shows for this account.
					require.Equal(t, "S-1-5-82-3006700770-424185619-1745488364-794895919-4004696415", a.SID)
					require.Equal(t, []string{appIIS}, a.Applications)
					require.Len(t, a.Hosts, 1)
				}
			}
			if opts.DomainName == "" {
				require.Equal(t, "blitz.local", env.DNSSuffix)
			} else {
				require.Equal(t, opts.DomainName, env.DNSSuffix)
			}
		}
	}
	require.Positive(t, iis)
}

// Without a domain, every machine is the one it would be in a domain, except for the
// domain controllers. Those are standalone servers in the same place.
func TestNoDomainKeepsTheOtherMachines(t *testing.T) {
	t.Parallel()
	standalone := 0
	for seed := range int64(100) {
		opts := EnvironmentOpts{SystemCount: 20}
		drawn := drawnSystems(t, seed, 20, DomainWindows)
		plain := withoutDomain(t, seed, opts)
		joined := clockEnvironment(t, sharedSeed(seed), opts)
		require.Len(t, plain.Systems, len(drawn))
		for i, s := range plain.Systems {
			was := drawn[i]
			require.Equal(t, was.HostID, s.HostID)
			require.Equal(t, was.Tier, s.Tier)
			require.Equal(t, was.CPUCores, s.CPUCores)
			if was.Role == RoleDC {
				standalone++
				require.Equal(t, RoleServer, s.Role)
				require.Equal(t, OSWindows, s.OSInfo.Type)
				require.NotEqual(t, was.Hostname, s.Hostname)
				require.NotEmpty(t, s.Services)
				continue
			}
			require.Equal(t, was.Hostname, s.Hostname)
			require.Equal(t, was.OSInfo, s.OSInfo)
			require.Equal(t, was.Role, s.Role)
			require.Equal(t, was.Services, s.Services)
		}
		for i, u := range plain.Users {
			require.Equal(t, joined.Users[i].Username, u.Username)
		}
		for i, n := range plain.NetworkSystems {
			require.Equal(t, joined.NetworkSystems[i].Hostname, n.Hostname)
		}
	}
	require.Positive(t, standalone)
}

// The servers in place of domain controllers differ in their patch level too, and so do the
// controllers themselves.
func TestStandaloneServersDifferInTheirPatchLevel(t *testing.T) {
	t.Parallel()
	mixed, mixedControllers := 0, 0
	for seed := range int64(100) {
		standalone, controllers := map[string]bool{}, map[string]bool{}
		drawn := drawnSystems(t, seed, 40, DomainWindows)
		for i, s := range withoutDomain(t, seed, EnvironmentOpts{SystemCount: 40}).Systems {
			if s.Tier == TierProd && drawn[i].Role == RoleDC {
				require.Equal(t, drawn[i].OSInfo, s.OSInfo)
				standalone[s.OSInfo.Version] = true
			}
		}
		for _, s := range clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{SystemCount: 40}).Systems {
			if s.Tier == TierProd && s.Role == RoleDC {
				controllers[s.OSInfo.Version] = true
			}
		}
		if len(standalone) > 1 {
			mixed++
		}
		if len(controllers) > 1 {
			mixedControllers++
		}
	}
	require.Greater(t, mixed, 20)
	require.Greater(t, mixedControllers, 20)
}

// A domain has a controller, whatever the fleet was drawn with. A fleet without a server
// that could be one gets another machine, before those that generators need.
func TestADomainAlwaysHasAController(t *testing.T) {
	t.Parallel()
	added := 0
	for seed := range int64(200) {
		for count := 1; count <= 4; count++ {
			opts := EnvironmentOpts{SystemCount: count, RequiredHosts: []HostRequirement{{OS: OSMacOS}}}
			env := clockEnvironment(t, sharedSeed(seed), opts)
			require.NotEmpty(t, env.Directory.DomainControllers, "seed %d, %d systems", seed, count)
			require.NoError(t, ValidateSecurity(env))
			drawn := drawnSystems(t, seed, count, DomainWindows)
			if slices.ContainsFunc(drawn, func(s *SystemIdentity) bool {
				return s.OSInfo.Type == OSWindows && (s.Role == RoleServer || s.Role == RoleDC)
			}) {
				require.Len(t, env.Systems, count+1)
				continue
			}
			added++
			require.Len(t, env.Systems, count+2)
			for i, s := range drawn {
				require.Equal(t, s, identityOf(env.Systems[i]), "a drawn machine stays")
			}
			dc := env.Systems[count]
			require.Equal(t, RoleDC, dc.Role)
			require.Equal(t, env.Directory.CAHost, dc.Hostname)
			require.Equal(t, OSMacOS, env.Systems[count+1].OSInfo.Type)
		}
	}
	require.Positive(t, added)
}

// With partitions, the instances share the controller, and those that describe one have
// their own.
func TestPartitionsShareTheController(t *testing.T) {
	for seed := range int64(30) {
		opts := EnvironmentOpts{SystemCount: 1, Partitions: instanceNames(2)}
		env := clockEnvironment(t, sharedSeed(seed), opts)
		require.Len(t, env.Directory.DomainControllers, 1)
		opts.RequiredHosts = []HostRequirement{aController}
		env = clockEnvironment(t, sharedSeed(seed), opts)
		require.Len(t, env.Directory.DomainControllers, 2)
	}
}

// An option that only a domain can satisfy fails without one.
func TestDomainOptionsMustFit(t *testing.T) {
	_, err := GenerateEnvironment(sharedSeed(1), &EnvironmentOpts{RequiredHosts: []HostRequirement{aController}})
	require.ErrorContains(t, err, "a domain controller is required, but no domain is requested")
	_, err = GenerateEnvironment(sharedSeed(1), &EnvironmentOpts{DomainType: "freeipa"})
	require.ErrorContains(t, err, `domain type must be one of: windows`)
}

// domainFrom is a contributor that replaces the domain with one of a type.
func domainFrom(kind DomainType) Contributor {
	return &partitionNames{replace: func(part Part, env *Environment) bool {
		if part != PartDomain {
			return false
		}
		env.Domain = GenerateDomainIdentity(1, "acme.example", clockNow)
		if env.Domain.Type = kind; kind == DomainSamba {
			env.Domain.CA = nil
		}
		return true
	}}
}

// The domain that counts for the options is the one of a contributor, if it brings one.
func TestDomainOptionsMustFitTheContributedDomain(t *testing.T) {
	for name, tc := range map[string]struct {
		asked, contributed DomainType
		want               string // the error
	}{
		"none, then windows":  {"", DomainWindows, ""},
		"samba, then windows": {DomainSamba, DomainWindows, ""},
		"none, then samba":    {"", DomainSamba, "domain: a windows domain controller is required, but the domain controllers run Samba on Linux"},
		"windows, then samba": {DomainWindows, DomainSamba, "domain: a windows domain controller is required, but the domain controllers run Samba on Linux"},
	} {
		t.Run(name, func(t *testing.T) {
			env, err := GenerateEnvironment(sharedSeed(1), &EnvironmentOpts{
				DomainType: tc.asked, RequiredHosts: []HostRequirement{aController}, Contributor: domainFrom(tc.contributed), Now: clockNow,
			})
			if tc.want != "" {
				require.EqualError(t, err, tc.want)
				return
			}
			require.NoError(t, err)
			require.True(t, slices.ContainsFunc(env.Systems, aController.accepts))
		})
	}
	// One that leaves the domain alone changes nothing, and is not to blame.
	_, err := GenerateEnvironment(sharedSeed(1), &EnvironmentOpts{RequiredHosts: []HostRequirement{aController}, Contributor: &partitionNames{}})
	require.EqualError(t, err, "a domain controller is required, but no domain is requested")
}

// A new hostname keeps the DNS suffix of a host in no domain.
func TestWithHostnameKeepsTheDNSSuffix(t *testing.T) {
	s := &SystemIdentity{Hostname: "old", FQDN: "old.blitz.local"}
	require.Equal(t, "new.blitz.local", s.WithHostname("new").FQDN)
}

// The stage that builds a domain controller of its own reports a failure too.
func TestAddingAControllerPropagatesTheError(t *testing.T) {
	b := newSystemBuilder(1, 1, 1, DomainWindows, &DomainIdentity{Name: "blitz.local"}, nil, osPolicy{"debian"}, clockNow, nil)
	_, err := b.ensureController(nil)
	require.ErrorContains(t, err, "domain.CA must not be nil")
}

// Any spelling that ParseDomainType accepts gives the same environment.
func TestDomainTypeSpelling(t *testing.T) {
	for i := range int64(5) {
		opts := EnvironmentOpts{SystemCount: 1, RequiredHosts: []HostRequirement{anyWindows, aController}, Partitions: instanceNames(3), Now: clockNow}
		other := opts
		opts.DomainType, other.DomainType = DomainWindows, " Windows"
		want, err := GenerateEnvironment(sharedSeed(i), &opts)
		require.NoError(t, err)
		got, err := GenerateEnvironment(sharedSeed(i), &other)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}

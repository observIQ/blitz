package datagen

import (
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestDomainControllersRunWindowsServer pins that a domain controller only
// ever runs a Windows Server release, whether built alone or in an
// environment (prod hosts share a pinned baseline, non-prod hosts roll newer).
func TestDomainControllersRunWindowsServer(t *testing.T) {
	t.Parallel()
	domain := GenerateDomainIdentity(1, "blitz.local", time.Unix(1700000000, 0))
	for seed := int64(0); seed < 200; seed++ {
		sys, err := GenerateSystemIdentity(rand.New(rand.NewSource(seed)), OSWindows, RoleDC, domain, GreekNames) // #nosec G404
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(sys.OSInfo.Name, "Windows Server") {
			t.Fatalf("seed %d: DC runs %q", seed, sys.OSInfo.Name)
		}
	}
	dc := HostRequirement{OS: OSWindows, Roles: []SystemRole{RoleDC}}
	for systems := 1; systems <= 20; systems++ {
		for seed := int64(0); seed < 50; seed++ {
			env, err := GenerateEnvironment(&SeedConfig{Shared: seed, Systems: -1, Users: -1, Groups: -1, Services: -1,
				Applications: -1, Networks: -1, Domains: -1, StorageSystems: -1, NetworkSystems: -1},
				&EnvironmentOpts{SystemCount: systems, RequiredHosts: []HostRequirement{dc, dc}})
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range env.Systems {
				if s.Role == RoleDC && !strings.Contains(s.OSInfo.Name, "Windows Server") {
					t.Fatalf("systems %d seed %d: DC %s (%s tier) runs %q", systems, seed, s.Hostname, s.Tier, s.OSInfo.Name)
				}
			}
		}
	}
}

// drawnSystems are the systems of a fleet as they are drawn. So many more follow them
// that one is drawn as the domain controller, and none of these has to become it.
func drawnSystems(t *testing.T, seed int64, count int) []*SystemIdentity {
	t.Helper()
	systems, err := generateSystems(seed, seed, seed, 100, nil, GenerateDomainIdentity(seed, "", clockNow), generateNetworksList(seed, 4), clockNow, nil)
	require.NoError(t, err)
	var out []*SystemIdentity
	for _, s := range systems[:count] {
		out = append(out, identityOf(s))
	}
	return out
}

// identityOf leaves out what depends on the other machines.
func identityOf(s *SystemIdentity) *SystemIdentity {
	c := *s
	c.Interfaces, c.Clock, c.Location, c.Hardware = nil, nil, nil, nil
	if s.Role == RoleDC { // the first one has the CA
		c.Services = slices.DeleteFunc(slices.Clone(s.Services), func(v *ServiceIdentity) bool { return v.Name == "CertSvc" })
		c.Applications = slices.DeleteFunc(slices.Clone(s.Applications), func(a *ApplicationIdentity) bool {
			return a.Name == "Active Directory Certificate Services"
		})
	}
	return &c
}

// A domain has a controller: when none was drawn, the first Windows server that was
// takes the role. It stays the same machine, and so do all the others.
func TestADrawnServerBecomesTheDomainController(t *testing.T) {
	t.Parallel()
	promoted, without := 0, 0
	for seed := range int64(300) {
		drawn := drawnSystems(t, seed, 5)
		env := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{SystemCount: 5})
		require.Len(t, env.Systems, len(drawn), "no machine is added")
		candidate := -1
		for i, s := range drawn {
			if s.Role == RoleDC {
				candidate = -1
				break
			}
			if candidate < 0 && s.Role == RoleServer && s.OSInfo.Type == OSWindows {
				candidate = i
			}
		}
		for i, s := range env.Systems {
			if i != candidate {
				require.Equal(t, drawn[i], identityOf(s), "seed %d: system %d", seed, i)
				continue
			}
			promoted++
			require.Equal(t, RoleDC, s.Role)
			require.Regexp(t, `^[A-Z]+-DC\d+$`, s.Hostname)
			require.Equal(t, s.Hostname+"."+env.Domain.Name, s.FQDN)
			require.Equal(t, s.FQDN, s.Cert.SubjectCN)
			require.Equal(t, "OU=Domain Controllers,"+domainToDC(env.Domain.Name), s.OUPath)
			require.Contains(t, s.OSInfo.Name, "Windows Server")
			require.True(t, s.runsService("NTDS"))
			require.True(t, s.runsService("CertSvc"))
			for _, a := range s.Applications {
				require.Equal(t, s.Hostname, a.SystemRef)
			}
			for _, v := range s.Services {
				require.Equal(t, s.Hostname, v.SystemRef)
			}
			require.Equal(t, drawn[i].HostID, s.HostID)
			require.Equal(t, drawn[i].Tier, s.Tier)
			require.Equal(t, s.Hostname, env.Directory.CAHost)
		}
		if len(env.Directory.DomainControllers) == 0 {
			without++
			require.False(t, slices.ContainsFunc(env.Systems, func(s *SystemIdentity) bool {
				return s.Role == RoleServer && s.OSInfo.Type == OSWindows
			}), "seed %d: a server could be the controller", seed)
		}
	}
	require.Positive(t, promoted)
	require.Positive(t, without, "a fleet without a Windows server stays as it is")
}

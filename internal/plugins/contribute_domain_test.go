package plugins

import (
	"strings"
	"testing"

	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envwire"
	"github.com/observiq/blitz/internal/plugintest"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/require"
)

// theirDomain is a plugin that replaces the domain with acme.example.
func theirDomain(change func(*environmentv1.Domain)) contribution {
	d := &environmentv1.Domain{
		Name: "acme.example", NetbiosName: "ACME", ForestName: "acme.example", DomainSid: "S-1-5-21-1-2-3",
		FunctionalLevel: "2016", Sites: []string{"Default-First-Site-Name"}, Type: "samba",
	}
	change(d)
	return contribution{
		name: "domain", claims: []*pluginv1.SurfaceClaim{claim("environment.domain", override, 0)}, datagen: []string{"environment.domain"},
		does: answer("environment.domain", lists(&environmentv1.Environment{Domain: d})),
	}
}

func addingTo(surface string, e *environmentv1.Environment) contribution {
	return contribution{name: "a", claims: []*pluginv1.SurfaceClaim{claim(surface, add, 0)}, does: answer(surface, lists(e))}
}

func controller(os *environmentv1.OsInfo) *environmentv1.System {
	s := infusionServer("dc-99")
	s.Role, s.OsInfo = "dc", os
	return s
}

// TestContributingWithoutADomain covers an environment for which nobody has asked for a
// domain: a plugin can add to it and rename its machines, and is told what to do when it
// brings something that only a domain has.
func TestContributingWithoutADomain(t *testing.T) {
	user := addingTo("environment.users", &environmentv1.Environment{Users: []*environmentv1.User{
		{Username: "svc-iis-prod", DisplayName: "Web"}, {Username: "nurse1", DisplayName: "Nurse One"},
	}})
	user.name = "users"
	sharePoint := infusionServer("infusion-01")
	sharePoint.Applications = append(sharePoint.Applications, &environmentv1.Application{Name: "Microsoft SharePoint Server 2019", Version: "16.0"})
	env, err := buildWith(t, workgroup(), config.Needs{}, adding("a", sharePoint), user, naming("names", "ward"))
	require.NoError(t, err)
	_, err = envwire.ToProto(env)
	require.NoError(t, err)
	require.Nil(t, env.Domain)
	require.Empty(t, env.Groups)
	require.Equal(t, "nurse1", env.Users[len(env.Users)-1].Username)
	for _, s := range env.Systems {
		require.Equal(t, s.Hostname+".blitz.local", s.FQDN)
		require.Empty(t, s.Domain+s.OUPath)
		require.Nil(t, s.Cert)
	}
	require.Equal(t, env.NetworkSystems[0].Hostname+".blitz.local", env.NetworkSystems[0].FQDN)

	for _, surface := range []string{"environment.users", "environment.systems"} {
		_, err := buildWith(t, workgroup(), config.Needs{}, contribution{
			name: "echo", claims: []*pluginv1.SurfaceClaim{claim(surface, override, 0)}, datagen: []string{surface}, does: plugintest.Contributions{Echo: surface},
		})
		require.NoError(t, err, "%s: what is built in is good", surface)
	}

	taken := addingTo("environment.users", &environmentv1.Environment{Users: []*environmentv1.User{{Username: "svc-node-prod", DisplayName: "Node"}}})
	_, err = buildWith(t, workgroup(), config.Needs{}, taken)
	require.ErrorContains(t, err, `the username "svc-node-prod" is one that Blitz gives to an account of its own`)

	system := func(change func(*environmentv1.System)) contribution {
		s := infusionServer("infusion-01")
		change(s)
		return adding("a", s)
	}
	for name, tc := range map[string]struct {
		from contribution
		want string
	}{
		"controller":  {system(func(s *environmentv1.System) { s.Role = "dc" }), "it is a domain controller"},
		"domain":      {system(func(s *environmentv1.System) { s.Domain = "blitz.local" }), "it has a domain or an organizational unit"},
		"OU":          {system(func(s *environmentv1.System) { s.OuPath = "OU=Servers,DC=blitz,DC=local" }), "it has a domain or an organizational unit"},
		"certificate": {system(func(s *environmentv1.System) { s.Cert = &environmentv1.Certificate{Issuer: "x"} }), "it has a certificate"},
		"group":       {addingTo("environment.groups", &environmentv1.Environment{Groups: []*environmentv1.Group{{Name: "Ward 7"}}}), "it is a group of a domain"},
		"user SID": {addingTo("environment.users", &environmentv1.Environment{Users: []*environmentv1.User{
			{Username: "nurse1", DisplayName: "Nurse One", Sid: "S-1-5-21-1-2-3-70001"},
		}}), "it has a SID, a UPN, a DN or a group"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := buildWith(t, workgroup(), config.Needs{}, tc.from)
			require.ErrorContains(t, err, tc.want+", but the environment has no domain. Set environment.domain_name to get one")
			require.ErrorContains(t, err, `plugin "a"`)
		})
	}
}

// TestAPluginsDomainIsARequest pins that a plugin which replaces the domain asks for one,
// and that everything follows its type and its name.
func TestAPluginsDomainIsARequest(t *testing.T) {
	ca := &environmentv1.CertAuthority{CommonName: "ACME Root"}
	drawn, err := envwire.ToProto(builtIn(t))
	require.NoError(t, err)
	ca.ValidFrom, ca.ValidTo = drawn.Domain.Ca.ValidFrom, drawn.Domain.Ca.ValidTo
	for kind, change := range map[datagen.DomainType]func(*environmentv1.Domain){
		datagen.DomainSamba:   func(*environmentv1.Domain) {},
		datagen.DomainWindows: func(d *environmentv1.Domain) { d.Type, d.Ca = "", ca }, // from before there were types
	} {
		for _, partitions := range [][]string{nil, {"one", "two", "three"}} {
			env, err := buildWith(t, workgroup(), config.Needs{Partitions: partitions}, theirDomain(change))
			require.NoError(t, err)
			_, err = envwire.ToProto(env)
			require.NoError(t, err)
			require.Equal(t, kind, env.Domain.Type)
			require.Equal(t, "2016", env.Domain.FunctionalLevel, "it stays what the plugin says")
			require.Equal(t, "acme.example", env.DNSSuffix)
			require.NotEmpty(t, env.Groups)
			require.True(t, strings.HasPrefix(env.Users[0].SID, "S-1-5-21-1-2-3-"))
			controllers := 0
			for _, s := range env.Systems {
				require.Equal(t, s.Hostname+".acme.example", s.FQDN)
				require.Equal(t, "acme.example", s.Domain)
				if s.Role == datagen.RoleDC {
					controllers++
					require.Equal(t, kind == datagen.DomainWindows, s.OSInfo.Type == datagen.OSWindows)
				}
			}
			require.Positive(t, controllers)
			require.Equal(t, env.NetworkSystems[0].Hostname+".acme.example", env.NetworkSystems[0].FQDN)
		}
	}
}

func TestAPluginAndASambaDomain(t *testing.T) {
	samba := workgroup()
	samba.DomainType = "samba"
	good := &environmentv1.OsInfo{Type: "linux", Name: "Ubuntu", Version: "22.04.5"}
	env, err := buildWith(t, samba, config.Needs{}, adding("a", controller(good)))
	require.NoError(t, err)
	_, err = envwire.ToProto(env)
	require.NoError(t, err)
	require.Equal(t, datagen.RoleDC, env.Systems[len(env.Systems)-1].Role)

	tooNew := workgroup()
	tooNew.OSMix = []config.EnvironmentOSShare{{OS: "ubuntu", Version: "24.04"}}
	certified := infusionServer("infusion-01")
	certified.Cert = &environmentv1.Certificate{Issuer: "x"}
	dc := datagen.HostRequirement{OS: datagen.OSWindows, Roles: []datagen.SystemRole{datagen.RoleDC}}
	for name, tc := range map[string]struct {
		cfg   config.EnvironmentConfig
		needs config.Needs
		from  contribution
		want  string
	}{
		"Windows controller": {samba, config.Needs{}, adding("a", controller(&environmentv1.OsInfo{Type: "windows", Name: "Microsoft Windows Server 2022", Version: "10.0.20348"})), "it is a domain controller that runs Microsoft Windows Server 2022 10.0.20348, which has none for a samba domain"},
		"unknown release":    {samba, config.Needs{}, adding("a", controller(&environmentv1.OsInfo{Type: "linux", Name: "Ubuntu", Version: "20.04"})), "it is a domain controller that runs Ubuntu 20.04"},
		"certificate":        {samba, config.Needs{}, adding("a", certified), "it has a certificate, but a samba domain has no certificate authority"},
		"CA":                 {workgroup(), config.Needs{}, theirDomain(func(d *environmentv1.Domain) { d.Ca = &environmentv1.CertAuthority{} }), "there is a certificate authority, which a samba domain does not have"},
		"unknown type":       {workgroup(), config.Needs{}, theirDomain(func(d *environmentv1.Domain) { d.Type = "freeipa" }), "domain type must be one of: windows, samba"},
		"no release for it": {tooNew, config.Needs{}, theirDomain(func(*environmentv1.Domain) {}),
			`surface "environment.domain": plugin "domain": environment.os_mix lists no Linux release that can be the domain controller of a samba domain`},
		"wel generator": {workgroup(), config.Needs{Hosts: []datagen.HostRequirement{dc}}, theirDomain(func(*environmentv1.Domain) {}),
			`surface "environment.domain": plugin "domain": a windows domain controller is required, but the domain controllers run Samba on Linux`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := buildWith(t, tc.cfg, tc.needs, tc.from)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// TestAPluginAndAnOSMix pins that the list is about the machines that Blitz draws.
func TestAPluginAndAnOSMix(t *testing.T) {
	mix := workgroup()
	mix.OSMix = []config.EnvironmentOSShare{{OS: "rhel", Version: "9"}}
	systems := func(env *datagen.Environment) map[string]int {
		out := map[string]int{}
		for _, s := range env.Systems {
			out[s.OSInfo.Name]++
		}
		return out
	}
	env, err := buildWith(t, mix, config.Needs{}, adding("a", infusionServer("infusion-01")))
	require.NoError(t, err)
	require.Equal(t, map[string]int{"Red Hat Enterprise Linux": 20, "Ubuntu": 1}, systems(env))

	replacing := adding("a", infusionServer("infusion-01"))
	replacing.claims, replacing.datagen = []*pluginv1.SurfaceClaim{claim("environment.systems", override, 0)}, []string{"environment.systems"}
	for _, partitions := range [][]string{nil, {"one", "two"}} {
		env, err = buildWith(t, mix, config.Needs{Partitions: partitions}, replacing)
		require.NoError(t, err)
		require.Equal(t, map[string]int{"Ubuntu": 1}, systems(env))
	}

	// The plan for the listed systems comes first.
	aix := config.Needs{Hosts: []datagen.HostRequirement{{OS: datagen.OSAIX}}, HostsFor: []string{"the hostmetrics generator"}}
	_, err = buildWith(t, mix, aix, replacing)
	require.EqualError(t, err, "environment.os_mix lists no system for an aix host, which a generator needs")
}

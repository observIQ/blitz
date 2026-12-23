package dispatch

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func welWithRole(role string) config.Generator {
	return config.Generator{Type: config.GeneratorTypeWel, Wel: config.WelGeneratorConfig{Role: role}}
}

// TestTheConfigAsksForADomain pins that the generators and the environment settings
// decide together whether there is one.
func TestTheConfigAsksForADomain(t *testing.T) {
	placed := welWithRole("dc")
	placed.Machine = "dc1"
	for name, tc := range map[string]struct {
		env    config.EnvironmentConfig
		gens   []config.Generator
		domain bool
	}{
		"nothing":              {},
		"wel":                  {gens: []config.Generator{welWithRole(""), welWithRole("member"), welWithRole("workstation")}},
		"wel.domain":           {gens: []config.Generator{{Type: config.GeneratorTypeWel, Wel: config.WelGeneratorConfig{Domain: "contoso.local"}}}},
		"wel with role dc":     {gens: []config.Generator{welWithRole("dc")}, domain: true},
		"a placed one as well": {gens: []config.Generator{placed}, domain: true},
		"domain_name":          {env: config.EnvironmentConfig{DomainName: "corp.example.com"}, domain: true},
	} {
		for seed := range int64(20) {
			tc.env.SeedConfig.Shared = &seed
			env, err := BuildEnvironment(zap.NewNop(), tc.env, tc.gens)
			require.NoError(t, err)
			require.Equal(t, tc.domain, env.Domain != nil, name)
			shared, err := buildSharedEnvironment(zap.NewNop(), tc.env, tc.gens, nil)
			require.NoError(t, err)
			require.Equal(t, tc.domain, shared.Domain != nil, "%s, shared", name)
			require.NoError(t, BindGenerators(overTheWire(t, shared), tc.gens))
		}
	}
}

// TestASharedDomainHasAControllerForOthers pins that another instance can describe a
// controller once there is a domain, and is told what to do when there is none.
func TestASharedDomainHasAControllerForOthers(t *testing.T) {
	seed := int64(1)
	cfg := config.EnvironmentConfig{SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}}
	theirs := []config.Generator{welWithRole("dc")}
	for _, partitions := range [][]string{nil, {"a", "b"}} {
		cfg.DomainName = "corp.example.com"
		env, err := buildSharedEnvironment(zap.NewNop(), cfg, nil, nil, partitions...)
		require.NoError(t, err)
		if partitions != nil {
			require.NoError(t, env.SpeakFor("b"))
		}
		require.NoError(t, BindGenerators(env, theirs))
		require.Equal(t, datagen.RoleDC, hostIdentity(env, theirs[0], 0).Role)

		cfg.DomainName = ""
		env, err = buildSharedEnvironment(zap.NewNop(), cfg, nil, nil, partitions...)
		require.NoError(t, err)
		require.EqualError(t, BindGenerators(env, theirs),
			"the environment has no domain, so a wel generator with the role dc has no domain controller to describe: set environment.domain_name on the instance that provides the environment")

		cfg.DomainType = "samba"
		env, err = buildSharedEnvironment(zap.NewNop(), cfg, nil, nil, partitions...)
		require.NoError(t, err)
		require.EqualError(t, BindGenerators(env, theirs),
			"the domain controllers of the environment run Samba on Linux, so a wel generator with the role dc has none to describe: set environment.domain_type to windows on the instance that provides the environment")
		require.NoError(t, BindGenerators(overTheWire(t, env), []config.Generator{welWithRole("")}))
		cfg.DomainType = ""
	}
}

// TestGeneratorsFollowTheMissingDomain pins that no record names a domain when there is
// none. The machines keep their DNS names.
func TestGeneratorsFollowTheMissingDomain(t *testing.T) {
	seed := int64(3)
	gens := []config.Generator{
		{Type: config.GeneratorTypeWel, Wel: config.WelGeneratorConfig{Workers: 2, Rate: 100 * time.Microsecond}},
		{Type: config.GeneratorTypePaloAlto, PaloAlto: config.PaloAltoGeneratorConfig{Workers: 2, Rate: 100 * time.Microsecond}},
	}
	for name, want := range map[string]bool{"": false, "corp.example.com": true} {
		cfg := config.EnvironmentConfig{DomainName: name, SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}}
		env, err := BuildEnvironment(zap.NewNop(), cfg, gens)
		require.NoError(t, err)
		windows, firewall := start(t, gens[0], 0, env, nil), start(t, gens[1], 0, env, nil)
		require.Eventually(t, func() bool { return windows.size() > 1000 && firewall.size() > 1000 }, 20*time.Second, 10*time.Millisecond)
		host := hostIdentity(env, gens[0], 0)
		computer := host.Hostname
		if want {
			computer = host.FQDN
		}
		for _, line := range windows.taken().lines {
			require.Contains(t, line, "<Computer>"+computer+"</Computer>")
			require.False(t, !want && strings.Contains(line, "CORP"), line)
		}
		lines := strings.Join(firewall.taken().lines, "\n")
		require.Equal(t, want, strings.Contains(lines, `corp\jdoe`))
		require.Equal(t, want, regexp.MustCompile(`\w\\+(jdoe|asmith)`).MatchString(lines))
		require.Contains(t, lines, applianceIdentity(env, gens[1], 0).FQDN)
	}
}

package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
)

var (
	controllerHost = Generator{Type: GeneratorTypeWel, Wel: WelGeneratorConfig{Role: "dc"}}.HostRequirement()
	windowsHost    = Generator{Type: GeneratorTypeWel}.HostRequirement()
)

// TestWhatAsksForADomain lists the settings that ask for one, and those that only look
// like it.
func TestWhatAsksForADomain(t *testing.T) {
	for name, tc := range map[string]struct {
		env   EnvironmentConfig
		hosts []datagen.HostRequirement
		want  datagen.DomainType
	}{
		"nothing":                 {},
		"domain_name":             {env: EnvironmentConfig{DomainName: "corp.example.com"}, want: datagen.DomainWindows},
		"domain_type":             {env: EnvironmentConfig{DomainType: "Windows"}, want: datagen.DomainWindows},
		"samba":                   {env: EnvironmentConfig{DomainType: "samba"}, hosts: []datagen.HostRequirement{windowsHost}, want: datagen.DomainSamba},
		"domain_admins":           {env: EnvironmentConfig{Counts: EnvironmentCounts{DomainAdmins: 1}}, want: datagen.DomainWindows},
		"wel with role dc":        {hosts: []datagen.HostRequirement{windowsHost, controllerHost}, want: datagen.DomainWindows},
		"wel with any role":       {hosts: []datagen.HostRequirement{windowsHost}},
		"groups and domains seed": {env: EnvironmentConfig{Counts: EnvironmentCounts{Groups: 15}, SeedConfig: EnvironmentSeedConfig{Domains: i64(1), Groups: i64(1)}}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := tc.env.RequestedDomain(tc.hosts)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)

			env, err := tc.env.Build(nil, nil, tc.hosts, 0)
			require.NoError(t, err)
			if tc.want == "" {
				require.Nil(t, env.Domain)
				require.Equal(t, "blitz.local", env.DNSSuffix)
				return
			}
			require.Equal(t, tc.want, env.Domain.Type)
			require.NotEmpty(t, env.Directory.DomainControllers)
			if tc.env.DomainName != "" {
				require.Equal(t, tc.env.DomainName, env.Domain.Name)
			}
		})
	}
}

func TestDomainTypeMustBeKnown(t *testing.T) {
	env := EnvironmentConfig{DomainType: "freeipa"}
	require.ErrorContains(t, env.Validate(), `environment domain_type: domain type must be one of: windows`)
	_, err := env.Build(nil, nil, nil, 0)
	require.ErrorContains(t, err, `domain type must be one of: windows`)
	for _, known := range datagen.DomainTypes() {
		require.NoError(t, EnvironmentConfig{DomainType: string(known)}.Validate())
	}
}

// TestDomainTypeUsageListsEveryType keeps the help in step with what is accepted.
func TestDomainTypeUsageListsEveryType(t *testing.T) {
	var types []string
	for _, d := range datagen.DomainTypes() {
		types = append(types, string(d))
	}
	require.Equal(t, types, fieldChoices(t, "environment.domain_type"))
}

// TestSambaHasNoControllerForWel pins that a configuration is refused whose wel generator
// describes the controller of a Samba domain: that has no Windows event log.
func TestSambaHasNoControllerForWel(t *testing.T) {
	const want = "environment domain_type: a wel generator with the role dc describes a Windows domain controller, and those of a samba domain run Linux"
	for _, generators := range []string{
		"generator: {type: wel, wel: {role: dc}}",
		"generators: [{type: nop}, {type: wel, wel: {role: dc}}]",
	} {
		for _, domain := range []string{"windows", "Samba"} {
			c := loadLikeCLI(t, generators+"\noutput: {type: nop}\nenvironment: {domain_type: "+domain+"}", nil)
			if domain == "windows" {
				require.NoError(t, c.Validate())
			} else {
				require.EqualError(t, c.Validate(), want)
			}
		}
	}
	_, err := EnvironmentConfig{DomainType: "samba"}.Build(nil, nil, []datagen.HostRequirement{controllerHost}, 0)
	require.EqualError(t, err, want)
}

func TestDomainNameMustBeValid(t *testing.T) {
	for _, name := range []string{"a..b", "my corp.com", "o=x,y.com", strings.Repeat("a", 70) + ".com", "10.0.0.5"} {
		env := EnvironmentConfig{DomainName: name}
		require.ErrorContains(t, env.Validate(), fmt.Sprintf("environment domain_name: domain name %q", name))
		_, err := env.Build(nil, nil, nil, 0)
		require.Error(t, err)
	}
	for _, name := range []string{"", "corp.example.com", "corp.example.com.", "CORP"} {
		require.NoError(t, EnvironmentConfig{DomainName: name}.Validate(), name)
	}
}

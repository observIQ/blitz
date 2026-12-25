package datagen

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var (
	longestLabel  = strings.Repeat("a", 63)
	longestDomain = strings.Repeat("a", 31) + "." + strings.Repeat("b", 32)
)

func TestParseDomainName(t *testing.T) {
	for in, want := range map[string]string{
		"corp.example.com":  "corp.example.com",
		"corp.example.com.": "corp.example.com",
		"Corp.Example.com":  "Corp.Example.com",
		"3com.example-1.co": "3com.example-1.co",
		"CORP":              "CORP",
		"ad":                "ad",
		"xn--bcher-kva.de":  "xn--bcher-kva.de",
		longestLabel:        longestLabel,
		longestDomain:       longestDomain,
		longestDomain + ".": longestDomain,
	} {
		got, err := ParseDomainName(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got)
	}
	for in, want := range map[string]string{
		"":                  "must have 2 to 64 characters",
		".":                 "must have 2 to 64 characters",
		"a":                 "must have 2 to 64 characters",
		longestDomain + "c": "must have 2 to 64 characters",
		"a..b":              "has an empty part",
		".corp.com":         "has an empty part",
		"corp.com..":        "has an empty part",
		longestLabel + "a":  "longer than 63 characters",
		"my corp.com":       "only letters, digits and hyphens",
		"o=x,y.com":         "only letters, digits and hyphens",
		"my_corp.com":       "only letters, digits and hyphens",
		"b\u00fccher.de":    "only letters, digits and hyphens",
		"corp.com\n":        "only letters, digits and hyphens",
		"-corp.com":         "starts or ends with a hyphen",
		"corp-.com":         "starts or ends with a hyphen",
		"10.0.0.5":          "is a number, as in an IP address",
		"corp.123":          "is a number, as in an IP address",
		"fd00::1":           "only letters, digits and hyphens",
	} {
		_, err := ParseDomainName(in)
		require.ErrorContains(t, err, want, "%q", in)
	}
}

func TestValidateHostname(t *testing.T) {
	for _, name := range []string{"W", "DC01", "ws-12345", "3PAR", longestLabel} {
		require.NoError(t, ValidateHostname(name), name)
	}
	for in, want := range map[string]string{
		"":                 "is empty",
		"DC01.contoso.com": "only letters, digits and hyphens",
		"DC 01":            "only letters, digits and hyphens",
		"DC01,OU=x":        "only letters, digits and hyphens",
		"DC01$":            "only letters, digits and hyphens",
		"DC01-":            "starts or ends with a hyphen",
		"12345":            "only digits",
		longestLabel + "a": "longer than 63 characters",
	} {
		require.ErrorContains(t, ValidateHostname(in), want, "%q", in)
	}
}

// A program that builds an environment itself gets the same checks as a configuration.
func TestGenerateEnvironmentChecksTheDomainName(t *testing.T) {
	_, err := GenerateEnvironment(sharedSeed(1), &EnvironmentOpts{DomainName: "a..b"})
	require.ErrorContains(t, err, `domain name "a..b" has an empty part`)
	env := clockEnvironment(t, sharedSeed(1), EnvironmentOpts{DomainType: DomainWindows, DomainName: "corp.example.com."})
	require.Equal(t, "corp.example.com", env.Domain.Name)
	require.Equal(t, "corp.example.com", env.DNSSuffix)
}

func TestValidateDomain(t *testing.T) {
	require.NoError(t, ValidateDomain(&Environment{}))
	require.NoError(t, ValidateDomain(&Environment{Domain: &DomainIdentity{Name: "corp.com"}}), "one that does not tell its type")
	// The NetBIOS name is cut after the hyphen.
	require.NoError(t, ValidateDomain(clockEnvironment(t, sharedSeed(1), EnvironmentOpts{DomainType: DomainWindows, DomainName: "fourteen-chars-and-more.com"})))

	for name, tc := range map[string]struct {
		kind   DomainType
		change func(*Environment)
		want   string
	}{
		"unknown type":     {DomainWindows, func(e *Environment) { e.Domain.Type = "freeipa" }, `domain type must be one of: windows, samba; got "freeipa"`},
		"capitals":         {DomainWindows, func(e *Environment) { e.Domain.Type = "Samba" }, `must be "samba", got "Samba"`},
		"samba with a CA":  {DomainSamba, func(e *Environment) { e.Domain.CA = &CertAuthority{CommonName: "corp-CA"} }, `the samba domain "blitz.local" has the certificate authority "corp-CA"`},
		"no name":          {DomainWindows, func(e *Environment) { e.Domain.Name = "" }, `domain name ""`},
		"bad name":         {DomainWindows, func(e *Environment) { e.Domain.Name = "a..b" }, `domain name "a..b"`},
		"trailing dot":     {DomainWindows, func(e *Environment) { e.Domain.Name = "corp.com." }, `domain name "corp.com." ends with a dot`},
		"bad forest":       {DomainWindows, func(e *Environment) { e.Domain.ForestName = "x y.com" }, `forest_name: domain name "x y.com"`},
		"bad suffix":       {"", func(e *Environment) { e.DNSSuffix = "x y.com" }, `dns_suffix: domain name "x y.com"`},
		"bad NetBIOS name": {DomainWindows, func(e *Environment) { e.Domain.NetBIOSName = "MY CORP" }, `netbios_name "MY CORP"`},
		"long NetBIOS":     {DomainWindows, func(e *Environment) { e.Domain.NetBIOSName = "ABCDEFGHIJKLMNOP" }, `netbios_name "ABCDEFGHIJKLMNOP"`},
	} {
		t.Run(name, func(t *testing.T) {
			env, err := GenerateEnvironment(sharedSeed(1), &EnvironmentOpts{DomainType: tc.kind, Now: clockNow})
			require.NoError(t, err)
			require.NoError(t, ValidateDomain(env))
			tc.change(env)
			require.ErrorContains(t, ValidateDomain(env), tc.want)
		})
	}
}

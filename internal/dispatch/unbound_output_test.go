package dispatch

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
)

// unboundConfigs are generator sets in which no entry names an application.
func unboundConfigs() map[string][]config.Generator {
	hm := func(os string) config.Generator {
		return config.Generator{Type: config.GeneratorTypeHostMetrics, HostMetrics: config.HostMetricsGeneratorConfig{OS: os}}
	}
	wel := func(role string) config.Generator {
		return config.Generator{Type: config.GeneratorTypeWel, Wel: config.WelGeneratorConfig{Role: role}}
	}
	flow := func(vendor string) config.Generator {
		return config.Generator{Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{ExporterVendor: vendor}}
	}
	of := func(types ...config.GeneratorType) []config.Generator {
		var out []config.Generator
		for _, typ := range types {
			out = append(out, config.Generator{Type: typ})
		}
		return out
	}
	bigIP := config.Generator{Type: config.GeneratorTypeF5, F5: config.F5GeneratorConfig{EnabledProducts: []string{"asm", "f5os"}}}
	return map[string][]config.Generator{
		"servers":  of(config.GeneratorTypeJSON, config.GeneratorTypeJSON, config.GeneratorTypeFIX, config.GeneratorTypeTraces, config.GeneratorTypeKubernetes),
		"any host": of(config.GeneratorTypeOkta, config.GeneratorTypeFile, config.GeneratorTypeFile, config.GeneratorTypeNop),
		"os":       {hm("linux"), hm("macos"), hm("freebsd"), hm("windows"), hm("linux")},
		"wel":      {wel(""), wel("dc"), wel("workstation"), wel("member")},
		besideApplications: append(of(config.GeneratorTypePostgres, config.GeneratorTypeJSON, config.GeneratorTypeNginx, config.GeneratorTypeTraces,
			config.GeneratorTypeApache, config.GeneratorTypeKubernetes, config.GeneratorTypeFile), hm("linux"), hm("macos"), wel("")),
		"appliances": {flow(""), {Type: config.GeneratorTypePaloAlto}, flow("cisco"), bigIP, bigIP, {Type: config.GeneratorTypeJSON}},
	}
}

// besideApplications is a config mixing generators that name an application
// with ones that do not. Only the latter's hosts are pinned.
const besideApplications = "beside applications"

func namesApplication(t config.GeneratorType) bool {
	return t == config.GeneratorTypePostgres || t == config.GeneratorTypeNginx || t == config.GeneratorTypeApache
}

// TestUnboundConfigsKeepTheirHosts pins that a config whose generators name no
// application holds the same fleet, and resolves every entry to the same
// machine or device, as before generators were bound to applications, and that
// such entries keep their machines beside application generators too. The
// digests are those of that earlier code, with a domain controller in every fleet
// that has a Windows server, and the software of the CA on the first one only.
// They leave out the addresses, which datagen's
// TestFleetsWithoutConflictsKeepTheirAddresses covers.
func TestUnboundConfigsKeepTheirHosts(t *testing.T) {
	want := map[string]string{
		besideApplications: "1fd4d18da7ba72cbbd91ed638f188e2d43472209ed6fa5f85d7cc81192d7de06",
		"servers":          "764792367e92843f746440c936ddba7f2025e493cbd31d25d7b1e809a31e81a4",
		"any host":         "fd54defb26931a148b9329238be8f97581322f374cde66b38ca2013c639f8d43",
		"os":               "42ed6a7a37347ba3f5a2c425da1a4c1eff9743f853a0cebd7ccb6ab207f45112",
		"wel":              "c6c77acbd5574b06fa7c4078c948dc92c0cb914058e5284ea130d25d1d409db7",
		"appliances":       "2cc2eff8e527fd73d34bed94ea26e474315da1f1262e5e320246d1357f1a5c18",
	}
	for name, gens := range unboundConfigs() {
		t.Run(name, func(t *testing.T) {
			h := sha256.New()
			for _, systems := range []int{1, 3, 20} {
				for seed := int64(0); seed < 40; seed++ {
					env, err := BuildEnvironment(zap.NewNop(), config.EnvironmentConfig{
						SeedConfig: config.EnvironmentSeedConfig{Shared: &seed},
						Counts:     config.EnvironmentCounts{Systems: systems},
					}, gens)
					require.NoError(t, err)
					require.NoError(t, datagen.ValidateAddresses(env))
					for _, s := range env.Systems {
						if name == besideApplications {
							break // application hosts may follow
						}
						_, _ = fmt.Fprintln(h, s.Hostname, s.HostID, s.OSInfo.Name, len(s.Applications), len(s.Services))
					}
					ordinals := map[config.GeneratorType]int{}
					for _, g := range gens {
						if namesApplication(g.Type) {
							continue
						}
						o := ordinals[g.Type]
						ordinals[g.Type]++
						var device *datagen.NetworkSystemIdentity
						switch g.Type {
						case config.GeneratorTypeFlow:
							device = flowExporter(env, g, o)
						case config.GeneratorTypePaloAlto, config.GeneratorTypeF5:
							device = applianceIdentity(env, g, o)
						default:
							_, _ = fmt.Fprintln(h, g.Type, o, hostIdentity(env, g, o).Hostname)
							continue
						}
						_, _ = fmt.Fprintln(h, g.Type, o, device.Hostname, device.Serial)
					}
				}
			}
			require.Equal(t, want[name], hex.EncodeToString(h.Sum(nil)))
		})
	}
}

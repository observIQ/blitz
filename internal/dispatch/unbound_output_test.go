package dispatch

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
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
// digests are those of that earlier code, for the fleets that had a domain controller
// or a Windows server that could become one, and with the software of the CA on the first
// controller only. They leave out the addresses, which datagen's
// TestFleetsWithoutConflictsKeepTheirAddresses covers.
func TestUnboundConfigsKeepTheirHosts(t *testing.T) {
	want := map[string]string{
		besideApplications: "3781d562489a33d2d3ba710d0e9361b3817d37ee7f71b09b9236659799c5cbb5",
		"servers":          "76c3fabe17229f6c7167a5932af921cc3c6e3a5f7d371dfc1c20bad990faa022",
		"any host":         "80ce23401a73fd6472a2bfac528b9686873037c000d513d3dd97fd4092aa44bc",
		"os":               "8907c1b82f3439dcdba775bc2596aaed696c6523049f11763196b5c609a41a80",
		"wel":              "dcbf781593c40ba2fd6c65ca9ff0b29e9eee04c4e67d91b04a720e16491f0086",
		"appliances":       "dd24ebd154d19836976d0b71ae1b5443ef4f1388dda95a5ace009ad3a84adeb8",
	}
	for name, gens := range unboundConfigs() {
		t.Run(name, func(t *testing.T) {
			h := sha256.New()
			for _, systems := range []int{1, 3, 20} {
				for seed := int64(0); seed < 40; seed++ {
					env, err := BuildEnvironment(zap.NewNop(), config.EnvironmentConfig{
						SeedConfig: config.EnvironmentSeedConfig{Shared: &seed},
						DomainType: string(datagen.DomainWindows),
						Counts:     config.EnvironmentCounts{Systems: systems},
					}, gens)
					require.NoError(t, err)
					require.NoError(t, datagen.ValidateAddresses(env))
					if !slices.ContainsFunc(env.Systems[:systems], func(s *datagen.SystemIdentity) bool { return s.Role == datagen.RoleDC }) {
						continue // a fleet that had no domain controller then
					}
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

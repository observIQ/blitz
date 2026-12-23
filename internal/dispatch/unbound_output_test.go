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
// that has a Windows server.
func TestUnboundConfigsKeepTheirHosts(t *testing.T) {
	want := map[string]string{
		besideApplications: "1fd4d18da7ba72cbbd91ed638f188e2d43472209ed6fa5f85d7cc81192d7de06",
		"servers":          "dc009596acb1026a8f637ca0369e86a7e15416c3db2428db977effe1862f5017",
		"any host":         "76633f5a6fceb1d067a3657cb6d0db38c5d195a35cfd3c737a042fe4073be221",
		"os":               "f4760e247f37a39eadd69c93bf56ec1d9dd1892bc9014a94ae69a61cd20735eb",
		"wel":              "eb5f40d458e7a12fff35b89b59946861302f4a49fcb770fa6eb840942f3a8f6f",
		"appliances":       "1ad29640d9c50e1670debde5e0582d35962d3346c3672e79b4cc01767ad732f5",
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
					for _, s := range env.Systems {
						if name == besideApplications {
							break // application hosts may follow
						}
						_, _ = fmt.Fprintln(h, s.Hostname, s.HostID, s.OSInfo.Name, s.Interfaces[0].IPv4, len(s.Applications), len(s.Services))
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

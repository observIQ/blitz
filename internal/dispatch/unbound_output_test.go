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
// digests were recorded from that earlier code.
func TestUnboundConfigsKeepTheirHosts(t *testing.T) {
	want := map[string]string{
		besideApplications: "f15135fe58aacedb1ebb159e032c47055ca8621c4cf4713928cb3af2288f9251",
		"servers":          "6e07552d13bd9b8a929123c41fdb82721fa5707baa8c70c3a1ccaca23feb2d50",
		"any host":         "05c5c2e6b54bb56bda2e459e668820606cb6f117ea556a3498f25895d9870a0c",
		"os":               "fa2dccceb68f8bba16f05b8bf3b65098cdca8e986922100af571c65db9a50f83",
		"wel":              "951d512888d603d33775d2677d10ae81972d426422c5391492a794dd5bb2f0bf",
		"appliances":       "efa1ddd10bbdfb30fa69a58e752aeaba638a166f2ceab30d317ac8c293ec7988",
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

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

// ofSomeSystems are the products that only some Linux distributions or releases of Windows
// can have, so whether a machine has them follows from its OS.
var ofSomeSystems = []string{"Microsoft Exchange Server Subscription Edition", "Microsoft SharePoint Server Subscription Edition", "MySQL", "Redis"}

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
// or a Windows server that could become one, and with the draws that hostnames take since
// the OS releases come from a file. They leave out ofSomeSystems, and the addresses, which
// datagen's TestFleetsWithoutConflictsKeepTheirAddresses covers.
func TestUnboundConfigsKeepTheirHosts(t *testing.T) {
	want := map[string]string{
		besideApplications: "29f91d97c5c9b4e8077468a5e22ace9dec9939c088c4d4d1f9c31eb6792e304b",
		"servers":          "c0cc11e932efe00e2941917e507d398ce5e014863d22697b23bb17c92b69e77d",
		"any host":         "e123805a5efbdf9048d9fd5c5d17fecd50f18628e824063b309d49d08be338af",
		"os":               "8b60c0252945d7951357abc935cbb32039d621336a1d6dfa7c63f0999b3c4591",
		"wel":              "8c1a831c33f7c2cb046a8d913caa8690e59c51b6335e5d45ad6f6445eb887940",
		"appliances":       "c0b69ea89d9c1b43e2533efd68c24fcfcc15053209be4b47ab3141b34cec740f",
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
						programs := 0
						for _, a := range s.Applications {
							if !slices.Contains(ofSomeSystems, a.Name) {
								programs++
							}
						}
						_, _ = fmt.Fprintln(h, s.Hostname, s.HostID, s.OSInfo.Type, programs, len(s.Services))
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

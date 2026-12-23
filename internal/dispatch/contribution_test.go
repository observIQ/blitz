package dispatch

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// ward is a contributor with servers of its own, in place of the built-in ones or next
// to them, which names every machine.
type ward struct {
	datagen.Contributor
	replaces bool
}

func (ward) Seeds(time.Time) (map[string]int64, error) { return nil, nil }
func (ward) Values(string, []datagen.WeightedValue, func([]datagen.WeightedValue) error) error {
	return nil
}
func (ward) Identities(*datagen.Environment) error { return nil }
func (ward) Finish() error                         { return nil }
func (ward) Begin()                                {}

func (w ward) Override(part datagen.Part, env *datagen.Environment, check func() error) error {
	if !w.replaces || part != datagen.PartSystems {
		return nil
	}
	env.Systems = pumps(12)
	return check()
}

func (w ward) Add(env *datagen.Environment, check func(datagen.Part) error) error {
	if w.replaces {
		return nil
	}
	env.Systems = append(env.Systems, pumps(6)...)
	return check(datagen.PartSystems)
}

func (ward) Names(_ *datagen.Environment, subjects []datagen.Machine, first int, rename func([]string) error) error {
	names := make([]string, len(subjects))
	for i := range names {
		names[i] = fmt.Sprintf("ward-%d", first+i)
	}
	return rename(names)
}

func pumps(n int) []*datagen.SystemIdentity {
	out := make([]*datagen.SystemIdentity, n)
	for i := range out {
		out[i] = &datagen.SystemIdentity{
			Hostname: fmt.Sprintf("pump-%d", i), HostID: fmt.Sprint(i), Role: datagen.RoleServer, Tier: datagen.DeploymentTiers[0], Arch: datagen.ArchAMD64,
			OSInfo: datagen.OSInfo{Type: datagen.OSLinux, Name: "Ubuntu", Version: "22.04"},
		}
	}
	return out
}

// TestFailuresCrossInstancesWithContributedMachines pins that every instance derives the
// same plan from an environment that a contributor has changed, that a failure crosses in
// it, with the final names, and that this is in the log.
func TestFailuresCrossInstancesWithContributedMachines(t *testing.T) {
	gens := []config.Generator{{Type: config.GeneratorTypeJSON}, {Type: config.GeneratorTypeHostMetrics}}
	for _, replaces := range []bool{false, true} {
		for seed := range int64(10) {
			sent, err := buildSharedEnvironment(zap.NewNop(), config.EnvironmentConfig{
				SeedConfig: config.EnvironmentSeedConfig{Shared: &seed}, Failures: config.EnvironmentFailures{Enabled: true},
				ChangeEvents: config.EnvironmentChangeEvents{Enabled: true},
			}, gens, ward{replaces: replaces}, threeInstances...)
			require.NoError(t, err)
			require.NotEmpty(t, sent.Failures)
			crossed := 0
			var plan []datagen.Consequence
			for _, name := range threeInstances {
				env := overTheWire(t, sent)
				require.NoError(t, env.SpeakFor(name))
				require.Equal(t, name, env.Instance())
				require.NoError(t, BindGenerators(env, gens))
				consequences, err := datagen.Consequences(env)
				require.NoError(t, err)
				if plan == nil {
					plan = consequences
				}
				require.Equal(t, plan, consequences, "instance %s", name)

				core, logs := observer.New(zap.InfoLevel)
				_, err = ConditionsOf(zap.New(core), clockwork.NewRealClock(), env)
				require.NoError(t, err)
				summary := logs.FilterMessage("failures and changes from other instances").All()
				require.Len(t, summary, 1)
				require.Equal(t, name, summary[0].ContextMap()["instance"])
				lines := logs.FilterMessage("failure from another instance").Len()
				require.EqualValues(t, summary[0].ContextMap()["failures"], lines)
				crossed += lines
			}
			require.NotZero(t, crossed, "replaces %v, seed %d", replaces, seed)
			require.True(t, slices.ContainsFunc(plan, func(c datagen.Consequence) bool { return strings.Contains(c.On.MachineID, "/ward-") }))
		}
	}
}

// without is a contributor that leaves the environment without a Linux server, or
// without an F5 device.
type without struct {
	ward
	part datagen.Part
}

func (w without) Override(part datagen.Part, env *datagen.Environment, check func() error) error {
	switch {
	case part != w.part:
		return nil
	case part == datagen.PartSystems:
		env.Systems = pumps(3)
		for _, s := range env.Systems {
			s.OSInfo = datagen.OSInfo{Type: datagen.OSWindows, Name: "Microsoft Windows Server 2022", Version: "10.0.20348"}
		}
	default:
		env.NetworkSystems = slices.DeleteFunc(env.NetworkSystems, func(n *datagen.NetworkSystemIdentity) bool { return n.Vendor == datagen.VendorF5 })
	}
	return check()
}

func (without) Add(*datagen.Environment, func(datagen.Part) error) error { return nil }
func (without) Blame(_ datagen.Part, err error) error                    { return err }

// TestF5NeedsOnlyWhatItsProductsDescribe pins that a contributor can leave out the host
// or device that no enabled product logs from.
func TestF5NeedsOnlyWhatItsProductsDescribe(t *testing.T) {
	const host, device = "the f5 generator needs a linux server that runs nginx", "the f5 generator needs a device"
	for name, tc := range map[string]struct {
		products []string
		part     datagen.Part
		want     string
	}{
		"BIG-IP without a server":        {[]string{"asm"}, datagen.PartSystems, ""},
		"BIG-IP without a device":        {[]string{"asm"}, datagen.PartNetworkSystems, device},
		"NGINX without a server":         {[]string{"nginx-plus"}, datagen.PartSystems, host},
		"NGINX without a device":         {[]string{"nginx-plus"}, datagen.PartNetworkSystems, ""},
		"every product without a server": {nil, datagen.PartSystems, host},
		"every product without a device": {nil, datagen.PartNetworkSystems, device},
		"both products without a device": {[]string{"nginx-plus", "asm"}, datagen.PartNetworkSystems, device},
		"both products without a server": {[]string{"nginx-plus", "asm"}, datagen.PartSystems, host},
	} {
		t.Run(name, func(t *testing.T) {
			g := config.Generator{Type: config.GeneratorTypeF5, F5: config.F5GeneratorConfig{Workers: 1, Rate: time.Second, EnabledProducts: tc.products}}
			env, err := BuildEnvironmentWith(t.Context(), zap.NewNop(), config.EnvironmentConfig{}, []config.Generator{g}, without{part: tc.part})
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, env)
		})
	}
}

package dispatch

import (
	"fmt"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
)

func hardwareOn(kind datagen.MachineKind) config.Generator {
	return config.Generator{Type: config.GeneratorTypeHardware, Hardware: config.HardwareGeneratorConfig{Rate: fast, Kind: string(kind)}}
}

// Every entry reports on a machine of the kind it names, and is bound to it.
func TestHardwareDescribesEachKindOfMachine(t *testing.T) {
	for _, kind := range append(datagen.MachineKinds(), "") {
		t.Run("kind "+string(kind), func(t *testing.T) {
			gens := []config.Generator{hardwareOn(kind), hardwareOn(kind), {Type: config.GeneratorTypeJSON, JSON: config.JSONGeneratorConfig{Workers: 1, Rate: fast}}}
			env := hookEnv(t, gens...)
			m, ok := hardwareMachine(env, gens[0], 0)
			require.True(t, ok)
			if kind != "" {
				require.Equal(t, kind, m.Kind)
			}
			var on []int
			for _, b := range env.GeneratorsOn(m) {
				if b.Type == "hardware" {
					on = append(on, b.Ordinal)
				}
			}
			require.Contains(t, on, 0)
			if other, _ := hardwareMachine(env, gens[1], 1); other != m {
				require.Equal(t, []int{0}, on, "the second entry has a machine of its own")
			}

			out := &sink{}
			mod, err := ForEmbedAt(zap.NewNop(), gens[0], 0, out.consumers(), nil, env, nil, embed.NopTelemetry())
			require.NoError(t, err)
			require.Equal(t, "hardware", mod.Name())
		})
	}
}

func TestHardwareNeedsAMachine(t *testing.T) {
	mainframe := hardwareOn(datagen.KindMainframe)
	env := hookEnv(t, mainframe)
	env.Mainframes = nil
	require.EqualError(t, BindGenerators(&datagen.Environment{Systems: env.Systems}, []config.Generator{mainframe}),
		"the environment has no mainframe whose hardware a hardware generator can report on")

	system := hardwareOn(datagen.KindSystem)
	virtual := &datagen.Environment{Systems: []*datagen.SystemIdentity{{Hostname: "vm"}}}
	require.EqualError(t, BindGenerators(virtual, []config.Generator{system}),
		"the environment has no system whose hardware a hardware generator can report on")
	for _, env := range []*datagen.Environment{nil, virtual} {
		_, err := ForEmbedAt(zap.NewNop(), system, 0, (&sink{}).consumers(), nil, env, nil, embed.NopTelemetry())
		require.ErrorContains(t, err, "no system whose hardware")
	}
	_, err := ForEmbed(zap.NewNop(), system, EmbedConsumers{}, nil, nil, embed.NopTelemetry())
	require.ErrorContains(t, err, "requires EmbedConsumers.MetricConsumer")
}

// While its operating system is down, a server with a management controller goes on
// to report its hardware, and one without does not. Without power neither does.
func TestHardwareGoesOnWithoutTheSystem(t *testing.T) {
	g := hardwareOn(datagen.KindSystem)
	for _, controller := range []string{"iDRAC9", ""} {
		for _, effect := range []condition.Effect{{Absent: true}, {PowerLost: true}} {
			t.Run(fmt.Sprintf("controller %q, power lost %t", controller, effect.PowerLost), func(t *testing.T) {
				env := hookEnv(t, g)
				m, _ := hardwareMachine(env, g, 0)
				m.Hardware()[0].ManagementController = controller
				effect.Target.MachineID = m.ID
				conds, err := NewConditions(zap.NewNop(), clockwork.NewRealClock(), env, []condition.Effect{effect})
				require.NoError(t, err)
				out := &sink{}
				mod, err := ForEmbedAt(zap.NewNop(), g, 0, out.consumers(), nil, env, conds, embed.NopTelemetry())
				require.NoError(t, err)
				require.NoError(t, mod.Start(t.Context()))
				defer func() { require.NoError(t, mod.Stop(t.Context())) }()

				reports := controller != "" && !effect.PowerLost
				require.Equal(t, reports, conds.CanGoOn(g, 0)(), "a finite run must not wait for it")
				if reports {
					require.Eventually(t, func() bool { return out.len() > 0 }, 5*time.Second, fast)
				} else {
					require.Never(t, func() bool { return out.len() > 0 }, 50*time.Millisecond, 5*time.Millisecond)
				}
			})
		}
	}
	var none *Conditions
	require.True(t, none.CanGoOn(g, 0)())
}

// High CPU utilization and high power draw fall together when both generators
// describe one machine.
func TestHostMetricsAndHardwareShowOneLoad(t *testing.T) {
	gens := []config.Generator{
		{Type: config.GeneratorTypeHostMetrics, Machine: "m", HostMetrics: config.HostMetricsGeneratorConfig{Rate: fast, Scrapers: []string{"cpu"}, Seed: 1}},
		{Type: config.GeneratorTypeHardware, Machine: "m", Hardware: config.HardwareGeneratorConfig{Rate: fast}},
	}
	env := hookEnv(t, gens...)
	m, ok := hardwareMachine(env, gens[1], 0)
	require.True(t, ok)
	require.Same(t, hostIdentity(env, gens[0], 0), m.Identity)
	h := m.Hardware()[0]
	h.MinWatts, h.MaxWatts = 100, 1100
	// The clock moves only by milliseconds while a generator is read, in which the load
	// hardly changes, so both see nearly the same.
	clock := clockwork.NewFakeClock()
	conds, err := NewConditions(zap.NewNop(), clock, env, []condition.Effect{{Target: datagen.Endpoint{MachineID: m.ID}, Latency: 1.2}})
	require.NoError(t, err)
	read := func(g config.Generator, name string) float64 {
		out := &sink{}
		mod, err := ForEmbedAt(zap.NewNop(), g, 0, out.consumers(), nil, env, conds, embed.NopTelemetry())
		require.NoError(t, err)
		require.NoError(t, mod.Start(t.Context()))
		require.Eventually(t, advancing(clock, fast, func() bool { return out.len() > 0 }), 5*time.Second, fast)
		require.NoError(t, mod.Stop(t.Context()))
		for _, p := range out.points {
			if p.Name == name {
				return *p.DoubleValue
			}
		}
		t.Fatalf("no %s", name)
		return 0
	}
	for range 5 {
		busy := read(gens[0], "system.cpu.utilization")
		require.InDelta(t, 100+1000*busy, read(gens[1], "hw.host.power"), 1)
		clock.Advance(3 * time.Hour)
	}
}

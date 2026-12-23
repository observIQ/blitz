package dispatch

import (
	"context"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// What the environment says goes for every instance, also for one that joins after a
// failure.
func TestSetLaunchedKeepsTheStart(t *testing.T) {
	before := EffectsOf
	t.Cleanup(func() { EffectsOf = before })
	start := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	for _, failure := range []time.Time{start.Add(-time.Minute), start.Add(time.Minute)} {
		EffectsOf = func(*datagen.Environment) []condition.Effect {
			return []condition.Effect{{From: failure, Until: failure.Add(time.Second), Absent: true}}
		}
		env := &datagen.Environment{Start: start, Traffic: &datagen.Traffic{Start: start.Add(time.Second)}}
		SetLaunched(env, true, start.Add(time.Hour))
		require.Equal(t, start, env.Launched())
	}
}

// Without a start in the environment, which an older Blitz does not send.
func TestSetLaunched(t *testing.T) {
	launched := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	began := launched.Add(-time.Hour) // the simulation, which this instance joins
	soon := launched.Add(time.Second) // when the environment is built
	restart := func(from time.Time) condition.Effect {
		return condition.Effect{From: from, Until: from.Add(time.Minute), Absent: true}
	}
	for name, tc := range map[string]struct {
		shared  bool
		traffic time.Time
		effects []condition.Effect
		want    time.Time
	}{
		"alone":                              {false, time.Time{}, nil, launched},
		"alone, with traffic":                {false, soon, nil, launched},
		"alone, and the clock was set back":  {false, began, nil, began},
		"shared":                             {true, time.Time{}, nil, launched},
		"shared, with traffic":               {true, began, []condition.Effect{restart(launched.Add(-time.Minute))}, began},
		"shared, with traffic, by its clock": {true, soon, nil, soon},
		"shared, joined after a failure":     {true, time.Time{}, []condition.Effect{{}, restart(launched.Add(-time.Minute)), restart(launched.Add(-time.Hour)), restart(launched.Add(time.Hour))}, began},
		"shared, before any failure":         {true, time.Time{}, []condition.Effect{restart(launched.Add(time.Hour))}, launched},
	} {
		t.Run(name, func(t *testing.T) {
			before := EffectsOf
			t.Cleanup(func() { EffectsOf = before })
			EffectsOf = func(*datagen.Environment) []condition.Effect { return tc.effects }
			env := &datagen.Environment{}
			if !tc.traffic.IsZero() {
				env.Traffic = &datagen.Traffic{Start: tc.traffic}
			}
			SetLaunched(env, tc.shared, launched)
			require.Equal(t, tc.want, env.Launched())
		})
	}
}

// Every generator counts from the launch in the environment, and so does what the
// machines tell each other.
func TestGeneratorsCountFromTheLaunch(t *testing.T) {
	host := config.Generator{Type: config.GeneratorTypeHostMetrics, HostMetrics: config.HostMetricsGeneratorConfig{Rate: time.Millisecond, OS: "linux", Scrapers: []string{"process", "cpu", "network"}, Seed: 1}}
	flow := config.Generator{Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{Workers: 1, Rate: time.Millisecond, Seed: 1}}
	env := trafficEnvironment(t, []config.Generator{host, flow})
	launched := time.Now().Add(-2 * time.Second).Round(0)
	SetLaunched(env, false, launched)
	conds, err := NewConditions(zap.NewNop(), clockwork.NewRealClock(), env, nil)
	require.NoError(t, err)
	metrics, flows := start(t, host, 0, env, conds), start(t, flow, 0, env, conds)
	require.Eventually(t, func() bool { return metrics.size() > 100 && flows.size() > 100 }, 30*time.Second, 5*time.Millisecond)
	counters := 0
	for _, p := range metrics.taken().metrics {
		if p.Name == "system.cpu.time" || p.Name == "system.network.io" {
			require.True(t, launched.Equal(p.Metadata.StartTime), "%s from %s", p.Name, p.Metadata.StartTime)
			counters++
		}
	}
	require.NotZero(t, counters)
	for _, f := range flows.taken().flows {
		require.False(t, f.StartTime.Before(launched), "%v", f)
	}
}

// Until the clock of an instance reaches the start of the simulation, all its generators
// show the same: a machine that has booted when the instance joined. It does not boot again
// when the clock gets there.
func TestGeneratorsWithAClockThatIsBehind(t *testing.T) {
	for name, scrapers := range map[string][]string{"network alone": {"network"}, "with the process scraper": {"process", "cpu", "network"}} {
		t.Run(name, func(t *testing.T) {
			// How long the first metrics take depends on the computer.
			for by := 200 * time.Millisecond; !generatorsBehind(t, scrapers, by); by *= 4 {
				require.Less(t, by, 10*time.Second, "no metrics came before the start")
			}
		})
	}
}

// generatorsBehind runs generators with a clock that is behind until it has caught up. It
// returns false when that was before the first metrics, so that they show nothing.
func generatorsBehind(t *testing.T, scrapers []string, by time.Duration) bool {
	t.Helper()
	host := config.Generator{Type: config.GeneratorTypeHostMetrics, HostMetrics: config.HostMetricsGeneratorConfig{Rate: time.Millisecond, OS: "linux", Scrapers: scrapers, Seed: 1}}
	flow := config.Generator{Type: config.GeneratorTypeFlow, Flow: config.FlowGeneratorConfig{Workers: 1, Rate: time.Millisecond, Seed: 1}}
	env := trafficEnvironment(t, []config.Generator{host, flow})
	env.Start = time.Now().Add(by).Round(0)
	env.Traffic.Start = env.Start.Add(time.Millisecond)
	SetLaunched(env, true, time.Now())
	if time.Now().After(env.Start) {
		return false
	}
	booted := env.Booted()
	require.True(t, booted.Before(env.Start))
	conds, err := NewConditions(zap.NewNop(), clockwork.NewRealClock(), env, nil)
	require.NoError(t, err)
	metrics, flows := start(t, host, 0, env, conds), start(t, flow, 0, env, conds)
	eventually(t, func() bool {
		return time.Now().After(env.Start.Add(100*time.Millisecond)) && metrics.size() > 100 && flows.size() > 100
	})

	early, last := 0, map[string]float64{}
	for _, p := range metrics.taken().metrics {
		var v float64
		switch p.Name {
		case "system.cpu.time":
			v = *p.DoubleValue
		case "system.network.io", "system.network.packets", "system.network.errors", "system.network.dropped":
			v = float64(*p.IntValue)
		default:
			continue
		}
		if p.Metadata.Timestamp.Before(env.Start) {
			early++
		}
		a := p.Metadata.Attributes
		series := p.Name + " " + a["direction"] + a["cpu"] + a["state"]
		require.True(t, booted.Equal(p.Metadata.StartTime), "%s from %s", series, p.Metadata.StartTime)
		require.False(t, p.Metadata.Timestamp.Before(booted), series)
		require.GreaterOrEqual(t, v, last[series], series)
		last[series] = v
	}
	require.NotZero(t, last["system.network.io receive"])
	for _, f := range flows.taken().flows {
		require.True(t, booted.Equal(f.ExporterBootTime), "%s", f.ExporterBootTime)
		require.False(t, f.StartTime.Before(booted), "%v", f)
	}
	return early > 0
}

// A hardware generator beside others counts from the same launch, also when the clock is
// not there yet.
func TestHardwareCountsFromTheLaunch(t *testing.T) {
	g := config.Generator{Type: config.GeneratorTypeHardware, Hardware: config.HardwareGeneratorConfig{Rate: time.Millisecond}}
	for name, since := range map[string]time.Duration{"launched": time.Hour, "a clock that is behind": -time.Hour} {
		t.Run(name, func(t *testing.T) {
			env := seededEnv(t, 1, 10, []config.Generator{g})
			m, ok := hardwareMachine(env, g, 0)
			require.True(t, ok)
			for _, h := range m.Hardware() {
				h.ManagementController = ""
			}
			env.Start = time.Now().Add(-since).Round(0)
			SetLaunched(env, true, time.Now())
			require.Equal(t, since > 0, env.Booted().Equal(env.Start))
			cons := metricCollector{make(chan []embed.MetricPoint)}
			mod, err := ForEmbed(zap.NewNop(), g, EmbedConsumers{MetricConsumer: cons}, nil, env, embed.TelemetrySettings{})
			require.NoError(t, err)
			require.NoError(t, mod.Start(context.Background()))
			t.Cleanup(func() { require.NoError(t, mod.Stop(context.Background())) })
			counted, last := 0, 0.0
			for range 5 {
				for _, p := range <-cons.batches {
					if p.Name == "hw.host.energy" {
						counted++
						require.True(t, env.Booted().Equal(p.Metadata.StartTime))
						require.False(t, p.Metadata.Timestamp.Before(p.Metadata.StartTime))
						require.GreaterOrEqual(t, *p.DoubleValue, last)
						last = *p.DoubleValue
					}
				}
			}
			require.Equal(t, 5, counted)
		})
	}
}

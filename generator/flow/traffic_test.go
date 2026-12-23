package flow

import (
	"math/rand"
	"net"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/traffic/traffictest"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestFlowsAreThoseOfTheEnvironment(t *testing.T) {
	env, model, _, clock := traffictest.New(t, 20)
	core := env.NetworkSystems[1]
	x := model.Exporter(core, 1000)
	require.True(t, x.OnPath())
	g, err := New(zap.NewNop(), 1, time.Millisecond, ScenarioDatacenter, 1, &captureConsumer{}, embed.NopTelemetry(), generator.WithAppliance(core), generator.WithFlows(x))
	require.NoError(t, err)
	g.clock = clock
	r := rand.New(rand.NewSource(1))
	clock.Advance(10 * time.Second)
	want := map[uint16]bool{}
	reference := model.Exporter(core, 1000)
	for f, ok := reference.Next(); ok; f, ok = reference.Next() {
		want[f.SrcPort] = true
	}
	simulated, madeUp := 0, 0
	for range 20_000 {
		f := g.next(r)
		require.Zero(t, f.SamplingRate, "a device does not sample some flows and others not")
		require.Equal(t, clock.Now(), f.Metadata.Timestamp)
		require.LessOrEqual(t, f.EndTime.Sub(f.StartTime), activeTimeout)
		require.False(t, f.EndTime.Before(f.StartTime))
		if x.Simulated(f.SrcIP) || x.Simulated(f.DstIP) {
			require.True(t, x.Simulated(f.SrcIP) && x.Simulated(f.DstIP))
			require.True(t, want[f.SrcPort])
			require.Zero(t, madeUp, "the real ones come first")
			simulated++
		} else {
			madeUp++
		}
	}
	require.NotZero(t, simulated)
	require.NotZero(t, madeUp)
}

// Addresses that the scenario draws can belong to a machine. The seed below draws
// one, which the generator then replaces.
func TestMadeUpFlowsAreWithNobodyInTheEnvironment(t *testing.T) {
	env, _, _, _ := traffictest.New(t, 20)
	// A machine gets the address that the scenario draws first.
	first := generateFlow(rand.New(rand.NewSource(1)), ScenarioDatacenter, traffictest.Start, host{})
	for _, m := range []string{first.SrcIP.String(), first.DstIP.String()} {
		env.Systems[0].Interfaces[0].IPv4 = m
		model, _, _ := traffictest.Of(t, env)
		x := model.Exporter(env.NetworkSystems[1], 1000)
		g, err := New(zap.NewNop(), 1, time.Second, ScenarioDatacenter, 1, &captureConsumer{}, embed.NopTelemetry(), generator.WithFlows(x))
		require.NoError(t, err)
		for ok := true; ok; {
			_, ok = x.Next()
		}
		f := g.next(rand.New(rand.NewSource(1)))
		require.NotEqual(t, m, f.SrcIP.String())
		require.NotEqual(t, m, f.DstIP.String())
	}
}

func TestStartSaysWhatTheFlowsLeaveOut(t *testing.T) {
	env, model, _, _ := traffictest.New(t, 20)
	log := func(d *datagen.NetworkSystemIdentity, rate time.Duration) []observer.LoggedEntry {
		core, logs := observer.New(zap.InfoLevel)
		perSecond := 1 / rate.Seconds()
		g, err := New(zap.New(core), 1, rate, "", 1, &captureConsumer{}, embed.NopTelemetry(), generator.WithAppliance(d), generator.WithFlows(model.Exporter(d, perSecond)))
		require.NoError(t, err)
		g.logTraffic()
		return logs.All()
	}
	slow := log(env.NetworkSystems[1], time.Second)
	require.Len(t, slow, 1)
	require.Equal(t, zap.WarnLevel, slow[0].Level)
	needed := slow[0].ContextMap()["needed_records_per_second"].(float64)
	require.Greater(t, needed, 1.0)
	require.Empty(t, log(env.NetworkSystems[1], time.Duration(float64(time.Second)/needed/1.01)), "the rate that it names is enough")
	off := log(env.NetworkSystems[2], time.Second)
	require.Len(t, off, 1)
	require.Contains(t, off[0].Message, "no traffic of the simulated machines")
}

// A device that has rebooted knows nothing of the time before: neither of its made-up
// flows nor of the connections of others.
func TestNoFlowStartsBeforeTheExporterHasRebooted(t *testing.T) {
	up := traffictest.Start.Add(10*time.Minute + 5*time.Second)
	env, _, _, _ := traffictest.New(t, 20)
	core := env.NetworkSystems[1]
	on := datagen.Endpoint{MachineID: traffictest.ID(env, core)}
	for name, connections := range map[string]bool{"made up": false, "with traffic": true} {
		t.Run(name, func(t *testing.T) {
			model, set, clock := traffictest.Of(t, env, condition.Effect{Target: on, From: up.Add(-time.Minute), Until: up, Absent: true})
			opts := []generator.Option{generator.WithAppliance(core), generator.WithApplianceHook(set.Hook(on)), generator.WithLaunched(traffictest.Start)}
			if connections {
				opts = append(opts, generator.WithFlows(model.Exporter(core, 1000)))
			}
			g, err := New(zap.NewNop(), 1, time.Millisecond, ScenarioDefault, 1, &captureConsumer{}, embed.NopTelemetry(), opts...)
			require.NoError(t, err)
			g.clock = clock
			clock.Advance(up.Add(8 * time.Second).Sub(clock.Now()))
			r := rand.New(rand.NewSource(1))
			clamped := false
			for range 5000 {
				f := g.next(r)
				require.False(t, f.StartTime.Before(up), "%v", f)
				require.False(t, f.EndTime.Before(f.StartTime), "%v", f)
				clamped = clamped || f.StartTime.Equal(up)
			}
			require.True(t, clamped)
		})
	}
}

// The victim of the scenario is always the same address, so another draw does not
// help when that belongs to a machine.
func TestTheVictimIsNobodyInTheEnvironment(t *testing.T) {
	env, _, _, _ := traffictest.New(t, 20)
	env.Systems[0].Interfaces[0].IPv4 = "203.0.112.254"
	env.Systems[1].Interfaces[0].IPv4 = "203.0.113.1" // the next one that a host can have
	model, _, clock := traffictest.Of(t, env)
	g, err := New(zap.NewNop(), 1, time.Second, ScenarioDDOSTarget, 1, &captureConsumer{}, embed.NopTelemetry(), generator.WithFlows(model.Exporter(env.NetworkSystems[2], 1000)))
	require.NoError(t, err)
	g.clock, g.victim = clock, host{ip: net.ParseIP("203.0.112.254")}
	next := make(chan embed.FlowRecord, 1)
	r := rand.New(rand.NewSource(1))
	for range 10 {
		go func() { next <- g.next(r) }()
		select {
		case f := <-next:
			require.Equal(t, "203.0.113.2", f.DstIP.String())
		case <-time.After(10 * time.Second):
			t.Fatal("it draws the same victim forever")
		}
	}
}

package flow

import (
	"math/rand"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// A record says when its exporter booted: at the launch, and then at each reboot.
func TestRecordsSayWhenTheirExporterBooted(t *testing.T) {
	launched := time.Unix(1700000000, 0)
	rebooted := launched.Add(time.Hour)
	clock := clockwork.NewFakeClockAt(launched.Add(-time.Second)) // the clocks of two instances differ
	device := datagen.Endpoint{MachineID: "device"}
	hook := condition.NewSet(zap.NewNop(), clock, []condition.Effect{{Target: device, From: rebooted.Add(-time.Minute), Until: rebooted, Absent: true}}).Hook(device)
	g, err := New(zap.NewNop(), 1, time.Second, ScenarioDefault, 1, &captureConsumer{}, embed.NopTelemetry(),
		generator.WithLaunched(launched), generator.WithAppliance(&datagen.NetworkSystemIdentity{}), generator.WithApplianceHook(hook))
	require.NoError(t, err)
	g.clock, g.victim = clock, testVictim
	r := rand.New(rand.NewSource(1))
	for _, want := range []time.Time{launched, launched, rebooted} {
		for range 100 {
			f := g.next(r)
			require.True(t, want.Equal(f.ExporterBootTime), "%s", f.ExporterBootTime)
			require.False(t, f.StartTime.Before(want) && clock.Now().After(want), "%s", f.StartTime)
		}
		clock.Advance(40 * time.Minute)
	}
}

// The host that Blitz runs on is none of the simulated machines.
func TestAnExporterOutsideTheEnvironmentHasNoBootTime(t *testing.T) {
	g, err := New(zap.NewNop(), 1, time.Second, ScenarioDefault, 1, &captureConsumer{}, embed.NopTelemetry())
	require.NoError(t, err)
	g.victim = testVictim
	require.Zero(t, g.next(rand.New(rand.NewSource(1))).ExporterBootTime)
}

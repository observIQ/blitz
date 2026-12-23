package hostmetrics

import (
	"math"
	"math/rand"
	"slices"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/generator/workload"
)

// loadRig scrapes a machine every ten minutes, with or without a hardware
// generator beside it.
func loadRig(t *testing.T, withHardware bool, scrapers ...string) (scrape func() ([]embed.MetricPoint, time.Time), hook *condition.Hook, clock *clockwork.FakeClock) {
	t.Helper()
	s := machineWith("rhel", "h", nil, []string{datagen.AppNginx})
	env := environmentOf(s)
	bind(env, s, "nginx", datagen.AppNginx, 20000)
	if withHardware {
		bind(env, s, "hardware", "", 1000)
	}
	clock = clockwork.NewFakeClockAt(bootTime)
	on := datagen.Endpoint{MachineID: "system/h"}
	hook = condition.NewSet(zap.NewNop(), clock, []condition.Effect{{Target: on, From: after(5 * time.Hour), Latency: 1.3}}).Hook(on)
	cons := &mockMetricConsumer{}
	cfg := baseCfg(t, cons)
	cfg.Identity, cfg.Environment, cfg.Hook, cfg.ScraperNames, cfg.Rate, cfg.Launched = s, env, hook, scrapers, 10*time.Minute, bootTime
	g, err := New(cfg)
	require.NoError(t, err)
	r := rand.New(rand.NewSource(1)) // #nosec G404
	seen := 0
	return func() ([]embed.MetricPoint, time.Time) {
		clock.Advance(cfg.Rate)
		g.scrape(r)
		all := cons.Snapshot()
		out := all[seen:]
		seen = len(all)
		return out, clock.Now()
	}, hook, clock
}

// Power draw and CPU utilization are two views of one load.
func TestUtilizationIsTheLoadThatTheHardwareShows(t *testing.T) {
	with, hook, _ := loadRig(t, true, "cpu", "memory")
	without, _, _ := loadRig(t, false, "cpu", "memory")
	for range 60 {
		got, now := with()
		old, _ := without()
		require.Len(t, got, len(old))
		for i, p := range got {
			if p.Name == "system.cpu.utilization" {
				require.InDelta(t, workload.Of("system/h").At(now, hook.Now()), value(p), 1e-9)
				continue
			}
			require.Equal(t, value(old[i]), value(p), "%s is as it was", p.Name)
		}
	}
}

// The processes have a load of their own. It rises and falls with that of the
// machine.
func TestProcessesFollowTheLoadThatTheHardwareShows(t *testing.T) {
	busy := func(points []embed.MetricPoint) float64 { return value(pointsOf(points, "system.cpu.utilization")[0]) }
	values := func(points []embed.MetricPoint, name string) (out []float64) {
		for _, p := range pointsOf(points, name) {
			out = append(out, value(p))
		}
		require.NotEmpty(t, out, name)
		return out
	}
	with, _, _ := loadRig(t, true, "cpu", "process")
	without, _, _ := loadRig(t, false, "cpu", "process")
	lowest, highest := 1.0, 0.0
	for range 60 {
		got, now := with()
		old, _ := without()
		swing := workload.Of("system/h").Swing(now)
		lowest, highest = min(lowest, swing), max(highest, swing)
		require.InDelta(t, (busy(old)-kernelShare)*swing+kernelShare, busy(got), 1e-9)
	}
	require.Greater(t, highest-lowest, 0.1)
	got, _ := with()
	old, _ := without()
	for name, follows := range map[string]bool{
		"process.cpu.time": true, "process.disk.io": true, "process.memory.usage": false, "process.threads": false, "process.open_file_descriptors": false,
	} {
		require.Equal(t, follows, !slices.Equal(values(got, name), values(old, name)), name)
	}
}

// After an outage, the processes have worked as much as the load asked for at each
// moment of it.
func TestProcessesFollowTheLoadThroughAnOutage(t *testing.T) {
	const gap = 12 * time.Hour
	used := func(points []embed.MetricPoint) (sum float64) {
		for _, p := range pointsOf(points, "process.cpu.time") {
			sum += value(p)
		}
		return sum
	}
	spent := func(withHardware bool) (float64, time.Time) {
		scrape, _, clock := loadRig(t, withHardware, "process")
		points, from := scrape()
		before := used(points)
		clock.Advance(gap - 10*time.Minute) // the scrape takes the rest
		points, _ = scrape()
		return used(points) - before, from
	}
	normal, from := spent(false)
	loaded, _ := spent(true)
	mean, last, steps := 0.0, 0.0, int(gap/(10*time.Minute))
	for i := range steps {
		last = workload.Of("system/h").Swing(from.Add(time.Duration(i+1) * 10 * time.Minute))
		mean += last / float64(steps)
	}
	require.Greater(t, math.Abs(last/mean-1), 0.05, "one moment does not stand for all")
	require.InEpsilon(t, mean, loaded/normal, 0.01)
}

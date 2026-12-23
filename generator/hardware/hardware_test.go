package hardware

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/zap"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/telemetry"
)

type sink struct {
	mu      sync.Mutex
	batches [][]embed.MetricPoint
	err     error
}

func (s *sink) ConsumeMetrics(_ context.Context, points []embed.MetricPoint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.batches = append(s.batches, points)
	return s.err
}

func (s *sink) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.batches)
}

type consumerFunc func(context.Context, []embed.MetricPoint) error

func (f consumerFunc) ConsumeMetrics(ctx context.Context, points []embed.MetricPoint) error {
	return f(ctx, points)
}

func config(out embed.MetricConsumer) Config {
	return Config{Logger: zap.NewNop(), Rate: time.Millisecond, Machine: machineOf(server(2, "a", "b")), Consumer: out, Telemetry: embed.NopTelemetry()}
}

type brokenMeters struct{ noop.MeterProvider }

func (brokenMeters) Meter(string, ...metric.MeterOption) metric.Meter { return brokenMeter{} }

type brokenMeter struct{ noop.Meter }

func (brokenMeter) Int64Counter(string, ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return nil, errors.New("no counters")
}

func TestNewChecksItsConfig(t *testing.T) {
	for want, change := range map[string]func(*Config){
		"logger cannot be nil":         func(c *Config) { c.Logger = nil },
		"MetricConsumer cannot be nil": func(c *Config) { c.Consumer = nil },
		"rate must be greater than 0":  func(c *Config) { c.Rate = 0 },
		`machine "system/vm" has no hardware to report on`: func(c *Config) {
			c.Machine = datagen.Machine{ID: "system/vm", Identity: &datagen.SystemIdentity{Hostname: "vm"}}
		},
		"build generator metrics": func(c *Config) { c.Telemetry.MeterProvider = brokenMeters{} },
	} {
		c := config(&sink{})
		change(&c)
		_, err := New(c)
		require.ErrorContains(t, err, want)
	}
	g, err := New(config(&sink{}))
	require.NoError(t, err)
	require.Equal(t, "hardware", g.Name())
	require.Equal(t, []telemetry.Type{telemetry.Metrics}, g.SupportedTelemetry())
}

func TestWithoutALaunchCountersBeginNow(t *testing.T) {
	h := server(2, "a", "b")
	h.ManagementController = ""
	c := config(&sink{})
	c.Machine = machineOf(h)
	clock := clockwork.NewFakeClockAt(start)
	c.Hook = condition.NewSet(zap.NewNop(), clock, []condition.Effect{{Target: datagen.Endpoint{MachineID: "none"}}}).Hook(datagen.Endpoint{MachineID: machineID})
	g, err := New(c)
	require.NoError(t, err)
	clock.Advance(time.Hour)
	got := (&rig{m: g.machine}).read(t)
	require.Equal(t, start, startOf(got, "hw.host.energy"))
	require.InDelta(t, 350*3600, got.get("hw.host.energy", "host"), 150*3600)

	c.Hook = nil
	before := time.Now()
	g, err = New(c)
	require.NoError(t, err)
	require.WithinRange(t, g.machine.since, before, time.Now())
}

func run(t *testing.T, c Config, tracker *count.Tracker) {
	t.Helper()
	g, err := New(c)
	require.NoError(t, err)
	g.SetCountTracker(tracker)
	require.NoError(t, g.Start(context.Background()))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, g.Stop(ctx))
	})
}

func TestCountIsInScrapes(t *testing.T) {
	out := &sink{}
	tracker := count.NewTracker(3)
	run(t, config(out), tracker)
	select {
	case <-tracker.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the count was not reached")
	}
	require.Equal(t, 3, out.len())
	require.Never(t, func() bool { return out.len() > 3 }, 50*time.Millisecond, 5*time.Millisecond)
	require.Equal(t, "web-01", out.batches[0][0].Metadata.Resource["host.name"])
	require.Equal(t, "PowerEdge R760", out.batches[0][0].Metadata.Resource["device.model.name"])
}

func TestAFailedScrapeDoesNotCount(t *testing.T) {
	out := &sink{err: errors.New("no output")}
	tracker := count.NewTracker(1)
	run(t, config(out), tracker)
	require.Eventually(t, func() bool { return out.len() > 3 }, 5*time.Second, time.Millisecond)
	select {
	case <-tracker.Done():
		t.Fatal("a failed scrape used up the count")
	default:
	}
}

func TestStopGivesUpWithItsContext(t *testing.T) {
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	c := config(consumerFunc(func(context.Context, []embed.MetricPoint) error {
		once.Do(func() { close(held) })
		<-release
		return nil
	}))
	g, err := New(c)
	require.NoError(t, err)
	require.NoError(t, g.Start(context.Background()))
	<-held
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, g.Stop(ctx), context.Canceled)
	close(release)
	g.wg.Wait()
}

// The management controller outlives the operating system, and nothing outlives
// the power.
func TestWhoReportsDuringAnOutage(t *testing.T) {
	for name, tc := range map[string]struct {
		effect     condition.Effect
		controller string
		reports    bool
	}{
		"crash, with a controller":     {condition.Effect{Absent: true}, "iDRAC9", true},
		"crash, without one":           {condition.Effect{Absent: true}, "", false},
		"no power, with a controller":  {condition.Effect{PowerLost: true}, "iDRAC9", false},
		"no power, without one":        {condition.Effect{PowerLost: true}, "", false},
		"cut off, with a controller":   {condition.Effect{Absent: true, Isolated: true}, "iDRAC9", false},
		"a failed part, no controller": {condition.Effect{Component: "psu-1", Health: condition.HealthFailed}, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			out := &sink{}
			c := config(out)
			c.Machine.Hardware()[0].ManagementController = tc.controller
			target := datagen.Endpoint{MachineID: c.Machine.ID}
			tc.effect.Target = target
			c.Hook = condition.NewSet(zap.NewNop(), clockwork.NewRealClock(), []condition.Effect{tc.effect}).Hook(target)
			run(t, c, nil)
			require.Equal(t, !tc.reports, Source(c.Machine, c.Hook).DownForGood())
			if tc.reports {
				require.Eventually(t, func() bool { return out.len() > 2 }, 5*time.Second, time.Millisecond)
				return
			}
			require.Never(t, func() bool { return out.len() > 0 }, 50*time.Millisecond, 5*time.Millisecond)
		})
	}
}

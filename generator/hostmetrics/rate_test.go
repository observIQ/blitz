package hostmetrics

import (
	"context"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
)

// scrapesChan is a consumer that hands over each scrape of the cpu scraper.
type scrapesChan chan []embed.MetricPoint

func (c scrapesChan) ConsumeMetrics(_ context.Context, points []embed.MetricPoint) error {
	if len(pointsOf(points, "system.cpu.time")) > 0 {
		c <- points
	}
	return nil
}

// TestCountersKeepUpWithTheClockAcrossARateChange pins that the first scrape after a
// change covers the time since the last one, not one interval of either rate.
func TestCountersKeepUpWithTheClockAcrossARateChange(t *testing.T) {
	s := machineWith("rhel", "h", nil, []string{datagen.AppPostgreSQL})
	scrapes := make(scrapesChan, 1000)
	r := newRig(t, environmentOf(s), s, func(c *Config) {
		c.Rate, c.Launched, c.Consumer = 10*time.Millisecond, time.Now(), scrapes
	})
	r.machine.now = time.Now
	require.NoError(t, r.Start(context.Background()))
	defer func() { _ = r.Stop(context.Background()) }()

	before, _ := cpuTime(<-scrapes)
	at := time.Now()
	require.NoError(t, r.Load().Set(1, time.Hour))
	// One more can have been on its way.
	require.Never(t, func() bool { return len(scrapes) > 1 }, 400*time.Millisecond, 10*time.Millisecond)
	for len(scrapes) > 0 {
		before, _ = cpuTime(<-scrapes)
	}
	require.NoError(t, r.Load().Set(1, 20*time.Millisecond))
	after, _ := cpuTime(<-scrapes)
	require.InDelta(t, time.Since(at).Seconds(), after-before, 0.1)
	next, _ := cpuTime(<-scrapes)
	require.InDelta(t, 0.02, next-after, 0.001, "and then one interval again")
}

package config_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/observiq/blitz/config"
	"github.com/observiq/blitz/embed"
	"github.com/stretchr/testify/require"
)

// hostsBySource records the host.name values each generator emits.
type hostsBySource struct {
	mu    sync.Mutex
	hosts map[string]map[string]bool
}

func (h *hostsBySource) add(res map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	source, host := fmt.Sprint(res["telemetry.source"]), fmt.Sprint(res["host.name"])
	if h.hosts == nil {
		h.hosts = map[string]map[string]bool{}
	}
	if h.hosts[source] == nil {
		h.hosts[source] = map[string]bool{}
	}
	h.hosts[source][host] = true
}

func (h *hostsBySource) ConsumeLogs(_ context.Context, records []embed.LogRecord) error {
	for _, r := range records {
		h.add(r.Metadata.Resource)
	}
	return nil
}

func (h *hostsBySource) ConsumeMetrics(_ context.Context, points []embed.MetricPoint) error {
	for _, p := range points {
		h.add(p.Metadata.Resource)
	}
	return nil
}

// names returns the hosts each source has emitted for so far.
func (h *hostsBySource) names() map[string][]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[string][]string{}
	for source, hosts := range h.hosts {
		for name := range hosts {
			out[source] = append(out[source], name)
		}
	}
	return out
}

const placementTail = `
environment: {seed_config: {shared: 11}}
output: {type: nop}
logging: {type: stdout}
metrics: {port: 19000}
`

// TestPlacedGeneratorsEmitOneMachine drives a config through the public
// loader and running generators: a database, the app that uses it, and that
// machine's metrics all name one machine, a second database entry names
// another, and a second run names the same machines.
func TestPlacedGeneratorsEmitOneMachine(t *testing.T) {
	yaml := []byte(`
generators:
  - {type: postgres, machine: shop-db, postgres: {rate: 5ms}}
  - {type: json, machine: shop-db, json: {rate: 5ms}}
  - {type: hostmetrics, machine: shop-db, hostmetrics: {rate: 5ms, seed: 1}}
  - {type: postgres, postgres: {rate: 5ms}}
  - {type: nginx, nginx: {rate: 5ms}}` + placementTail)
	run := func() map[string][]string {
		got := &hostsBySource{}
		mods, err := config.LoadModules(yaml, config.EmbedOpts{LogConsumer: got, MetricConsumer: got})
		require.NoError(t, err)
		require.Len(t, mods, 5)
		for _, m := range mods {
			require.NoError(t, m.Start(context.Background()))
		}
		require.Eventually(t, func() bool {
			n := got.names()
			return len(n) == 4 && len(n["postgres"]) == 2
		}, 5*time.Second, 5*time.Millisecond)
		for _, m := range mods {
			require.NoError(t, m.Stop(context.Background()))
		}
		return got.names()
	}
	first := run()
	require.Len(t, first["json"], 1)
	require.Equal(t, first["json"], first["hostmetrics"], "the app and the metrics describe one machine")
	require.Contains(t, first["postgres"], first["json"][0], "the database runs on the app's machine")
	second := run()
	for source := range first {
		require.ElementsMatch(t, first[source], second[source], source)
	}
}

// TestLoadRejectsAnImpossiblePlacement pins that the public loader refuses a
// placement no machine can satisfy.
func TestLoadRejectsAnImpossiblePlacement(t *testing.T) {
	_, err := config.Load([]byte("generators:\n  - {type: wel, machine: m}\n  - {type: postgres, machine: m}"+placementTail), config.LoadOpts{})
	require.ErrorContains(t, err, `machine "m" cannot run both generators[0] (wel) and generators[1] (postgres): no windows server runs PostgreSQL`)
}

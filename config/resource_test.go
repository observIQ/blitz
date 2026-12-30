package config_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/observiq/blitz/config"
	"github.com/observiq/blitz/embed"
)

// resourceConsumer takes every signal, and keeps the resources by the generator that set them.
type resourceConsumer struct {
	mu       sync.Mutex
	bySource map[string][]map[string]any
}

func (c *resourceConsumer) add(resource map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bySource == nil {
		c.bySource = map[string][]map[string]any{}
	}
	source, _ := resource["telemetry.source"].(string)
	c.bySource[source] = append(c.bySource[source], resource)
}

func (c *resourceConsumer) sources() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.bySource)
}

func (c *resourceConsumer) ConsumeLogs(_ context.Context, records []embed.LogRecord) error {
	for _, r := range records {
		c.add(r.Metadata.Resource)
	}
	return nil
}

func (c *resourceConsumer) ConsumeMetrics(_ context.Context, points []embed.MetricPoint) error {
	for _, p := range points {
		c.add(p.Metadata.Resource)
	}
	return nil
}

func (c *resourceConsumer) ConsumeTraces(_ context.Context, spans []embed.Span) error {
	for _, s := range spans {
		c.add(s.Metadata.Resource)
	}
	return nil
}

func (c *resourceConsumer) ConsumeFlows(_ context.Context, records []embed.FlowRecord) error {
	for _, r := range records {
		c.add(r.Metadata.Resource)
	}
	return nil
}

// Real generators of all four signals. All of them set host.name, so theirs stays.
func TestLoadModules_RecordsCarryTheResourceOfTheHost(t *testing.T) {
	yaml := []byte(`
generators:
  - {type: json, json: {workers: 4, rate: 1ms}}
  - {type: apache-common, apache-common: {workers: 4, rate: 1ms}}
  - {type: wel, wel: {workers: 2, rate: 1ms}}
  - {type: hostmetrics, hostmetrics: {rate: 1ms, os: linux}}
  - {type: traces, traces: {workers: 2, rate: 1ms}}
  - {type: flow, flow: {workers: 4, rate: 1ms}}
output: {type: nop}
environment: {seed_config: {shared: 7}}
`)
	consumer := &resourceConsumer{}
	mine := map[string]any{"deployment.id": "d-1", "zones": []string{"a", "b"}, "host.name": "from the host"}
	host := embed.Host{Logs: consumer, Metrics: consumer, Traces: consumer, Flows: consumer, Resource: mine}
	var cfg embed.Config
	require.NoError(t, cfg.Wire(&host))
	clear(mine)

	var err error
	cfg.Modules, err = config.LoadModules(yaml, config.EmbedOpts{
		LogConsumer: host.Logs, MetricConsumer: host.Metrics, TraceConsumer: host.Traces, FlowConsumer: host.Flows,
	})
	require.NoError(t, err)
	runner, err := embed.New(cfg)
	require.NoError(t, err)
	require.NoError(t, runner.Start(context.Background(), host))
	t.Cleanup(func() { _ = runner.Stop(context.Background()) })
	require.Eventually(t, func() bool { return consumer.sources() >= len(cfg.Modules) }, 20*time.Second, 5*time.Millisecond)
	require.NoError(t, runner.Stop(context.Background()))

	require.Len(t, consumer.bySource, len(cfg.Modules))
	require.NotContains(t, consumer.bySource, "")
	for source, resources := range consumer.bySource {
		for _, r := range resources {
			require.Equal(t, "d-1", r["deployment.id"], source)
			require.Equal(t, []string{"a", "b"}, r["zones"], source)
			require.NotEmpty(t, r["host.name"], source)
			require.NotEqual(t, "from the host", r["host.name"], source)
		}
	}
}

func TestLoadModules_AResourceNeedsWire(t *testing.T) {
	consumer := &resourceConsumer{}
	host := embed.Host{Logs: consumer, Resource: map[string]any{"deployment.id": "d-1"}}
	modules, err := config.LoadModules([]byte("generator: {type: json, json: {rate: 1ms}}\noutput: {type: nop}\n"),
		config.EmbedOpts{LogConsumer: host.Logs})
	require.NoError(t, err)
	runner, err := embed.New(embed.Config{Modules: modules})
	require.NoError(t, err)
	require.ErrorContains(t, runner.Start(context.Background(), host), "Config.Wire")
	require.Zero(t, consumer.sources())
}

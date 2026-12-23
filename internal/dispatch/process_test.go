package dispatch

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
)

type metricCollector struct{ batches chan []embed.MetricPoint }

func (c metricCollector) ConsumeMetrics(_ context.Context, points []embed.MetricPoint) error {
	select {
	case c.batches <- points:
	default:
	}
	return nil
}

// TestProcessScraperSeesTheMachine pins that the hostmetrics generator gets the
// environment: its processes are those of the generators placed beside it.
func TestProcessScraperSeesTheMachine(t *testing.T) {
	gens := []config.Generator{
		{Type: config.GeneratorTypeHostMetrics, Machine: "m", HostMetrics: config.HostMetricsGeneratorConfig{Rate: time.Millisecond, OS: "linux", Scrapers: []string{"process"}, Seed: 1}},
		{Type: config.GeneratorTypePostgres, Machine: "m", Postgres: config.PostgresGeneratorConfig{Workers: 1, Rate: time.Second}},
		{Type: config.GeneratorTypeKubernetes, Machine: "m", Kubernetes: config.KubernetesGeneratorConfig{Workers: 1, Rate: time.Second}},
		{Type: config.GeneratorTypeF5, Machine: "m", F5: config.F5GeneratorConfig{Workers: 1, Rate: time.Second}},
	}
	for seed := range int64(10) {
		env := seededEnv(t, seed, 10, gens)
		cons := metricCollector{make(chan []embed.MetricPoint, 1)}
		g, err := ForEmbed(zap.NewNop(), gens[0], EmbedConsumers{MetricConsumer: cons}, nil, env, embed.TelemetrySettings{})
		require.NoError(t, err)
		require.NoError(t, g.Start(context.Background()))
		points := <-cons.batches
		require.NoError(t, g.Stop(context.Background()))

		var titles strings.Builder
		for _, p := range points {
			if p.Name == "process.threads" {
				require.Equal(t, hostIdentity(env, gens[0], 0).Hostname, p.Metadata.Resource["host.name"])
				title, _ := p.Metadata.Resource["process.command_line"].(string)
				titles.WriteString(title + "\n")
			}
		}
		for _, want := range []string{"postgres: ", "crio", "kubelet", "nginx: worker process"} {
			require.Contains(t, titles.String(), want, "seed %d", seed)
		}
	}
}

// TestProcessScraperSupport pins that config validation and the generator agree
// on every OS.
func TestProcessScraperSupport(t *testing.T) {
	for _, os := range datagen.OSTypes() {
		g := config.Generator{Type: config.GeneratorTypeHostMetrics, HostMetrics: config.HostMetricsGeneratorConfig{Rate: time.Second, OS: string(os), Scrapers: []string{"process"}}}
		_, err := ForEmbed(zap.NewNop(), g, EmbedConsumers{MetricConsumer: metricCollector{}}, nil, nil, embed.TelemetrySettings{})
		require.Equal(t, g.HostMetrics.Validate() == nil, err == nil, os)
	}
}

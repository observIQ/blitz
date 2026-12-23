package main

import (
	"context"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/dispatch"
)

// seen keeps what the generators of a run have sent.
type seen struct {
	mu      sync.Mutex
	logs    []string
	flows   []embed.FlowRecord
	metrics []embed.MetricPoint // of the last scrape
}

func (s *seen) ConsumeLogs(_ context.Context, records []embed.LogRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range records {
		s.logs = append(s.logs, r.Message)
	}
	return nil
}

func (s *seen) ConsumeFlows(_ context.Context, records []embed.FlowRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flows = append(s.flows, records...)
	return nil
}

func (s *seen) ConsumeMetrics(_ context.Context, points []embed.MetricPoint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.metrics = points
	return nil
}

// The first example of docs/traffic.md shows one connection in all the places that the
// page names. When this fails because the seed gives another environment than it did,
// find a seed that shows as much, and change the document.
func TestTheTrafficExample(t *testing.T) {
	page, err := os.ReadFile("../../docs/traffic.md")
	require.NoError(t, err)
	_, rest, _ := strings.Cut(string(page), "```yaml\n")
	example, _, found := strings.Cut(rest, "```\n")
	require.True(t, found)
	cfg, err := loadConfig(viper.GetViper(), writeConfig(t, example))
	require.NoError(t, err)
	require.NoError(t, cfg.Validate())
	gens := cfg.EffectiveGenerators()
	env, err := dispatch.BuildEnvironment(zap.NewNop(), cfg.Environment, gens)
	require.NoError(t, err)
	launched := env.Traffic.Start.Add(-20 * time.Millisecond) // as in run, which launches before it builds
	dispatch.SetLaunched(env, false, launched)
	clock := clockwork.NewFakeClockAt(env.Traffic.Start)
	conds, err := dispatch.NewConditions(zap.NewNop(), clock, env, nil)
	require.NoError(t, err)

	at := map[config.GeneratorType]*seen{}
	for _, g := range gens {
		require.NotContains(t, at, g.Type, "so each is the first of its type")
		switch g.Type { // the same lines and scrapes, sooner
		case config.GeneratorTypeNginx:
			g.Nginx.Rate = 5 * time.Millisecond
		case config.GeneratorTypePostgres:
			g.Postgres.Rate = 5 * time.Millisecond
		case config.GeneratorTypeHostMetrics:
			g.HostMetrics.Rate = 5 * time.Millisecond
		}
		s := &seen{}
		at[g.Type] = s
		module, err := dispatch.ForEmbedAt(zap.NewNop(), g, 0, dispatch.EmbedConsumers{LogConsumer: s, MetricConsumer: s, FlowConsumer: s}, nil, env, conds, embed.NopTelemetry())
		require.NoError(t, err)
		require.NoError(t, module.Start(t.Context()))
		t.Cleanup(func() { require.NoError(t, module.Stop(context.Background())) })
	}
	machines := map[string]bool{}
	for _, m := range env.Machines() {
		if i := m.Address(); i != nil {
			machines[i.IPv4] = true
		}
	}

	// A flow record of a connection that the log of the database tells of, with a query
	// on it.
	opened := regexp.MustCompile(`connection received: host=(\S+) port=(\d+)$`)
	var connection embed.FlowRecord
	logins := 0
	matched := func() bool {
		database, device := at[config.GeneratorTypePostgres], at[config.GeneratorTypeFlow]
		database.mu.Lock()
		defer database.mu.Unlock()
		device.mu.Lock()
		defer device.mu.Unlock()
		clients := map[string]bool{}
		for _, l := range database.logs {
			if m := opened.FindStringSubmatch(l); m != nil {
				clients[m[1]+" "+m[2]] = true
			}
		}
		logins = len(clients)
		i := slices.IndexFunc(device.flows, func(f embed.FlowRecord) bool {
			return f.DstPort == 5432 && clients[f.SrcIP.String()+" "+strconv.Itoa(int(f.SrcPort))]
		})
		if i < 0 {
			return false
		}
		connection = device.flows[i]
		return slices.ContainsFunc(database.logs, func(l string) bool {
			return strings.Contains(l, "client="+connection.SrcIP.String()+",") && strings.Contains(l, "statement: ")
		})
	}
	require.Eventually(t, func() bool {
		if matched() {
			return true
		}
		// Slow enough for the flow generator, which keeps the rate of the example.
		if clock.Since(launched) < 90*time.Second {
			clock.Advance(250 * time.Millisecond)
		}
		return false
	}, time.Minute, 50*time.Millisecond, "the page promises it within about a minute")
	client, server := connection.SrcIP.String(), connection.DstIP.String()
	require.NotEqual(t, client, server)
	require.True(t, machines[client])
	require.True(t, machines[server])

	now := clock.Now()
	host := at[config.GeneratorTypeHostMetrics]
	var scrape []embed.MetricPoint
	require.Eventually(t, func() bool {
		host.mu.Lock()
		defer host.mu.Unlock()
		scrape = host.metrics
		return len(scrape) > 0 && !scrape[0].Metadata.Timestamp.Before(now)
	}, 10*time.Second, time.Millisecond)
	values := map[string]int64{}
	for _, p := range scrape {
		require.Contains(t, p.Metadata.Resource["host.ip"], server, "the host of the database")
		values[p.Name+" "+p.Metadata.Attributes["direction"]+p.Metadata.Attributes["state"]] = *p.IntValue
	}
	require.GreaterOrEqual(t, values["system.network.connections ESTABLISHED"], int64(logins))
	require.Greater(t, values["system.network.io receive"], int64(connection.Bytes)) // #nosec G115 -- far below 2^63

	web := at[config.GeneratorTypeNginx]
	web.mu.Lock()
	defer web.mu.Unlock()
	require.True(t, slices.ContainsFunc(web.logs, func(l string) bool {
		client, _, _ := strings.Cut(l, " ")
		return machines[client]
	}), "a web client from the environment")
}

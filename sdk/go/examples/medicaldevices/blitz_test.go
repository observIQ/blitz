package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/grpc"
)

// collector takes logs and metrics over OTLP.
type collector struct {
	collectorlogs.UnimplementedLogsServiceServer

	mu      sync.Mutex
	texts   []string
	terms   []string
	metrics map[string]int
}

func (c *collector) Export(_ context.Context, req *collectorlogs.ExportLogsServiceRequest) (*collectorlogs.ExportLogsServiceResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, resource := range req.GetResourceLogs() {
		for _, scope := range resource.GetScopeLogs() {
			for _, log := range scope.GetLogRecords() {
				body := map[string]string{}
				for _, one := range log.GetBody().GetKvlistValue().GetValues() {
					body[one.GetKey()] = one.GetValue().GetStringValue()
				}
				c.texts = append(c.texts, body["message"])
				c.terms = append(c.terms, body["mdc.event"])
			}
		}
	}
	return &collectorlogs.ExportLogsServiceResponse{}, nil
}

type metricsCollector struct {
	collectormetrics.UnimplementedMetricsServiceServer
	*collector
}

func (c metricsCollector) Export(_ context.Context, req *collectormetrics.ExportMetricsServiceRequest) (*collectormetrics.ExportMetricsServiceResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, resource := range req.GetResourceMetrics() {
		for _, scope := range resource.GetScopeMetrics() {
			for _, metric := range scope.GetMetrics() {
				for _, attribute := range metric.GetGauge().GetDataPoints()[0].GetAttributes() {
					if attribute.GetKey() == "device.id" {
						c.metrics[metric.GetName()+" "+attribute.GetValue().GetStringValue()]++
					}
				}
			}
		}
	}
	return &collectormetrics.ExportMetricsServiceResponse{}, nil
}

// TestBlitz follows the README: it builds the plugin and the real blitz, and runs them
// with the configuration that the README shows.
func TestBlitz(t *testing.T) {
	dir := t.TempDir()
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	build := func(source, path string) string {
		cmd := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(dir, path+suffix), ".") // #nosec G204 -- constants
		cmd.Dir = source
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return cmd.Args[3]
	}
	build(".", filepath.Join("plugins", "medical-devices"))
	unused, err := net.Listen("tcp", "127.0.0.1:0") // for Blitz's own metrics
	require.NoError(t, err)
	_, metricsPort, err := net.SplitHostPort(unused.Addr().String())
	require.NoError(t, err)
	require.NoError(t, unused.Close())
	blitz := build("../../../../cmd/blitz", "blitz")

	b := startBroker(t, nil)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server, c := grpc.NewServer(), &collector{metrics: map[string]int{}}
	collectorlogs.RegisterLogsServiceServer(server, c)
	collectormetrics.RegisterMetricsServiceServer(server, metricsCollector{collector: c})
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()

	guide, err := os.ReadFile("README.md")
	require.NoError(t, err)
	config := regexp.MustCompile("(?s)```yaml\n(plugins:.*?)```").FindSubmatch(guide)
	require.NotNil(t, config)
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	text := string(config[1])
	for _, change := range [][2]string{
		{"mqtt://localhost:1883", "mqtt://" + b.address},
		{"port: 4317", "port: " + port},
	} {
		require.Contains(t, text, change[0])
		text = strings.Replace(text, change[0], change[1], 1)
	}
	run := func(config, count string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(config), 0o600))
		cmd := exec.CommandContext(t.Context(), blitz, "--config", "config.yaml", "--generator-count", count, "--metrics-port", metricsPort) // #nosec G204 -- built above
		cmd.Dir = dir
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		require.NoError(t, cmd.Run(), output.String())
	}
	// 20 devices make 100 metrics and at least 40 logs in the first tick.
	run(text, "500")

	c.mu.Lock()
	defer c.mu.Unlock()
	require.Contains(t, c.texts, "infusion-pump-001 connected")
	require.Contains(t, c.terms, "MDC_EVT_STAT_CONN")
	require.Len(t, c.metrics, 5*20, "five metrics of each device, which can be told apart")
	sent := b.texts(t)
	require.NotEmpty(t, sent)
	for _, text := range c.texts {
		require.Contains(t, sent, text, "the broker got what the collector got")
	}
	states := map[string]bool{}
	for _, m := range b.received() {
		if strings.HasSuffix(m.TopicName, "/state") {
			var s stateJSON
			require.NoError(t, json.Unmarshal(m.Payload, &s))
			states[s.Device.ID] = s.Readings != nil
		}
	}
	require.Len(t, states, 20)

	before := len(b.received())
	withoutOutput, _, found := strings.Cut(text, "output:")
	require.True(t, found)
	run(withoutOutput, "40") // Only logs count then.
	require.GreaterOrEqual(t, len(b.received()), before+60, "MQTT works alone")
}

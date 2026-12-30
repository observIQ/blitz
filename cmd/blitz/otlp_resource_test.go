package main

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/grpc"
)

// otlpResources keeps the resources of each request that an OTLP endpoint gets, by signal.
type otlpResources struct {
	mu       sync.Mutex
	requests map[string][][]*resourcepb.Resource
}

func (r *otlpResources) keep(signal string, resources []*resourcepb.Resource) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests[signal] = append(r.requests[signal], resources)
}

type otlpLogs struct {
	collectorlogs.UnimplementedLogsServiceServer
	*otlpResources
}

func (s otlpLogs) Export(_ context.Context, req *collectorlogs.ExportLogsServiceRequest) (*collectorlogs.ExportLogsServiceResponse, error) {
	var resources []*resourcepb.Resource
	for _, e := range req.GetResourceLogs() {
		resources = append(resources, e.GetResource())
	}
	s.keep("logs", resources)
	return &collectorlogs.ExportLogsServiceResponse{}, nil
}

type otlpMetrics struct {
	collectormetrics.UnimplementedMetricsServiceServer
	*otlpResources
}

func (s otlpMetrics) Export(_ context.Context, req *collectormetrics.ExportMetricsServiceRequest) (*collectormetrics.ExportMetricsServiceResponse, error) {
	var resources []*resourcepb.Resource
	for _, e := range req.GetResourceMetrics() {
		resources = append(resources, e.GetResource())
	}
	s.keep("metrics", resources)
	return &collectormetrics.ExportMetricsServiceResponse{}, nil
}

type otlpTraces struct {
	collectortrace.UnimplementedTraceServiceServer
	*otlpResources
}

func (s otlpTraces) Export(_ context.Context, req *collectortrace.ExportTraceServiceRequest) (*collectortrace.ExportTraceServiceResponse, error) {
	var resources []*resourcepb.Resource
	for _, e := range req.GetResourceSpans() {
		resources = append(resources, e.GetResource())
	}
	s.keep("traces", resources)
	return &collectortrace.ExportTraceServiceResponse{}, nil
}

// TestRunSendsResourcesOverOTLP runs two generators of each signal, each on a machine of
// its own, into an OTLP endpoint. Their records arrive under the resource of the
// generator, also when both are in one request.
func TestRunSendsResourcesOverOTLP(t *testing.T) {
	got := &otlpResources{requests: map[string][][]*resourcepb.Resource{}}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	collectorlogs.RegisterLogsServiceServer(srv, otlpLogs{otlpResources: got})
	collectormetrics.RegisterMetricsServiceServer(srv, otlpMetrics{otlpResources: got})
	collectortrace.RegisterTraceServiceServer(srv, otlpTraces{otlpResources: got})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	origFile := configFile
	t.Cleanup(func() { configFile = origFile })
	configFile = writeConfig(t, fmt.Sprintf(`environment:
  seed_config: {shared: 42}
generators:
  - {type: json, machine: a, count: 20, json: {rate: 1ms}}
  - {type: nginx, machine: b, count: 20, nginx: {rate: 1ms}}
  - {type: hostmetrics, count: 20, hostmetrics: {rate: 1ms}}
  - {type: hostmetrics, count: 20, hostmetrics: {rate: 1ms}}
  - {type: traces, count: 20, traces: {rate: 1ms}}
  - {type: traces, count: 20, traces: {rate: 1ms}}
output:
  type: otlp-grpc
  otlp-grpc: {host: 127.0.0.1, port: %d, workers: 1, batchTimeout: 2s, maxExportBatchSize: 10000}
metrics:
  port: %d
`, lis.Addr().(*net.TCPAddr).Port, freePort(t)))
	require.NoError(t, run(nil, nil))

	sources := map[string][]string{"logs": {"json", "nginx"}, "metrics": {"hostmetrics"}, "traces": {"traces"}}
	require.Len(t, got.requests, len(sources))
	for signal, requests := range got.requests {
		hosts, seen, together := map[string]bool{}, map[string]bool{}, false
		for _, resources := range requests {
			inRequest := map[string]bool{}
			for _, r := range resources {
				attrs := map[string]string{}
				for _, kv := range r.GetAttributes() {
					require.NotContains(t, attrs, kv.GetKey(), "%s: an attribute comes twice", signal)
					attrs[kv.GetKey()] = kv.GetValue().GetStringValue()
					if kv.GetKey() == "host.ip" {
						require.NotEmpty(t, kv.GetValue().GetArrayValue().GetValues(), "%s: host.ip is a list", signal)
					}
				}
				require.NotEmpty(t, attrs["host.name"], signal)
				require.Contains(t, attrs, "host.ip", signal)
				require.NotEmpty(t, attrs["service.name"], signal)
				require.NotContains(t, inRequest, attrs["host.name"], "%s: one entry for each host", signal)
				hosts[attrs["host.name"]], inRequest[attrs["host.name"]] = true, true
				seen[attrs["telemetry.source"]] = true
			}
			together = together || len(inRequest) > 1
		}
		require.Len(t, hosts, 2, signal)
		require.True(t, together, "%s: a request has the records of both hosts", signal)
		require.Len(t, seen, len(sources[signal]), signal)
		for _, source := range sources[signal] {
			require.Contains(t, seen, source, signal)
		}
	}
}

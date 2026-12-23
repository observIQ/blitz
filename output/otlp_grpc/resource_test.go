package otlpgrpc

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"go.uber.org/zap"
)

// entry is one ResourceLogs, ResourceMetrics or ResourceSpans that a collector got.
type entry struct {
	Resource map[string]any
	Records  []string // the bodies or names
}

// sink is a collector that keeps what it gets, one element for each request. It answers
// with err, or says that it has rejected some records.
type sink struct {
	err      error
	rejected int64

	mu       sync.Mutex
	requests [][]entry
	logs     []*logspb.LogRecord
}

func (s *sink) keep(entries []entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, entries)
	return s.err
}

type logSink struct {
	collectorlogs.UnimplementedLogsServiceServer
	*sink
}

func (s logSink) Export(_ context.Context, req *collectorlogs.ExportLogsServiceRequest) (*collectorlogs.ExportLogsServiceResponse, error) {
	var got []entry
	for _, rl := range req.GetResourceLogs() {
		e := entry{Resource: plain(rl.GetResource())}
		for _, r := range rl.GetScopeLogs()[0].GetLogRecords() {
			e.Records = append(e.Records, r.GetBody().GetStringValue())
			s.mu.Lock()
			s.logs = append(s.logs, r)
			s.mu.Unlock()
		}
		got = append(got, e)
	}
	return &collectorlogs.ExportLogsServiceResponse{
		PartialSuccess: &collectorlogs.ExportLogsPartialSuccess{RejectedLogRecords: s.rejected},
	}, s.keep(got)
}

type metricSink struct {
	collectormetrics.UnimplementedMetricsServiceServer
	*sink
}

func (s metricSink) Export(_ context.Context, req *collectormetrics.ExportMetricsServiceRequest) (*collectormetrics.ExportMetricsServiceResponse, error) {
	var got []entry
	for _, rm := range req.GetResourceMetrics() {
		e := entry{Resource: plain(rm.GetResource())}
		for _, m := range rm.GetScopeMetrics()[0].GetMetrics() {
			e.Records = append(e.Records, m.GetName())
		}
		got = append(got, e)
	}
	return &collectormetrics.ExportMetricsServiceResponse{
		PartialSuccess: &collectormetrics.ExportMetricsPartialSuccess{RejectedDataPoints: s.rejected},
	}, s.keep(got)
}

type traceSink struct {
	collectortrace.UnimplementedTraceServiceServer
	*sink
}

func (s traceSink) Export(_ context.Context, req *collectortrace.ExportTraceServiceRequest) (*collectortrace.ExportTraceServiceResponse, error) {
	var got []entry
	for _, rs := range req.GetResourceSpans() {
		e := entry{Resource: plain(rs.GetResource())}
		for _, span := range rs.GetScopeSpans()[0].GetSpans() {
			e.Records = append(e.Records, span.GetName())
		}
		got = append(got, e)
	}
	return &collectortrace.ExportTraceServiceResponse{
		PartialSuccess: &collectortrace.ExportTracePartialSuccess{RejectedSpans: s.rejected},
	}, s.keep(got)
}

// plain returns the attributes of a resource as Go values. A key that is there twice
// gets the value "twice".
func plain(r *resourcepb.Resource) map[string]any {
	attrs := map[string]any{}
	for _, kv := range r.GetAttributes() {
		if _, ok := attrs[kv.GetKey()]; ok {
			attrs[kv.GetKey()] = "twice"
			continue
		}
		attrs[kv.GetKey()] = plainValue(kv.GetValue())
	}
	return attrs
}

func plainValue(v *commonpb.AnyValue) any {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return x.StringValue
	case *commonpb.AnyValue_IntValue:
		return x.IntValue
	case *commonpb.AnyValue_DoubleValue:
		return x.DoubleValue
	case *commonpb.AnyValue_BoolValue:
		return x.BoolValue
	case *commonpb.AnyValue_ArrayValue:
		list := []any{}
		for _, e := range x.ArrayValue.GetValues() {
			list = append(list, plainValue(e))
		}
		return list
	default:
		return fmt.Sprintf("unexpected %T", x)
	}
}

// writers writes one record called name with a resource, for each signal.
var writers = map[string]func(ctx context.Context, o *OTLPGrpc, name string, resource map[string]any) error{
	"logs": func(ctx context.Context, o *OTLPGrpc, name string, resource map[string]any) error {
		return o.WriteLog(ctx, output.LogRecord{Message: name, Metadata: output.LogRecordMetadata{Resource: resource}})
	},
	"metrics": func(ctx context.Context, o *OTLPGrpc, name string, resource map[string]any) error {
		return o.WriteMetric(ctx, output.MetricRecord{Name: name, Type: output.MetricTypeGauge, Metadata: output.MetricPointMetadata{Resource: resource}})
	},
	"traces": func(ctx context.Context, o *OTLPGrpc, name string, resource map[string]any) error {
		return o.WriteTrace(ctx, output.TraceRecord{Name: name, Metadata: output.SpanMetadata{Resource: resource}})
	},
}

// eachWriter runs test once for each signal.
func eachWriter(t *testing.T, test func(t *testing.T, write func(ctx context.Context, o *OTLPGrpc, name string, resource map[string]any) error)) {
	t.Helper()
	for signal, write := range writers {
		t.Run(signal, func(t *testing.T) { test(t, write) })
	}
}

// outputTo returns an output with one worker, which sends to s when it has batchSize
// records or stops.
func outputTo(t testing.TB, s *sink, batchSize int) *OTLPGrpc {
	t.Helper()
	o, err := New(zap.NewNop(), WithHost("127.0.0.1"), WithPort(startServer(t, logSink{sink: s}, metricSink{sink: s}, traceSink{sink: s})),
		WithInsecure(true), WithWorkers(1), WithBatchTimeout(time.Hour), WithMaxExportBatchSize(batchSize))
	require.NoError(t, err)
	return o
}

// finish waits until the worker has every record, since one that has not started yet when
// the output stops sends nothing. Then it stops o, which sends the rest.
func finish(t testing.TB, o *OTLPGrpc) {
	t.Helper()
	require.Eventually(t, func() bool {
		return len(o.dataChan)+len(o.metricChan)+len(o.traceChan) == 0
	}, 30*time.Second, time.Millisecond)
	require.NoError(t, o.Stop(context.Background()))
}

// sent writes a record for each resource, named by its position, and returns the
// one request that they come in.
func sent(t *testing.T, write func(ctx context.Context, o *OTLPGrpc, name string, resource map[string]any) error, resources ...map[string]any) []entry {
	t.Helper()
	var s sink
	o := outputTo(t, &s, len(resources))
	for i, resource := range resources {
		require.NoError(t, write(context.Background(), o, strconv.Itoa(i), resource))
	}
	finish(t, o)
	require.Len(t, s.requests, 1)
	return s.requests[0]
}

// TestRecordsKeepTheirResource sends the records of several generators in one batch.
// There is one entry for each resource, in the order in which they first come.
func TestRecordsKeepTheirResource(t *testing.T) {
	web := map[string]any{"host.name": "web", "telemetry.source": "nginx", "host.ip": []string{"10.0.0.1", "10.0.0.2"}, "process.pid": int64(7)}
	db := map[string]any{"host.name": "db", "telemetry.source": "postgres", "service.name": "orders"}
	eachWriter(t, func(t *testing.T, write func(context.Context, *OTLPGrpc, string, map[string]any) error) {
		got := sent(t, write, web, db, maps.Clone(web), nil, db, web)
		require.Equal(t, []entry{
			{map[string]any{"host.name": "web", "telemetry.source": "nginx", "host.ip": []any{"10.0.0.1", "10.0.0.2"}, "process.pid": int64(7), "service.name": "blitz"}, []string{"0", "2", "5"}},
			{map[string]any{"host.name": "db", "telemetry.source": "postgres", "service.name": "orders"}, []string{"1", "4"}},
			{map[string]any{"service.name": "blitz"}, []string{"3"}},
		}, got)
	})
}

// TestFlowsKeepTheirResource sends flows, which go out as logs.
func TestFlowsKeepTheirResource(t *testing.T) {
	var s sink
	o := outputTo(t, &s, 10)
	flow := func(host string) embed.FlowRecord {
		return embed.FlowRecord{Metadata: embed.FlowRecordMetadata{Resource: map[string]any{"host.name": host}}}
	}
	require.NoError(t, o.ConsumeFlows(context.Background(), []embed.FlowRecord{flow("r1"), flow("r2"), flow("r1")}))
	finish(t, o)
	require.Equal(t, [][]entry{{
		{map[string]any{"host.name": "r1", "service.name": "blitz"}, []string{"", ""}},
		{map[string]any{"host.name": "r2", "service.name": "blitz"}, []string{""}},
	}}, s.requests)
}

// TestSameAndDifferentResources pins which resources share an entry: those that are
// the same on the wire.
func TestSameAndDifferentResources(t *testing.T) {
	x := func(v any) map[string]any { return map[string]any{"x": v} }
	for name, tc := range map[string]struct {
		a, b map[string]any
		same bool
	}{
		"int and int64":              {x(1), x(int64(1)), true},
		"int and text":               {x(1), x("1"), false},
		"int and double":             {x(1), x(1.0), false},
		"double and text":            {x(1.5), x("1.5"), false},
		"bool and text":              {x(true), x("true"), false},
		"true and false":             {x(true), x(false), false},
		"equal lists":                {x([]string{"a", "b"}), x([]string{"a", "b"}), true},
		"lists in another order":     {x([]string{"a", "b"}), x([]string{"b", "a"}), false},
		"lists cut in other places":  {x([]string{"ab", "c"}), x([]string{"a", "bc"}), false},
		"list and text":              {x([]string{"a"}), x("[a]"), false},
		"list of one and its member": {x([]string{"a"}), x("a"), false},
		"bytes and text":             {x([]byte("a")), x("a"), false},
		"what is sent as text":       {x(time.Second), x("1s"), true},
		"another key":                {map[string]any{"a": "1"}, map[string]any{"b": "1"}, false},
		"key and value cut elsewhere": {
			map[string]any{"a": "bc"}, map[string]any{"ab": "c"}, false,
		},
		"one more attribute":        {map[string]any{"a": "1"}, map[string]any{"a": "1", "b": ""}, false},
		"none and the default name": {nil, map[string]any{"service.name": "blitz"}, true},
		"no value and no attribute": {x(nil), map[string]any{}, true},
		"a name without a value":    {map[string]any{"service.name": nil}, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			got := sent(t, writers["logs"], tc.a, tc.b)
			require.Len(t, got, map[bool]int{true: 1, false: 2}[tc.same])
			for _, e := range got {
				require.Equal(t, "blitz", e.Resource["service.name"])
			}
		})
	}
}

// TestLogRecordsCarryTheirAttributes pins that a log record has the attributes that its
// generator gave it, and no others.
func TestLogRecordsCarryTheirAttributes(t *testing.T) {
	var s sink
	o := outputTo(t, &s, 2)
	want := map[string]any{"environment": "staging", "count": 3, "ratio": 0.5, "ok": true, "list": []string{"a", "b"}, "none": nil}
	for _, attrs := range []map[string]any{want, nil} {
		require.NoError(t, o.WriteLog(context.Background(), output.LogRecord{Message: "m", Metadata: output.LogRecordMetadata{Attributes: attrs}}))
	}
	finish(t, o)
	require.Len(t, s.logs, 2)
	require.Equal(t, map[string]any{"environment": "staging", "count": int64(3), "ratio": 0.5, "ok": true, "list": []any{"a", "b"}},
		plain(&resourcepb.Resource{Attributes: s.logs[0].GetAttributes()}))
	require.Empty(t, s.logs[1].GetAttributes())
}

// TestAMixedBatchCountsItsRecords pins that a batch is full by its records, not by its
// resources, and that all its records have one result.
func TestAMixedBatchCountsItsRecords(t *testing.T) {
	for name, tc := range map[string]struct {
		sink      *sink
		delivered bool
	}{
		"accepted":        {&sink{}, true},
		"failed":          {&sink{err: errors.New("unavailable")}, false},
		"partial success": {&sink{rejected: 1}, false},
	} {
		t.Run(name, func(t *testing.T) {
			eachWriter(t, func(t *testing.T, write func(context.Context, *OTLPGrpc, string, map[string]any) error) {
				s := &sink{err: tc.sink.err, rejected: tc.sink.rejected}
				o := outputTo(t, s, 4)
				defer func() { _ = o.Stop(context.Background()) }()
				var permits []count.Permit
				for i := range 4 {
					ctx, p := counttest.Held(t)
					require.NoError(t, write(ctx, o, strconv.Itoa(i), map[string]any{"host.name": strconv.Itoa(i % 3)}))
					p.Commit()
					permits = append(permits, p)
				}
				for _, p := range permits {
					requireSettled(t, p, tc.delivered)
				}
				s.mu.Lock()
				defer s.mu.Unlock()
				require.Len(t, s.requests, 1, "the fourth record fills the batch")
				require.Len(t, s.requests[0], 3)
			})
		})
	}
}

// TestManyResources sends more resources in one batch than the output remembers. Each
// still has one entry only.
func TestManyResources(t *testing.T) {
	const hosts = 5000
	var resources []map[string]any
	for i := range 2 * hosts {
		resources = append(resources, map[string]any{"host.name": strconv.Itoa(i % hosts)})
	}
	got := sent(t, writers["logs"], resources...)
	require.Len(t, got, hosts)
	for i, e := range got {
		require.Equal(t, strconv.Itoa(i), e.Resource["host.name"])
		require.Equal(t, []string{strconv.Itoa(i), strconv.Itoa(i + hosts)}, e.Records)
	}
}

// TestWorkersShareAResource writes with one map from several goroutines, as the workers
// of a generator do. The race detector sees a write to it.
func TestWorkersShareAResource(t *testing.T) {
	shared := map[string]any{"host.name": "h", "host.ip": []string{"10.0.0.1"}}
	attrs := map[string]any{"a": "b"}
	before := maps.Clone(shared)
	var s sink
	o := outputTo(t, &s, 50)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				_ = o.WriteLog(context.Background(), output.LogRecord{Message: "m", Metadata: output.LogRecordMetadata{Resource: shared, Attributes: attrs}})
			}
		})
	}
	wg.Wait()
	finish(t, o)
	require.Equal(t, before, shared)
	require.Len(t, s.logs, 400)
	for _, request := range s.requests {
		require.Len(t, request, 1)
	}
}

// TestTheResourceIsThatOfTheWrite changes a map between two writes. The first record
// keeps what the map said when it was written.
func TestTheResourceIsThatOfTheWrite(t *testing.T) {
	eachWriter(t, func(t *testing.T, write func(context.Context, *OTLPGrpc, string, map[string]any) error) {
		var s sink
		o := outputTo(t, &s, 2)
		list := []string{"10.0.0.1"}
		resource := map[string]any{"host.name": "old", "host.ip": list}
		require.NoError(t, write(context.Background(), o, "0", resource))
		resource["host.name"], list[0] = "new", "10.0.0.2"
		require.NoError(t, write(context.Background(), o, "1", resource))
		finish(t, o)
		require.Equal(t, [][]entry{{
			{map[string]any{"host.name": "old", "host.ip": []any{"10.0.0.1"}, "service.name": "blitz"}, []string{"0"}},
			{map[string]any{"host.name": "new", "host.ip": []any{"10.0.0.2"}, "service.name": "blitz"}, []string{"1"}},
		}}, s.requests)
	})
}

// benchmarkResources returns resources as a simulated host has them.
func benchmarkResources(n int) []map[string]any {
	var resources []map[string]any
	for i := range n {
		resources = append(resources, map[string]any{
			"host.name": "app-" + strconv.Itoa(i), "host.id": "6b3a2f1e-1122-3344-5566-778899aabbcc", "host.arch": "amd64",
			"os.type": "linux", "os.name": "Rocky Linux", "os.version": "9.5", "os.build_id": "5.14.0-503", "os.description": "Rocky Linux 9.5 (Blue Onyx)",
			"deployment.environment.name": "production", "telemetry.source": "nginx",
			"host.ip": []string{"10.10.1.20", "fe80::1"}, "host.mac": []string{"00:1a:2b:3c:4d:5e"},
		})
	}
	return resources
}

// BenchmarkExport writes and sends batches of 512 log records. One operation is one batch.
func BenchmarkExport(b *testing.B) {
	for _, n := range []int{1, 100} {
		b.Run(fmt.Sprintf("resources=%d", n), func(b *testing.B) {
			resources := benchmarkResources(n)
			o, err := New(zap.NewNop(), WithHost("127.0.0.1"), WithPort(startServer(b, okLogsServer{}, okMetricsServer{}, okTraceServer{})),
				WithInsecure(true), WithWorkers(1), WithBatchTimeout(time.Hour), WithMaxExportBatchSize(512))
			require.NoError(b, err)
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N * 512 {
				_ = o.WriteLog(context.Background(), output.LogRecord{
					Message:  "10.0.0.1 - - [01/Jan/2026:00:00:00 +0000] \"GET / HTTP/1.1\" 200 1234",
					Metadata: output.LogRecordMetadata{Severity: "INFO", Resource: resources[i%n]},
				})
			}
			finish(b, o)
		})
	}
}

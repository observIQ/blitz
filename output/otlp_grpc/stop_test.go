package otlpgrpc

import (
	"context"
	"crypto/tls"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/internal/stoptest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// The services of a collector that answers a request once wait returns. The server has the
// deadline of its client and can see it pass first, so it must not answer with success then.
type (
	slowLogs struct {
		okLogsServer
		wait func(context.Context)
	}
	slowMetrics struct {
		okMetricsServer
		wait func(context.Context)
	}
	slowTraces struct {
		okTraceServer
		wait func(context.Context)
	}
)

func (s slowLogs) Export(ctx context.Context, r *collectorlogs.ExportLogsServiceRequest) (*collectorlogs.ExportLogsServiceResponse, error) {
	s.wait(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.okLogsServer.Export(ctx, r)
}

func (s slowMetrics) Export(ctx context.Context, r *collectormetrics.ExportMetricsServiceRequest) (*collectormetrics.ExportMetricsServiceResponse, error) {
	s.wait(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.okMetricsServer.Export(ctx, r)
}

func (s slowTraces) Export(ctx context.Context, r *collectortrace.ExportTraceServiceRequest) (*collectortrace.ExportTraceServiceResponse, error) {
	s.wait(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.okTraceServer.Export(ctx, r)
}

// slowServer starts a collector that calls wait before each answer, and returns its port.
func slowServer(t *testing.T, wait func(context.Context)) string {
	t.Helper()
	return startServer(t, slowLogs{wait: wait}, slowMetrics{wait: wait}, slowTraces{wait: wait})
}

// writes has a write for each signal.
var writes = map[string]func(context.Context, *OTLPGrpc) error{
	"logs": func(ctx context.Context, o *OTLPGrpc) error { return o.WriteLog(ctx, output.LogRecord{Message: "x"}) },
	"metrics": func(ctx context.Context, o *OTLPGrpc) error {
		return o.WriteMetric(ctx, output.MetricRecord{Name: "m"})
	},
	"traces": func(ctx context.Context, o *OTLPGrpc) error { return o.WriteTrace(ctx, output.TraceRecord{Name: "s"}) },
	"flows":  func(ctx context.Context, o *OTLPGrpc) error { return o.ConsumeFlows(ctx, []embed.FlowRecord{{}}) },
}

func eachSignal(t *testing.T, check func(t *testing.T, o stoptest.Output, release func())) {
	for signal, write := range writes {
		t.Run(signal, func(t *testing.T) {
			answer := make(chan struct{})
			port := slowServer(t, func(context.Context) { <-answer })
			o, err := New(zap.NewNop(), WithHost("127.0.0.1"), WithPort(port), WithWorkers(1), WithMaxExportBatchSize(1))
			require.NoError(t, err)
			check(t, stoptest.Output{Stop: o.Stop, Write: func(ctx context.Context) error { return write(ctx, o) }}, func() { close(answer) })
		})
	}
}

func TestStopWhileOthersWrite(t *testing.T) {
	eachSignal(t, func(t *testing.T, o stoptest.Output, release func()) {
		release()
		stoptest.Busy(t, o)
	})
}

func TestStopWithAFullQueue(t *testing.T) {
	eachSignal(t, func(t *testing.T, o stoptest.Output, release func()) {
		stoptest.Full(t, o, DefaultOTLPGrpcChannelSize+1, release) // the worker has one
	})
}

// brief is how long a Stop has that cannot send its records. The limit of a request is an
// hour in these tests, so only the context of Stop can end one.
const brief = 200 * time.Millisecond

// patient returns an output with one worker, whose requests have an hour.
func patient(t *testing.T, port string, opts ...OTLPGrpcOption) *OTLPGrpc {
	t.Helper()
	o, err := New(zap.NewNop(), append([]OTLPGrpcOption{WithHost("127.0.0.1"), WithPort(port), WithWorkers(1),
		WithMaxExportBatchSize(1), WithRequestTimeout(time.Hour)}, opts...)...)
	require.NoError(t, err)
	return o
}

// writeCounted writes one record, and returns its permit.
func writeCounted(t *testing.T, o *OTLPGrpc, write func(context.Context, *OTLPGrpc) error) count.Permit {
	t.Helper()
	ctx, p := counttest.Held(t)
	require.NoError(t, write(ctx, o))
	p.Commit()
	return p
}

// stop stops an output, and fails the test if that hangs. The limit is far above brief,
// and below the 20 seconds after which gRPC gives up on a connection by itself.
func stop(ctx context.Context, t *testing.T, o *OTLPGrpc) {
	t.Helper()
	stopped := make(chan error, 1)
	go func() { stopped <- o.Stop(ctx) }()
	select {
	case err := <-stopped:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "Stop goes on although its context has ended")
	}
}

func stopBriefly(t *testing.T, o *OTLPGrpc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), brief)
	defer cancel()
	stop(ctx, t, o)
}

// TestStopEndsARunningExport stops an output whose server never answers.
func TestStopEndsARunningExport(t *testing.T) {
	for signal, write := range writes {
		for name, records := range map[string]int{"one record": 1, "full queue": 1 + DefaultOTLPGrpcChannelSize} {
			t.Run(signal+", "+name, func(t *testing.T) {
				var requests atomic.Int64
				o := patient(t, slowServer(t, func(ctx context.Context) {
					requests.Add(1)
					<-ctx.Done()
				}))
				permits := []count.Permit{writeCounted(t, o, write)}
				require.Eventually(t, func() bool { return requests.Load() == 1 }, 5*time.Second, time.Millisecond)
				for len(permits) < records {
					permits = append(permits, writeCounted(t, o, write))
				}
				stopBriefly(t, o)
				for _, p := range permits {
					requireSettled(t, p, false)
				}
				require.EqualValues(t, 1, requests.Load(), "an export began after the context of Stop had ended")
			})
		}
	}
}

// TestStopBeginsNoFurtherExport stops an output that has a partial batch of each signal.
func TestStopBeginsNoFurtherExport(t *testing.T) {
	var requests atomic.Int64
	o := patient(t, slowServer(t, func(ctx context.Context) {
		requests.Add(1)
		<-ctx.Done()
	}), WithMaxExportBatchSize(100), WithBatchTimeout(time.Hour))
	permits := writeHeld(t, o)
	require.Eventually(t, func() bool {
		return len(o.dataChan)+len(o.metricChan)+len(o.traceChan) == 0
	}, 5*time.Second, time.Millisecond, "the worker batched every record")
	stopBriefly(t, o)
	for _, p := range permits {
		requireSettled(t, p, false)
	}
	require.EqualValues(t, 1, requests.Load(), "an export began after the context of Stop had ended")
}

// TestStopEndsAConnect stops an output while it connects to a server that says nothing.
func TestStopEndsAConnect(t *testing.T) {
	for name, opts := range map[string][]OTLPGrpcOption{
		"plain": nil,
		"TLS":   {WithInsecure(false), WithTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12})},
	} {
		t.Run(name, func(t *testing.T) {
			address, accepted := stoptest.Silent(t)
			_, port, err := net.SplitHostPort(address)
			require.NoError(t, err)
			o := patient(t, port, opts...)
			p := writeCounted(t, o, writes["logs"])
			stoptest.Accept(t, accepted)
			stopBriefly(t, o)
			requireSettled(t, p, false)
		})
	}
}

// TestStopWaitsForASlowServer stops an output with records in its queue. What the server
// answers before the context of Stop ends is delivered, and the rest is not.
func TestStopWaitsForASlowServer(t *testing.T) {
	const records = 10
	for signal, write := range writes {
		for name, answers := range map[string]int{"enough time": records, "too little time": 3} {
			t.Run(signal+", "+name, func(t *testing.T) {
				answer := make(chan struct{})
				var requests atomic.Int64
				o := patient(t, slowServer(t, func(ctx context.Context) {
					requests.Add(1)
					select {
					case <-answer:
					case <-ctx.Done():
					}
				}))
				var permits []count.Permit
				for range records {
					permits = append(permits, writeCounted(t, o, write))
				}
				require.Eventually(t, func() bool { return requests.Load() == 1 }, 5*time.Second, time.Millisecond)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go func() {
					<-o.ctx.Done() // Stop has begun.
					for range answers {
						answer <- struct{}{}
					}
					if answers < records {
						<-permits[answers-1].Settled()
						cancel()
					}
				}()
				stop(ctx, t, o)
				for i, p := range permits {
					requireSettled(t, p, i < answers)
				}
			})
		}
	}
}

// TestStopBeforeTheWorkersRun stops an output whose workers get to run only once Stop
// waits for them, as can happen right after New.
func TestStopBeforeTheWorkersRun(t *testing.T) {
	for signal, write := range writes {
		for name, records := range map[string]int{"nothing queued": 0, "records queued": 10} {
			t.Run(signal+", "+name, func(t *testing.T) {
				var requests atomic.Int64
				port := slowServer(t, func(context.Context) { requests.Add(1) })
				core, logs := observer.New(zapcore.InfoLevel)
				var o *OTLPGrpc
				late := false
				logger := zap.New(core, zap.Hooks(func(e zapcore.Entry) error {
					if e.Message == "Stopping worker manager" && !late {
						late = true
						o.workerManager.Stop() // Without workers it only ends their context.
						o.workerManager.Start()
					}
					return nil
				}))
				o, err := newIdle(logger, WithHost("127.0.0.1"), WithPort(port), WithWorkers(2), WithMaxExportBatchSize(3))
				require.NoError(t, err)
				var permits []count.Permit
				for range records {
					permits = append(permits, writeCounted(t, o, write))
				}
				stop(context.Background(), t, o)
				require.True(t, late)
				for _, p := range permits {
					requireSettled(t, p, true)
				}
				if records == 0 {
					require.Zero(t, requests.Load())
				}
				require.Zero(t, logs.Filter(func(e observer.LoggedEntry) bool { return e.Level > zapcore.InfoLevel }).Len())
			})
		}
	}
}

// TestARequestKeepsItsLimit checks that an export also ends without Stop.
func TestARequestKeepsItsLimit(t *testing.T) {
	for signal, write := range writes {
		t.Run(signal, func(t *testing.T) {
			o := patient(t, slowServer(t, func(ctx context.Context) { <-ctx.Done() }), WithRequestTimeout(brief))
			requireSettled(t, writeCounted(t, o, write), false)
			require.NoError(t, o.Stop(context.Background()))
		})
	}
}

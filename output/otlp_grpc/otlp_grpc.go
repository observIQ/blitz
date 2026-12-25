package otlpgrpc

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/otlptext"
	"github.com/observiq/blitz/internal/workermanager"
	"github.com/observiq/blitz/output"
	"github.com/observiq/blitz/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

const (
	// DefaultOTLPGrpcChannelSize is the default size of the data channel
	DefaultOTLPGrpcChannelSize = 100

	// DefaultOTLPGrpcWorkers is the default number of worker goroutines
	DefaultOTLPGrpcWorkers = 1

	// DefaultOTLPGrpcHost is the default host for OTLP gRPC connections
	DefaultOTLPGrpcHost = "localhost"

	// DefaultOTLPGrpcPort is the default port for OTLP gRPC connections
	DefaultOTLPGrpcPort = "4317"

	// DefaultOTLPGrpcBatchTimeout is the default timeout for batching log records
	DefaultOTLPGrpcBatchTimeout = 5 * time.Second

	// DefaultOTLPGrpcMaxQueueSize is the default maximum queue size for batching
	DefaultOTLPGrpcMaxQueueSize = 2048

	// DefaultOTLPGrpcMaxExportBatchSize is the default maximum batch size for export
	DefaultOTLPGrpcMaxExportBatchSize = 512

	// DefaultOTLPGrpcStopTimeout is the default timeout for graceful shutdown
	DefaultOTLPGrpcStopTimeout = 30 * time.Second

	// DefaultOTLPGrpcRequestTimeout is the default timeout for each gRPC export call
	DefaultOTLPGrpcRequestTimeout = 10 * time.Second
)

// OTLPGrpcOption is a functional option for configuring OTLP gRPC output
type OTLPGrpcOption func(*OTLPGrpcConfig) error

// OTLPGrpcConfig holds configuration for OTLP gRPC output
type OTLPGrpcConfig struct {
	host               string
	port               string
	workers            int
	batchTimeout       time.Duration
	requestTimeout     time.Duration
	maxQueueSize       int
	maxExportBatchSize int
	insecure           bool
	tlsConfig          *tls.Config
	dialer             grpc.DialOption // for tests, nil for the usual one
	tel                embed.TelemetrySettings
}

// WithHost sets the host for OTLP gRPC connections
func WithHost(host string) OTLPGrpcOption {
	return func(cfg *OTLPGrpcConfig) error {
		cfg.host = host
		return nil
	}
}

// WithPort sets the port for OTLP gRPC connections
func WithPort(port string) OTLPGrpcOption {
	return func(cfg *OTLPGrpcConfig) error {
		cfg.port = port
		return nil
	}
}

// WithWorkers sets the number of worker goroutines
func WithWorkers(workers int) OTLPGrpcOption {
	return func(cfg *OTLPGrpcConfig) error {
		cfg.workers = workers
		return nil
	}
}

// WithBatchTimeout sets the timeout for batching log records
func WithBatchTimeout(timeout time.Duration) OTLPGrpcOption {
	return func(cfg *OTLPGrpcConfig) error {
		cfg.batchTimeout = timeout
		return nil
	}
}

// WithRequestTimeout sets the timeout for each individual gRPC export call
func WithRequestTimeout(timeout time.Duration) OTLPGrpcOption {
	return func(cfg *OTLPGrpcConfig) error {
		cfg.requestTimeout = timeout
		return nil
	}
}

// WithMaxQueueSize sets the maximum queue size for batching
func WithMaxQueueSize(size int) OTLPGrpcOption {
	return func(cfg *OTLPGrpcConfig) error {
		cfg.maxQueueSize = size
		return nil
	}
}

// WithMaxExportBatchSize sets the maximum batch size for export
func WithMaxExportBatchSize(size int) OTLPGrpcOption {
	return func(cfg *OTLPGrpcConfig) error {
		cfg.maxExportBatchSize = size
		return nil
	}
}

// WithInsecure sets whether to send plain text even with a TLS configuration.
// It is off by default.
func WithInsecure(insecure bool) OTLPGrpcOption {
	return func(cfg *OTLPGrpcConfig) error {
		cfg.insecure = insecure
		return nil
	}
}

// WithTLSConfig sets the TLS configuration, which turns TLS on. Without one the
// output sends plain text.
func WithTLSConfig(tlsConfig *tls.Config) OTLPGrpcOption {
	return func(cfg *OTLPGrpcConfig) error {
		cfg.tlsConfig = tlsConfig
		return nil
	}
}

// WithTelemetry sets the OTel providers blitz routes its self-telemetry through.
func WithTelemetry(tel embed.TelemetrySettings) OTLPGrpcOption {
	return func(cfg *OTLPGrpcConfig) error {
		cfg.tel = tel
		return nil
	}
}

// outputType is the output_type attribute value for OTLP gRPC metrics.
const outputType = "otlp-grpc"

// OTLPGrpc implements the Output interface for OTLP gRPC connections
type OTLPGrpc struct {
	logger        *zap.Logger
	tel           embed.TelemetrySettings
	host          string
	port          string
	workers       int
	insecure      bool
	tlsConfig     *tls.Config
	dialer        grpc.DialOption
	dataChan      chan queued[*logspb.LogRecord]
	metricChan    chan queued[*metricspb.Metric]
	traceChan     chan queued[*tracepb.Span]
	ctx           context.Context
	cancel        context.CancelFunc
	workerManager *workermanager.WorkerManager
	metrics       *output.Metrics
	resources     resources
	probe         capacity.Probe

	// exports is the parent context of every export. It outlives ctx, so that the workers
	// can send the rest after Stop has begun, and endExports ends it with the context of Stop.
	exports    context.Context
	endExports context.CancelFunc

	// Configuration
	batchTimeout       time.Duration
	requestTimeout     time.Duration
	maxQueueSize       int
	maxExportBatchSize int

	// sending is held for reading by each send on the channels, and for writing to close
	// them. A send gives up as soon as Stop cancels ctx, so it does not hold up Stop.
	sending sync.RWMutex
}

// New creates a new OTLP gRPC output instance using functional options
func New(logger *zap.Logger, opts ...OTLPGrpcOption) (*OTLPGrpc, error) {
	otlp, err := newIdle(logger, opts...)
	if err != nil {
		return nil, err
	}
	otlp.workerManager.Start()
	return otlp, nil
}

// newIdle returns an output whose workers have not started.
func newIdle(logger *zap.Logger, opts ...OTLPGrpcOption) (*OTLPGrpc, error) {
	if logger == nil {
		return nil, fmt.Errorf("logger cannot be nil")
	}

	// Initialize config with defaults
	cfg := &OTLPGrpcConfig{
		host:               DefaultOTLPGrpcHost,
		port:               DefaultOTLPGrpcPort,
		workers:            DefaultOTLPGrpcWorkers,
		batchTimeout:       DefaultOTLPGrpcBatchTimeout,
		requestTimeout:     DefaultOTLPGrpcRequestTimeout,
		maxQueueSize:       DefaultOTLPGrpcMaxQueueSize,
		maxExportBatchSize: DefaultOTLPGrpcMaxExportBatchSize,
	}

	// Apply options
	for _, opt := range opts {
		if err := opt(cfg); err != nil {
			return nil, fmt.Errorf("apply option: %w", err)
		}
	}

	// Validate config
	if cfg.host == "" {
		return nil, fmt.Errorf("host cannot be empty")
	}
	if cfg.port == "" {
		return nil, fmt.Errorf("port cannot be empty")
	}
	if cfg.workers <= 0 {
		cfg.workers = DefaultOTLPGrpcWorkers
	}
	if cfg.maxQueueSize <= 0 {
		cfg.maxQueueSize = DefaultOTLPGrpcMaxQueueSize
	}
	if cfg.maxExportBatchSize <= 0 {
		cfg.maxExportBatchSize = DefaultOTLPGrpcMaxExportBatchSize
	}
	if cfg.batchTimeout <= 0 {
		cfg.batchTimeout = DefaultOTLPGrpcBatchTimeout
	}
	if cfg.requestTimeout <= 0 {
		cfg.requestTimeout = DefaultOTLPGrpcRequestTimeout
	}

	ctx, cancel := context.WithCancel(context.Background())

	m, err := output.NewMetrics(cfg.tel.MeterProvider)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("build output metrics: %w", err)
	}

	exports, endExports := context.WithCancel(context.Background())
	otlp := &OTLPGrpc{
		logger:             logger.Named("output-otlp-grpc"),
		host:               cfg.host,
		tel:                cfg.tel,
		port:               cfg.port,
		workers:            cfg.workers,
		insecure:           cfg.insecure,
		tlsConfig:          cfg.tlsConfig,
		dialer:             cfg.dialer,
		dataChan:           make(chan queued[*logspb.LogRecord], DefaultOTLPGrpcChannelSize),
		metricChan:         make(chan queued[*metricspb.Metric], DefaultOTLPGrpcChannelSize),
		traceChan:          make(chan queued[*tracepb.Span], DefaultOTLPGrpcChannelSize),
		ctx:                ctx,
		cancel:             cancel,
		exports:            exports,
		endExports:         endExports,
		batchTimeout:       cfg.batchTimeout,
		requestTimeout:     cfg.requestTimeout,
		maxQueueSize:       cfg.maxQueueSize,
		maxExportBatchSize: cfg.maxExportBatchSize,
		metrics:            m,
	}

	otlp.logger.Info("Starting OTLP gRPC output",
		zap.String("host", otlp.host),
		zap.String("port", otlp.port),
		zap.Int("workers", otlp.workers),
		zap.Int("channel_size", DefaultOTLPGrpcChannelSize),
		zap.Duration("batch_timeout", otlp.batchTimeout),
		zap.Duration("request_timeout", otlp.requestTimeout),
		zap.Int("max_queue_size", otlp.maxQueueSize),
		zap.Int("max_export_batch_size", otlp.maxExportBatchSize),
		zap.Bool("tls_enabled", cfg.tlsConfig != nil && !cfg.insecure),
	)

	// Register observable metrics (queue_size)
	if err := otlp.metrics.InitObservable(otlp); err != nil {
		cancel()
		endExports()
		return nil, fmt.Errorf("init observable metrics: %w", err)
	}

	// Create worker manager
	otlp.workerManager = workermanager.NewWorkerManager(otlp.logger, cfg.workers, otlp.otlpWorker)

	// Record initial active workers count
	otlp.metrics.BlitzOutputActiveWorkersGauge.Record(context.Background(), int64(cfg.workers), outputType)

	return otlp, nil
}

// ObserveBlitzOutputQueueSize implements the output.ObservableCallbacks interface
func (o *OTLPGrpc) ObserveBlitzOutputQueueSize(_ context.Context, observer metric.Int64Observer) error {
	observer.Observe(int64(len(o.dataChan)))
	return nil
}

// WriteLog sends data to the OTLP gRPC output channel for processing by workers.
// Once Stop has begun, it returns an error.
// If the provided context is done, WriteLog will return immediately
// even if the data is not written to the channel.
func (o *OTLPGrpc) WriteLog(ctx context.Context, data output.LogRecord) error {
	// Build OTLP log record before batching
	timestamp := time.Now()
	severityText := "INFO"
	severityNumber := logspb.SeverityNumber_SEVERITY_NUMBER_INFO

	var body *commonpb.AnyValue
	if data.ParseFunc != nil {
		parsed, err := data.ParseFunc(data.Message)
		if err != nil {
			o.logger.Warn("ParseFunc error; using raw message", zap.Error(err))
			body = otlptext.Value(data.Message)
		} else {
			body = o.convertMapToAnyValue(parsed)
			if body == nil {
				o.logger.Warn("ParseFunc returned unsupported map; using raw message")
				body = otlptext.Value(data.Message)
			}
		}

	} else {
		body = otlptext.Value(data.Message)
	}

	if !data.Metadata.Timestamp.IsZero() {
		timestamp = data.Metadata.Timestamp
	}

	if data.Metadata.Severity != "" {
		severityText = data.Metadata.Severity
	}

	if severityText != "" {
		severityNumber = o.mapSeverityNumber(severityText)
	}

	record := &logspb.LogRecord{
		TimeUnixNano:         output.TimeToUnixNanoUint64(timestamp),
		ObservedTimeUnixNano: output.TimeToUnixNanoUint64(time.Now()),
		SeverityNumber:       severityNumber,
		SeverityText:         otlptext.Valid(severityText),
		Body:                 body,
		Attributes:           anyMapToKeyValues(data.Metadata.Attributes),
	}

	return enqueue(ctx, o, o.dataChan, record, o.resources.of(data.Metadata.Resource), "logs", "data")
}

// enqueue puts v, a record of res, on queue, one of o's channels. It waits for room until
// ctx ends or Stop begins. The error calls v what.
func enqueue[T any](ctx context.Context, o *OTLPGrpc, queue chan<- queued[T], v T, res *resource, signal, what string) error {
	item := hold(ctx, v, res)
	if err := send(ctx, o, queue, item, what); err != nil {
		return item.fail(err)
	}
	o.metrics.BlitzOutputEntriesReceivedCounter.Add(ctx, 1, outputType, signal)
	return nil
}

// send waits for room in queue. The caller settles an item that is refused, without the
// lock, since that runs code of others.
func send[T any](ctx context.Context, o *OTLPGrpc, queue chan<- queued[T], item queued[T], what string) error {
	o.sending.RLock()
	defer o.sending.RUnlock()
	if o.ctx.Err() != nil {
		return errStopping
	}
	select {
	case queue <- item:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("context cancelled while waiting to write %s: %w", what, ctx.Err())
	case <-o.ctx.Done():
		return errStopping
	}
}

// errStopping refuses a record once Stop has begun.
var errStopping = errors.New("OTLP gRPC output is shutting down")

// queued is one record waiting for a worker, with its resource and the settle
// function for its count permit; sent is nil for a record a count run does not
// track.
type queued[T any] struct {
	v        T
	resource *resource
	sent     func(error)
}

func hold[T any](ctx context.Context, v T, res *resource) queued[T] {
	q := queued[T]{v: v, resource: res}
	if count.Counted(ctx) {
		q.sent = count.Hold(ctx)
	}
	return q
}

// fail settles the record as unsent and returns err.
func (q queued[T]) fail(err error) error {
	if q.sent != nil {
		q.sent(err)
	}
	return err
}

// errStopped settles records a worker or Stop leaves unsent.
var errStopped = errors.New("OTLP gRPC output stopped before the record was exported")

// failQueued settles every record left in the closed channels as unsent.
func (o *OTLPGrpc) failQueued() {
	for item := range o.dataChan {
		_ = item.fail(errStopped)
	}
	for item := range o.metricChan {
		_ = item.fail(errStopped)
	}
	for item := range o.traceChan {
		_ = item.fail(errStopped)
	}
}

// Stop refuses further records, lets the workers send what is still queued, and closes the
// connections. Stop shall not be called more than once.
// Until ctx ends, each worker finishes its running export and then drains the queues, also
// one that has not run before. One whose export fails, or that waits to start again, sends
// nothing more. When ctx ends, running exports are cancelled and no further one begins.
// Every record that is left then settles as not delivered, although the server may still
// have got those of a cancelled export. After that, only closing a connection can take
// time, at most about 5 seconds if the server no longer reads from it.
func (o *OTLPGrpc) Stop(ctx context.Context) error {
	o.logger.Info("Stopping OTLP gRPC output")
	defer context.AfterFunc(ctx, o.endExports)()

	// Record zero active workers
	o.metrics.BlitzOutputActiveWorkersGauge.Record(ctx, 0, outputType)

	// Refuse further writes, and signal the workers to stop.
	o.cancel()

	// Close the channels once no write sends any more, so that the workers
	// can drain them to the end.
	o.sending.Lock()
	close(o.dataChan)
	close(o.metricChan)
	close(o.traceChan)
	o.sending.Unlock()

	// Stop the worker manager
	o.workerManager.Stop()

	// Workers drain the channels at shutdown, but one that exits
	// on a failed send leaves the rest queued.
	o.failQueued()

	o.logger.Info("OTLP gRPC output stopped successfully")
	return nil
}

// otlpWorker processes OTLP gRPC data from the channel and sends it to the configured host and port.
// This function is designed to work with the worker manager, which handles automatic restart
// with exponential backoff when the worker exits due to connection failures or errors.
// The worker should return immediately on any failure - the worker manager will handle
// reconnection attempts with appropriate backoff delays.
func (o *OTLPGrpc) otlpWorker(id int) {
	o.logger.Info("Starting OTLP gRPC worker", zap.Int("worker_id", id))

	conn, err := o.connect()
	if err != nil {
		o.logger.Error("Failed to establish initial OTLP gRPC connection",
			zap.Int("worker_id", id),
			zap.Error(err))
		return
	}
	defer conn.Close()

	logsClient := collectorlogs.NewLogsServiceClient(conn)
	metricsClient := collectormetrics.NewMetricsServiceClient(conn)
	traceClient := collectortrace.NewTraceServiceClient(conn)

	logBatch := newLogBatch(o.maxExportBatchSize, o.batchTimeout)
	mBatch := newMetricBatch(o.maxExportBatchSize, o.batchTimeout)
	tBatch := newTraceBatch(o.maxExportBatchSize, o.batchTimeout)

	// Whatever is still batched when the worker exits was never exported;
	// a send settles its batch, so these are only the unsent records.
	defer func() {
		logBatch.fail(errStopped)
		mBatch.fail(errStopped)
		tBatch.fail(errStopped)
	}()

	for {
		select {
		case rec, ok := <-o.dataChan:
			if !ok {
				o.logger.Info("OTLP gRPC worker exiting - channel closed", zap.Int("worker_id", id))
				o.shutdown(logsClient, metricsClient, traceClient, logBatch, mBatch, tBatch, id)
				return
			}
			logBatch.add(rec.v, rec.resource, rec.sent)
			if logBatch.isFull() {
				if err := o.sendBatch(logsClient, logBatch); err != nil {
					o.logger.Error("Failed to send log batch", zap.Int("worker_id", id), zap.Error(err))
					return
				}
				logBatch = newLogBatch(o.maxExportBatchSize, o.batchTimeout)
			}

		case rec, ok := <-o.metricChan:
			if !ok {
				o.shutdown(logsClient, metricsClient, traceClient, logBatch, mBatch, tBatch, id)
				return
			}
			mBatch.add(rec.v, rec.resource, rec.sent)
			if mBatch.isFull() {
				if err := o.sendMetricBatch(metricsClient, mBatch); err != nil {
					o.logger.Error("Failed to send metric batch", zap.Int("worker_id", id), zap.Error(err))
					return
				}
				mBatch = newMetricBatch(o.maxExportBatchSize, o.batchTimeout)
			}

		case rec, ok := <-o.traceChan:
			if !ok {
				o.shutdown(logsClient, metricsClient, traceClient, logBatch, mBatch, tBatch, id)
				return
			}
			tBatch.add(rec.v, rec.resource, rec.sent)
			if tBatch.isFull() {
				if err := o.sendTraceBatch(traceClient, tBatch); err != nil {
					o.logger.Error("Failed to send trace batch", zap.Int("worker_id", id), zap.Error(err))
					return
				}
				tBatch = newTraceBatch(o.maxExportBatchSize, o.batchTimeout)
			}

		// Each signal times out on its own timer, so steady traffic on one
		// signal never holds back another's partial batch.
		case <-logBatch.timer.C:
			if err := o.sendBatch(logsClient, logBatch); err != nil {
				o.logger.Error("Failed to send log batch", zap.Int("worker_id", id), zap.Error(err))
				return
			}
			logBatch = newLogBatch(o.maxExportBatchSize, o.batchTimeout)

		case <-mBatch.timer.C:
			if err := o.sendMetricBatch(metricsClient, mBatch); err != nil {
				o.logger.Error("Failed to send metric batch", zap.Int("worker_id", id), zap.Error(err))
				return
			}
			mBatch = newMetricBatch(o.maxExportBatchSize, o.batchTimeout)

		case <-tBatch.timer.C:
			if err := o.sendTraceBatch(traceClient, tBatch); err != nil {
				o.logger.Error("Failed to send trace batch", zap.Int("worker_id", id), zap.Error(err))
				return
			}
			tBatch = newTraceBatch(o.maxExportBatchSize, o.batchTimeout)

		case <-o.ctx.Done():
			o.logger.Info("OTLP gRPC worker exiting - context cancelled", zap.Int("worker_id", id))
			o.shutdown(logsClient, metricsClient, traceClient, logBatch, mBatch, tBatch, id)
			return
		}
	}
}

// shutdown moves every record still queued into the batches, sending each
// batch that fills, then sends the partial batches. Stop closes the channels
// right after it cancels the context, so the drains end. A failed send stops the
// drain; the worker's deferred fail and Stop's failQueued settle the rest.
func (o *OTLPGrpc) shutdown(
	logsClient collectorlogs.LogsServiceClient,
	metricsClient collectormetrics.MetricsServiceClient,
	traceClient collectortrace.TraceServiceClient,
	logBatch *logBatch, mBatch *metricBatch, tBatch *traceBatch,
	workerID int,
) {
	if err := o.drainQueued(logsClient, metricsClient, traceClient, logBatch, mBatch, tBatch); err != nil {
		o.logger.Error("Failed to send a queued batch at shutdown", zap.Int("worker_id", workerID), zap.Error(err))
		return
	}
	o.flushAll(logsClient, metricsClient, traceClient, logBatch, mBatch, tBatch, workerID)
}

func (o *OTLPGrpc) drainQueued(
	logsClient collectorlogs.LogsServiceClient,
	metricsClient collectormetrics.MetricsServiceClient,
	traceClient collectortrace.TraceServiceClient,
	logBatch *logBatch, mBatch *metricBatch, tBatch *traceBatch,
) error {
	for rec := range o.dataChan {
		logBatch.add(rec.v, rec.resource, rec.sent)
		if logBatch.isFull() {
			if err := o.sendBatch(logsClient, logBatch); err != nil {
				return err
			}
		}
	}
	for rec := range o.metricChan {
		mBatch.add(rec.v, rec.resource, rec.sent)
		if mBatch.isFull() {
			if err := o.sendMetricBatch(metricsClient, mBatch); err != nil {
				return err
			}
		}
	}
	for rec := range o.traceChan {
		tBatch.add(rec.v, rec.resource, rec.sent)
		if tBatch.isFull() {
			if err := o.sendTraceBatch(traceClient, tBatch); err != nil {
				return err
			}
		}
	}
	return nil
}

func (o *OTLPGrpc) flushAll(
	logsClient collectorlogs.LogsServiceClient,
	metricsClient collectormetrics.MetricsServiceClient,
	traceClient collectortrace.TraceServiceClient,
	logBatch *logBatch, mBatch *metricBatch, tBatch *traceBatch,
	workerID int,
) {
	// Stop timers
	logBatch.timer.Stop()
	mBatch.timer.Stop()
	tBatch.timer.Stop()

	if !logBatch.isEmpty() {
		if err := o.sendBatch(logsClient, logBatch); err != nil {
			o.logger.Error("Failed to flush final log batch", zap.Int("worker_id", workerID), zap.Error(err))
		}
	}
	if !mBatch.isEmpty() {
		if err := o.sendMetricBatch(metricsClient, mBatch); err != nil {
			o.logger.Error("Failed to flush final metric batch", zap.Int("worker_id", workerID), zap.Error(err))
		}
	}
	if !tBatch.isEmpty() {
		if err := o.sendTraceBatch(traceClient, tBatch); err != nil {
			o.logger.Error("Failed to flush final trace batch", zap.Int("worker_id", workerID), zap.Error(err))
		}
	}
}

func (o *OTLPGrpc) sendMetricBatch(client collectormetrics.MetricsServiceClient, batch *metricBatch) (err error) {
	metrics, from, sends := batch.getAndClear()
	if len(metrics) == 0 {
		return nil
	}
	var rejected error
	defer func() { sends.Settle(cmp.Or(err, rejected)) }()

	_, span := output.StartSendSpan(o.ctx, o.tel, "blitz.output.otlp.send")
	span.SetAttributes(attribute.Int("blitz.batch.size", len(metrics)), attribute.String("blitz.signal", "metrics"))
	defer span.End()

	request := &collectormetrics.ExportMetricsServiceRequest{
		ResourceMetrics: buildMetricRequest(metrics, from),
	}

	answered, ok := o.begin(len(metrics), request)
	if !ok {
		rejected = capacity.ErrEnded
		return nil
	}
	defer func() { answered(err, rejected) }()

	ctx, cancel := context.WithTimeout(o.exports, o.requestTimeout)
	defer cancel()
	ctx = metadata.NewOutgoingContext(ctx, metadata.New(map[string]string{}))

	startTime := time.Now()
	resp, err := client.Export(ctx, request)
	if err != nil {
		span.RecordError(err)
		o.metrics.BlitzOutputSendErrorsCounter.Add(context.Background(), 1, outputType, "metrics")
		return fmt.Errorf("failed to export metrics: %w", err)
	}
	ps := resp.GetPartialSuccess()
	if rejected = partialRejection(ps.GetRejectedDataPoints(), "data points", ps.GetErrorMessage()); rejected != nil {
		span.RecordError(rejected)
		o.metrics.BlitzOutputSendErrorsCounter.Add(context.Background(), 1, outputType, "metrics")
	}

	latency := output.DurationMillis(time.Since(startTime))
	requestSize := int64(proto.Size(request))
	o.metrics.BlitzOutputEntryRateCounter.Add(context.Background(), float64(len(metrics)), outputType, "metrics")
	o.metrics.BlitzOutputRequestSizeHistogram.Record(context.Background(), requestSize, outputType, "metrics")
	o.metrics.BlitzOutputRequestLatencyHistogram.Record(context.Background(), latency, outputType, "metrics")

	return nil
}

func (o *OTLPGrpc) sendTraceBatch(client collectortrace.TraceServiceClient, batch *traceBatch) (err error) {
	spans, from, sends := batch.getAndClear()
	if len(spans) == 0 {
		return nil
	}
	var rejected error
	defer func() { sends.Settle(cmp.Or(err, rejected)) }()

	_, span := output.StartSendSpan(o.ctx, o.tel, "blitz.output.otlp.send")
	span.SetAttributes(attribute.Int("blitz.batch.size", len(spans)), attribute.String("blitz.signal", "traces"))
	defer span.End()

	request := &collectortrace.ExportTraceServiceRequest{
		ResourceSpans: buildTraceRequest(spans, from),
	}

	answered, ok := o.begin(len(spans), request)
	if !ok {
		rejected = capacity.ErrEnded
		return nil
	}
	defer func() { answered(err, rejected) }()

	ctx, cancel := context.WithTimeout(o.exports, o.requestTimeout)
	defer cancel()
	ctx = metadata.NewOutgoingContext(ctx, metadata.New(map[string]string{}))

	startTime := time.Now()
	resp, err := client.Export(ctx, request)
	if err != nil {
		span.RecordError(err)
		o.metrics.BlitzOutputSendErrorsCounter.Add(context.Background(), 1, outputType, "traces")
		return fmt.Errorf("failed to export traces: %w", err)
	}
	ps := resp.GetPartialSuccess()
	if rejected = partialRejection(ps.GetRejectedSpans(), "spans", ps.GetErrorMessage()); rejected != nil {
		span.RecordError(rejected)
		o.metrics.BlitzOutputSendErrorsCounter.Add(context.Background(), 1, outputType, "traces")
	}

	latency := output.DurationMillis(time.Since(startTime))
	requestSize := int64(proto.Size(request))
	o.metrics.BlitzOutputEntryRateCounter.Add(context.Background(), float64(len(spans)), outputType, "traces")
	o.metrics.BlitzOutputRequestSizeHistogram.Record(context.Background(), requestSize, outputType, "traces")
	o.metrics.BlitzOutputRequestLatencyHistogram.Record(context.Background(), latency, outputType, "traces")

	return nil
}

// partialRejection reports a collector's partial success as an error when it
// rejected any records. Which records it rejected is unknown, so the caller
// releases the whole batch: delivery is at least once, and the records the
// collector did accept are sent again. It returns nil when nothing was
// rejected. The send itself succeeded, so the worker keeps running.
func partialRejection(rejected int64, what, msg string) error {
	if rejected <= 0 {
		return nil
	}
	return fmt.Errorf("collector rejected %d %s: %s", rejected, what, msg)
}

// connect establishes a gRPC connection to the configured host and port
func (o *OTLPGrpc) connect() (*grpc.ClientConn, error) {
	endpoint := fmt.Sprintf("%s:%s", o.host, o.port)

	var opts []grpc.DialOption

	if o.insecure || o.tlsConfig == nil {
		opts = append(opts, grpc.WithTransportCredentials(insecure.NewCredentials()))
	} else {
		tlsCreds := credentials.NewTLS(o.tlsConfig)
		opts = append(opts, grpc.WithTransportCredentials(tlsCreds))
	}

	if o.dialer != nil {
		opts = append(opts, o.dialer)
	}

	conn, err := grpc.NewClient(endpoint, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create gRPC client for %s: %w", endpoint, err)
	}

	return conn, nil
}

// logBatch holds a batch of logs to be sent
type logBatch struct {
	logs    []*logspb.LogRecord
	from    []*resource // of each log
	sends   count.Sends
	maxSize int
	timer   *time.Timer
	mu      sync.Mutex
}

// newLogBatch creates a new log batch
func newLogBatch(maxSize int, timeout time.Duration) *logBatch {
	return &logBatch{
		logs:    make([]*logspb.LogRecord, 0, maxSize),
		from:    make([]*resource, 0, maxSize),
		maxSize: maxSize,
		timer:   time.NewTimer(timeout),
	}
}

// add adds a log to the batch
func (b *logBatch) add(data *logspb.LogRecord, res *resource, sent func(error)) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.logs = append(b.logs, data)
	b.from = append(b.from, res)
	if sent != nil {
		b.sends = append(b.sends, sent)
	}
}

// isFull returns true if the batch is full
func (b *logBatch) isFull() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.logs) >= b.maxSize
}

// isEmpty returns true if the batch is empty
func (b *logBatch) isEmpty() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.logs) == 0
}

// getAndClear returns all logs with their resources and clears the batch
func (b *logBatch) getAndClear() ([]*logspb.LogRecord, []*resource, count.Sends) {
	b.mu.Lock()
	defer b.mu.Unlock()
	logs, from, sends := b.logs, b.from, b.sends
	b.logs = make([]*logspb.LogRecord, 0, b.maxSize)
	b.from = make([]*resource, 0, b.maxSize)
	b.sends = nil
	return logs, from, sends
}

// fail settles every record still in the batch as unsent.
func (b *logBatch) fail(err error) {
	_, _, sends := b.getAndClear()
	sends.Settle(err)
}

// sendBatch sends a batch of logs via OTLP gRPC
func (o *OTLPGrpc) sendBatch(client collectorlogs.LogsServiceClient, batch *logBatch) (err error) {
	startTime := time.Now()

	logs, from, sends := batch.getAndClear()
	if len(logs) == 0 {
		return nil
	}
	var rejected error
	defer func() { sends.Settle(cmp.Or(err, rejected)) }()

	// The batch send covers many records from many emit spans, so it is a
	// standalone operation span carrying the batch size rather than a child of
	// any single record's trace.
	_, span := output.StartSendSpan(o.ctx, o.tel, "blitz.output.otlp.send")
	span.SetAttributes(attribute.Int("blitz.batch.size", len(logs)), attribute.String("blitz.signal", "logs"))
	defer span.End()

	// Build OTLP request
	request := buildOTLPRequest(logs, from)

	answered, ok := o.begin(len(logs), request)
	if !ok {
		rejected = capacity.ErrEnded
		return nil
	}
	defer func() { answered(err, rejected) }()

	// Send request
	ctx, cancel := context.WithTimeout(o.exports, o.requestTimeout)
	defer cancel()

	ctx = metadata.NewOutgoingContext(ctx, metadata.New(map[string]string{}))

	resp, err := client.Export(ctx, request)
	if err != nil {
		span.RecordError(err)
		o.recordSendError("export_error", err)
		return fmt.Errorf("failed to export logs: %w", err)
	}
	ps := resp.GetPartialSuccess()
	if rejected = partialRejection(ps.GetRejectedLogRecords(), "log records", ps.GetErrorMessage()); rejected != nil {
		span.RecordError(rejected)
		o.recordSendError("partial_success", rejected)
	}

	// Record successful send metrics
	latency := output.DurationMillis(time.Since(startTime))
	requestSize := int64(proto.Size(request))
	o.metrics.BlitzOutputEntryRateCounter.Add(context.Background(), float64(len(logs)), outputType, "logs")
	o.metrics.BlitzOutputRequestSizeHistogram.Record(context.Background(), requestSize, outputType, "logs")
	o.metrics.BlitzOutputRequestLatencyHistogram.Record(context.Background(), latency, outputType, "logs")

	return nil
}

// buildOTLPRequest builds an OTLP ExportLogsServiceRequest from prepared LogRecord
// entries, with one ResourceLogs for each resource. from has the resource of each entry.
func buildOTLPRequest(logs []*logspb.LogRecord, from []*resource) *collectorlogs.ExportLogsServiceRequest {
	request := &collectorlogs.ExportLogsServiceRequest{}
	for _, g := range groupByResource(logs, from) {
		request.ResourceLogs = append(request.ResourceLogs, &logspb.ResourceLogs{
			Resource:  g.resource.pb,
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: g.records}},
		})
	}
	return request
}

// convertMapToAnyValue converts map[string]any to OTLP AnyValue (kvlist)
func (o *OTLPGrpc) convertMapToAnyValue(m map[string]any) *commonpb.AnyValue {
	kvs := make([]*commonpb.KeyValue, 0, len(m))
	for k, v := range m {
		av := o.toAnyValue(v)
		if av == nil {
			o.logger.Warn("Unsupported value in map; dropping key", zap.String("key", k), zap.String("type", fmt.Sprintf("%T", v)))
			continue
		}
		kvs = append(kvs, &commonpb.KeyValue{Key: otlptext.Valid(k), Value: av})
	}
	return &commonpb.AnyValue{
		Value: &commonpb.AnyValue_KvlistValue{
			KvlistValue: &commonpb.KeyValueList{Values: kvs},
		},
	}
}

// toAnyValue converts common Go types to OTLP AnyValue; returns nil for unsupported
func (o *OTLPGrpc) toAnyValue(v any) *commonpb.AnyValue {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return otlptext.Value(x)
	case []byte:
		return otlptext.Bytes(x)
	case bool:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: x}}
	case int:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(x)}}
	case int32:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(x)}}
	case int64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: x}}
	case uint:
		ux := uint64(x)
		if ux > uint64(math.MaxInt64) {
			return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: float64(ux)}}
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(ux)}}
	case uint32:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(x)}}
	case uint64:
		if x > uint64(math.MaxInt64) {
			return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: float64(x)}}
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(x)}}
	case float32:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: float64(x)}}
	case float64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: x}}
	case []any:
		values := make([]*commonpb.AnyValue, 0, len(x))
		for _, e := range x {
			av := o.toAnyValue(e)
			if av == nil {
				o.logger.Warn("Unsupported value in array; dropping element", zap.String("type", fmt.Sprintf("%T", e)))
				continue
			}
			values = append(values, av)
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: values}}}
	case []string:
		values := make([]*commonpb.AnyValue, 0, len(x))
		for _, s := range x {
			values = append(values, otlptext.Value(s))
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: values}}}
	case map[string]any:
		return o.convertMapToAnyValue(x)
	default:
		return nil
	}
}

// recordSendError records metrics for send errors
func (o *OTLPGrpc) recordSendError(_ string, _ error) {
	o.metrics.BlitzOutputSendErrorsCounter.Add(context.Background(), 1, outputType, "logs")
}

// SupportedTelemetry returns the telemetry types this output can consume.
func (o *OTLPGrpc) SupportedTelemetry() []telemetry.Type {
	return []telemetry.Type{telemetry.Logs, telemetry.Metrics, telemetry.Traces, telemetry.Flows}
}

// mapSeverityNumber maps string log levels to OTLP severity numbers. The
// syslog NOTICE, CRITICAL, ALERT, and EMERGENCY levels follow the
// OpenTelemetry log data model's syslog table (INFO2, ERROR2, ERROR3, FATAL).
func (o *OTLPGrpc) mapSeverityNumber(level string) logspb.SeverityNumber {
	switch level {
	case "DEBUG":
		return logspb.SeverityNumber_SEVERITY_NUMBER_DEBUG
	case "INFO":
		return logspb.SeverityNumber_SEVERITY_NUMBER_INFO
	case "NOTICE":
		return logspb.SeverityNumber_SEVERITY_NUMBER_INFO2
	case "WARN":
		return logspb.SeverityNumber_SEVERITY_NUMBER_WARN
	case "ERROR":
		return logspb.SeverityNumber_SEVERITY_NUMBER_ERROR
	case "CRITICAL":
		return logspb.SeverityNumber_SEVERITY_NUMBER_ERROR2
	case "ALERT":
		return logspb.SeverityNumber_SEVERITY_NUMBER_ERROR3
	case "EMERGENCY":
		return logspb.SeverityNumber_SEVERITY_NUMBER_FATAL
	case "FATAL":
		return logspb.SeverityNumber_SEVERITY_NUMBER_FATAL2
	default:
		return logspb.SeverityNumber_SEVERITY_NUMBER_INFO
	}
}

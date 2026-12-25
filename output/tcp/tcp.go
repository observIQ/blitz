package tcp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/workermanager"
	"github.com/observiq/blitz/output"
	"github.com/observiq/blitz/telemetry"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
)

const (
	// DefaultTCPChannelSize is the default size of the data channel
	DefaultTCPChannelSize = 100

	// DefaultTCPWorkers is the default number of worker goroutines
	DefaultTCPWorkers = 1

	// DefaultTCPConnectTimeout is the default timeout for establishing TCP connections,
	// and again for the TLS handshake on them
	DefaultTCPConnectTimeout = 2 * time.Second

	// DefaultTCPWriteTimeout is the default timeout for writing data to TCP connections
	DefaultTCPWriteTimeout = 5 * time.Second

	// DefaultTCPStopTimeout is the default timeout for graceful shutdown
	DefaultTCPStopTimeout = 30 * time.Second
)

// outputType is the output_type attribute value for TCP metrics.
const outputType = "tcp"

// tcpItem is one queued message plus the emit-span context it was written
// under, so the worker can parent its send span to the emit span.
type tcpItem struct {
	ctx context.Context
	msg string
	// sent settles the record's count permit, if any, with the send result.
	sent func(error)
}

func newTCPItem(ctx context.Context, msg string) tcpItem {
	return tcpItem{ctx: ctx, msg: msg, sent: count.Hold(ctx)}
}

// TCP implements the Output interface for TCP connections
type TCP struct {
	logger        *zap.Logger
	tel           embed.TelemetrySettings
	host          string
	port          string
	workers       int
	tlsConfig     *tls.Config
	dataChan      chan tcpItem
	ctx           context.Context
	cancel        context.CancelFunc
	workerManager *workermanager.WorkerManager
	metrics       *output.Metrics
	probe         capacity.Probe

	// connectTimeout is for the dial, and again for the TLS handshake.
	connectTimeout time.Duration

	// sending is held for reading by each send on dataChan, and for writing to close
	// it. A send gives up as soon as Stop cancels ctx, so it does not hold up Stop.
	sending sync.RWMutex
}

// New creates a new TCP output instance. A nil tlsConfig sends plain text. When
// tlsConfig has no ServerName, the server's certificate has to name host.
// New does not write to tlsConfig.
func New(logger *zap.Logger, host, port string, workers int, tlsConfig *tls.Config, tel embed.TelemetrySettings) (*TCP, error) {
	return newTCP(logger, host, port, workers, tlsConfig, tel, DefaultTCPConnectTimeout)
}

func newTCP(logger *zap.Logger, host, port string, workers int, tlsConfig *tls.Config, tel embed.TelemetrySettings, connectTimeout time.Duration) (*TCP, error) {
	if logger == nil {
		return nil, fmt.Errorf("logger cannot be nil")
	}
	if host == "" {
		return nil, fmt.Errorf("host cannot be empty")
	}
	if port == "" {
		return nil, fmt.Errorf("port cannot be empty")
	}
	if workers <= 0 {
		workers = DefaultTCPWorkers
	}

	m, err := output.NewMetrics(tel.MeterProvider)
	if err != nil {
		return nil, fmt.Errorf("build output metrics: %w", err)
	}

	// tls.Client needs the name to check the certificate against.
	if tlsConfig != nil && tlsConfig.ServerName == "" {
		tlsConfig = tlsConfig.Clone()
		tlsConfig.ServerName = host
	}

	ctx, cancel := context.WithCancel(context.Background())

	tcp := &TCP{
		logger:    logger.Named("output-tcp"),
		tel:       tel,
		host:      host,
		port:      port,
		workers:   workers,
		tlsConfig: tlsConfig,
		dataChan:  make(chan tcpItem, DefaultTCPChannelSize),
		ctx:       ctx,
		cancel:    cancel,
		metrics:   m,

		connectTimeout: connectTimeout,
	}

	tcp.logger.Info("Starting TCP output",
		zap.String("host", tcp.host),
		zap.String("port", tcp.port),
		zap.Int("workers", tcp.workers),
		zap.Int("channel_size", DefaultTCPChannelSize),
		zap.Bool("tls_enabled", tlsConfig != nil),
	)

	// Register observable metrics (queue_size)
	if err := tcp.metrics.InitObservable(tcp); err != nil {
		return nil, fmt.Errorf("init observable metrics: %w", err)
	}

	// Create worker manager
	tcp.workerManager = workermanager.NewWorkerManager(tcp.logger, workers, tcp.tcpWorker)

	// Record initial active workers count
	tcp.metrics.BlitzOutputActiveWorkersGauge.Record(context.Background(), int64(workers), outputType)

	// Start the workers
	tcp.workerManager.Start()

	return tcp, nil
}

// ObserveBlitzOutputQueueSize implements the output.ObservableCallbacks interface
func (t *TCP) ObserveBlitzOutputQueueSize(_ context.Context, observer metric.Int64Observer) error {
	observer.Observe(int64(len(t.dataChan)))
	return nil
}

// WriteLog sends data to the TCP output channel for processing by workers.
// Once Stop has begun, it returns an error.
// If the provided context is done, WriteLog will return immediately
// even if the data is not written to the channel.
func (t *TCP) WriteLog(ctx context.Context, data output.LogRecord) error {
	item := newTCPItem(ctx, data.Message)
	if err := t.enqueue(ctx, item); err != nil {
		item.sent(err)
		return err
	}
	t.metrics.BlitzOutputEntriesReceivedCounter.Add(ctx, 1, outputType, "logs")
	return nil
}

// enqueue waits for room in dataChan, until ctx ends or Stop begins. The caller settles an
// item that is refused, without the lock, since that runs code of others.
func (t *TCP) enqueue(ctx context.Context, item tcpItem) error {
	t.sending.RLock()
	defer t.sending.RUnlock()
	if t.ctx.Err() != nil {
		return errStopping
	}
	select {
	case t.dataChan <- item:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("context cancelled while waiting to write data: %w", ctx.Err())
	case <-t.ctx.Done():
		return errStopping
	}
}

// errStopping refuses a record once Stop has begun.
var errStopping = errors.New("TCP output is shutting down")

// Stop refuses further records, ends the workers, and sends what is still queued over a
// connection of its own. Stop shall not be called more than once.
// A worker that is still connecting gives up at once. When ctx ends, so does Stop, and the
// records that are left are lost. Only a write that has begun goes on, for at most
// DefaultTCPWriteTimeout, and so does the end of a TLS connection, for at most 5 seconds.
func (t *TCP) Stop(ctx context.Context) error {
	t.logger.Info("Stopping TCP output")

	// Record zero active workers
	t.metrics.BlitzOutputActiveWorkersGauge.Record(ctx, 0, outputType)

	// Reject any further writes and stop the workers (and their restart loop).
	t.cancel()
	t.workerManager.Stop()

	// The workers have now exited, and no write sends any more once the lock is
	// taken, so this goroutine is the sole owner of dataChan. Close it and drain any
	// records that were still buffered when shutdown began, delivering them instead of
	// dropping them. Draining here, after the workers are joined, keeps delivery
	// deterministic rather than racing a worker's channel-drain against context
	// cancellation.
	t.sending.Lock()
	close(t.dataChan)
	t.sending.Unlock()
	t.drainBuffered(ctx)

	t.logger.Info("TCP output stopped successfully")
	return nil
}

// tcpWorker processes TCP data from the channel and sends it to the configured host and port.
// This function is designed to work with the worker manager, which handles automatic restart
// with exponential backoff when the worker exits due to connection failures or errors.
// The worker should return immediately on any failure - the worker manager will handle
// reconnection attempts with appropriate backoff delays.
func (t *TCP) tcpWorker(id int) {
	t.logger.Info("Starting TCP worker", zap.Int("worker_id", id))

	conn, err := t.connect(t.ctx)
	if err != nil && t.ctx.Err() != nil {
		t.logger.Info("TCP worker exiting - context cancelled", zap.Int("worker_id", id))
		return
	}
	if err != nil {
		t.probe.Unreachable(err)
		t.logger.Error("Failed to establish initial TCP connection",
			zap.Int("worker_id", id),
			zap.Error(err))
		return
	}
	defer conn.Close()
	t.serve(id, conn)
}

// serve sends queued records on conn until a send fails, which returns so
// the worker manager reconnects, or until shutdown.
func (t *TCP) serve(id int, conn net.Conn) {
	limited := false
	for {
		select {
		case item, ok := <-t.dataChan:
			if !ok {
				// Safety net: Stop closes dataChan only after the workers exit.
				t.logger.Info("TCP worker exiting - channel closed", zap.Int("worker_id", id))
				return
			}

			if !limited && t.probe.Meter() != nil {
				limitBuffer(conn)
				limited = true
			}
			if err := t.deliver(conn, item); err != nil {
				t.logger.Error("Failed to send TCP data",
					zap.Int("worker_id", id),
					zap.Error(err))
				return
			}

		case <-t.ctx.Done():
			t.logger.Info("TCP worker exiting - context cancelled", zap.Int("worker_id", id))
			return
		}
	}
}

// drainBuffered sends any records still buffered in dataChan at shutdown. It runs
// after the workers have stopped, so it is the sole consumer of the (now closed)
// channel and delivery is deterministic. The end of ctx cuts the dial and the TLS
// handshake short, and each has a limit of its own. After that, no write begins once ctx
// or DefaultTCPStopTimeout is over, and each has DefaultTCPWriteTimeout. So a destination
// that cannot be reached, or does not answer, cannot hang shutdown.
func (t *TCP) drainBuffered(ctx context.Context) {
	if len(t.dataChan) == 0 {
		return
	}

	conn, err := t.connect(ctx)
	if err != nil {
		t.logger.Error("Failed to connect while draining buffered records on shutdown",
			zap.Int("dropped", len(t.dataChan)),
			zap.Error(err))
		t.failRemaining(err)
		return
	}
	defer conn.Close()

	t.drainTo(ctx, conn, time.Now().Add(DefaultTCPStopTimeout))
}

// drainTo sends every record remaining in dataChan over conn until the channel
// is closed and empty, a send fails, or ctx is done / the deadline passes. It is
// split out from drainBuffered so the send-failure and deadline paths can be
// exercised directly with a fake connection.
func (t *TCP) drainTo(ctx context.Context, conn net.Conn, deadline time.Time) {
	for data := range t.dataChan {
		if ctx.Err() != nil || time.Now().After(deadline) {
			t.logger.Warn("Shutdown deadline reached while draining buffered records",
				zap.Int("dropped", len(t.dataChan)+1))
			err := errors.New("shutdown deadline reached")
			data.sent(err)
			t.failRemaining(err)
			return
		}
		if err := t.deliver(conn, data); err != nil {
			t.logger.Error("Failed to send buffered record while draining on shutdown",
				zap.Int("dropped", len(t.dataChan)+1),
				zap.Error(err))
			t.failRemaining(err)
			return
		}
	}
}

// failRemaining settles every record left in the closed dataChan as unsent.
func (t *TCP) failRemaining(err error) {
	for data := range t.dataChan {
		data.sent(err)
	}
}

// deliver sends one record and settles its permit with the result.
func (t *TCP) deliver(conn net.Conn, item tcpItem) error {
	size := int64(len(item.msg) + 1)
	return t.probe.Write(capacity.Volume{Events: 1, Bytes: size, WireBytes: size}, item.sent, func() error {
		_, span := output.StartSendSpan(item.ctx, t.tel, "blitz.output.tcp.send")
		defer span.End()
		err := t.sendData(conn, item.msg)
		if err != nil {
			span.RecordError(err)
		}
		return err
	})
}

// connect establishes a TCP connection to the configured host and port. It gives up when
// ctx ends, or when the dial or the TLS handshake takes longer than connectTimeout.
func (t *TCP) connect(ctx context.Context) (net.Conn, error) {
	address := net.JoinHostPort(t.host, t.port)

	dialer := &net.Dialer{
		Timeout: t.connectTimeout,
	}

	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to %s: %w", address, err)
	}

	// If TLS is configured, upgrade the connection to TLS
	if t.tlsConfig != nil {
		tlsConn := tls.Client(conn, t.tlsConfig)
		ctx, cancel := context.WithTimeout(ctx, t.connectTimeout)
		defer cancel()
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			// A handshake that ctx ends has closed the connection already.
			if closeErr := conn.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
				t.logger.Error("Failed to close connection after TLS handshake error",
					zap.Error(closeErr))
			}
			return nil, fmt.Errorf("failed to perform TLS handshake: %w", err)
		}
		return tlsConn, nil
	}

	return conn, nil
}

// sendData sends data to the TCP connection with a timeout
func (t *TCP) sendData(conn net.Conn, data string) error {
	startTime := time.Now()

	// Set write timeout
	if err := conn.SetWriteDeadline(time.Now().Add(DefaultTCPWriteTimeout)); err != nil {
		t.recordSendError("unknown", err)
		return fmt.Errorf("failed to set write deadline: %w", err)
	}

	// Append newline to data before sending
	dataWithNewline := append([]byte(data), '\n')

	// Send the data
	bytesWritten, err := conn.Write(dataWithNewline)
	if err != nil {
		// Classify error type
		errorType := "unknown"
		if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
			errorType = "timeout"
		}
		t.recordSendError(errorType, err)
		return fmt.Errorf("failed to write data: %w", err)
	}

	// Record successful send metrics
	latency := output.DurationMillis(time.Since(startTime))
	t.metrics.BlitzOutputEntryRateCounter.Add(context.Background(), 1.0, outputType, "logs")
	t.metrics.BlitzOutputRequestSizeHistogram.Record(context.Background(), int64(bytesWritten), outputType, "logs")
	t.metrics.BlitzOutputRequestLatencyHistogram.Record(context.Background(), latency, outputType, "logs")

	return nil
}

// recordSendError records metrics for send errors
func (t *TCP) recordSendError(_ string, _ error) {
	t.metrics.BlitzOutputSendErrorsCounter.Add(context.Background(), 1, outputType, "logs")
}

// SupportedTelemetry returns the telemetry types this output can consume.
func (t *TCP) SupportedTelemetry() []telemetry.Type {
	return []telemetry.Type{telemetry.Logs}
}

var _ capacity.Raiser = (*TCP)(nil)

// measuredBuffer is the send buffer of a connection in a measurement. The system would
// let it grow to megabytes, and so take data for seconds that the target does not, and
// then block a write for seconds although the target still reads.
const measuredBuffer = 128 << 10

func limitBuffer(conn net.Conn) {
	if secure, ok := conn.(*tls.Conn); ok {
		conn = secure.NetConn()
	}
	if plain, ok := conn.(*net.TCPConn); ok {
		_ = plain.SetWriteBuffer(measuredBuffer) // Without it a result only takes longer.
	}
}

// Measure implements capacity.Output.
func (t *TCP) Measure(m *capacity.Meter) { t.probe.Measure(m) }

// RaiseLoad implements capacity.Raiser. Each worker has a connection of its own.
func (t *TCP) RaiseLoad(workers int) error {
	if err := t.workerManager.Raise(workers); err != nil {
		return err
	}
	t.metrics.BlitzOutputActiveWorkersGauge.Record(t.ctx, int64(workers), outputType)
	return nil
}

// CapacityTraits implements capacity.Output.
func (t *TCP) CapacityTraits() capacity.Traits {
	return capacity.Traits{
		Title: "TCP", Load: capacity.ByWorkers, Proof: capacity.ProofWritten, Records: "lines",
		Meaning: "lines that were written to the connections. Once the receiver is full it holds Blitz back, and then this is its rate",
	}
}

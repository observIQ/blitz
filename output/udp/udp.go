package udp

import (
	"context"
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
	// DefaultUDPChannelSize is the default size of the data channel
	DefaultUDPChannelSize = 100

	// DefaultUDPWorkers is the default number of worker goroutines
	DefaultUDPWorkers = 1

	// DefaultUDPWriteTimeout is the default timeout for writing data to UDP connections
	DefaultUDPWriteTimeout = 5 * time.Second

	// DefaultUDPStopTimeout is the default timeout for graceful shutdown
	DefaultUDPStopTimeout = 30 * time.Second
)

// outputType is the output_type attribute value for UDP metrics.
const outputType = "udp"

// udpItem is one queued message plus the emit-span context it was written
// under, so the worker can parent its send span to the emit span.
type udpItem struct {
	ctx context.Context
	msg string
	// sent settles the record's count permit, if any, with the send result.
	sent func(error)
}

func newUDPItem(ctx context.Context, msg string) udpItem {
	return udpItem{ctx: ctx, msg: msg, sent: count.Hold(ctx)}
}

// UDP implements the Output interface for UDP connections
type UDP struct {
	logger        *zap.Logger
	tel           embed.TelemetrySettings
	host          string
	port          string
	workers       int
	dataChan      chan udpItem
	ctx           context.Context
	cancel        context.CancelFunc
	workerManager *workermanager.WorkerManager
	metrics       *output.Metrics
	dtls          *dtlsClient // nil for plain UDP
	probe         capacity.Probe

	// sending is held for reading by each send on dataChan, and for writing to close
	// it. A send gives up as soon as Stop cancels ctx, so it does not hold up Stop.
	sending sync.RWMutex
}

// New creates a new UDP output instance
func New(logger *zap.Logger, host, port string, workers int, tel embed.TelemetrySettings) (*UDP, error) {
	return newUDP(logger, host, port, workers, tel, nil)
}

func newUDP(logger *zap.Logger, host, port string, workers int, tel embed.TelemetrySettings, dtls *dtlsClient) (*UDP, error) {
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
		workers = DefaultUDPWorkers
	}

	m, err := output.NewMetrics(tel.MeterProvider)
	if err != nil {
		return nil, fmt.Errorf("build output metrics: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())

	udp := &UDP{
		logger:   logger.Named("output-udp"),
		tel:      tel,
		host:     host,
		port:     port,
		workers:  workers,
		dataChan: make(chan udpItem, DefaultUDPChannelSize),
		ctx:      ctx,
		cancel:   cancel,
		metrics:  m,
		dtls:     dtls,
	}

	udp.logger.Info("Starting UDP output",
		zap.String("host", udp.host),
		zap.String("port", udp.port),
		zap.Int("workers", udp.workers),
		zap.Int("channel_size", DefaultUDPChannelSize),
		zap.Bool("dtls_enabled", dtls != nil),
	)

	// Register observable metrics (queue_size)
	if err := udp.metrics.InitObservable(udp); err != nil {
		return nil, fmt.Errorf("init observable metrics: %w", err)
	}

	// Create worker manager
	udp.workerManager = workermanager.NewWorkerManager(udp.logger, workers, udp.udpWorker)

	// Record initial active workers count
	udp.metrics.BlitzOutputActiveWorkersGauge.Record(context.Background(), int64(workers), outputType)

	// Start the workers
	udp.workerManager.Start()

	return udp, nil
}

// ObserveBlitzOutputQueueSize implements the output.ObservableCallbacks interface
func (u *UDP) ObserveBlitzOutputQueueSize(_ context.Context, observer metric.Int64Observer) error {
	observer.Observe(int64(len(u.dataChan)))
	return nil
}

// WriteLog sends data to the UDP output channel for processing by workers.
// Once Stop has begun, it returns an error.
// If the provided context is done, WriteLog will return immediately
// even if the data is not written to the channel.
// Over DTLS, a message longer than MaxDTLSMessage is refused.
func (u *UDP) WriteLog(ctx context.Context, data output.LogRecord) error {
	if u.dtls != nil && len(data.Message) > MaxDTLSMessage {
		return fmt.Errorf("message of %d bytes does not fit in a DTLS record, which holds %d", len(data.Message), MaxDTLSMessage)
	}
	item := newUDPItem(ctx, data.Message)
	if err := u.enqueue(ctx, item); err != nil {
		item.sent(err)
		return err
	}
	u.metrics.BlitzOutputEntriesReceivedCounter.Add(ctx, 1, outputType, "logs")
	return nil
}

// enqueue waits for room in dataChan, until ctx ends or Stop begins. The caller settles an
// item that is refused, without the lock, since that runs code of others.
func (u *UDP) enqueue(ctx context.Context, item udpItem) error {
	u.sending.RLock()
	defer u.sending.RUnlock()
	if u.ctx.Err() != nil {
		return errStopping
	}
	select {
	case u.dataChan <- item:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("context cancelled while waiting to write data: %w", ctx.Err())
	case <-u.ctx.Done():
		return errStopping
	}
}

// errStopping refuses a record once Stop has begun.
var errStopping = errors.New("UDP output is shutting down")

// Stop refuses further records, ends the workers, and sends what is still queued over a
// connection of its own. Stop shall not be called more than once.
// A worker that is still connecting gives up at once. When ctx ends, so does Stop, and the
// records that are left are lost. Only a write that has begun goes on, for at most
// DefaultUDPWriteTimeout.
func (u *UDP) Stop(ctx context.Context) error {
	u.logger.Info("Stopping UDP output")

	// Record zero active workers
	u.metrics.BlitzOutputActiveWorkersGauge.Record(ctx, 0, outputType)

	// Reject any further writes and stop the workers (and their restart loop).
	u.cancel()
	u.workerManager.Stop()

	// The workers have now exited, and no write sends any more once the lock is
	// taken, so this goroutine is the sole owner of dataChan. Close it and drain any
	// records that were still buffered when shutdown began, delivering them instead of
	// dropping them. Draining here, after the workers are joined, keeps delivery
	// deterministic rather than racing a worker's channel-drain against context
	// cancellation.
	u.sending.Lock()
	close(u.dataChan)
	u.sending.Unlock()
	u.drainBuffered(ctx)

	u.logger.Info("UDP output stopped successfully")
	return nil
}

// drainBuffered sends any records still buffered in dataChan at shutdown. It runs
// after the workers have stopped, so it is the sole consumer of the (now closed)
// channel and delivery is deterministic. The end of ctx cuts the lookup of the host name
// short. After that, no write begins once ctx or DefaultUDPStopTimeout is over, and each
// has DefaultUDPWriteTimeout. So a name server that does not answer cannot hang shutdown.
func (u *UDP) drainBuffered(ctx context.Context) {
	if len(u.dataChan) == 0 {
		return
	}

	conn, err := u.connect(ctx)
	if err != nil {
		u.logger.Error("Failed to connect while draining buffered records on shutdown",
			zap.Int("dropped", len(u.dataChan)),
			zap.Error(err))
		u.failRemaining(err)
		return
	}
	defer conn.Close()

	u.drainTo(ctx, conn, time.Now().Add(DefaultUDPStopTimeout))
}

// drainTo sends every record remaining in dataChan over conn until the channel
// is closed and empty, a send fails, or ctx is done / the deadline passes. It is
// split out from drainBuffered so the send-failure and deadline paths can be
// exercised directly with a fake connection.
func (u *UDP) drainTo(ctx context.Context, conn net.Conn, deadline time.Time) {
	for data := range u.dataChan {
		if ctx.Err() != nil || time.Now().After(deadline) {
			u.logger.Warn("Shutdown deadline reached while draining buffered records",
				zap.Int("dropped", len(u.dataChan)+1))
			err := errors.New("shutdown deadline reached")
			data.sent(err)
			u.failRemaining(err)
			return
		}
		if err := u.deliver(conn, data); err != nil {
			u.logger.Error("Failed to send buffered record while draining on shutdown",
				zap.Int("dropped", len(u.dataChan)+1),
				zap.Error(err))
			u.failRemaining(err)
			return
		}
	}
}

// failRemaining settles every record left in the closed dataChan as unsent.
func (u *UDP) failRemaining(err error) {
	for data := range u.dataChan {
		data.sent(err)
	}
}

// deliver sends one record and settles its permit with the result.
func (u *UDP) deliver(conn net.Conn, item udpItem) error {
	size := int64(len(item.msg))
	return u.probe.Write(capacity.Volume{Events: 1, Bytes: size, WireBytes: size}, item.sent, func() error {
		_, span := output.StartSendSpan(item.ctx, u.tel, "blitz.output.udp.send")
		defer span.End()
		err := u.sendData(conn, item.msg)
		if err != nil {
			span.RecordError(err)
		}
		return err
	})
}

// udpWorker processes UDP data from the channel and sends it to the configured host and port.
// This function is designed to work with the worker manager, which handles automatic restart
// with exponential backoff when the worker exits due to connection failures or errors.
// The worker should return immediately on any failure - the worker manager will handle
// reconnection attempts with appropriate backoff delays.
func (u *UDP) udpWorker(id int) {
	u.logger.Info("Starting UDP worker", zap.Int("worker_id", id))

	for renew := true; renew; {
		conn, err := u.connect(u.ctx)
		if err != nil && u.ctx.Err() != nil {
			u.logger.Info("UDP worker exiting - context cancelled", zap.Int("worker_id", id))
			return
		}
		if err != nil {
			u.probe.Unreachable(err)
			u.logger.Error("Failed to establish initial UDP connection",
				zap.Int("worker_id", id),
				zap.Error(err))
			return
		}
		renew = u.serve(id, conn)
		_ = conn.Close()
	}
}

// serve sends queued records on conn until a send fails or the server ends the
// association, which returns so the worker manager reconnects, or until shutdown.
// It reports whether conn is only too old, so that the worker replaces it at once.
func (u *UDP) serve(id int, conn net.Conn) (renew bool) {
	lost, expired := ends(conn)
	for {
		// A record taken from the queue for an association that has ended is lost, so
		// look for the end first.
		select {
		case <-lost:
			u.logger.Error("DTLS association ended",
				zap.Int("worker_id", id),
				zap.Error(conn.(*association).err))
			return false
		default:
		}

		select {
		case <-lost: // reported above

		case <-expired:
			return true

		case item, ok := <-u.dataChan:
			if !ok {
				// Safety net: Stop closes dataChan only after the workers exit.
				u.logger.Info("UDP worker exiting - channel closed", zap.Int("worker_id", id))
				return false
			}

			if err := u.deliver(conn, item); err != nil {
				u.logger.Error("Failed to send UDP data",
					zap.Int("worker_id", id),
					zap.Error(err))
				return false
			}

		case <-u.ctx.Done():
			u.logger.Info("UDP worker exiting - context cancelled", zap.Int("worker_id", id))
			return false
		}
	}
}

// connect establishes a UDP connection to the configured host and port, with DTLS when
// it is enabled. It gives up when ctx ends, since a name server or a DTLS server may not
// answer.
func (u *UDP) connect(ctx context.Context) (net.Conn, error) {
	address := net.JoinHostPort(u.host, u.port)

	conn, err := new(net.Dialer).DialContext(ctx, "udp", address)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to %s: %w", address, err)
	}
	if u.dtls != nil {
		return u.dtls.handshake(ctx, conn)
	}
	return conn, nil
}

// sendData sends data to the UDP connection with a timeout
func (u *UDP) sendData(conn net.Conn, data string) error {
	// Set write timeout
	if err := conn.SetWriteDeadline(time.Now().Add(DefaultUDPWriteTimeout)); err != nil {
		u.recordSendError("unknown", err)
		return fmt.Errorf("failed to set write deadline: %w", err)
	}

	// Send the data
	bytesWritten, err := conn.Write([]byte(data))
	if err != nil {
		// Classify error type
		errorType := "unknown"
		if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
			errorType = "timeout"
		}
		u.recordSendError(errorType, err)
		return fmt.Errorf("failed to write data: %w", err)
	}

	// Record successful send metrics
	u.metrics.BlitzOutputEntryRateCounter.Add(context.Background(), 1.0, outputType, "logs")
	u.metrics.BlitzOutputRequestSizeHistogram.Record(context.Background(), int64(bytesWritten), outputType, "logs")

	return nil
}

// recordSendError records metrics for send errors
func (u *UDP) recordSendError(_ string, _ error) {
	u.metrics.BlitzOutputSendErrorsCounter.Add(context.Background(), 1, outputType, "logs")
}

// SupportedTelemetry returns the telemetry types this output can consume.
func (u *UDP) SupportedTelemetry() []telemetry.Type {
	return []telemetry.Type{telemetry.Logs}
}

var _ capacity.Raiser = (*UDP)(nil)

// Measure implements capacity.Output.
func (u *UDP) Measure(m *capacity.Meter) { u.probe.Measure(m) }

// RaiseLoad implements capacity.Raiser. Each worker has a connection of its own.
func (u *UDP) RaiseLoad(workers int) error {
	if err := u.workerManager.Raise(workers); err != nil {
		return err
	}
	u.metrics.BlitzOutputActiveWorkersGauge.Record(u.ctx, int64(workers), outputType)
	return nil
}

// CapacityTraits implements capacity.Output.
func (u *UDP) CapacityTraits() capacity.Traits {
	return capacity.Traits{
		Title: "UDP", Load: capacity.ByWorkers, Proof: capacity.ProofSent, Records: "datagrams",
		Meaning: "datagrams that were sent. The network and the receiver can lose any of them",
	}
}

package hec

import (
	"bytes"
	"context"
	"crypto/tls"
	stdjson "encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-json"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/output"
	"github.com/observiq/blitz/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.uber.org/zap"
)

const (
	// DefaultChannelSize is the default size of the data channel
	DefaultChannelSize = 100

	// DefaultHTTPTimeout is the default timeout for HTTP requests
	DefaultHTTPTimeout = 30 * time.Second

	// eventEndpoint is the HEC event submission endpoint
	eventEndpoint = "/services/collector/event"
)

// hecEvent represents a single HEC event payload
type hecEvent struct {
	Time       float64 `json:"time"`
	Host       string  `json:"host"`
	Source     string  `json:"source,omitempty"`
	SourceType string  `json:"sourcetype,omitempty"`
	Index      string  `json:"index,omitempty"`
	Event      any     `json:"event"`
}

// hecResponse represents the response from HEC event submission
type hecResponse struct {
	Text  string `json:"text"`
	Code  int    `json:"code"`
	AckID *int64 `json:"ackId,omitempty"`
}

// HEC implements the Output interface for Splunk HTTP Event Collector
type HEC struct {
	logger   *zap.Logger
	cfg      Config
	hostname string
	dataChan chan hecItem
	ctx      context.Context
	cancel   context.CancelFunc
	load     *load
	// workers are all that were ever started. Those from load.workers on pause.
	// load.mu guards the slice.
	workers []*worker
	metrics *hecMetrics

	// sending is held for reading by each send on dataChan, and for writing to close
	// it. A send gives up as soon as Stop closes load.stopping, so it does not hold up Stop.
	sending sync.RWMutex
}

// worker represents a single HEC worker with its own channel UUID and HTTP client
type worker struct {
	id         int
	logger     *zap.Logger
	cfg        Config
	hostname   string
	channelID  string
	httpClient *http.Client
	baseURL    string
	dataChan   chan hecItem
	load       *load
	ctx        context.Context
	done       chan struct{}
	// bodies is used by the goroutine of run only.
	bodies *bodyBuilder

	// Metrics
	metrics *hecMetrics

	// ACK support
	tracker    *ackTracker
	poller     *ackPoller
	pollerStop chan struct{}
	resendCh   chan resendItem
	// resendsDone closes when processResends has drained resendCh.
	resendsDone chan struct{}
}

// hecItem is one queued record and the settle function for its count permit;
// sent is nil for a record a count run does not track.
type hecItem struct {
	rec  output.LogRecord
	sent func(error)
}

func newHECItem(ctx context.Context, rec output.LogRecord) hecItem {
	item := hecItem{rec: rec}
	if count.Counted(ctx) {
		item.sent = count.Hold(ctx)
	}
	return item
}

// fail settles the record as unsent and returns err.
func (i hecItem) fail(err error) error {
	if i.sent != nil {
		i.sent(err)
	}
	return err
}

// New creates a new HEC output instance
func New(logger *zap.Logger, opts ...Option) (*HEC, error) {
	if logger == nil {
		return nil, fmt.Errorf("logger cannot be nil")
	}

	cfg := Config{
		workers:         config.DefaultHECWorkers,
		batchSize:       config.DefaultHECBatchSize,
		batchTimeout:    config.DefaultHECBatchTimeout,
		eventFormat:     config.DefaultHECEventFormat,
		enableACK:       config.DefaultHECEnableACK,
		ackPollInterval: config.DefaultHECACKPollInterval,
		ackTimeout:      config.DefaultHECACKTimeout,
		maxRetries:      config.DefaultHECMaxRetries,
		source:          config.DefaultHECSource,
		sourceType:      config.DefaultHECSourceType,
		compression:     config.DefaultHECCompression,
		enableTLS:       config.DefaultHECEnableTLS,
	}

	for _, opt := range opts {
		if err := opt(&cfg); err != nil {
			return nil, fmt.Errorf("apply option: %w", err)
		}
	}

	if cfg.host == "" {
		return nil, fmt.Errorf("host cannot be empty")
	}
	if cfg.port == "" {
		return nil, fmt.Errorf("port cannot be empty")
	}
	if cfg.token == "" {
		return nil, fmt.Errorf("token cannot be empty")
	}
	if cfg.batchTimeout <= 0 {
		return nil, fmt.Errorf("batch timeout must be greater than 0, got %s", cfg.batchTimeout)
	}
	if cfg.enableACK && cfg.ackPollInterval <= 0 {
		return nil, fmt.Errorf("ACK poll interval must be greater than 0 with ACK enabled, got %s", cfg.ackPollInterval)
	}
	if cfg.enableACK && cfg.ackTimeout <= 0 {
		return nil, fmt.Errorf("ACK timeout must be greater than 0 with ACK enabled, got %s", cfg.ackTimeout)
	}
	switch cfg.compression {
	case "", config.HECCompressionNone, config.HECCompressionGzip:
	default:
		return nil, fmt.Errorf("compression must be one of: none, gzip; got %q", cfg.compression)
	}
	if cfg.maxContentLen < 0 || cfg.maxContentLen > config.MaxHECMaxContentLength {
		return nil, fmt.Errorf("max content length must be between 0 and %d, got %d", config.MaxHECMaxContentLength, cfg.maxContentLen)
	}
	if cfg.workers <= 0 {
		cfg.workers = config.DefaultHECWorkers
	}

	hostname, err := os.Hostname()
	if err != nil {
		hostname = "unknown"
	}

	m, err := newHECMetrics(cfg.tel)
	if err != nil {
		return nil, fmt.Errorf("create metrics: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())

	h := &HEC{
		logger:   logger.Named("output-hec"),
		cfg:      cfg,
		hostname: hostname,
		dataChan: make(chan hecItem, DefaultChannelSize),
		load:     newLoad(cfg.workers, cfg.batchSize),
		ctx:      ctx,
		cancel:   cancel,
		metrics:  m,
	}

	h.logger.Info("Starting HEC output",
		zap.String("host", cfg.host),
		zap.String("port", cfg.port),
		zap.Int("workers", cfg.workers),
		zap.Int("batch_size", cfg.batchSize),
		zap.Duration("batch_timeout", cfg.batchTimeout),
		zap.String("event_format", cfg.eventFormat),
		zap.Bool("enable_ack", cfg.enableACK),
		zap.Bool("enable_tls", cfg.enableTLS),
		zap.String("compression", cfg.compression),
		zap.Int("max_content_length", cfg.maxContentLen),
	)

	// Create workers
	for i := range cfg.workers {
		w, err := newWorker(i, h)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("create worker %d: %w", i, err)
		}
		h.workers = append(h.workers, w)
	}

	// Start workers
	for _, w := range h.workers {
		go w.run()
	}

	m.recordActiveWorkers(context.Background(), int64(cfg.workers))

	return h, nil
}

// WriteLog sends data to the HEC output channel for processing by workers. Once Stop has
// begun, it returns an error.
func (h *HEC) WriteLog(ctx context.Context, data output.LogRecord) error {
	item := newHECItem(ctx, data)
	if err := h.enqueue(ctx, item); err != nil {
		return item.fail(err)
	}
	h.metrics.recordLogsReceived(ctx, 1)
	return nil
}

// enqueue waits for room in dataChan, until ctx ends or Stop begins. The caller settles an
// item that is refused, without the lock, since that runs code of others.
func (h *HEC) enqueue(ctx context.Context, item hecItem) error {
	h.sending.RLock()
	defer h.sending.RUnlock()
	select {
	case <-h.load.stopping:
		return errStopping
	default:
	}
	select {
	case h.dataChan <- item:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("context cancelled while waiting to write data: %w", ctx.Err())
	case <-h.load.stopping:
		return errStopping
	}
}

// errStopping refuses a record once Stop has begun.
var errStopping = errors.New("HEC output is shutting down")

// Stop gracefully shuts down all workers
func (h *HEC) Stop(ctx context.Context) error {
	h.logger.Info("Stopping HEC output")
	h.load.mu.Lock()
	h.load.stopped = true
	workers := h.workers
	close(h.load.stopping)
	h.load.mu.Unlock()
	h.metrics.recordActiveWorkers(ctx, 0)

	// Close the channel to signal workers to drain remaining items and stop.
	// Do NOT cancel the context yet — workers need it for in-flight HTTP requests
	// during the drain phase.
	h.sending.Lock()
	close(h.dataChan)
	h.sending.Unlock()

	// Wait for all workers to finish draining
	for _, w := range workers {
		select {
		case <-w.done:
		case <-ctx.Done():
			h.logger.Warn("Timed out waiting for worker to stop", zap.Int("worker_id", w.id))
		}
	}

	// Now cancel the context (cleanup)
	h.cancel()

	h.logger.Info("HEC output stopped successfully")
	return nil
}

func newWorker(id int, h *HEC) (*worker, error) {
	cfg, m := h.cfg, h.metrics
	scheme := "https"
	if !cfg.enableTLS {
		scheme = "http"
	}
	baseURL := fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(cfg.host, cfg.port))

	transport := &http.Transport{
		DialContext:         cfg.dial,
		MaxIdleConns:        10,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  false,
		MaxIdleConnsPerHost: 10,
	}
	if cfg.tlsConfig != nil {
		transport.TLSClientConfig = cfg.tlsConfig
	} else if cfg.enableTLS {
		transport.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
		}
	}

	channelID := generateChannelID()

	w := &worker{
		id:        id,
		logger:    h.logger.With(zap.Int("worker_id", id), zap.String("channel_id", channelID)),
		cfg:       cfg,
		hostname:  h.hostname,
		channelID: channelID,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   DefaultHTTPTimeout,
		},
		baseURL:  baseURL,
		dataChan: h.dataChan,
		load:     h.load,
		ctx:      h.ctx,
		done:     make(chan struct{}),
		bodies:   newBodyBuilder(cfg.compression, cfg.maxContentLen),
		metrics:  m,
	}

	// Set up ACK tracking if enabled
	if cfg.enableACK {
		w.tracker = newACKTracker()
		w.pollerStop = make(chan struct{})
		w.resendCh = make(chan resendItem, 100)
		w.resendsDone = make(chan struct{})
		w.poller = newACKPoller(
			w.logger,
			w.tracker,
			w.httpClient,
			baseURL,
			cfg.token,
			channelID,
			cfg.ackPollInterval,
			cfg.ackTimeout,
			cfg.maxRetries,
			w.resendCh,
			m,
			cfg.tel,
		)
	}

	return w, nil
}

func (w *worker) run() {
	defer close(w.done)
	w.logger.Info("Starting HEC worker")

	// Start ACK poller if enabled
	if w.poller != nil {
		go w.poller.run(w.pollerStop)
		go w.processResends()
	}

	load := w.load.view()
	batch := make([]hecItem, 0, min(load.batchSize, DefaultChannelSize))
	timer := time.NewTimer(w.cfg.batchTimeout)
	defer timer.Stop()

	flush := func() {
		w.sendBatch(batch)
		batch = batch[:0]
	}
	// adopt takes over a changed load.
	adopt := func() {
		load = w.load.view()
		if len(batch) > 0 && (w.id >= load.workers || len(batch) >= load.batchSize) {
			flush()
			timer.Reset(w.cfg.batchTimeout)
		}
	}
	exit := func() {
		if len(batch) > 0 {
			flush()
		}
		w.stopACKPoller()
		w.logger.Info("HEC worker exiting - output stopped")
	}
	for {
		// A change goes before the next event. When both are there, a worker that has just
		// sent something would otherwise take one more, although it has to pause.
		select {
		case <-load.changed:
			adopt()
		default:
		}
		// A paused worker leaves the events to the others, so it needs another sign
		// that the output stops.
		items, stopping := w.dataChan, (<-chan struct{})(nil)
		if w.id >= load.workers {
			items, stopping = nil, w.load.stopping
		}
		select {
		case <-load.changed:
			adopt()

		case <-stopping:
			exit()
			return

		case item, ok := <-items:
			if !ok {
				// Channel closed, so all that was in it is in the batches.
				exit()
				return
			}

			batch = append(batch, item)
			if len(batch) >= load.batchSize {
				flush()
				timer.Reset(w.cfg.batchTimeout)
			}

		case <-timer.C:
			if len(batch) > 0 {
				flush()
			}
			timer.Reset(w.cfg.batchTimeout)
		}
	}
}

// processResends handles resend payloads from the ACK poller.
// These are pre-serialized batch payloads that need to be re-POSTed to HEC.
func (w *worker) processResends() {
	defer close(w.resendsDone)
	for item := range w.resendCh {
		resp, err := w.postEvents(item.payload)
		if err != nil {
			w.logger.Error("Failed to resend batch", zap.Error(err))
			w.metrics.recordSendError(context.Background(), err.kind)
			item.sends.Settle(err)
			continue
		}
		// Track the new ackId from the resend, preserving the accumulated retry count
		if resp.AckID != nil {
			w.tracker.trackWithRetries(*resp.AckID, item.payload, item.retryCount, item.sends)
			continue
		}
		item.sends.Settle(nil)
	}
}

// stopACKPoller stops the ACK poller and waits for it to finish, then closes the resend channel.
func (w *worker) stopACKPoller() {
	if w.pollerStop == nil {
		return
	}
	close(w.pollerStop)
	<-w.poller.done
	close(w.resendCh)
	<-w.resendsDone
	// Batches still awaiting their ACK were never confirmed as indexed.
	w.tracker.failAll(errors.New("HEC output stopped before the batch was acknowledged"))
}

// sendBatch sends items in as many requests as the size limit asks for.
func (w *worker) sendBatch(items []hecItem) {
	ctx := context.Background()
	raw, ends, err := w.encodeBatch(items)
	if err != nil {
		w.logger.Error("Failed to build HEC payload", zap.Error(err))
		w.metrics.recordBatchSize(ctx, int64(len(items)))
		w.metrics.recordSendError(ctx, errorTypeEncode)
		sendsOf(items).Settle(err)
		return
	}

	start := 0
	for len(items) > 0 {
		payload, n, need := w.bodies.next(raw, start, ends)
		if n == 0 {
			err := fmt.Errorf("event needs a request of %d bytes, over the limit of %d", need, w.cfg.maxContentLen)
			w.logger.Error("Dropping an event that is too large", zap.Error(err))
			w.metrics.recordSendError(ctx, errorTypeEventTooLarge)
			n = 1
			sendsOf(items[:n]).Settle(err)
			if m := w.load.meter.Load(); m != nil {
				m.Skip()
			}
		} else {
			w.sendRequest(payload, ends[n-1]-start, n, sendsOf(items[:n]))
		}
		start = ends[n-1]
		items, ends = items[n:], ends[n:]
	}
}

// sendsOf returns the settle functions of the items that a count run tracks.
func sendsOf(items []hecItem) count.Sends {
	var sends count.Sends
	for _, item := range items {
		if item.sent != nil {
			sends = append(sends, item.sent)
		}
	}
	return sends
}

// sendRequest posts one request with the given number of events, which had rawSize bytes
// before compression.
func (w *worker) sendRequest(payload []byte, rawSize, events int, sends count.Sends) {
	ctx := context.Background()
	meter, volume := w.load.meter.Load(), capacity.Volume{Events: int64(events), Bytes: int64(rawSize), WireBytes: int64(len(payload))}
	if meter != nil && !meter.Begin(volume) {
		sends.Settle(capacity.ErrEnded)
		return
	}
	w.metrics.recordBatchSize(ctx, int64(events))

	// The batch POST covers many records from many emit spans, so it is a
	// standalone operation span carrying the batch size. The indexing
	// confirmation is traced separately in the ACK poller.
	_, span := output.StartSendSpan(w.ctx, w.cfg.tel, "blitz.output.hec.send")
	span.SetAttributes(attribute.Int("blitz.batch.size", events))
	defer span.End()

	startTime := time.Now()
	resp, err := w.postEvents(payload)
	if meter != nil {
		if settle := w.measured(meter, volume, resp, err); settle != nil {
			sends = append(sends, settle)
		}
	}
	latency := output.DurationMillis(time.Since(startTime))

	if resp != nil {
		w.metrics.recordRequestLatency(ctx, latency)
		w.metrics.recordRequestSize(ctx, int64(len(payload)))
	}
	if err != nil {
		span.RecordError(err)
		w.logger.Error("Failed to send HEC events", zap.Error(err), zap.Int("batch_size", events))
		w.metrics.recordSendError(ctx, err.kind)
		sends.Settle(err)
		return
	}

	w.metrics.recordLogRate(ctx, float64(events))

	// With ACKs on, the batch counts once Splunk confirms it was indexed.
	if w.tracker != nil && resp.AckID != nil {
		w.await(*resp.AckID, payload, sends)
	} else {
		sends.Settle(nil)
	}

	w.logger.Debug("HEC batch sent successfully",
		zap.Int("batch_size", events),
		zap.Int64p("ack_id", resp.AckID),
	)
}

// encodeBatch returns the events of items one after the other, and where each one
// ends.
func (w *worker) encodeBatch(items []hecItem) (raw []byte, ends []int, err error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	ends = make([]int, 0, len(items))

	for _, item := range items {
		if err := encoder.Encode(w.formatEvent(item.rec)); err != nil {
			return nil, nil, fmt.Errorf("encode event: %w", err)
		}
		ends = append(ends, buf.Len())
	}

	return buf.Bytes(), ends, nil
}

// jsonSourceType is Splunk's own sourcetype for JSON.
const jsonSourceType = "_json"

// sourceType returns the sourcetype of an event, empty to leave it to Splunk. Parsed
// says that the event is sent as an object instead of its line.
func (w *worker) sourceType(record output.LogRecord, parsed bool) string {
	if w.cfg.sourceType != "" {
		return w.cfg.sourceType
	}
	named := record.Metadata.SplunkSourceType
	if named != "" && !parsed {
		return named
	}
	switch isObject := isJSONObject(record.Message); {
	case named != "" && isObject:
		return named
	case parsed || isObject:
		// The sourcetype of a line that is not JSON does not fit its parsed form.
		return jsonSourceType
	}
	return ""
}

// isJSONObject reports whether a line is one JSON object. Under _json, Splunk drops
// text that is not JSON and still accepts the request.
func isJSONObject(line string) bool {
	line = strings.TrimLeft(line, " \t\r\n")
	return strings.HasPrefix(line, "{") && stdjson.Valid([]byte(line))
}

func (w *worker) formatEvent(record output.LogRecord) hecEvent {
	var eventData any
	isParsed := false

	if w.cfg.eventFormat == config.HECEventFormatParsed && record.ParseFunc != nil {
		parsed, err := record.ParseFunc(record.Message)
		if err == nil {
			eventData, isParsed = parsed, true
		} else {
			// Fall back to raw on parse error
			eventData = record.Message
		}
	} else {
		eventData = record.Message
	}

	timestamp := float64(record.Metadata.Timestamp.UnixMilli()) / 1000.0
	if record.Metadata.Timestamp.IsZero() {
		timestamp = float64(time.Now().UnixMilli()) / 1000.0
	}

	return hecEvent{
		Time:       timestamp,
		Host:       w.hostname,
		Source:     w.cfg.source,
		SourceType: w.sourceType(record, isParsed),
		Index:      w.cfg.index,
		Event:      eventData,
	}
}

// postEvents sends one request. The response is nil when there was none from HEC,
// and is there beside the error when HEC refused the request.
func (w *worker) postEvents(payload []byte) (*hecResponse, *sendError) {
	url := w.baseURL + eventEndpoint

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, transportError(fmt.Errorf("create request: %w", err))
	}

	req.Header.Set("Authorization", "Splunk "+w.cfg.token)
	req.Header.Set("Content-Type", "application/json")
	if w.cfg.compression == config.HECCompressionGzip {
		req.Header.Set("Content-Encoding", "gzip")
	}
	if w.cfg.enableACK {
		req.Header.Set("X-Splunk-Request-Channel", w.channelID)
	}

	resp, err := w.httpClient.Do(req)
	if err != nil {
		return nil, transportError(fmt.Errorf("send request: %w", err))
	}
	defer resp.Body.Close()

	accepted := resp.StatusCode >= 200 && resp.StatusCode <= 299
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	var hecResp hecResponse
	decodeErr := json.NewDecoder(bytes.NewReader(body)).Decode(&hecResp)
	switch {
	case decodeErr == nil && hecResp.Code != 0:
		if accepted && (hecResp.Code == hecCodeNearQueueCapacity || hecResp.Code == hecCodeNearACKCapacity) {
			return &hecResp, nil
		}
		return &hecResp, codeError(hecResp.redacted(w.cfg.token), resp.StatusCode)
	case !accepted:
		// A body without a HEC error code, as from a proxy.
		return nil, statusError(resp.StatusCode)
	case decodeErr == nil:
		return &hecResp, nil
	case readErr != nil:
		return nil, transportError(fmt.Errorf("read response: %w", readErr))
	default:
		return nil, &sendError{kind: errorTypeInvalidResponse, err: fmt.Errorf("decode response (status %d): %w", resp.StatusCode, decodeErr)}
	}
}

// SupportedTelemetry returns the telemetry types this output can consume.
func (h *HEC) SupportedTelemetry() []telemetry.Type {
	return []telemetry.Type{telemetry.Logs}
}

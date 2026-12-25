package routing

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/pluginhost"
	"github.com/observiq/blitz/output"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/telemetry"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

const (
	// outputQueue is how many calls to Consume wait for a plugin, as for each output
	// of a fan-out.
	outputQueue = 100
	// maxRequest limits a request to a plugin. gRPC libraries take 4 MiB unless told
	// otherwise.
	maxRequest = 4<<20 - 1
	// maxTries is how often a batch is sent. It is below the number of restarts in a
	// row that a plugin gets, so that one batch that crashes the plugin cannot use
	// them up.
	maxTries = 3
	// firstRetry is the wait before a batch is sent again. It doubles each time.
	firstRetry = time.Second

	// outputType and translatorType are the output_type of plugins in the metrics. The
	// scope attribute "output" has the name.
	outputType     = "plugin"
	translatorType = "translator"
	// mixedTypes is the telemetry_type of a request with records of several types.
	mixedTypes = "mixed"
)

var (
	errOutputStopped = errors.New("the output is stopped")
	errBadRejection  = errors.New("the plugin rejected a record that was not in the batch, so nobody knows which one it means")
)

// OutputOptions says what NewOutputs connects.
type OutputOptions struct {
	// Plugins have been launched. One without the Output capability is left alone.
	Plugins []*pluginhost.Plugin
	// Alone says that the run has no other output. A full queue then makes the
	// writer wait. Otherwise it drops the record, so that no output slows another.
	Alone bool
	// Telemetry has the logger and the providers.
	Telemetry embed.TelemetrySettings
	// Clock times the waits. Nil is the real one.
	Clock clockwork.Clock
}

// Outputs hands records to plugins with the Output capability. Stop it after
// everything that makes records and before the plugins.
type Outputs struct {
	outputs     []*pluginOutput
	translators []*pluginOutput // from Connect. They are stopped by Translators.
	router      *Router
	logger      *zap.Logger
}

// NewOutputs starts to wait for records. The plugins can be run later.
func NewOutputs(opts OutputOptions) (*Outputs, error) {
	logger := opts.Telemetry.Logger
	if logger == nil {
		logger = zap.NewNop()
	}
	clock := opts.Clock
	if clock == nil {
		clock = clockwork.NewRealClock()
	}
	var outputs []*pluginOutput
	for _, p := range opts.Plugins {
		desc := p.Description()
		if desc.GetOutput() == nil {
			continue
		}
		o, err := newPluginOutput(p, desc.GetOutput().GetTypeUrls(), opts.Alone, opts.Telemetry, logger, clock)
		if err != nil { // Safety net: a broken meter provider.
			return nil, errors.Join(err, (&Outputs{outputs: outputs}).Stop(context.Background()))
		}
		o.only = desc.GetProducer() == nil && desc.GetTranslator() == nil && desc.GetEffector() == nil && desc.GetDatagenProvider() == nil
		outputs = append(outputs, o)
	}
	return newOutputs(outputs, opts.Telemetry.MeterProvider, logger)
}

func newOutputs(outputs []*pluginOutput, mp metric.MeterProvider, logger *zap.Logger) (*Outputs, error) {
	m := &Outputs{outputs: outputs, logger: logger}
	var err error
	if m.router, err = NewRouter(mp, m.Consumers()...); err != nil {
		return nil, errors.Join(err, m.Stop(context.Background()))
	}
	return m, nil
}

// Connect puts the translators next to the plugins that deliver. Call it before
// everything else that asks who takes what.
func (m *Outputs) Connect(t *Translators, mp metric.MeterProvider) error {
	m.translators = t.outputs
	var err error
	m.router, err = NewRouter(mp, m.Consumers()...)
	return err
}

// Consumers returns the plugins that take records, for the records of others.
func (m *Outputs) Consumers() []Consumer {
	var consumers []Consumer
	for _, o := range slices.Concat(m.outputs, m.translators) {
		consumers = append(consumers, o)
	}
	return consumers
}

// Signals returns the native signals that a plugin takes.
func (m *Outputs) Signals() []telemetry.Type {
	var signals []telemetry.Type
	for _, signal := range nativeSignals {
		if len(m.router.byType[signal.typeURL]) > 0 {
			signals = append(signals, signal.telemetry)
		}
	}
	return signals
}

// Measurable returns the output for a measurement of its capacity, and the name of its
// plugin. It is nil unless there is only one plugin, and that has no other capability. A
// nil m stands for no plugin that is an output.
func (m *Outputs) Measurable() (capacity.Output, string) {
	if m == nil || len(m.outputs) != 1 || len(m.translators) > 0 || !m.outputs[0].only || !m.outputs[0].alone {
		return nil, ""
	}
	return m.outputs[0], m.outputs[0].plugin.Name()
}

// CheckUse returns an error for each plugin that would get no record, as there is
// for a built-in output. signals are what the generators make. If the plugin has
// other capabilities the user may want those, so it is only logged.
func (m *Outputs) CheckUse(signals []telemetry.Type, producers *Producers) error {
	made := map[string]bool{}
	for _, signal := range nativeSignals {
		made[signal.typeURL] = slices.Contains(signals, signal.telemetry)
	}
	if producers != nil {
		for _, p := range producers.producers {
			for typeURL := range p.source.routes {
				made[typeURL] = true
			}
		}
	}
	for _, o := range m.translators {
		made[o.pair.GetToTypeUrl()] = true
	}
	var errs []error
	for _, o := range m.outputs {
		if slices.ContainsFunc(o.types, func(typeURL string) bool { return made[typeURL] }) {
			continue
		}
		if o.only {
			errs = append(errs, fmt.Errorf("nothing makes a type that the output plugin %q takes: %s",
				o.plugin.Name(), shorten(strings.Join(o.types, ", "))))
			continue
		}
		m.logger.Warn("nothing makes a type that the plugin takes, so its output does nothing", zap.String("plugin", o.plugin.Name()))
	}
	return errors.Join(errs...)
}

// Stop takes no more records and hands over the ones that wait, for half of the time
// that ctx has, or ten seconds. Then it gives up on the rest.
func (m *Outputs) Stop(ctx context.Context) error { return stopAll(ctx, m.outputs) }

func stopAll(ctx context.Context, outputs []*pluginOutput) error {
	patience := stopTimeout
	if deadline, ok := ctx.Deadline(); ok {
		patience = time.Until(deadline) / 2
	}
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	errs := make([]error, len(outputs))
	var wg sync.WaitGroup
	for i, o := range outputs {
		wg.Go(func() { errs[i] = o.stop(ctx) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// outputPlugin is the part of pluginhost.Plugin that an output uses.
type outputPlugin interface {
	Name() string
	Status() pluginhost.Status
	Done() <-chan struct{}
	Consume(context.Context, *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error)
	Generate(context.Context, *pluginv1.GenerateRequest, func([]*pluginv1.Record) error) error
}

// pluginOutput is a Consumer that delivers to one plugin. A plugin takes one Consume
// at a time, so it has one goroutine behind its queue.
//
// With a pair it translates instead: it hands each batch to the plugin, reads what the
// plugin made of it, and routes that onward.
type pluginOutput struct {
	plugin  outputPlugin
	kind    string // the output_type in the metrics
	limit   int    // for the records of a request, in bytes
	types   []string
	alone   bool
	only    bool // the plugin has no other capability
	clock   clockwork.Clock
	tel     embed.TelemetrySettings
	logger  *zap.Logger // samples each message
	metrics *output.Metrics
	probe   capacity.Probe
	waiting atomic.Int64 // records in the queue

	pair   *pluginv1.Translation // nil for an output
	onward *Source
	turn   chan struct{} // has one place, for the translations of one plugin

	queue chan []*parcelRecord
	ctx   context.Context // ends when there is no time left to deliver
	abort context.CancelFunc
	ended chan struct{} // closed after run
	lost  int           // records that Stop gave up on, once ended is closed

	// closing ends when Stop begins, which frees the writers that wait for room. mu
	// guards the end of queue against them.
	closing context.Context
	close   context.CancelFunc
	mu      sync.RWMutex
	closed  bool
}

// parcelRecord is a record on its way, with the call it came in.
type parcelRecord struct {
	record *pluginv1.Record
	size   int // in a request
	call   *call
}

// call settles the hold on a count permit once every record of a call to Consume is
// settled. Those of a translator are settled by the outputs behind it, hence the lock.
type call struct {
	counted bool // the call came with a permit
	sent    func(error)

	mu   sync.Mutex
	left int
	err  error
}

func (r *parcelRecord) settle(err error) {
	c := r.call
	c.mu.Lock()
	defer c.mu.Unlock()
	c.err = cmp.Or(c.err, err)
	if c.left--; c.left == 0 {
		c.sent(c.err)
	}
}

func newPluginOutput(p outputPlugin, types []string, alone bool, tel embed.TelemetrySettings, logger *zap.Logger, clock clockwork.Clock) (*pluginOutput, error) {
	return (&pluginOutput{plugin: p, kind: outputType, limit: maxRequest, types: slices.Clone(types), alone: alone, clock: clock, tel: tel}).start(p.Name(), logger)
}

// start fills in the rest and begins to wait for records. The name is for metrics.
func (o *pluginOutput) start(name string, logger *zap.Logger) (*pluginOutput, error) {
	metrics, err := output.NewMetrics(output.WithOutputPosition(o.tel.MeterProvider, name))
	if err != nil {
		return nil, fmt.Errorf("build output metrics: %w", err)
	}
	o.metrics = metrics
	o.queue, o.ended = make(chan []*parcelRecord, outputQueue), make(chan struct{})
	o.logger = logger.With(zap.String("plugin", o.plugin.Name())).WithOptions(zap.WrapCore(func(core zapcore.Core) zapcore.Core {
		return zapcore.NewSamplerWithOptions(core, time.Second, 1, 100) // As for a fan-out.
	}))
	if err := metrics.InitObservable(o); err != nil { // Safety net, as above.
		return nil, fmt.Errorf("init observable metrics: %w", err)
	}
	o.ctx, o.abort = context.WithCancel(context.Background())
	o.closing, o.close = context.WithCancel(context.Background())
	metrics.BlitzOutputActiveWorkersGauge.Record(o.ctx, 1, o.kind)
	go o.run()
	return o, nil
}

// ObserveBlitzOutputQueueSize implements output.ObservableCallbacks.
func (o *pluginOutput) ObserveBlitzOutputQueueSize(_ context.Context, observer metric.Int64Observer) error {
	observer.Observe(o.waiting.Load())
	return nil
}

func (o *pluginOutput) TypeURLs() []string { return o.types }

// Done and failure let JoinCount see the end of the plugin.
func (o *pluginOutput) Done() <-chan struct{} { return o.plugin.Done() }

func (o *pluginOutput) failure() error {
	status := o.plugin.Status()
	if status.State != pluginhost.StateFailed {
		return nil
	}
	return fmt.Errorf("plugin %q failed for good: %w", o.plugin.Name(), status.Err)
}

// Consume queues records for the plugin. All of them share the permit in ctx.
func (o *pluginOutput) Consume(ctx context.Context, records []*pluginv1.Record) []Failure {
	var failures []Failure
	shared := &call{counted: count.Counted(ctx)}
	var accepted []*parcelRecord
	var indexes []int
	for i, rec := range records {
		size := proto.Size(rec)
		size += protowire.SizeTag(1) + protowire.SizeVarint(uint64(size)) // #nosec G115 -- never negative
		if size > o.limit {
			failures = append(failures, Failure{i, fmt.Errorf("%w: it takes %d bytes, and the limit for a plugin is %d", ErrUnusable, size, o.limit)})
			continue
		}
		accepted, indexes = append(accepted, &parcelRecord{rec, size, shared}), append(indexes, i)
	}
	if len(accepted) == 0 {
		return failures
	}
	shared.left, shared.sent = len(accepted), count.Hold(ctx)
	if err := o.enqueue(ctx, accepted); err != nil {
		shared.sent(err)
		for _, i := range indexes {
			failures = append(failures, Failure{i, err})
		}
	}
	return failures
}

func (o *pluginOutput) enqueue(ctx context.Context, records []*parcelRecord) error {
	o.mu.RLock()
	defer o.mu.RUnlock()
	select {
	case <-o.plugin.Done():
		return cmp.Or(o.failure(), errOutputStopped)
	default:
	}
	if o.closed || o.closing.Err() != nil {
		return errOutputStopped
	}
	o.waiting.Add(int64(len(records)))
	err := o.push(ctx, records)
	if err != nil {
		o.waiting.Add(-int64(len(records)))
		return err
	}
	for _, r := range records {
		o.metrics.BlitzOutputEntriesReceivedCounter.Add(ctx, 1, o.kind, signalName(r.record))
	}
	return nil
}

// push returns an error when the records are not in the queue.
func (o *pluginOutput) push(ctx context.Context, records []*parcelRecord) error {
	if !o.alone {
		select {
		case o.queue <- records:
			return nil
		default:
		}
		o.logger.Warn("the queue of the output plugin is full, records dropped", zap.Int("records", len(records)))
		o.countLost(o.metrics.BlitzOutputFanoutDroppedCounter.Add, records)
		return fmt.Errorf("plugin %q: %w", o.plugin.Name(), output.ErrQueueFull)
	}
	select {
	case o.queue <- records:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("plugin %q is busy: %w", o.plugin.Name(), ctx.Err())
	case <-o.plugin.Done():
		return cmp.Or(o.failure(), errOutputStopped)
	case <-o.closing.Done():
		return errOutputStopped
	}
}

func (o *pluginOutput) countLost(add func(context.Context, int64, string, string, string, ...metric.AddOption), records []*parcelRecord) {
	for _, r := range records {
		add(context.Background(), 1, o.kind, signalName(r.record), o.plugin.Name())
	}
}

// run hands the queue to the plugin, in order and in batches as large as what is
// there allows. It never waits for a batch to fill up.
func (o *pluginOutput) run() {
	defer close(o.ended)
	var next []*parcelRecord
	for {
		if len(next) == 0 {
			var ok bool
			if next, ok = <-o.queue; !ok {
				return
			}
		}
		var batch []*parcelRecord
		size := 0
		for len(next) > 0 && size+next[0].size <= o.limit {
			size += next[0].size
			batch, next = append(batch, next[0]), next[1:]
			if len(next) == 0 {
				select {
				case next = <-o.queue: // Nil once the queue is closed and empty.
				default:
				}
			}
		}
		o.waiting.Add(-int64(len(batch)))
		o.deliver(batch, size)
	}
}

// deliver sends a batch until the plugin has it, and settles its records.
func (o *pluginOutput) deliver(batch []*parcelRecord, size int) {
	req := &pluginv1.ConsumeRequest{Records: make([]*pluginv1.Record, len(batch)), Translation: o.pair}
	kind := signalName(batch[0].record)
	for i, r := range batch {
		req.Records[i] = r.record
		if signalName(r.record) != kind {
			kind = mixedTypes
		}
	}
	ctx, span := output.StartSendSpan(o.ctx, o.tel, "blitz.output.plugin.send")
	// Records that were translated are settled when the results are.
	var translated []*parcelRecord
	results := newResults(slices.ContainsFunc(batch, func(r *parcelRecord) bool { return o.pair != nil && r.call.counted }), func(err error) {
		for _, r := range translated {
			r.settle(err)
		}
	})
	rejected, err := o.send(ctx, req, kind, size, results)
	if err != nil {
		span.RecordError(err)
	}
	span.End()

	var lost []*parcelRecord
	for i, r := range batch {
		why := err
		if reason, ok := rejected[i]; ok {
			why = fmt.Errorf("plugin %q rejected the record: %s", o.plugin.Name(), reason)
			o.logger.Warn("the plugin rejected a record", zap.String("telemetry_type", signalName(r.record)), zap.String("reason", reason))
			o.metrics.BlitzOutputSendErrorsCounter.Add(ctx, 1, o.kind, signalName(r.record))
		}
		if why == nil {
			o.metrics.BlitzOutputEntryRateCounter.Add(ctx, 1, o.kind, signalName(r.record))
			if o.pair != nil {
				translated = append(translated, r)
				continue
			}
		} else {
			lost = append(lost, r)
		}
		r.settle(why)
	}
	results.settle()
	switch {
	case len(lost) == 0:
		return
	case o.ctx.Err() != nil:
		o.lost += len(lost) // Stop reports them all at once.
		return
	case errors.Is(err, capacity.ErrEnded):
		return
	case err != nil:
		o.logger.Warn("the plugin did not take a batch", zap.Int("records", len(batch)), zap.Error(err))
	}
	if !o.alone {
		o.countLost(o.metrics.BlitzOutputFanoutWriteErrorsCounter.Add, lost)
	}
}

// send calls the plugin. It waits while the plugin restarts, and repeats the call
// only after UNAVAILABLE, which is also what a crash in the middle of it gives. It
// returns the reasons of rejected records by their position.
func (o *pluginOutput) send(ctx context.Context, req *pluginv1.ConsumeRequest, kind string, size int, results *results) (map[int]string, error) {
	if m := o.probe.Meter(); m != nil {
		return o.sendMeasured(ctx, m, req, size, results)
	}
	wait := firstRetry
	for try := 1; ; {
		if err := o.awaitPlugin(ctx); err != nil {
			return nil, err
		}
		began := o.clock.Now()
		rejected, err := o.call(ctx, req, results)
		if errors.Is(err, pluginhost.ErrNotRunning) {
			o.pause(ctx, restartPoll) // The plugin did not see it, so it was no try.
			continue
		}
		o.metrics.BlitzOutputRequestSizeHistogram.Record(ctx, int64(size), o.kind, kind)
		o.metrics.BlitzOutputRequestLatencyHistogram.Record(ctx, output.DurationMillis(o.clock.Since(began)), o.kind, kind)
		if err == nil {
			return rejected, nil
		}
		o.metrics.BlitzOutputSendErrorsCounter.Add(ctx, 1, o.kind, kind)
		if status.Code(err) != codes.Unavailable || try == maxTries || ctx.Err() != nil {
			return nil, err
		}
		o.logger.Warn("the plugin is not available, and gets the batch again", zap.Int("try", try), zap.Error(err))
		o.pause(ctx, wait)
		try, wait = try+1, 2*wait
	}
}

func (o *pluginOutput) call(ctx context.Context, req *pluginv1.ConsumeRequest, results *results) (map[int]string, error) {
	if o.pair != nil {
		return o.translate(ctx, req, results)
	}
	resp, err := o.plugin.Consume(ctx, req)
	if err != nil {
		return nil, err
	}
	return rejections(resp, len(req.GetRecords()))
}

// awaitPlugin returns when the plugin takes calls, or with an error when it never
// will again.
func (o *pluginOutput) awaitPlugin(ctx context.Context) error {
	for {
		if ctx.Err() != nil {
			return errOutputStopped
		}
		switch o.plugin.Status().State {
		case pluginhost.StateRunning:
			return nil
		case pluginhost.StateFailed, pluginhost.StateStopped:
			return cmp.Or(o.failure(), errOutputStopped)
		}
		o.pause(ctx, restartPoll)
	}
}

// pause ends early when ctx does or the plugin is gone.
func (o *pluginOutput) pause(ctx context.Context, d time.Duration) {
	timer := o.clock.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.Chan():
	case <-o.plugin.Done():
	case <-ctx.Done():
	}
}

// rejections returns the reasons by position in the batch.
func rejections(resp *pluginv1.ConsumeResponse, records int) (map[int]string, error) {
	rejected := map[int]string{}
	for _, r := range resp.GetRejected() {
		if uint64(r.GetIndex()) >= uint64(records) { // #nosec G115 -- never negative
			return nil, fmt.Errorf("%w: index %d of %d records", errBadRejection, r.GetIndex(), records)
		}
		rejected[int(r.GetIndex())] = shorten(r.GetReason())
	}
	return rejected, nil
}

func (o *pluginOutput) stop(ctx context.Context) error {
	o.close()
	o.mu.Lock()
	if !o.closed {
		o.closed = true
		close(o.queue)
	}
	o.mu.Unlock()
	select {
	case <-o.ended:
	case <-ctx.Done():
	}
	o.abort()
	<-o.ended // Consume of a plugin returns when its context ends.
	o.metrics.BlitzOutputActiveWorkersGauge.Record(context.Background(), 0, o.kind)
	if o.lost == 0 {
		return nil
	}
	o.logger.Warn("the plugin was too slow to stop in order, records abandoned", zap.Int("records", o.lost))
	return fmt.Errorf("plugin %q did not take the last %d records in time", o.plugin.Name(), o.lost)
}

// signalName is the telemetry_type of a record in the metrics: the native signals
// under the name they have everywhere, and other types under that of the message.
func signalName(rec *pluginv1.Record) string {
	typeURL := rec.GetPayload().GetTypeUrl()
	for _, signal := range nativeSignals {
		if signal.typeURL == typeURL {
			return string(signal.telemetry)
		}
	}
	return messageName(typeURL)
}

func messageName(typeURL string) string {
	return shorten(typeURL[strings.LastIndex(typeURL, "/")+1:])
}

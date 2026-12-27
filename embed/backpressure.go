package embed

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/runtime"
	"github.com/observiq/blitz/telemetry"
)

var (
	errBusy    = errors.New("the consumer is busy")
	errStopped = errors.New("the embed runner has stopped")
)

// channel is one signal on its way to the consumer of the host. It adds the attributes of
// Host.Resource to each record and counts errors. With BackpressureBlock that is all. Otherwise a goroutine of its own calls the consumer, one batch at
// a time and in order, so that a module does not have to wait for it. The goroutine
// lives as long as there are batches.
type channel[R any] struct {
	signal   telemetry.Type
	setting  ConsumerBackpressure
	attrs    map[string]any // Workers read it at the same time, so nothing writes to it.
	resource func(*R) *map[string]any
	consume  func(context.Context, []R) error
	metrics  *runtime.Metrics
	logger   *zap.Logger
	used     atomic.Bool // a module has sent something

	// slots has an entry for each batch in the buffer.
	slots chan struct{}
	// stopped closes when no more batches are taken.
	stopped chan struct{}
	// aborted is done when Stop gives up on the consumer.
	aborted context.Context
	abort   context.CancelFunc

	mu      sync.Mutex
	queue   []batch[R]
	idle    chan struct{} // of the goroutine: closed when it ends, nil while there is none
	claimed bool          // a runner uses the channel
}

// batch is what a module sent, until the consumer has had it.
type batch[R any] struct {
	ctx     context.Context // without the end of the module's call
	allowed time.Duration   // how long the module lets a call take, or 0
	records []R
	settle  func(error) // settles the hold on the count permit
}

func newChannel[R any](signal telemetry.Type, setting ConsumerBackpressure, attrs map[string]any, resource func(*R) *map[string]any,
	consume func(context.Context, []R) error, metrics *runtime.Metrics, logger *zap.Logger) *channel[R] {
	c := &channel[R]{signal: signal, setting: setting, attrs: attrs, resource: resource, consume: consume, metrics: metrics, logger: logger}
	if setting.Mode != BackpressureBlock {
		c.slots, c.stopped = make(chan struct{}, setting.BufferSize), make(chan struct{})
		c.aborted, c.abort = context.WithCancel(context.Background()) // #nosec G118 -- stop calls it
	}
	return c
}

// send is the Consume method that modules call.
func (c *channel[R]) send(ctx context.Context, records []R) error {
	if c.unused() { // Workers would slow each other down if all of them wrote.
		c.used.Store(true)
	}
	if c.setting.Mode == BackpressureBlock {
		return c.call(ctx, records)
	}
	b := batch[R]{ctx: context.WithoutCancel(ctx), records: slices.Clone(records)}
	if deadline, ok := ctx.Deadline(); ok {
		// Also if it is over already, which is not the same as no deadline.
		b.allowed = max(time.Until(deadline), 1)
	}
	if c.setting.Mode == BackpressureBuffer {
		select {
		case c.slots <- struct{}{}:
		case <-c.stopped:
			return errStopped
		case <-ctx.Done():
			return fmt.Errorf("the buffer for %s is full: %w", c.signal, ctx.Err())
		}
	}
	c.mu.Lock()
	if isClosed(c.stopped) {
		c.mu.Unlock()
		return errStopped
	}
	// Before the consumer can have the batch, and after the last error, which leaves the
	// permit to the module.
	b.settle = count.Hold(ctx)
	busy := c.idle != nil
	if c.setting.Mode == BackpressureDrop && busy {
		c.mu.Unlock()
		// No error, since the module did nothing wrong and should not slow down. The
		// record does not count, because a part of its permit failed.
		b.settle(errBusy)
		c.dropped(len(records))
		return nil
	}
	c.queue = append(c.queue, b)
	if !busy {
		c.idle = make(chan struct{})
		go c.deliver(c.idle)
	}
	c.mu.Unlock()
	return nil
}

// deliver hands batches to the consumer until there are none.
func (c *channel[R]) deliver(idle chan<- struct{}) {
	defer close(idle)
	for {
		c.mu.Lock()
		if len(c.queue) == 0 {
			c.queue, c.idle = nil, nil
			c.mu.Unlock()
			return
		}
		b := c.queue[0]
		c.queue[0] = batch[R]{} // The array lives on.
		c.queue = c.queue[1:]
		c.mu.Unlock()
		if c.setting.Mode == BackpressureBuffer {
			<-c.slots
		}
		c.deliverOne(b)
	}
}

func (c *channel[R]) deliverOne(b batch[R]) {
	ctx, cancel := context.WithCancel(b.ctx)
	defer cancel()
	defer context.AfterFunc(c.aborted, cancel)()
	if b.allowed > 0 {
		var end context.CancelFunc
		ctx, end = context.WithTimeout(ctx, b.allowed)
		defer end()
	}
	err := c.call(ctx, b.records)
	if err != nil {
		// The module has gone on, so nobody else would tell.
		c.logger.Error("The consumer returned an error",
			zap.String("telemetry_type", string(c.signal)), zap.Error(err))
	}
	b.settle(err)
}

func (c *channel[R]) call(ctx context.Context, records []R) error {
	if len(c.attrs) > 0 {
		records = c.add(records)
	}
	err := c.consume(ctx, records)
	if err != nil {
		c.metrics.BlitzEmbedConsumerErrorsCounter.Add(context.Background(), 1, string(c.signal))
	}
	return err
}

// add returns a copy of records that has the attributes of the host.
func (c *channel[R]) add(records []R) []R {
	// The slice and the maps in it belong to the module, which may share them between
	// records and workers.
	records = slices.Clone(records)
	var last, merged map[string]any
	for i := range records {
		r := c.resource(&records[i])
		// Records that share a map share the merged one too. That saves most of the work.
		if *r == nil || !sameMap(*r, last) {
			last, merged = *r, c.merge(*r)
		}
		*r = merged
	}
	return records
}

func (c *channel[R]) merge(own map[string]any) map[string]any {
	out := make(map[string]any, len(c.attrs)+len(own))
	maps.Copy(out, c.attrs)
	maps.Copy(out, own)
	return out
}

func sameMap(a, b map[string]any) bool {
	return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
}

func (c *channel[R]) dropped(records int) {
	c.metrics.BlitzEmbedRecordsDroppedCounter.Add(context.Background(), int64(records), string(c.signal))
}

// claim makes the channel that of one runner. It works once, since Stop ends it. A channel
// that blocks has nothing to end, so any number of runners can have it.
func (c *channel[R]) claim() bool {
	if c.setting.Mode == BackpressureBlock {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	first := !c.claimed
	c.claimed = true
	return first
}

// stop takes no more batches, and waits until the consumer has had the ones that are
// there, or until ctx ends. Then it drops them.
func (c *channel[R]) stop(ctx context.Context) error {
	if c.setting.Mode == BackpressureBlock {
		return nil
	}
	defer c.abort()
	c.mu.Lock()
	close(c.stopped)
	idle := c.idle
	c.mu.Unlock()
	if idle == nil {
		return nil
	}
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
	}
	c.mu.Lock()
	rest := c.queue
	c.queue = nil
	running := c.idle != nil
	c.mu.Unlock()
	if !running { // The consumer was done at the same moment.
		return nil
	}
	records := 0
	for _, b := range rest {
		b.settle(errStopped)
		records += len(b.records)
	}
	if records > 0 {
		c.dropped(records)
	}
	return fmt.Errorf("the consumer of %s was not done in time, %d records in the buffer are lost: %w", c.signal, records, ctx.Err())
}

func (c *channel[R]) unused() bool { return !c.used.Load() }

func (c *channel[R]) attributes() map[string]any { return c.attrs }

func (c *channel[R]) backpressure() ConsumerBackpressure { return c.setting }

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

type (
	logChannel    struct{ *channel[LogRecord] }
	metricChannel struct{ *channel[MetricPoint] }
	traceChannel  struct{ *channel[Span] }
	flowChannel   struct{ *channel[FlowRecord] }
)

func (c logChannel) ConsumeLogs(ctx context.Context, records []LogRecord) error {
	return c.send(ctx, records)
}

func (c metricChannel) ConsumeMetrics(ctx context.Context, points []MetricPoint) error {
	return c.send(ctx, points)
}

func (c traceChannel) ConsumeTraces(ctx context.Context, spans []Span) error {
	return c.send(ctx, spans)
}

func (c flowChannel) ConsumeFlows(ctx context.Context, records []FlowRecord) error {
	return c.send(ctx, records)
}

func (c Config) validateBackpressure() error {
	for _, l := range c.links(Host{}) {
		switch s := l.setting; {
		case s.Mode < BackpressureBlock || s.Mode > BackpressureBuffer:
			return fmt.Errorf("the backpressure for %s has the unknown mode %d", l.signal, s.Mode)
		case s.Mode == BackpressureBuffer && s.BufferSize < 1:
			return fmt.Errorf("the backpressure for %s needs a BufferSize of 1 or more, got %d", l.signal, s.BufferSize)
		case s.Mode != BackpressureBuffer && s.BufferSize != 0:
			return fmt.Errorf("the backpressure for %s has a BufferSize, which works only with BackpressureBuffer", l.signal)
		}
	}
	return nil
}

// channels are the consumers of a host that Wire made. A runner stops them after its modules.
type channels []link

// claimChannels returns the channels of host. It is an error if they do not have the
// settings of c, since a setting would have no effect then.
func (c Config) claimChannels(host Host) (channels, error) {
	var found channels
	for _, l := range c.links(host) {
		var has ConsumerBackpressure
		w, ok := l.consumer.(wired)
		if ok {
			has = w.backpressure()
		}
		if has != l.setting {
			return nil, fmt.Errorf("the backpressure for %s is not that of the consumer in Host: "+
				"call Config.Wire with the final settings, and use the Host that it changed for the modules and for Start", l.signal)
		}
		if ok {
			found = append(found, l)
		}
	}
	for _, l := range found {
		if !l.consumer.(wired).claim() {
			return nil, fmt.Errorf("another start has used the consumer of %s: call Config.Wire again, with the original consumers", l.signal)
		}
	}
	return found, nil
}

// stop delivers what the channels still have.
func (cs channels) stop(ctx context.Context) error {
	var all error
	for _, l := range cs {
		all = errors.Join(all, l.consumer.(wired).stop(ctx))
	}
	return all
}

// warnUnused tells of settings and attributes that no batch has met although a module
// yields the signal. The runner cannot ask a module which consumer it was constructed with.
func (cs channels) warnUnused(logger *zap.Logger, modules []ProducerModule) {
	for _, l := range cs {
		w := l.consumer.(wired)
		if !w.unused() || l.setting.Mode == BackpressureBlock && len(w.attributes()) == 0 {
			continue
		}
		for _, m := range modules {
			if yields(m, l.signal) {
				logger.Warn("No records went through the consumer that Config.Wire put into the Host. If the module has sent some, "+
					"it was constructed with another one, and they miss the backpressure setting and the attributes in Host.Resource",
					zap.String("module", m.Name()), zap.String("telemetry_type", string(l.signal)))
			}
		}
	}
}

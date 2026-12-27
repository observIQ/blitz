package embed

import "context"

// Runner is the embedded blitz lifecycle handle returned by New.
//
// Implementations are constructed via New and are not instantiated by
// hosts directly. Start dispatches every configured ProducerModule's
// output through the Host's consumers; Stop terminates module execution
// and flushes pending records to the bound consumers.
type Runner interface {
	// Start begins running every configured module. Returns once all
	// modules have signaled successful startup, or on the first start
	// error.
	Start(ctx context.Context, host Host) error

	// Stop terminates module execution and flushes pending records.
	// Stop honors ctx.Done() to bound shutdown time. Records that the
	// consumers have not taken by then are lost, which is an error.
	Stop(ctx context.Context) error
}

// BackpressureMode selects how a Runner handles consumer slowness on
// each signal channel.
type BackpressureMode int

const (
	// BackpressureBlock blocks the producing module until the consumer
	// accepts the batch. Default.
	BackpressureBlock BackpressureMode = iota

	// BackpressureDrop drops the batch while the consumer is busy with an
	// earlier one. The dropped records are counted in the
	// blitz.embed.records_dropped metric.
	BackpressureDrop

	// BackpressureBuffer queues up to BufferSize batches in memory. When
	// the buffer is full, behavior reverts to Block.
	BackpressureBuffer
)

// ConsumerBackpressure configures backpressure for one signal channel.
type ConsumerBackpressure struct {
	Mode BackpressureMode
	// BufferSize is how many batches BackpressureBuffer holds, at least 1. The
	// other modes have no buffer and need 0.
	BufferSize int
}

// Config configures a Runner returned by New.
//
// Modules is typed []ProducerModule so that the compiler rejects any
// EffectorModule at the call site — embed.New cannot accept modules
// whose effects land outside blitz's process.
type Config struct {
	// Modules lists the ProducerModules the Runner will operate.
	Modules []ProducerModule

	// Logs, Metrics, Traces, Flows configure backpressure per signal channel.
	// Zero values mean BackpressureBlock. Any other mode takes effect through
	// Wire, and Runner.Start returns an error without it.
	Logs    ConsumerBackpressure
	Metrics ConsumerBackpressure
	Traces  ConsumerBackpressure
	Flows   ConsumerBackpressure
}

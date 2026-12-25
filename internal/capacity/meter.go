package capacity

import (
	"sync"
	"time"

	"github.com/jonboulle/clockwork"
)

// Meter counts what an output sends, and closes it for good at the data limit, at the
// first failed request, or when the measurement ends. The output asks it before every
// request, so nothing leaves after that. It is safe for concurrent use.
type Meter struct {
	limit int64
	clock clockwork.Clock
	done  chan struct{} // closed by the first stop

	mu     sync.Mutex
	totals Totals
	// charged is what counts towards the limit.
	charged int64
	at      time.Time // when totals.Busy was brought up to date
	reason  StopReason
	detail  string
	fetched chan Fetch
}

// Totals are the counts since the start.
type Totals struct {
	Sent      Volume // requests that went out, answered or not
	Accepted  Volume // requests that the target took
	Confirmed Volume // those that it acknowledged, or took without acknowledgment
	Requests  int64  // answered requests
	Open      int    // requests on their way
	// Busy is the time of all requests together, those on their way included.
	Busy time.Duration
	// Held is the time of the writes that had to wait for the target.
	Held    time.Duration
	Skipped int64
}

func (v *Volume) add(o Volume) {
	v.Events += o.Events
	v.Bytes += o.Bytes
	v.WireBytes += o.WireBytes
}

func (v Volume) minus(o Volume) Volume {
	return Volume{Events: v.Events - o.Events, Bytes: v.Bytes - o.Bytes, WireBytes: v.WireBytes - o.WireBytes}
}

// heldAfter is how long a write takes at least if it had to wait. One that only fills a
// buffer takes some microseconds.
const heldAfter = 50 * time.Microsecond

// NewMeter returns a meter that lets at most limit bytes out. They are those of the
// request bodies, before or after compression, whichever is more.
func NewMeter(limit int64, clock clockwork.Clock) *Meter {
	return &Meter{limit: limit, clock: clock, done: make(chan struct{}), at: clock.Now(), fetched: make(chan Fetch, 16)}
}

// Begin asks for permission to send a request. After true, Accept or Fail has to follow.
func (m *Meter) Begin(v Volume) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.reason != "" {
		return false
	}
	size := max(v.Bytes, v.WireBytes)
	if size > m.limit-m.charged {
		m.stop(StopData, "")
		return false
	}
	m.pass()
	m.charged += size
	m.totals.Sent.add(v)
	m.totals.Open++
	return true
}

// Accept ends a request that the target took. The function that it returns says once
// whether the target acknowledged it. Without acknowledgment, call it with nil right away.
func (m *Meter) Accept(v Volume) func(error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.answered()
	m.totals.Accepted.add(v)
	return func(err error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if err != nil {
			m.stop(StopOverload, err.Error())
			return
		}
		m.totals.Confirmed.add(v)
	}
}

// Fail ends a request that failed, because the target had too much to do or for another
// reason.
func (m *Meter) Fail(overload bool, detail string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.answered()
	reason := StopError
	if overload {
		reason = StopOverload
	}
	m.stop(reason, detail)
}

// held adds the time of a write to Totals.Held if the target made it wait.
func (m *Meter) held(took time.Duration) {
	if took < heldAfter {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.totals.Held += took
}

// Fetched tells the measurement about a response. If nobody waits for it, it is dropped.
func (m *Meter) Fetched(f Fetch) {
	select {
	case m.fetched <- f:
	default:
	}
}

// Skip counts an event that is too large for any request.
func (m *Meter) Skip() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.totals.Skipped++
}

// Stop lets no further request out. Only the first reason counts.
func (m *Meter) Stop(reason StopReason, detail string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stop(reason, detail)
}

// Done is closed once no request goes out anymore.
func (m *Meter) Done() <-chan struct{} { return m.done }

// Stopped returns why no request goes out anymore, or an empty reason.
func (m *Meter) Stopped() (StopReason, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reason, m.detail
}

// Totals returns the counts up to now.
func (m *Meter) Totals() Totals {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pass()
	return m.totals
}

// The caller of the following holds m.mu.

func (m *Meter) stop(reason StopReason, detail string) {
	if m.reason == "" {
		m.reason, m.detail = reason, detail
		close(m.done)
	}
}

func (m *Meter) answered() {
	m.pass()
	m.totals.Open--
	m.totals.Requests++
}

// pass adds the time since the last call for the requests on their way.
func (m *Meter) pass() {
	now := m.clock.Now()
	m.totals.Busy += time.Duration(m.totals.Open) * now.Sub(m.at)
	m.at = now
}

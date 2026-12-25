package push

import (
	"errors"
	"fmt"
	"time"

	"github.com/observiq/blitz/embed"
)

// ErrBadLimit is returned for a policy with a limit below 1.
var ErrBadLimit = errors.New("the limit of a push policy has to be 1 or more")

// Policy is what happens when a connection is slower than the generators. It belongs
// to one connection, and there is none for a whole hub.
//
// Backpressure is a part of what is simulated, so an adapter uses the policy of the real
// system. A constructor takes a setting where the real system has one, and an adapter
// passes it on under the same name. Where the real system has none, there is none
// here either, and no way around that. The zero value is Block.
type Policy struct {
	mode  embed.BackpressureMode
	limit int // records in the queue. Block has no queue.
	// evict makes room for a new record by dropping the oldest.
	evict bool
	// writeTime is how long one write can take before the client counts as stuck and is
	// disconnected. Zero is as long as it takes.
	writeTime time.Duration
}

// Block makes the publisher wait until the connection has taken the record to write it.
// There is no queue.
func Block() Policy { return Policy{} }

// Drop queues up to limit records and drops new ones beyond that. The publisher never
// waits.
func Drop(limit int) Policy { return Policy{mode: embed.BackpressureDrop, limit: limit} }

// Buffer queues up to size records, and makes the publisher wait beyond that.
func Buffer(size int) Policy { return Policy{mode: embed.BackpressureBuffer, limit: size} }

// Retain queues the last limit records, and drops the oldest for a new one. The
// publisher never waits. This is the retention of a log such as that of Kafka, where a
// consumer that fetches too late misses the oldest records.
func Retain(limit int) Policy {
	return Policy{mode: embed.BackpressureBuffer, limit: limit, evict: true}
}

// sseWriteTime is as long as generators wait for a write.
const sseWriteTime = 5 * time.Second

// SSE is the policy of Server-Sent Events. The server writes to the response, and that
// blocks once the client stops reading. The protocol has no setting for it. As HTTP servers
// with a write timeout do, this one ends the connection when a write takes too long. So a
// client sees a break, and can connect again, instead of a gap that nothing tells it of.
func SSE() Policy { return Policy{writeTime: sseWriteTime} }

func (p Policy) validate() error {
	if p.mode != embed.BackpressureBlock && p.limit < 1 {
		return fmt.Errorf("%w, got %d", ErrBadLimit, p.limit)
	}
	return nil
}

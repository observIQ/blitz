package push

import "github.com/observiq/blitz/embed"

// Message is one published record. Exactly one field is set. All connections share it,
// so nobody may change it.
type Message struct {
	Log    *embed.LogRecord
	Metric *embed.MetricPoint
	Span   *embed.Span
	Flow   *embed.FlowRecord
}

// Delivery is a message on its way to one connection.
type Delivery struct {
	// Message is what to write.
	Message *Message

	// sent settles the hold that this delivery has on the count permit of the record.
	sent func(error)
	// taken closes when the delivery leaves the inbox. If that is because the
	// connection was closed, lost is set before.
	taken chan struct{}
	lost  error
}

// Settle says what became of the delivery: nil if the client has it. Whoever has the
// delivery calls this once. That is the publisher until it is in an inbox, then the
// connection, and after the write its Semantics. It is safe on any goroutine.
func (d *Delivery) Settle(err error) { d.sent(err) }

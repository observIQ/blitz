package push

import (
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/telemetry"
)

// Message is one published record. Exactly one of the four signals is set. All
// connections share it, so nobody may change it.
type Message struct {
	Log    *embed.LogRecord
	Metric *embed.MetricPoint
	Span   *embed.Span
	Flow   *embed.FlowRecord
	// Frame is the record as HubOptions.Encode returned it. It is set once a connection
	// has the message, and not yet for the Selector.
	Frame []byte
}

// Signal returns which of the four it is.
func (m *Message) Signal() telemetry.Type {
	switch {
	case m.Log != nil:
		return telemetry.Logs
	case m.Metric != nil:
		return telemetry.Metrics
	case m.Span != nil:
		return telemetry.Traces
	}
	return telemetry.Flows
}

// Delivery is a message on its way to one connection.
type Delivery struct {
	// Message is what to write.
	Message *Message

	// sent settles the hold that this delivery has on the count permit of the record.
	sent func(error)
	// accepted is set if the publisher has to wait, and closes when it may go on. If
	// that is because the connection was closed, lost is set before.
	accepted chan struct{}
	lost     error
}

// Settle says what became of the delivery: nil if the client has it. Whoever has the
// delivery calls this once. That is the publisher until it is in an inbox, then the
// connection, and after the write its Semantics. It is safe on any goroutine.
func (d *Delivery) Settle(err error) { d.sent(err) }

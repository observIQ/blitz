package push

// Selector decides which connections get a message. It is the extension point for
// every way of matching: the wildcards of MQTT topics, the partitions that the consumers
// of a Kafka group divide between them, and the subjects and queue groups of NATS.
//
// It is asked once for each message, on the goroutine that publishes, so it must be
// safe for concurrent use and quick.
type Selector interface {
	// Select returns the connections that get m, each once. active has all that get
	// records now, in the order in which they became active, and is never empty. It is
	// the whole set, because a group picks one of its members.
	//
	// active is shared: it must not be changed, but it or a part of it can be the
	// result. A selector that keeps an index can ignore it and follow
	// Hooks.OnTransition instead. If it then returns a connection that is over, the
	// message counts as lost for that one.
	Select(m *Message, active []*Conn) []*Conn
}

// Broadcast selects every connection.
type Broadcast struct{}

// Select implements Selector.
func (Broadcast) Select(_ *Message, active []*Conn) []*Conn { return active }

package push

// Semantics decides when a record that was written to a connection is delivered. It is
// the extension point for acknowledgments, as in MQTT QoS 1 and 2, and for the offsets
// that consumers commit, as in Kafka.
type Semantics interface {
	// Written is called after each write, with its result, on the goroutine that
	// serves the connection. The next record is written once it returns.
	//
	// It has to see to it that d.Settle is called once, now or later, or a finite run
	// never ends. One that waits for an answer keeps d and settles it from wherever
	// the answer arrives. When Conn.Serve has returned, the adapter has to settle
	// what is still kept, with an error.
	Written(d *Delivery, err error)
}

// FireAndForget takes a record for delivered as soon as it is written, and awaits no
// answer.
type FireAndForget struct{}

// Written implements Semantics.
func (FireAndForget) Written(d *Delivery, err error) { d.Settle(err) }

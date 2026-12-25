package push

import (
	"context"
	"fmt"
)

// Adapter speaks one wire protocol. It is the contract of every protocol in which
// Blitz pushes, whether the adapter runs in this process or in a plugin, and
// pushtest.Contract tests whether it is kept.
//
// The adapter owns the sockets and the goroutines, and the hub knows the connections.
// For each client, the adapter does this on a goroutine of that client:
//
//  1. Hub.Connect registers the connection. WithPolicy says what the real system does
//     with a slow client, and WithSemantics when it takes a record for delivered.
//  2. The handshake. If it fails, Conn.Close ends the connection. No record comes
//     before it is over, and a client that does not finish it is not waited for forever.
//  3. Conn.Serve writes the frames, until the connection is over. Its context ends when
//     the client leaves, which the adapter notices also while there is nothing to write.
//
// Once Conn.Done is closed, the adapter closes the socket or lets it time out, so that a
// write that is stuck returns.
type Adapter interface {
	// Name is the output_type in the metrics, such as "sse".
	Name() string

	// Encode returns the frame of a record: the bytes that a client gets for it. It is
	// called once for each record that has a connection to go to, on the goroutine of the
	// generator, so it must be safe for concurrent use. The connections share the frame.
	// What differs between them, such as the number of a packet, is up to the write.
	//
	// An error is that of the record, which then reaches nobody. The connections go on.
	Encode(ctx context.Context, m *Message) ([]byte, error)

	// Start takes clients for hub and returns once they can connect. ctx is for the start
	// alone. It is called once. After an error nothing keeps running.
	Start(ctx context.Context, hub *Hub) error

	// Stop takes no more clients, calls Hub.Stop, which lets those that are there have
	// what they were handed, and then ends what the adapter runs. It returns once all of
	// that is over, and at the latest when ctx ends. It can be called again.
	Stop(ctx context.Context) error
}

// Start makes a hub for an adapter and starts the adapter. The hub is what generators
// write to. To end both, call Adapter.Stop.
//
// The adapter gets its records straight from the hub, on goroutines of this process. The
// output type and the encoder in opts are those of the adapter.
func Start(ctx context.Context, a Adapter, opts HubOptions) (*Hub, error) {
	opts.OutputType, opts.Encode = a.Name(), a.Encode
	hub := NewHub(opts)
	if err := a.Start(ctx, hub); err != nil {
		// Without a client there is nothing to wait for.
		_ = hub.Stop(ctx)
		return nil, fmt.Errorf("start the push adapter %q: %w", a.Name(), err)
	}
	return hub, nil
}

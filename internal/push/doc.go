// Package push is the engine behind every protocol in which Blitz is the server and
// pushes telemetry to clients that hold a connection open.
//
// A Registry knows who is connected. It has no goroutines and knows nothing of any
// wire format: a wire adapter accepts the clients, registers a connection for each,
// and ends them.
package push

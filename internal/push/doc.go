// Package push is the engine behind every protocol in which Blitz is the server and
// pushes telemetry to clients that hold a connection open.
//
// A Hub takes the telemetry of the generators and hands each record to every active
// connection. A Registry knows who is connected. Neither has a goroutine or knows
// anything of a wire format. A wire adapter does the rest: it accepts a client, calls
// Hub.Connect, does the handshake, and then writes what Conn.Serve gives it.
//
// To stop, an adapter first takes no more clients, then calls Hub.Stop, and last waits
// for its own goroutines.
package push

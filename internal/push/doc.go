// Package push is the engine behind every protocol in which Blitz is the server and
// pushes telemetry to clients that hold a connection open.
//
// A Hub takes the telemetry of the generators and hands each record to the connections
// it is for. A Registry knows who is connected. Neither has a goroutine or knows
// anything of a wire format. An Adapter does the rest: it accepts a client, calls
// Hub.Connect, does the handshake, and then writes what Conn.Serve gives it. Start brings
// a hub and an adapter together.
//
// Protocols also differ in who gets a record, which is up to a Selector, in when it is
// delivered, which is up to the Semantics of the connection, and in what happens to a
// slow client, which is up to its Policy.
//
// To stop, an adapter first takes no more clients, then calls Hub.Stop, and last waits
// for its own goroutines.
package push

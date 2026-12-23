// Package coordination connects several Blitz instances over NATS so they can
// share one simulation: who is in it, what state each instance holds, and what
// events happen.
//
// It is transport only. It emits no simulated telemetry and does not interpret
// payloads, which are bytes with a type name and a version.
//
// A Node offers three ways to share data, with different guarantees:
//
//   - State (SetState, Snapshot, Watch) is a value one instance owns under a
//     name. Every other instance ends up with the latest value, including one
//     that joins later, reconnects, or lost a message.
//   - Events (Publish, Subscribe) are delivered at most once, to the instances
//     subscribed at the time. A subscriber learns how many it missed.
//   - Documents (Offer, Fetch) are for data too large for one NATS message. A
//     reader gets all of it unaltered, or an error.
//
// Nothing a Node returns is ordered by arrival: Snapshot is sorted by name, and
// CompareEvents gives events an order every instance agrees on. The wire format
// is documented in docs/coordination.md.
package coordination

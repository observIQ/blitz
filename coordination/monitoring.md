# Coordination Metrics Reference

## Quick Reference

| Metric | Type | Unit | Description |
|--------|------|------|-------------|
| [`blitz.coordination.events_missed`](#blitzcoordinationevents_missed) | Counter | `{event}` | total number of events a subscription did not receive |
| [`blitz.coordination.members`](#blitzcoordinationmembers) | Gauge | `{instance}` | number of live instances in the simulation, including this one |
| [`blitz.coordination.messages`](#blitzcoordinationmessages) | Counter | `{message}` | total number of coordination messages exchanged with other instances |
| [`blitz.coordination.messages_rejected`](#blitzcoordinationmessages_rejected) | Counter | `{message}` | total number of received coordination messages that were ignored as unreadable |

---

## Metrics Detail

### blitz.coordination.events_missed

| Property | Value |
|----------|-------|
| **Type** | Counter |
| **Unit** | `{event}` |
| **Meter** | `coordination` |
| **Stability** | Stable |
| **Description** | total number of events a subscription did not receive |

**Usage:**
```go
blitzCoordinationEventsMissedCounter.Add(ctx, 1)
```

---

### blitz.coordination.members

| Property | Value |
|----------|-------|
| **Type** | Gauge |
| **Unit** | `{instance}` |
| **Meter** | `coordination` |
| **Stability** | Stable |
| **Description** | number of live instances in the simulation, including this one |

**Usage:**
```go
blitzCoordinationMembersGauge.Record(ctx, 1)
```

---

### blitz.coordination.messages

| Property | Value |
|----------|-------|
| **Type** | Counter |
| **Unit** | `{message}` |
| **Meter** | `coordination` |
| **Stability** | Stable |
| **Description** | total number of coordination messages exchanged with other instances |
| **Attributes** |`direction`, `kind` |

**Attributes:**

| Name | Type | Required | Values |
|------|------|----------|--------|
| `direction` | string | ✓ | - |
| `kind` | string | ✓ | - |

**Usage:**
```go
// Type-safe wrapper with required attributes
blitzCoordinationMessagesCounter.Add(ctx, 1, directionValue, kindValue)
```

---

### blitz.coordination.messages_rejected

| Property | Value |
|----------|-------|
| **Type** | Counter |
| **Unit** | `{message}` |
| **Meter** | `coordination` |
| **Stability** | Stable |
| **Description** | total number of received coordination messages that were ignored as unreadable |
| **Attributes** |`reason` |

**Attributes:**

| Name | Type | Required | Values |
|------|------|----------|--------|
| `reason` | string | ✓ | - |

**Usage:**
```go
// Type-safe wrapper with required attributes
blitzCoordinationMessagesRejectedCounter.Add(ctx, 1, reasonValue)
```

---



---

**Generated:** `make generate-o11y` | **Registry:** `coordination/monitoring/` | **Templates:** `weaver/templates/`
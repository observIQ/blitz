# Push Metrics Reference

## Quick Reference

| Metric | Type | Unit | Description |
|--------|------|------|-------------|
| [`blitz.push.entries_dropped`](#blitzpushentries_dropped) | Counter | `{entry}` | total number of entries that a push connection did not get, counted for each connection |

---

## Metrics Detail

### blitz.push.entries_dropped

| Property | Value |
|----------|-------|
| **Type** | Counter |
| **Unit** | `{entry}` |
| **Meter** | `push` |
| **Stability** | Stable |
| **Description** | total number of entries that a push connection did not get, counted for each connection |
| **Attributes** |`output_type`, `telemetry_type`, `drop_reason` |

**Attributes:**

| Name | Type | Required | Values |
|------|------|----------|--------|
| `output_type` | string | ✓ | - |
| `telemetry_type` | string | ✓ | - |
| `drop_reason` | enum | ✓ | `full`, `evicted`, `timeout`, `closed` |

**Usage:**
```go
// Type-safe wrapper with required attributes
blitzPushEntriesDroppedCounter.Add(ctx, 1, outputTypeValue, telemetryTypeValue, dropReasonValue)
```

---



---

**Generated:** `make generate-o11y` | **Registry:** `push/monitoring/` | **Templates:** `weaver/templates/`
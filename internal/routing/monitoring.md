# Routing Metrics Reference

## Quick Reference

| Metric | Type | Unit | Description |
|--------|------|------|-------------|
| [`blitz.routing.records`](#blitzroutingrecords) | Counter | `{record}` | total number of records a producer handed over for routing |
| [`blitz.routing.records_dropped`](#blitzroutingrecords_dropped) | Counter | `{record}` | total number of records that did not reach every consumer that should have had them |
| [`blitz.plugin.tick_overruns`](#blitzplugintick_overruns) | Counter | `{tick}` | total number of ticks that were not done when the next one was due |
| [`blitz.plugin.ticks`](#blitzpluginticks) | Counter | `{tick}` | total number of times a plugin was asked for the records of a tick |

---

## Metrics Detail

### blitz.routing.records

| Property | Value |
|----------|-------|
| **Type** | Counter |
| **Unit** | `{record}` |
| **Meter** | `routing` |
| **Stability** | Stable |
| **Description** | total number of records a producer handed over for routing |
| **Attributes** |`producer` |

**Attributes:**

| Name | Type | Required | Values |
|------|------|----------|--------|
| `producer` | string | ✓ | - |

**Usage:**
```go
// Type-safe wrapper with required attributes
blitzRoutingRecordsCounter.Add(ctx, 1, producerValue)
```

---

### blitz.routing.records_dropped

| Property | Value |
|----------|-------|
| **Type** | Counter |
| **Unit** | `{record}` |
| **Meter** | `routing` |
| **Stability** | Stable |
| **Description** | total number of records that did not reach every consumer that should have had them |
| **Attributes** |`producer`, `drop_reason` |

**Attributes:**

| Name | Type | Required | Values |
|------|------|----------|--------|
| `producer` | string | ✓ | - |
| `drop_reason` | enum | ✓ | `undeclared`, `unconsumed`, `unusable`, `failed` |

**Usage:**
```go
// Type-safe wrapper with required attributes
blitzRoutingRecordsDroppedCounter.Add(ctx, 1, producerValue, dropReasonValue)
```

---

### blitz.plugin.tick_overruns

| Property | Value |
|----------|-------|
| **Type** | Counter |
| **Unit** | `{tick}` |
| **Meter** | `routing` |
| **Stability** | Stable |
| **Description** | total number of ticks that were not done when the next one was due |
| **Attributes** |`plugin_name` |

**Attributes:**

| Name | Type | Required | Values |
|------|------|----------|--------|
| `plugin_name` | string | ✓ | - |

**Usage:**
```go
// Type-safe wrapper with required attributes
blitzPluginTickOverrunsCounter.Add(ctx, 1, pluginNameValue)
```

---

### blitz.plugin.ticks

| Property | Value |
|----------|-------|
| **Type** | Counter |
| **Unit** | `{tick}` |
| **Meter** | `routing` |
| **Stability** | Stable |
| **Description** | total number of times a plugin was asked for the records of a tick |
| **Attributes** |`plugin_name`, `tick_result` |

**Attributes:**

| Name | Type | Required | Values |
|------|------|----------|--------|
| `plugin_name` | string | ✓ | - |
| `tick_result` | enum | ✓ | `completed`, `failed` |

**Usage:**
```go
// Type-safe wrapper with required attributes
blitzPluginTicksCounter.Add(ctx, 1, pluginNameValue, tickResultValue)
```

---



---

**Generated:** `make generate-o11y` | **Registry:** `routing/monitoring/` | **Templates:** `weaver/templates/`
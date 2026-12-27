# Runtime Metrics Reference

## Quick Reference

| Metric | Type | Unit | Description |
|--------|------|------|-------------|
| [`blitz.embed.consumer_errors`](#blitzembedconsumer_errors) | Counter | `{error}` | total number of calls that the consumer of the embedding program answered with an error |
| [`blitz.embed.records_dropped`](#blitzembedrecords_dropped) | Counter | `{record}` | total number of records that the consumer of the embedding program did not get, because it was busy or Blitz stopped |
| [`blitz.module.startup.duration`](#blitzmodulestartupduration) | Histogram | `ms` | time to start a single module during session startup |
| [`blitz.session.startup.duration`](#blitzsessionstartupduration) | Histogram | `ms` | time to start all modules in the session |
| [`blitz.startup.duration`](#blitzstartupduration) | Histogram | `ms` | time from process start to the service running |

---

## Metrics Detail

### blitz.embed.consumer_errors

| Property | Value |
|----------|-------|
| **Type** | Counter |
| **Unit** | `{error}` |
| **Meter** | `runtime` |
| **Stability** | Stable |
| **Description** | total number of calls that the consumer of the embedding program answered with an error |
| **Attributes** |`telemetry_type` |

**Attributes:**

| Name | Type | Required | Values |
|------|------|----------|--------|
| `telemetry_type` | string | ✓ | - |

**Usage:**
```go
// Type-safe wrapper with required attributes
blitzEmbedConsumerErrorsCounter.Add(ctx, 1, telemetryTypeValue)
```

---

### blitz.embed.records_dropped

| Property | Value |
|----------|-------|
| **Type** | Counter |
| **Unit** | `{record}` |
| **Meter** | `runtime` |
| **Stability** | Stable |
| **Description** | total number of records that the consumer of the embedding program did not get, because it was busy or Blitz stopped |
| **Attributes** |`telemetry_type` |

**Attributes:**

| Name | Type | Required | Values |
|------|------|----------|--------|
| `telemetry_type` | string | ✓ | - |

**Usage:**
```go
// Type-safe wrapper with required attributes
blitzEmbedRecordsDroppedCounter.Add(ctx, 1, telemetryTypeValue)
```

---

### blitz.module.startup.duration

| Property | Value |
|----------|-------|
| **Type** | Histogram |
| **Unit** | `ms` |
| **Meter** | `runtime` |
| **Stability** | Stable |
| **Description** | time to start a single module during session startup |
| **Attributes** |`module_name` |

**Attributes:**

| Name | Type | Required | Values |
|------|------|----------|--------|
| `module_name` | string | ✓ | - |

**Usage:**
```go
// Type-safe wrapper with required attributes
blitzModuleStartupDurationHistogram.Record(ctx, 1, moduleNameValue)
```

---

### blitz.session.startup.duration

| Property | Value |
|----------|-------|
| **Type** | Histogram |
| **Unit** | `ms` |
| **Meter** | `runtime` |
| **Stability** | Stable |
| **Description** | time to start all modules in the session |

**Usage:**
```go
blitzSessionStartupDurationHistogram.Record(ctx, 1)
```

---

### blitz.startup.duration

| Property | Value |
|----------|-------|
| **Type** | Histogram |
| **Unit** | `ms` |
| **Meter** | `runtime` |
| **Stability** | Stable |
| **Description** | time from process start to the service running |

**Usage:**
```go
blitzStartupDurationHistogram.Record(ctx, 1)
```

---



---

**Generated:** `make generate-o11y` | **Registry:** `runtime/monitoring/` | **Templates:** `weaver/templates/`
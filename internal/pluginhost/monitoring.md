# Pluginhost Metrics Reference

## Quick Reference

| Metric | Type | Unit | Description |
|--------|------|------|-------------|
| [`blitz.plugin.restarts`](#blitzpluginrestarts) | Counter | `{restart}` | total number of attempts to start a plugin again after it failed |
| [`blitz.plugin.state`](#blitzpluginstate) | Gauge | `1` | 1 for the state the plugin is in, 0 for the others it has been in |

---

## Metrics Detail

### blitz.plugin.restarts

| Property | Value |
|----------|-------|
| **Type** | Counter |
| **Unit** | `{restart}` |
| **Meter** | `pluginhost` |
| **Stability** | Stable |
| **Description** | total number of attempts to start a plugin again after it failed |
| **Attributes** |`plugin_name` |

**Attributes:**

| Name | Type | Required | Values |
|------|------|----------|--------|
| `plugin_name` | string | ✓ | - |

**Usage:**
```go
// Type-safe wrapper with required attributes
blitzPluginRestartsCounter.Add(ctx, 1, pluginNameValue)
```

---

### blitz.plugin.state

| Property | Value |
|----------|-------|
| **Type** | Gauge |
| **Unit** | `1` |
| **Meter** | `pluginhost` |
| **Stability** | Stable |
| **Description** | 1 for the state the plugin is in, 0 for the others it has been in |
| **Attributes** |`plugin_name`, `plugin_state` |

**Attributes:**

| Name | Type | Required | Values |
|------|------|----------|--------|
| `plugin_name` | string | ✓ | - |
| `plugin_state` | enum | ✓ | `starting`, `running`, `restarting`, `failed`, `stopped` |

**Usage:**
```go
// Type-safe wrapper with required attributes
blitzPluginStateGauge.Record(ctx, 1, pluginNameValue, pluginStateValue)
```

---



---

**Generated:** `make generate-o11y` | **Registry:** `pluginhost/monitoring/` | **Templates:** `weaver/templates/`
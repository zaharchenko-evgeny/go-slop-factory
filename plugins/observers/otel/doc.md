# otel observer

Exports OpenTelemetry OTLP/HTTP JSON traces and metrics for factory ticks, effects, stage transitions, agent runs, and evaluations.

## Config options (`observers`)

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `name` | string | yes | | Entry name (used as default adapter). |
| `adapter` | string | no | `name` | Set to `otel`. |
| `enabled` | bool | no | `true` | Enables or disables this observer. |
| `endpoint` | string | no | env `OTEL_EXPORTER_OTLP_ENDPOINT` | Collector base URL (`/v1/traces` and `/v1/metrics` are appended). Without an endpoint, spans are not exported while `TRACEPARENT` minting remains active. |
| `endpoint_env` | string | no | `OTEL_EXPORTER_OTLP_ENDPOINT` | Override env var name holding the collector endpoint. |
| `service_name` | string | no | `go-slop-factory` | `service.name` resource attribute. |
| `headers` | map | no | | Extra HTTP headers (merged over `OTEL_EXPORTER_OTLP_HEADERS`). |
| `timeout` | duration string | no | `2s` | HTTP export timeout per batch. |

## Example

```yaml factory
name: demo
observers:
  - name: otel
    adapter: otel
    enabled: true
    service_name: demo-factory
    timeout: 2s
```

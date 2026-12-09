# jsonl observer

Appends redacted telemetry records (ticks, effects, stage transitions, agent runs, evaluations) to a local JSON Lines file.

## Config options (`observers`)

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `name` | string | yes | | Entry name. |
| `adapter` | string | no | `name` | Set to `jsonl`. |
| `enabled` | bool | no | `true` | Enables or disables this observer. |
| `path` | string | no | `<state>/telemetry.jsonl` | Output JSON Lines file path. |

## Example

```yaml factory
name: demo
observers:
  - name: jsonl
    adapter: jsonl
    enabled: true
    path: telemetry.jsonl
```

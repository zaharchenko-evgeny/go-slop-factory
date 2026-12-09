# decisions observer

Records redacted live `TickResult` snapshots (event, facts, rule traces, and effects) into an append-only SQLite database for funnel queries and `factory replay`.

## Config options (`observers`)

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `name` | string | yes | | Entry name. |
| `adapter` | string | no | `name` | Set to `decisions`. |
| `enabled` | bool | no | `true` | Enables or disables this observer. |
| `path` | string | no | `<state>/decisions.sqlite` | SQLite database path (`:memory:` allowed for tests). |

## Example

```yaml factory
name: demo
observers:
  - name: decisions
    adapter: decisions
    enabled: true
    path: decisions.sqlite
```

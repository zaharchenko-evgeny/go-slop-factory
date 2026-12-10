# sqlite run_stats

Reads cumulative task agent run counts, fix-round retries, token counts, and USD spend from the local SQLite journal database.

A task limit reset (`factory task reset-limits` or `factory task reply --reset-limits`) stores a
watermark in the journal. Usage then counts only runs that started after the newest watermark for the
task and environment, while the runs table keeps the full history.

## Config options (`surfaces.<name>.run_stats`)

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `run_stats` | string | no | matches `journal` (`sqlite`) | Set to `sqlite` on surfaces backed by a local SQLite journal. |

## Example

```yaml factory
name: demo
surfaces:
  local:
    type: local
    journal: sqlite
    run_stats: sqlite
```

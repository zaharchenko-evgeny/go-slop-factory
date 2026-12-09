# air run_stats

Queries accumulated task agent run counts, fix rounds, token totals, and USD spend from the JetBrains Air usage REST endpoint for cap enforcement.

## Config options (`surfaces.<name>.run_stats`)

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `run_stats` | string | no | `air` when `project_id` is set and workflow uses `run.*` caps | Set to `air`. |

Authentication and endpoint resolution reuse `extra.base_url` (`AIR_API_URL`) and `extra.token_env` (`AIR_API_TOKEN`).

## Example

```yaml factory
name: demo
surfaces:
  cloud:
    type: air
    project_id: my-project
    run_stats: air
```

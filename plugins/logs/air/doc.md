# air (log sink)

Applies `log.put` effects. It appends one redacted text line per effect:
timestamp, key, kind, then sorted `arg="value"` pairs.

## Config options

Set as a `logs:` entry: the shorthand `air`, or a mapping with `name: air`.

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `name` | string | yes | none | Set to `air`. |
| `path` | string | no | none | File to append to. Without it, lines are discarded (Air keeps its own run log). |

## Environment variables

None.

## Caveats

- Args whose key ends in `url` lose their query string, so signed links never reach the log.
- Other values pass through secret redaction.
- The parent directory of `path` must exist.

## Example

```yaml factory
name: demo
logs:
  - jsonl
  - name: air
    path: logs/air-runs.log
```

```yaml workflow
nodes:
  reviewer:
    agent: reviewer
    on: [pr.opened]
    output: read-only
    outcomes:
      done:
        do: [{ log.put: { run_id: "$run.active_run_id", summary: "$run.summary" } }]
```

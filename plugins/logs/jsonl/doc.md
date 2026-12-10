# jsonl (log sink)

Applies `log.put` effects. It appends one redacted JSON object per effect:
`{at, key, kind, target, args}`.

## Config options

Set as a `logs:` entry: the shorthand `jsonl`, or a mapping with `name: jsonl`.

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `name` | string | yes | none | Set to `jsonl`. |
| `path` | string | no | `$FACTORY_STATE/runs.jsonl` | File to append to. Parent directories are created. |

## Environment variables

| Variable | Description |
|----------|-------------|
| `FACTORY_STATE` | Directory for the default `runs.jsonl`. The system temp dir when unset. |

## Caveats

- The whole line passes through secret redaction.
- Without `path` or `FACTORY_STATE`, the log lands in the temp dir and may not survive a reboot.

## Example

```yaml factory
name: demo
logs: [jsonl]
```

```yaml factory
name: demo
logs:
  - name: jsonl
    path: /var/log/factory/runs.jsonl
```

```yaml workflow
nodes:
  developer:
    agent: developer
    on: [label.added]
    when: 'hasLabel("factory:implement")'
    output: create-pr
    outcomes:
      done:
        do: [{ log.put: { summary: "$run.summary" } }]
```

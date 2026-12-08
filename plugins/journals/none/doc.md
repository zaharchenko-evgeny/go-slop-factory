# none journal

Stateless journal. It stores nothing and every claim succeeds.

## Options

Set the journal name at `surfaces.<name>.journal`.

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| journal | string | no | `none` on `air`, `sqlite` on `local` | Set to `none` to pick this journal. |

## Environment variables

- None.

## Behavior

- It is the default journal of the `air` surface, where Air keeps the state.
- Run lookups return not found. Run, event and effect lists are empty.
- Nothing stops two runs of the same task and node. Duplicate events are not filtered. Pending effects are not retried after a crash.
- Do not use it on a `local` surface unless losing that state is fine.

## Example

```yaml factory
name: demo
surfaces:
  air:
    type: air
    journal: none
```

# none journal

Stateless journal. It stores nothing and every claim succeeds.

## Options

Set the journal name at `surfaces.<name>.journal`.

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| journal | string | no | `none` on `air` | Set to `none` to pick this journal. The `local` surface refuses it. |

## Environment variables

- None.

## Behavior

- It is the default journal of the `air` surface, where Air keeps the state.
- Run lookups return not found. Run and pending event lists are empty, and run counts are zero.
- Nothing stops two runs of the same task and node, or two runs of one `run.start` key. Duplicate events are not filtered. Accepted events are not replayed after a crash. The effect ledger and the stored decisions hold nothing, so every tick is decided from fresh facts.
- It reports that it is not durable. A `local` surface configured with it fails with an error that names the journal and says to use `sqlite`.

## Example

```yaml factory
name: demo
surfaces:
  air:
    type: air
    journal: none
```

# sqlite journal

Durable record of runs, accepted events, and the effects decided and applied for them, in one SQLite file.

## Options

Set the journal name at `surfaces.<name>.journal`.

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| journal | string | no | `sqlite` on `local`, `none` on `air` | Set to `sqlite` to pick this journal. |

The file path is not configurable. The surface passes `journal.sqlite` in its state directory.

## Environment variables

- None.

## Behavior

- It is the default journal of the `local` surface.
- The file opens in WAL mode with a 5 second busy timeout and one writer per process.
- A task and node pair holds at most one active run.
- A run records the key of the `run.start` effect that launched it. A second run with that key is refused unless the earlier run was cancelled or lost. A run that failed holds its key, so it is not run again for the same stage attempt.
- An accepted event stays pending, with its full payload, until it is completed or retired after its last failed attempt.
- The effect ledger records each effect applied for an event, keyed by event key and effect key.
- The `decisions` table stores the effects each tick of an event's chain first decided, keyed by event key and tick key. A replay resumes them. They are deleted when the event is completed or retired.
- The `task_limit_resets` table stores per-task reset watermarks. A reset keeps every run row and only moves the usage window that `TaskUsage` counts.
- The `stage_entries` table counts the stage entries of every task. A task that no journal recorded yet is in its first entry. Every `stage.set` the engine applies that moves the task records one more entry, from a probe or a reconcile tick too, and a task whose tracker reports no attempt count takes its `run.start` key count from here, so a node the task re-enters starts again.
- Opening a journal whose schema is current writes nothing.
- A journal from an older version keeps its `inbox` keys as completed events. The `inbox` and `outbox` tables are dropped.
- The `air` surface passes no path. Use `none` there.

## Example

```yaml factory
name: demo
surfaces:
  local:
    type: local
    journal: sqlite
```

# sqlite journal

Durable record of runs, accepted events and pending effects in one SQLite file.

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
- The `air` surface passes no path. Use `none` there.

## Example

```yaml factory
name: demo
surfaces:
  local:
    type: local
    journal: sqlite
```

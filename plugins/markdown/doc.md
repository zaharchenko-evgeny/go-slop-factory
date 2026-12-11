# markdown tracker

Stores each task as `<path>/<id>.md`: YAML frontmatter plus a Markdown body. Works offline.

## Options

Keys sit under `trackers.<name>`.

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| adapter | string | yes | | Must be `markdown`. |
| path | string | yes | | Task directory. A relative path is resolved against the factory directory. Created if missing. |
| done_state | string | no | | A task whose state equals this is closed on its next stage change. |
| state_mirror | map | no | | Stage to state, written on each stage change. |
| state_rules | map | no | | State to `stop` or `blocked`. |
| scoped_prefixes | list | no | | Label prefixes that allow one label each, such as `risk:`. |

## Environment variables

- None.

## Behavior

- Frontmatter keys: `id`, `title`, `stage`, `state`, `labels`, `fields`, `assignee`, `blockers`, `children`, `closed`, `stage_since`, `updated_at`, `history`, `comments`, `lessons`.
- `factory task submit --blocked-by R1,R2` writes those refs into `blockers`; the task's `blockers_closed` fact stays false until every one of them closes.
- A file without frontmatter fails to load.
- A task id must be a plain file name without a leading dot.
- Stage `done` closes the task.
- Writes go to a temp file and then rename, so a crash leaves the old file.

## Example

```yaml factory
name: demo
trackers:
  local:
    adapter: markdown
    path: tasks
environments:
  app:
    tracker: local
```

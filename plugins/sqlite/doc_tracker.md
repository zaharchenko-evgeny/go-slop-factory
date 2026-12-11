# sqlite tracker

Stores tasks in one SQLite file. Works offline. It is the default tracker.

## Options

Keys sit under `trackers.<name>`.

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| adapter | string | yes | | Must be `sqlite`. |
| path | string | no | `<state>/<factory>/tasks.sqlite` | Database file. Omit to store in the factory's out-of-checkout state directory (`$FACTORY_STATE`, `$XDG_STATE_HOME/factory`, or `~/.local/state/factory`). A relative path is resolved against the factory directory. Parent directories are created. |
| done_state | string | no | | A task whose state equals this is closed on its next stage change. |
| state_mirror | map | no | | Stage to state, written on each stage change. |
| state_rules | map | no | | State to `stop` or `blocked`. |
| scoped_prefixes | list | no | | Label prefixes that allow one label each, such as `risk:`. |

## Environment variables

- None.

## Behavior

- With no `trackers` at all, the factory uses tracker `local` at `<state>/<factory>/tasks.sqlite` and binds it to every environment without a tracker.
- The file opens in WAL mode with a 5 second busy timeout.
- Stage `done` closes the task.
- `factory task submit --blocked-by R1,R2` writes those refs into the task's `blockers` list, which gates `blockers_closed`.

## Example

```yaml factory
name: demo
trackers:
  local:
    adapter: sqlite
    path: /var/lib/factory/demo/tasks.sqlite
environments:
  app:
    tracker: local
```

# cron (event source)

Emits `schedule.tick` events for workflow nodes that set `schedule`.
A node with `schedule` runs on its ticks; no `on:` entry is needed.

## Config options

Set on a workflow node in `workflow.yaml`.

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `schedule` | string | yes | none | 5-field UNIX cron line, or an Air `interval:` line. |
| `timezone` | string | no | `UTC` | IANA timezone for the schedule, for example `Europe/Berlin`. |

### Cron lines

Fields: minute (0-59), hour (0-23), day of month (1-31), month (1-12), day of week (0-7, 0 and 7 are Sunday).
Each field accepts `*`, `a`, `a-b`, `*/n`, `a/n`, `a-b/n`, and comma lists.
Names such as `MON` or `JAN` and macros such as `@daily` are not supported.
When both day fields are restricted, a day matching either one fires.

### Interval lines

`interval: <minute> <hour> <day>` with exactly one `*/n` field.
Fields before it are fixed integers. Fields after it must be `*`.

- `interval: */15 * *`: every 15 minutes.
- `interval: 30 */2 *`: every 2 hours at minute 30.
- `interval: 0 9 */3`: every 3 days at 09:00.

Steps count from 1970-01-01 00:00 in the schedule timezone.

## Environment variables

None.

## Caveats

- Nodes whose agent has `harness: human` are skipped.
- A node emits one tick per effective environment.
- Ticks missed while the daemon is busy are delivered on catch-up. Ticks missed while it is stopped are not.
- A bad expression or timezone fails startup and names the node.

## Example

```yaml workflow
nodes:
  retro:
    agent: retro
    schedule: "0 2 * * *"
    timezone: Europe/Berlin
    when: 'true'
    output: as-instructed
    outcomes:
      nothing: {}
  sweep:
    agent: router
    schedule: "interval: */30 * *"
    output: read-only
    outcomes:
      done: {}
```

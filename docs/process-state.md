# Process state in the tracker

A process keeps its state on a task, so it survives a restart and continues on another machine. The
journal keeps only what a tracker cannot: locks, running agents and delivery retries.

| State | Where | Effect | Read in a rule |
|-------|-------|--------|----------------|
| Current step | stage | `stage.set` | `task.stage` |
| Flag, join of parallel nodes | label | `label.set` | `hasLabel("done:a")` |
| Short value people filter by | field | `field.set` | `task.fields.Area` |
| Data for later steps | readable comment | `state.set` | `state.invoice.total` |
| Work beside the task | subtasks | `subtask.start` | `subtasks.<step>.open` |
| A message or a signal for the task | label `message:<name>`, `signal:<name>` | `message.send`, `signal.send` | `hasLabel("message:paid")` |
| How each step ended | comment | `process.log` | |

## Start a process from an event: `task.create`

A webhook or a schedule tick has no task, so there is nowhere to keep state. `task.create` opens one in the
tracker of the event's environment.

| Arg | Description |
|-----|-------------|
| `title` | Required. |
| `stage` | Required: the stage the process starts in. |
| `body` | Text. A map such as `$event.payload` is written as a list. |
| `labels`, `fields` | Optional. The environment's `scope` fields are added. |
| `key` | Stable ID of the source, such as a message ID. The same key never creates a second task. Without it, only a retry of the same event is recognized. |

GitHub and YouTrack look for the key in the newest 100 issues.

## Keep data: `state.set`

`state.set: { key: invoice, value: <any JSON> }` writes one comment per key and updates it in place.
People see a list, not JSON:

```markdown
**invoice:**

- **note:**
  > Paid late last year.
  > Check the terms.
- **total:** 1500
- **vendor:** ACME
```

Rules read it as `state.invoice`, effect arguments as `$state.invoice.total`. The factory parses the same
text, so a person can correct a value by editing the comment where the tracker lets them. Quotes mark
text that looks like something else: `"42"` is a string. If an edit breaks the list, the task stops with an
error that names the key.

- A condition that reads an unset key does not match. Use `has(state.invoice)` to test for it.
- An `after:` node does not see which outcome the run reported, but it sees `state.*`.
- The value is limited to 32 KiB.
- Everyone who can read the task can read the state. Do not store a secret, and do not store private data in a shared tracker.
- Only comments of the factory count, and on GitHub also those of people with access to the repository.
- There is no lock: two runs that set the same key at once leave the value of one of them.

## Subtasks, messages and the log

A [BPMN diagram](bpmn.md) writes these effects by itself. In YAML they work too:

| Effect | What it does |
|--------|--------------|
| `message.send` | Gives `name` to the task with the ID `task`, or with the `key` of its `task.create`. `payload` becomes `state.<name>`. |
| `signal.send` | Gives `name` to every open task in one of `stages`. |
| `process.log` | Writes `**<step>:** <result>` and `text` as a comment. |
| `subtask.start` | Opens the subtasks of a step. The BPMN plugin fills in what it needs beside `title`, `each` and the other arguments of [its rule](bpmn.md#subtasks). |
| `event.fired` | Counts an event that may come again. `since` is `$task.stage_since`, or `process` for the whole life of the task, and `round` is the count so far, `$state.fired_<event>.round`. |
| `decision.make` | Stores the result of a [DMN decision](dmn.md) as `state.<key>`. |
| `subtask.cancel` | Moves the open subtasks of `step`, or of all steps, to the stage `cancelled`. |

These CEL functions help with conditions:

| Function | Value |
|----------|-------|
| `holds(x)` | `x`, and false where `x` fails, for example on a value nobody set. |
| `minutesIn(["a", "b"])` | How long the task has been in these stages without leaving them. |
| `visitsIn("a", ["a", "b"])` | How often it entered `a` since it has been only in these stages. |
| `reached(state.due)` | Whether the date is over. `now` is the time. |
| `minutesOf("PT90M")` | An ISO 8601 duration in minutes. |
| `fired("reminder")` | How often `event.fired` has counted this event since the task entered its stage. |

## Keep the task readable

- `state.set` replaces the old value. For a log that people follow, add a `comment.put` with a sentence,
  such as `$run.summary`, to the outcome.
- An agent that works for long can report on the way: put the `comment.put` or `state.set` under `actions` of
  its node, and it calls `factory do <action>` as often as it needs.
- Store in `state.set` only what a rule or a later step reads.
- The factory marks its comments with `<!-- factory:... -->`, which Markdown does not show.

## Example

```yaml
nodes:
  parse:
    agent: parser
    on: [stage.changed]
    when: task.stage == "triage" && !has(state.invoice)
    output: read-only
    outcomes:
      parsed:
        do:
          - state.set: { key: invoice, value: $run.invoice }
          - comment.put: $run.summary
  approve:
    agent: approver
    after: [parse]
    when: state.invoice.total > 1000
    output: read-only
    outcomes:
      asked:
        do:
          - stage.set: waiting
rules:
  - id: mail-to-task
    on: [webhook]
    when: event.webhook == "mail"
    do:
      - task.create:
          key: $event.payload.message_id
          title: $event.payload.subject
          body: $event.payload
          stage: triage
```

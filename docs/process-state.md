# Process state in the tracker

A process keeps its state on a task, so it survives a restart and continues on another machine. The
journal keeps only what a tracker cannot: locks, running agents and delivery retries.

| State | Where | Effect | Read in a rule |
|-------|-------|--------|----------------|
| Current step | stage | `stage.set` | `task.stage` |
| Flag, join of parallel nodes | label | `label.set` | `hasLabel("done:a")` |
| Short value people filter by | field | `field.set` | `task.fields.Area` |
| Data for later steps | readable comment | `state.set` | `state.invoice.total` |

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

## Keep the task readable

- `state.set` replaces the old value. For a log that people follow, add a `comment.put` with a sentence,
  such as `$run.summary`, to the outcome.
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

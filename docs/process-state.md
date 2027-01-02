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
| `process.log` | Writes how the step ended as a comment: `text` as it is, or a sentence such as “Build” is done. when there is none. A step that failed or was stopped always says so first. |
| `subtask.start` | Opens a subtask with `title` and `body` in `stage`, also in another `environment`, or [the parts](#let-an-agent-split-a-task) of the task. In a BPMN diagram it opens the [subtasks of a step](bpmn.md#subtasks), which waits for them. |
| `subtask.report` | Writes a comment on the task that this one is a part of. Does nothing when there is none. |
| `subtask.cancel` | Moves the open subtasks of `step`, or of all steps, to the stage `cancelled`. |

Two CEL functions help with conditions. `holds(x)` is false where `x` fails, for example on a value nobody set.
`minutesIn(["a", "b"])` is how long the task has been in these stages without leaving them.

## Ask another process

An agent that sees work for somebody else, such as outdated documentation, can hand it to the process that does it and
go on with its own step. The process reports back where it was asked:

```yaml
nodes:
  implement:
    agent: dev
    # on, when and outcomes as before
    actions:
      update-docs:
        description: The change makes the documentation wrong. Say what changed.
        do:
          - subtask.start: { stage: docs, title: Update the documentation, body: $run.summary }
  docs:
    agent: writer
    on: [stage.changed]
    when: task.stage == "docs"
    output: create-pr
    outcomes:
      done:
        do:
          - subtask.report: $run.summary   # the role of the writer says: give the link to the pull request
          - stage.set: done
```

The agent calls `factory do update-docs --summary "..."`. The subtask is a task of its own, with its own agents, retries
and limits. In BPMN, draw the other process beside the first one and put `actions` and `subtask.report` under
the nodes of its steps in `workflow.yaml`. To wait for the result, draw a [call activity](bpmn.md#subtasks) instead.

## Let an agent split a task

Whether and how a task is split is up to the agent, so the rules for it belong in its role. The workflow only
says where the parts start, and that the task waits for them and the parts for each other:

```yaml
stages:
  waiting:
    ready: { wait: "task.blockers_closed && !holds(subtasks.earlier.open.size() > 0)" }
    split: { wait: holds(subtasks.parts.open.size() == 0) }
rules:
  - id: start-ready
    on: [stage.changed, schedule.tick]
    when: task.stage == "ready" && task.blockers_closed && !holds(subtasks.earlier.open.size() > 0)
    do: [{ stage.set: in-dev }]
  - id: finish-split
    on: [stage.changed, schedule.tick]
    when: task.stage == "split" && holds(subtasks.parts.open.size() == 0) && !holds(subtasks.parts.results.exists(r, r.end == "rejected"))
    do: [{ stage.set: done }]
  - id: part-rejected
    on: [stage.changed, schedule.tick]
    when: task.stage == "split" && holds(subtasks.parts.open.size() == 0) && holds(subtasks.parts.results.exists(r, r.end == "rejected"))
    do: [{ stage.set: triage }]
nodes:
  intake:
    outcomes:
      reject:
        do:
          - comment.put: $run.reason
          - subtask.report: $run.reason
          - stage.set: rejected
      split:
        do:
          - subtask.start: { parts: $run.parts, stage: triage }
          - comment.put: $run.summary
          - stage.set: split
```

The agent reports the parts in delivery order, as `{title, body, environment, after}`:

- `environment` opens the part in another project, with its own tracker and repositories. The factory tells the agent
  which ones there are, with the `description` that `factory.yaml` gives the environment. Without it, the part stays in the project of the task.
- `after` names earlier parts by their title. They become blockers of the part, which `task.blockers_closed` reads. A
  tracker cannot link to a task of another one, so those are named in the text of the part, as `Starts after web:12.`, and
  `subtasks.earlier` reads them.
- A list with an unknown project or title is refused as a whole, and the agent can correct it.

The task lists its parts in a comment, and each part names the task it is a part of. Where the tracker can, the part is
also a real subtask: a sub-issue between GitHub repositories of one owner, a "subtask of" link within one YouTrack.

A part that ends as rejected is over, but the task may now miss something. In the process above the reason goes to the
task with `subtask.report`, and the task goes back to the agent, which splits what is missing again or ends the task.
A new split replaces the list that the task waits for, and a part that is over cannot be in it. A part that came after the
rejected one starts all the same, so its agent has to check that what it builds on is there.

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

# Describe a process in BPMN

A BPMN 2.0 diagram can decide the order of the steps in place of `on`, `after`, `when` and `stage.set`.
Draw it in any editor that saves standard BPMN, such as [bpmn.io](https://demo.bpmn.io) or Camunda Modeler.

```yaml
# factory.yaml
workflow: [workflow.yaml, request.bpmn, watch.bpmn, release.bpmn, license-check.bpmn, retro.bpmn]
```

There is no second engine. When the factory loads the definition, the `bpmn` plugin turns the diagram into
ordinary stages, nodes and rules. So `validate`, `describe`, the UI, delivery retries and state in the
tracker work the same way, on every surface that can run the resulting triggers.

[docs/bpmn](bpmn) is a complete example with five diagrams:

**[`request.bpmn`](bpmn/request.bpmn)**: a request from mail with an estimate, a budget approval, tests that send the work
back, and two parallel reviews.

![A request from mail](bpmn/request.svg)

**[`release.bpmn`](bpmn/release.bpmn)**: a release that builds each component in its own subtask, calls another process
and waits for an answer of the customer.

![A release](bpmn/release.svg)

**[`license-check.bpmn`](bpmn/license-check.bpmn)**: the process that the release calls.

![A check of licenses](bpmn/license-check.svg)

**[`watch.bpmn`](bpmn/watch.bpmn)**: an hourly check for news.

![An hourly check](bpmn/watch.svg)

**[`retro.bpmn`](bpmn/retro.bpmn)**: an optional process beside them, see
[docs/observability.md](observability.md#improve-the-factory-from-it).

![A nightly retro](bpmn/retro.svg)

[docs/hello](hello) is a smaller one that you can run [without an API key](getting-started.md). The pictures come from the
diagrams: run `scripts/render-bpmn.sh` after you change one.

`workflow` lists the files that describe the process, each in the format its suffix says. YAML and BPMN are two
formats of the same thing, and another plugin can add one with `RegisterWorkflowFormat`. Without the key the
process is `workflow.yaml` alone.

## Two files, one ID

The diagram says **what follows what**. `workflow.yaml` says **how a step works**, under the ID of the element:

```yaml
nodes:
  triage:                    # <serviceTask id="triage">
    agent: analyst
    output: read-only
    outcomes:
      done:
        do:
          - state.set: { key: estimate, value: $run.estimate }
    actions:                 # factory do progress --text "...", while the agent works
      progress:
        do:
          - comment.put: $run.text
stages:
  waiting:
    approval:                # <userTask id="approval">
      wait: hasLabel("approved") || hasLabel("rejected")
rules:
  - id: announce             # <sendTask id="announce">
    do:
      - notify: { title: $task.title, text: The request is ready. }
```

- An outcome takes a flow out of the step. An action takes none: the task stays in the step and its agent goes
  on working.
- The diagram adds the moves between stages. `stage.set`, `after` and `when` in these entries are errors.
- The ID is the stage that people see on the task, so an ID made up by the editor, such as
  `Activity_0x1y2z3`, is an error. Set a readable one in the properties panel.
- Entries whose ID is not in a diagram work as before.

## Supported elements

Anything that is not in this table fails `factory validate` with the name of the element.

| Element | Becomes |
|---------|---------|
| Task, service task | A stage and a node. Its agent is `nodes.<id>.agent`, else its [performer](#who-performs-a-step), else the name of the lane. Each may be a [group](groups.md#a-group-performs-a-step): its agent starts, and its people decide when it cannot. |
| Business rule task | With a decision (`camunda:decisionRef` or `zeebe:calledDecision`), the effect `decision.make` of a [DMN table](dmn.md). The result is `state.<resultVariable>`, else `state.<id>`. It is not a stage. Without a decision, a service task. |
| Script task | The same, and its script is the command of an agent with `harness: shell`. Exit code 0 reports `done`, any other one `failed`. A script that calls `factory outcome` reports for itself. It is a `sh` script, or a Bash one with `scriptFormat="bash"`; start another language from there. |
| User task, manual task | With a [performer](#who-performs-a-step), or in the lane of a [group](groups.md#a-group-performs-a-step) with people, they answer with a comment. Else a stage that waits for `stages.waiting.<id>.wait`, or a node with a `harness: human` agent that ends with `factory outcome <name> --task <id> --node <id>`. |
| Send task, message or plain throw event | The effects of the rule with the same ID. It is not a stage: they apply with the move that passes the step, so `$run.summary` still works. |
| Receive task, message catch event | A stage that waits for the message. See [Messages and signals](#messages-and-signals). |
| Signal catch event, signal throw event | A stage that waits for the signal, and a step that sends it. |
| Conditional catch event | A stage that waits for its condition. |
| Timer catch event | A stage that waits for a [duration or a date](#timers). |
| Link events | The flow goes on at the catch event with the same name. |
| Exclusive gateway | See [Conditions](#conditions). |
| Parallel gateway | One stage in which the nodes of all branches run. A label `done:<id>` marks a finished node, and the join removes the labels. A branch that is more than a chain of tasks, with a gateway or a boundary event inside, becomes a subtask. |
| Several flows out of a task | The gateway that they stand for: exclusive when the flows have conditions, else parallel. |
| Inclusive gateway | The same, with the branches whose condition is true. A label `branch:<id>` marks each of them. |
| Complex gateway | A join that opens when its activation condition is true, such as `activationCount >= 2`. The agents and the subtasks of the other branches stop. |
| Event-based gateway | A stage that waits for the first of its events. |
| Sub-process | Its steps, as stages of the same task. Inside a branch of a gateway it is a subtask. |
| Call activity | A subtask that goes through the process `calledElement`, which may be in another file. |
| Several instances | One subtask for each item of a list. See [Subtasks](#subtasks). |
| Loop | The step repeats while the loop condition holds, at most `loopMaximum` times. |
| Ad-hoc sub-process | An agent picks the next step. See [Let an agent pick the steps](#let-an-agent-pick-the-steps). |
| Boundary error event | The outcome named by its error code, `failed` without one. On a sub-process or a call activity, the error end event with that code. |
| Boundary escalation event | The escalation that a step inside throws. |
| Transaction | A sub-process. A cancel end event undoes its finished steps, as compensation does, and leaves through the boundary cancel event. |
| Boundary timer, message, signal or conditional event | Leaves the step when the event comes, ends its agent and its subtasks. |
| Event that does not interrupt | The task stays in its step. Send steps behind the event run at once, and from the first step with a stage on a subtask goes its own way. Nothing waits for it. |
| Event with several definitions | Any of them, or all of them with `parallelMultiple`. |
| Event sub-process | The same for the whole process or sub-process around it. |
| Compensation | A compensation throw or end event runs the steps attached to the finished steps, against the order of the diagram. A label `undo:<id>` marks a step that has something to undo. |
| Start event | The process starts when something puts a task in the first stage. `factory task submit` without `--stage` does: see [Where a new task starts](#where-a-new-task-starts). |
| Message start event | The message name is a webhook of `factory.yaml` or an event kind. The rule with the same ID opens the task with `task.create`. |
| Timer start event | The `schedule` of the first step (five cron fields or `interval: ...`). That step runs without a task, so a check that finds nothing leaves no trace. An outcome that goes on needs `task.create`. |
| End event | A final stage, with the effects of the rule with the same ID. A terminate end event is the same. |

Not supported: choreographies, conversations, and a start event with several definitions.

Notes, groups and data objects are drawings and have no effect. Of the extensions of other engines only people,
decisions and the collection of several instances are read. Forms, listeners and topics are ignored: the agent or
`workflow.yaml` has their place.

When an agent works in a step that the diagram leads back to, `settings.limits.agent_runs_per_ticket` is required,
so a process that never ends stops. A loop with `loopMaximum` needs no limit.

## Where a new task starts

A task that you submit without a stage starts at the first step behind the start event. With several processes it is the
first one in `workflow:` that no call activity runs. A process that a message starts counts only when none has a plain
start event, and one that a timer starts never does. To name another stage, set it in `workflow.yaml`:

```yaml
settings:
  extra: { entry_stage: intake }
```

## Who performs a step

A `potentialOwner`, `humanPerformer` or `performer`, or the attributes `camunda:assignee`,
`camunda:candidateUsers` and `camunda:candidateGroups`, name who does a step. A sub-process passes its performer on
to the steps inside that have none.

| Expression | Who |
|------------|-----|
| `approvers` or `group(approvers)` | A [group](groups.md) or an agent of `factory.yaml`. |
| `user(alice, bob)` | These people. An assignee is a login without `user()`. |
| `user(state.owner)` | The people in a process value: a login, a list, or logins with commas. So an earlier step can decide who approves. |

`${expressions}` are errors. People answer as [a group does](groups.md#a-group-performs-a-step).

## Timers

| Timer | Example | On an event in the process | On a start event |
|-------|---------|----------------------------|------------------|
| Duration | `PT30M`, `P2D` | Since the task entered the step | |
| Date | `2026-12-01`, `2026-12-01T09:00:00+01:00` | From then on. Without a zone it is UTC. | |
| Cycle | `R3/PT1H`, `R/P1D` | Each time, on a boundary event that does not interrupt | `R/PT1H` without a number |
| Cron | `0 9 * * 1-5`, `interval: ...` | | The schedule |

A date or a duration can come from the task: `state.due`. An event that the factory missed while it was down comes
once, not once for each round. The clock is read on each reconcile pass, so a timer can be late by
`reconcile_interval`.

## Conditions

A condition on a flow out of an exclusive gateway has one of two forms:

- `outcome == "failed"` on a gateway right after a step. The flow is taken when the step reports that
  outcome, and the agent sees the outcome in its prompt. The default flow takes the other outcomes that the
  node declares. When there are none, it takes `done`, or `failed` if a flow names `done`.
- Any CEL condition of `workflow.yaml`, such as `state.estimate.hours > 8`. Such a gateway is a stage of its
  own, so the conditions see what the last step wrote to the tracker. The first true one wins, and a default
  flow is required. A condition that fails, for example on a value nobody set, stops the task in the gateway.
  Test with `has(state.estimate)`.

FEEL and JUEL expressions (`=x > 1`, `${x}`) are errors.

## Subtasks

A task is in one stage, so whatever runs beside it gets a task of its own: each instance of a step, a called
process, a sub-process in a branch. People see these tasks in the tracker, and each has its own agents, retries
and limits. The parent waits in the stage of the step.

```yaml
rules:
  - id: build                # <serviceTask id="build"> with several instances
    do:
      - subtask.start: { each: $state.components, title: Build $item, max: 10 }
```

- `each` is the list. The diagram can name it instead: `loopDataInputRef` or `camunda:collection` with
  `state.components`. The step of a subtask reads its item as `state.item`. Several sequential instances open
  one at a time.
- A subtask gets a copy of the process values of its parent. `environment` opens it in another environment, with
  its own tracker, repositories and roles. `labels`, `fields` and `body` work as in `task.create`.
- The call activity `update-docs` below runs the process it calls in the environment `docs`. The agent of its steps
  works there, and the parent goes on when it is done:

  ```yaml
  rules:
    - id: update-docs
      do:
        - subtask.start: { environment: docs }
  ```

  Environments that share a tracker need a `scope`, which tells whose task it is.
- When all subtasks are done, `state.<id>` of the parent lists them: `task`, `end` (the final stage) and `result`,
  the value that the subtask kept with `state.set: { key: result, ... }`.
- A subtask that ends with an error takes the boundary error event, which cancels the others.
- Closing a subtask by hand counts as done.

## Messages and signals

A message goes to one task, a signal to every task that waits for it:

```yaml
rules:
  - id: customer-answer
    on: [webhook]
    when: event.webhook == "customer"
    do:
      - message.send: { name: agreed, key: $event.payload.version, payload: $event.payload }
```

- `key` is the key that the `task.create` of the process had. `task` names the task by its ID instead.
- The payload is `state.<name>` of the task.
- A message is a label `message:<name>` on the task, a signal `signal:<name>`. So a message that comes before the
  process waits for it is not lost, and a person can send one by adding the label. The step that takes it removes it.
- A signal reaches the tasks that wait for it at that moment, and no others.

## Let an agent pick the steps

An ad-hoc sub-process holds steps without an order. The node with the ID of the sub-process is the agent that
picks: each step is an outcome it can report, and `done` ends the sub-process. After each step it is asked again.
`settings.limits.agent_runs_per_ticket` is required, so a process that never ends stops.
A completion condition is tested when the agent reports `done`: while it is false, the agent is asked again.

## The log on the task

Every finished step that has a name leaves a comment that a person can read: the summary of the agent word for word,
or a sentence such as “Build” is done. when there is none. A step that failed or was stopped says so first.

Data that later steps need is a comment too, see [process state](process-state.md).

## Extend it

| You want | What it takes |
|----------|---------------|
| Another agent, model, executor, tracker or channel | `factory.yaml` only. |
| A new effect, fact, CEL function, event or node key of any plugin | Nothing in this plugin: the entries in `workflow.yaml` and the conditions are the ones of the kernel. |
| A step in another language | The `command` harness, or an `exec` adapter. |
| A new BPMN element that stages, nodes and rules can express, | An entry in `kinds` and its translation in `plugins/bpmn`. |
| An element that runs beside the task | A subtask: the effects of `plugins/processkit`. The kernel keeps one stage for each task. |

## Limits

- On `air`, a node starts only on an event that Air can subscribe to. List it under the node, for example
  `on: [label.added]` with GitHub issues, where a stage is a label. There, a script task is a
  session that runs `factory script`, and a message start event gets an automation with a webhook of its own.
  `run.cancel` stops only a run whose ID the factory knows, so an agent that Air started itself works on after an
  interrupting event. What it reports then changes nothing.
- A parent notices a finished subtask, and a task a new message, on the next poll or reconcile pass
  (`poll_interval`, `reconcile_interval`). With GitHub issues, a subtask that an agent finishes wakes its parent at once.
- A change to the diagram applies to tasks already under way. A task whose stage is gone stays where it is:
  move it by hand.

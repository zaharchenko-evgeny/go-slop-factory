# Describe a process in BPMN

A BPMN 2.0 diagram can decide the order of the steps in place of `on`, `after`, `when` and `stage.set`.
Draw it in any editor that saves standard BPMN, such as [bpmn.io](https://demo.bpmn.io) or Camunda Modeler.

```yaml
# factory.yaml
workflow: [workflow.yaml, request.bpmn, watch.bpmn]
```

There is no second engine. When the factory loads the definition, the `bpmn` plugin turns the diagram into
ordinary stages, nodes and rules. So `validate`, `describe`, the UI, delivery retries and state in the
tracker work the same way, on every surface that can run the resulting triggers.

[docs/bpmn](bpmn) is a complete example: a request from mail with an estimate, a budget approval, tests that
send the work back, two parallel reviews, and an hourly check for news.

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
stages:
  waiting:
    approval:                # <userTask id="approval">
      wait: hasLabel("approved") || hasLabel("rejected")
rules:
  - id: announce             # <sendTask id="announce">
    do:
      - notify: { title: $task.title, text: The request is ready. }
```

- The diagram adds the moves between stages. `stage.set`, `after` and `when` in these entries are errors.
- The ID is the stage that people see on the task, so an ID made up by the editor, such as
  `Activity_0x1y2z3`, is an error. Set a readable one in the properties panel.
- Entries whose ID is not in a diagram work as before.

## Supported elements

Anything that is not in this table fails `factory validate` with the name of the element.

| Element | Becomes |
|---------|---------|
| Task, service task, business rule task | A stage and a node. The agent is `nodes.<id>.agent`, else the name of the lane. |
| Script task | The same, and its script is the command of an agent with `harness: shell`. Exit code 0 reports `done`, any other one `failed`. A script that calls `factory outcome` reports for itself. |
| User task, manual task | A stage that waits for `stages.waiting.<id>.wait`, or a node with a `harness: human` agent that ends with `factory outcome <name> --task <id> --node <id>`. |
| Send task, message or plain throw event | The effects of the rule with the same ID. It is not a stage: they apply with the move that passes the step, so `$run.summary` still works. |
| Conditional catch event | A stage that waits for its condition. |
| Timer catch event | A stage that waits for a duration such as `PT30M` or `P2D`. |
| Exclusive gateway | See below. |
| Parallel gateway | One stage in which the nodes of all branches run. A label `done:<id>` marks a finished node, and the join removes the labels. A branch is a chain of tasks. |
| Boundary error event | The outcome named by its error code, `failed` without one. |
| Boundary timer event on a user task | Moves the task on when the stage is older than the duration. |
| Start event | The process starts when something puts a task in the first stage. |
| Message start event | The message name is a webhook of `factory.yaml` or an event kind. The rule with the same ID opens the task with `task.create`. |
| Timer start event | The `schedule` of the first step (five cron fields or `interval: ...`). That step runs without a task, so a check that finds nothing leaves no trace. An outcome that goes on needs `task.create`. |
| End event | A final stage, with the effects of the rule with the same ID. |

Notes, groups and data objects are drawings and have no effect. Extensions of other engines, such as
`camunda:` attributes, are ignored.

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

## Extend it

| You want | What it takes |
|----------|---------------|
| Another agent, model, executor, tracker or channel | `factory.yaml` only. |
| A new effect, fact, CEL function, event or node key of any plugin | Nothing in this plugin: the entries in `workflow.yaml` and the conditions are the ones of the kernel. |
| A step in another language | The `command` harness, or an `exec` adapter. |
| A new BPMN element that stages, nodes and rules can express, such as an event-based gateway | An entry in `kinds` and its translation in `plugins/bpmn`. |
| An element with new semantics: many instances of one step, a token per branch with its own gateways, compensation | The kernel first. It tracks one stage per task. Until then model it as tasks: `issue.create` or `task.create` for each instance. |

## Limits

- On `air`, a node starts only on an event that Air can subscribe to. List it under the node, for example
  `on: [label.added]` with GitHub issues, where a stage is a label. A message start event needs `local` or `kubernetes`.
- A change to the diagram applies to tasks already under way. A task whose stage is gone stays where it is:
  move it by hand.

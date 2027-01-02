# Proactive agents

An agent does not have to wait until somebody files a task. It can start on a clock, on a call from outside, or on
a change in the repository. And it can create work: for itself, for another agent, or for you.

## On a schedule

A node with a `schedule` needs no task and no stage:

```yaml
# workflow.yaml
nodes:
  look-around:
    agent: scout
    schedule: "0 9 * * 1-5"        # five cron fields, or an interval: "interval: */15 * *"
    timezone: Europe/Berlin        # UTC without it
    output: read-only
    outcomes:
      news: { do: [{ notify: { title: News, text: $run.summary } }] }
      nothing: {}
```

The outcome `nothing` is what makes such an agent bearable: a check that finds nothing leaves no task, no comment and no
message. Say in its role what counts as news.

The same as a diagram, [`watch.bpmn`](bpmn/watch.bpmn), is a timer start event:

![Every hour: look for news, and send a message only if there are any](bpmn/watch.svg)

## On a call from outside

A mailbox, a monitor or a CD pipeline calls a webhook, and a rule opens a task for it:

```yaml
# factory.yaml
webhooks:
  alert: { description: the monitor found something, api_key_env: ALERT_HOOK_KEY }
surfaces:
  local: { type: local, extra: { listen_addr: "127.0.0.1:8787" } }
```

```yaml
# workflow.yaml
rules:
  - id: alert
    on: [webhook]
    when: event.webhook == "alert"
    do:
      - task.create:
          key: $event.payload.id          # the same alert never opens a second task
          title: $event.payload.title
          body: $event.payload
          stage: triage
```

```sh
curl -H "Authorization: ApiKey $ALERT_HOOK_KEY" -d '{"id": "a-17", "title": "Disk full"}' http://127.0.0.1:8787/events/alert
factory trigger alert --local --payload '{"id": "a-17", "title": "Disk full"}'     # the same, for a test
```

From there the process is an ordinary one, with its stages, agents and people.
[`request.bpmn`](bpmn/request.bpmn) does this for each mail of a mailbox:

![A request from mail: estimate, budget approval, build, tests, two parallel reviews](bpmn/request.svg)

What comes from outside is text that an agent will read. Give the agent that reads it first `output: read-only` and as few
tools as you can, and let a person or a second agent approve what follows.

## On a change in the repository

Events of a pull request wake its task: `ci.updated`, `pr.reviewed`, `pr.pushed`, `pr.merged`, `comment.by_person`. So an
agent can go back to its work without being told:

```yaml
rules:
  - id: fix-red-build
    on: [ci.updated, schedule.tick]
    when: task.stage == "review" && pr != null && pr.ci == "red"
    do:
      - stage.set: build
```

The guide of each plugin lists its events, as in `factory plugins vcs github`. [`factory/workflow.yaml`](../factory/workflow.yaml) has the
rules of this repository.

## Agents that give work to others

| An agent | How |
| --- | --- |
| notices work for somebody else, and goes on with its own | An action with `subtask.start`. See [Ask another process](process-state.md#ask-another-process). |
| finds that a task is too big | It reports the parts, and `issue.create` files them in order. See [Let an agent split a task](process-state.md#let-an-agent-split-a-task). |
| needs the result before it goes on | A [call activity](bpmn.md#subtasks) in the diagram. |
| needs a decision | The outcome `hand-over` of a [group](groups.md#a-group-performs-a-step) asks its people. |

## An agent that improves the factory

Agents record lessons while they work. Every night one of them reads the closed tasks and opens a pull request to the definition
itself: its roles, skills and process. A person merges it, and the running factory takes the new version.

![Every night: study the closed tasks and propose a change](bpmn/retro.svg)

This is a role, a skill and one node, not a part of the engine. [`docs/retro`](retro) has all of it, and
[Improve the factory from it](observability.md#improve-the-factory-from-it) explains it.

## Keep it under control

- **Propose first.** Let a new agent open a task or a pull request, and allow it to merge later, when you trust it.
- **Set limits.** `settings.limits` bounds runs and cost for each ticket. A run without a task belongs to no ticket, so
  there its schedule and `run_timeout_minutes` are the bound.
- **Look at what it did.** `factory trace --since 7d` shows the runs of a week, also those without a task.

## Where it works

| | `local` | `kubernetes` | `air` |
| --- | --- | --- | --- |
| Schedule | yes, while the daemon runs | yes | yes, as an automation of Air |
| Webhook | yes, at `listen_addr` | yes, with `webhooks.service` | yes, as an automation of Air |

`factory validate --all-surfaces` prints where each trigger runs, and fails for one that the surface cannot serve.

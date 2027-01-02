# See how a step came to its result

Every agent run keeps a record in the state dir, `<state>/<factory>/logs/<run-id>/`:

| File | Content |
| --- | --- |
| `prompt.md` | The prompt the agent got. |
| `output.log` | The raw output of the harness. `claude`, `codex` and `pi` log an event stream: every message, tool call, and result. |
| `reports.jsonl` | Every `factory outcome` and `factory do` of the agent: inputs, applied effects, or why it was refused. |

The run journal holds the rest: stage, node, agent, model, times, usage, and the outcome the agent reported.
Nothing deletes these files while the factory exists; `factory undeploy --purge` does.

## Read it

```sh
factory trace T-1                        # the steps of a task in order, and what each handed in
factory trace T-1 --steps                # also what the agents did
factory trace --since 7d --out traces/   # for another process: one directory per task
factory trace T-1 --json                 # the same as data
```

`--out` writes `trace.txt` and one `<n>-<node>.trajectory.json` per run. A trajectory is in
[ATIF](https://github.com/harbor-framework/harbor/blob/main/rfcs/0001-trajectory-format.md), the format of Harbor, so its
tools read it. The task, the stage, the outcome and the reports are in `extra`. Another harness, such as `shell` or
`junie`, has its output in one step.

`trace` masks the secrets it knows by their form. `output.log` and `prompt.md` are raw: share the export, not
the state dir.

Live telemetry is separate: the observers `otel` (traces and metrics over OTLP) and `jsonl`.

## Improve the factory from it

A retro is not a part of the engine. It is a role, a skill, and a step of your process, in the repository of your
definition, and every part of it is yours to change:

1. **Agents record lessons while they work.** An action of a node puts a comment that starts with `Lesson` on the task,
   and the label `factory:lesson`:

   ```yaml
   nodes:
     implement:
       actions:
         lesson:
           description: record a rule that a later agent needs
           do:
             - lesson.record: { text: $run.text, evidence: $run.evidence }
   ```

   The agent calls `factory do lesson --text "..." --evidence "..."`.
2. **A retro agent reads what the tracker has**: the closed tasks, their comments and lessons, the commits and reviews.
   So it needs no journal and works on every surface, `air` too. Where there is a journal, `factory trace` adds how
   each step came to its result.
3. **It opens one pull request** to the definition: lessons, roles, skills, the workflow, knowledge of the project. A
   person merges it, and [the factory takes the new version](versions.md). `factory analyze` then compares each changed
   node before and after.

Put it where your process needs it:

| Where | How |
| --- | --- |
| Beside the tasks, in YAML | A node with a `schedule`, as in [`docs/retro/retro.yaml`](retro/retro.yaml). |
| Beside the tasks, in BPMN | A timer start event before the step, as in [`docs/bpmn/retro.bpmn`](bpmn/retro.bpmn). |
| In the delivery of each task | One more step before the end event, or a node on the last stage in YAML. |

The first two are files of their own, so one line of `factory.yaml` switches them on:

```yaml
workflow: [workflow.yaml, retro.yaml]
```

[docs/retro](retro) is a complete example of such a repository: lessons, the [role](retro/roles/retro.md) and the
[skill](retro/skills/retro/SKILL.md) of the retro, and an environment in which it opens its pull request.

## Limits

`factory trace` needs the state dir, so an agent can call it only where the journal is (the `worktree` executor). For
a container executor, export the traces on the host. The `air` surface keeps no journal. A run that was lost with its
daemon keeps its prompt and output, but not its reports.

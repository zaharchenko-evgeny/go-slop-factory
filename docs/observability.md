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

The improvement is a process like any other, described in the definition: a role, a skill, and a node. In
[`factory/workflow.yaml`](../factory/workflow.yaml) the node `retro` runs every night beside the tasks:

1. The agent reads the traces of the last day and looks for rework, refused reports, questions, and wasted tokens.
2. It calls `factory do propose` for each improvement. The action opens a draft ticket with the evidence. Its `key`
   names the problem, so the next night does not open it again.
3. A person labels the ticket `factory:ready`, and the factory builds it like any other task. Nothing changes the
   roles, skills, or workflow before that.

When the definition lives in its own repository, give the draft tickets an environment whose repository is that one.

Limits: `factory trace` needs the state dir, so the retro agent must run where the journal is (the `worktree`
executor). In a container executor, export the traces on the host. The `air` surface keeps no journal. A run that was
lost with its daemon keeps its prompt and output, but not its reports.

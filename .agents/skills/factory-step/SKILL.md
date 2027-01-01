---
name: factory-step
description: How a factory role starts a step, inspects the current node's valid outcomes and effects, and reports its outcome through the `factory` CLI. Use whenever a role file asks to start a step, check allowed outcomes, record lessons, or report an outcome.
---

# Factory step

Never change labels, stages, reviews, or comments directly. Inspect the current node's declared outcomes and report one outcome through `factory`; the engine checks preconditions and applies the effects.

Inside a run, the `FACTORY_*` environment variables bind the task, node, environment, tracker, surface, and launch stage. Never pass `--task`, `--node`, `--env`, or `--tracker`, and never unset `FACTORY_*`. Your prompt and the generated `factory-node` skill hold the node instructions: every outcome with its exact command, flags and types, `if`/`else` guard, effects, and the stage it moves the task to.

| Intention | Command |
| --- | --- |
| Read fresh facts, branch, and the node instructions | `factory begin` |
| Inspect the node's outcomes, effects, guards, and flags without reading a task | `factory describe` (`factory --json describe` includes the instructions) |
| Report an outcome; it is validated and applied at once | `factory outcome <name> [flags]` |
| Apply an effect of the node while you go on working (progress, a memory entry, a new task) | `factory do <action> [flags]` |
| Ask a person, when the node instructions allow it | `factory ask [channels] "<question>" [--wait 30m]` |
| Run a reconcile sweep or single tick | `factory reconcile [--dry-run]` or `factory tick --task <id> --env <env> [--dry-run]` |
| Expose outcome, action and status tools over stdio MCP | `factory mcp` |

## Procedure

1. Read the node instructions in your prompt, or run `factory begin`.
   - Exit 10 means the node is not eligible on fresh facts. Stop immediately without editing code or reporting an outcome.
   - The JSON output holds `branch`, `launch_stage`, `output`, `settings`, `task`, `pr`, `outcomes` (each with `if`/`else`, `effects`, `inputs`, `stage`, and `command`), and `instructions`.
2. Complete the role's work in the environment's writable repository (never write `.factory/` files and never edit read-only sibling repositories).
   When the node instructions list actions, `factory do <action> [flags]` applies one at once, as often as you need. It does not end the run or push commits.
3. Report exactly one declared outcome with its `factory outcome <name> [flags]` command from the node instructions, replacing the sample values:
   - Flags come from the node's effects (`--<field>` for each `$run.<field>`); `@path` reads text or JSON from a file, JSON fields also accept `--<field>-file <path>` and plain text, which becomes a string, and list fields take comma-separated values.
   - Pass any extra payload field with repeatable `--field key=value`.
4. An undeclared outcome or a missing flag fails with exit 2 and leaves the task unchanged. Fix the outcome or flags and retry; never bypass the gate.
   Exit 10 means that the task left the stage your run works on, so nothing was applied. Stop: its next step has started.
   Commit before you report: the command pushes your commits first. If it says the push failed, nothing was applied; fix the cause and report the same outcome again.
5. If you asked with `--wait` and it timed out (exit 124), report the fallback outcome the node instructions name.

---
name: factory-step
description: How a factory role starts a step, inspects the current node's valid outcomes and effects, and reports its outcome through the `factory` CLI. Use whenever a role file asks to start a step, check allowed outcomes, record lessons, or report an outcome.
---

# Factory step

Never change labels, stages, reviews, or comments directly. Inspect the current node's declared outcomes and report one outcome through `factory`; the engine checks preconditions and applies the effects.

| Intention | Command |
| --- | --- |
| Start a step and read fresh facts, branch, and valid outcomes with their effects and flags | `factory begin --env <env> --task <id> --node <node>` |
| Inspect a node's possible outcomes, effects, guards, and CLI flags without reading a task | `factory describe --node <node>` (add `--json` for machine output) |
| Report an outcome inside an engine-managed run (`FACTORY_OUT` set) | `factory outcome <outcome> [flags]` |
| Ask a person via tracker/notification channels (add `--wait 30m` to poll for a reply) | `factory ask [channels] "<question>" [--wait 30m]` |
| Report and immediately apply a verified transition in agent-driven CLI mode | `factory outcome <outcome> --apply --env <env> --task <id> --node <node> --launch-stage <stage> [flags]` |
| Preview `--apply` effects without writing | `factory outcome <outcome> --apply --dry-run --env <env> --task <id> --node <node> --launch-stage <stage> [flags]` |
| Run a reconcile sweep or single tick | `factory reconcile [--dry-run]` or `factory tick --task <id> --env <env> [--dry-run]` |
| Expose outcome and status tools over stdio MCP | `factory mcp` |

## Procedure

1. Run `factory begin --env <env> --task <id> --node <node>`.
   - Exit 10 means the node is not eligible on fresh facts. Stop immediately without editing code or reporting an outcome.
   - Read `branch`, `launch_stage`, `output`, `settings`, `task`, `pr`, and `outcomes` from the JSON output. Each entry in `outcomes` lists its `if`/`else` guard, `effects`, required `inputs` (exact flags), and `example_cmd`.
2. If you need the list of possible outcomes and effects for a node at any time, run `factory describe --node <node>`.
3. Complete the role's work in the environment's writable repository (never write `.factory/` files and never edit read-only sibling repositories).
4. Report exactly one declared outcome using `factory outcome <outcome>` with the required flags from `begin` / `describe`:
   - In agent-driven CLI / Air mode (`--apply`), pass `--launch-stage <launch_stage>` (from step 1) so late outcomes are ignored if another parallel run already advanced the task stage.
   - Text fields: `--note`, `--summary`, `--reason`, `--verdict`, `--questions`, `--walkthrough`, `--message`, `--failing-check` (`@path` reads from a file for `--note`).
   - Structured fields: `--size-estimate <int>`, `--reviewers <a,b>`, `--children-file <path.json>`.
   - Actionable lessons for later runs: repeatable `--lesson "<scope>:<target>:<text>"` (`project`, `factory`, or `engine`).
5. An undeclared outcome is rejected with the valid outcome list. Fix the outcome or flags and retry; never bypass the gate.

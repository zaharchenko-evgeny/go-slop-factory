# Commands

Global flags go before the command: `-C <dir>` names the directory of the definition, `-F <name>` a registered
factory, `--surface <name>` a surface other than the default, and `--json` prints JSON.

## Lifecycle

| Command | Action |
| --- | --- |
| `deploy [--plan]` | Plan (`Surface.Plan`) and apply (`Surface.Apply`) surface setup and tracker stages. `--plan` prints the diff without writing. A running local daemon changes over to the new version without a restart. |
| `undeploy [--purge]` | Remove surface automations and workspaces (`Surface.Remove`). Keeps logs unless `--purge`. |
| `start [--foreground]` | Start the daemon loop (`local`) or enable automations (`air`). |
| `stop [--now]` | Stop the daemon loop (`local`) or pause automations (`air`). |
| `status`, `overview` | Show deployed/running status for one factory or across all registered factories. |
| `watch [--once] [--attention] [--only <N>] [--timeout <D>]` | Print a line for each change in the registered factories (`--json` for one JSON object a line): a task needs a person, moved or finished, or a factory fails or stopped. It stops after `--timeout` (`10m` by default, `0` never stops). A saved cursor makes the next `watch` go on where the last one ended. |
| `registry <list\|add\|remove>` | Manage the local factory registry. |
| `task <submit\|attach\|stage\|list\|show\|open\|handback\|reply\|reset-limits\|followup\|exec>` | Create, attach, move stages, inspect, lease locally, reply, reset usage limits, follow up, exec in sandbox, and hand back tasks. |
| `run <task> [--step] [--dry-run]` | Drive one task once (`Surface.RunTask`). |
| `trigger <webhook> [--local]` | POST a webhook or submit it directly to the surface locally. |

## Agent and automation

| Command | Action |
| --- | --- |
| `begin --node <N>` | Verify node eligibility, branch, and valid outcomes (exits `10` if ineligible). |
| `script --node <N>` | Run the command of a `harness: shell` node here and report `failed` when it fails. Air uses it. |
| `describe [--node <N>]` | Print the factory summary (environments, stages, workflow, capabilities), or one node's outcomes, effects, guards, and CLI flags. |
| `outcome <name>` | Validate inputs and apply the node outcome transition synchronously (or via `Surface.Submit` outside a run). |
| `do <action>` | Apply an action of the node at once while its agent goes on working. |
| `tick`, `reconcile` | Run one tick, node sweep, or full reconcile sweep (`reconcile` is an alias for `tick --all`). |
| `mcp [--node <N>]` | Serve stdio JSON-RPC MCP tools: `factory_outcome`, one `factory_do_<action>` for each action of the node, `factory_status`. |
| `mcp --operator [--only <N>]` | Serve MCP tools for the agent that a person talks to. See [Master chat](master-chat.md). |

## Setup and observability

| Command | Action |
| --- | --- |
| `init <name>` | Create a new definition from an embedded template. |
| `validate [--surface S \| --all-surfaces] [--json]` | Check the definition offline (no credentials, no network): load, compile, registry and runtime checks, and where each trigger runs on the surface (`native`, `bridged`, `unsupported`). Exit 1 on any error. |
| `doctor` | Run `validate`, then check skills, prompts, notifications, and required env vars. |
| `skills install --agent <A>` | Install embedded engine skills (`claude`, `codex`, `pi`, `junie`). |
| `plugins [<kind> [name] \| core [topic]]` | List registered plugins or show config guides. |
| `ui` | Serve the read-only progress UI or export a static snapshot. |
| `logs (--run <run_id> \| --daemon)` | Print the raw output of one agent run or the daemon log. |
| `trace [<task>] [--steps] [--since 7d] [--out <dir>]` | Show how each step of a task came to what it handed in: prompt, tool calls, reported actions and outcome. See [Observability](observability.md). |
| `analyze` | Aggregate journal and telemetry data and print deterministic improvement suggestions. |
| `eval` | Export tickets, run optional evaluation suites (`harbor`), and compare baseline vs candidate reports. |
| `replay` | Replay recorded decisions against the current workflow and show diffs. |

## The progress UI

Start the local progress UI whenever you want to inspect tickets, stages, runs, and logs:

```sh
factory -C /path/to/factory ui
```

Open `http://127.0.0.1:8765` in a browser. Press `Ctrl-C` to stop the server.

Options:

- `--addr <host:port>` binds a different address or port (default `127.0.0.1:8765`).
- `--all` adds an overview across every factory with state on this machine.
- `--export <dir>` writes a self-contained static HTML snapshot into `<dir>` and exits without
  starting a server.

The UI is read-only. It serves `GET` endpoints only and never mutates trackers, pull requests, or
factory files. Setup and deploy never start the UI automatically.

## Execution modes

A factory runs in one of two modes. Both use the same compiled rules from `workflow.yaml`.

1. **Engine-driven loop.** The engine wakes on events, reads fresh facts, runs `Decide`, and applies
   effects. `factory start` runs this loop on the deployed surface; `factory run <task>` drives one task
   to a waiting or final stage.
2. **Agent-driven CLI transitions.** An agent or operator works one node directly, for testing, recovery,
   or hosted sessions. `factory begin --node <N>` checks eligibility and opens a run record (exits `10`
   when ineligible); `factory outcome <name>` applies the outcome's effects: synchronously inside an agent run, through the surface outside one. While it works, `factory do <action>` applies an effect the node declares under `actions`.

package cli

import (
	"fmt"
)

func (a *App) printUsage() { fmt.Fprintln(a.Stdout, usageText) }

const usageText = `factory - pluggable event-driven software factory

Usage:
  factory [-C dir | -F name] [--surface name] [--json] <command> [args]

Lifecycle commands:
  validate [--surface S | --all-surfaces] [--json]
                                  Check the definition offline (no credentials, no network): load, compile,
                                  registry, and where each trigger and effect runs on the surface; exit 1 on error
  deploy [--plan]                 Validate the surface first, then diff or apply surface setup and tracker stages
  undeploy [--purge]              Remove surface automations/workspaces (keeps logs unless --purge)
  start [--background] [--plain] [dirs...]
                                  Start the factory loop in foreground with interactive TUI (--plain streams logs; --background detaches) or enable Air automations
  stop [--now] [dirs...]          Stop the factory loop or pause Air automations
  halt [--reason R] [--by U]      Activate kill switch to freeze outbound mutations
  resume                          Clear kill switch and allow outbound mutations
  status                          Show deployed/running state
  overview [--only N[,N]]        Show status and tasks across registered factories (-F N / --only narrow it)
  watch [--only N[,N]] [--once] [--attention] [--interval 15s] [--timeout D] [--cursor NAME]
                                  Print a line for each change in the registered factories: a task needs a person,
                                  moved, finished, or a factory fails or stopped. It stops after --timeout (10m;
                                  0 never stops). The next watch with the same cursor goes on where this one ended
  registry <list|add|remove>      Manage the local factory registry
  task <submit|attach|stage|list|show|open|handback|reply|reset-limits|followup|exec> [args]
                                  Submit, attach, change stage, inspect, open locally, reply to, reset limits,
                                  follow up, exec in sandbox, and hand back tasks. Submit takes
                                  --blocked-by R1,R2 and a --batch whose entries may set key and blocked_by
  task reset-limits <ref> [--env E] [--tracker T] [--reason R]
                                  Reset a task's agent-run, fix-round, and spend counters without deleting run history
  run <task> [--step] [--dry-run] [--env E] [--tracker T]
                                  Drive one task to a waiting or final stage
  trigger <webhook> [--payload JSON] [--url U] [--local] [--token-env V] [--env E] [--dry-run]
                                  POST a configured webhook to U (or FACTORY_WEBHOOK_URL); without a URL
                                  or with --local, process it locally (run.start is reported, not launched)

Agent & automation commands:
  begin --node N [--task ID] [--env E] [--tracker T]
                                  (--task may be omitted for schedule, webhook and after: nodes)
                                  Verify node eligibility, branch, and valid outcomes (exits 10 if ineligible)
  script --node N [--task ID] [--env E] [--tracker T]
                                  Run the command of a node with harness: shell here, and report failed when it fails
  describe [--node N | N]         Print the factory summary (environments, stages, workflow, capabilities), or one node's outcomes and CLI flags
  outcome <name> [flags]          Validate and apply a node outcome (in a run, or with --task and --node)
  ask [channels] "<question>" [--wait 30m] [--interval 5m]
                                  Send a question to tracker/notify channels and optionally wait for a reply
  tick [--all | --env E --task ID | --env E --node N] [--dry-run]
                                  Run one read -> decide -> apply tick, node sweep or reconcile sweep
  reconcile [--dry-run]           Alias for tick --all
  do <action> [flags]             Apply an action of the node at once while its agent goes on working
  relay <socket>                  Carry the socket of a run into its pod over stdin and stdout (the pod executor runs it)
  mcp [--node N]                  Serve stdio JSON-RPC MCP tools (factory_outcome, factory_do_<action>, factory_status)
  mcp --operator [--only N[,N]] [--cursor NAME]
                                  Serve MCP tools for the agent a person talks to: submit, list, show, answer, move and
                                  watch the tasks of the registered factories. The person confirms each decision
  setup --env E --root D [--role R] [--agent A] [--skills-dir S] [--offline] [--json]
                                  Install the environment's tools under D (or one agent's), and the skills
                                  with --skills-dir (every role of the environment when --role is omitted);
                                  print their bin directories (bin_dirs with --json)

Setup & observability commands:
  init <name> [--tracker T] [--surface S] [--template minimal|multi-repo]
  version [--json]                Print this binary's engine version ("dev" for a source build)
  doctor                          Run validate, then check skills, prompts, notifications, env, and the
                                  task dependency graph (cycles, dangling blockers, stalled waits)
  skills install --agent A        Install embedded engine skills for an agent harness
  ui [--addr 127.0.0.1:8765] [--all] [--export dir]
  tui [dir]                       Open interactive terminal dashboard for tasks, agent activity, next states, and replies
  logs (--run <run_id> | --daemon) [--follow]
                                  Print one agent run's output.log or the daemon log from the state dir
  trace [<task>] [--run R] [--since 7d] [--steps] [--out DIR]
                                  Show how each step of a task came to what it handed in; --out writes
                                  the whole trajectories in Harbor's format (ATIF)
  analyze [--window 7d] [--telemetry path] [--prometheus url]
                                  Aggregate run and telemetry stats and suggest improvements
  eval <export|run|compare> [args]
                                  Run optional evaluation plugin (disabled by default unless enabled)
  replay [--db path] [--since 168h] [--limit N]
                                  Replay recorded decisions against the current workflow and show diffs
  plugins [<kind> [name] | core [topic]]
                                  List plugins; show a provider's config guide or a core config guide`

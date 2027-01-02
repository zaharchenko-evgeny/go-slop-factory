# go-slop-factory

go-slop-factory runs a factory: a set of agents that take tickets from a tracker, do the work in
isolated multi-repo checkouts, open pull requests, and move each ticket through stages until it is done.
A factory is defined by two YAML files, `factory.yaml` (what exists) and `workflow.yaml` (how it connects).
Terms are defined in [GLOSSARY.md](GLOSSARY.md).

`factory/` in this repo is the canonical example: the factory that delivers `go-slop-factory` itself.

## Build and test

```sh
CGO_ENABLED=0 go build -o factory ./cmd/factory
go test -race ./...
```

`CGO_ENABLED=0` works because the SQLite driver (`modernc.org/sqlite`) is pure Go.

## How the factory is built

### Architecture

Core owns the decision kernel (`Compile`, `Decide`, `Engine`, `Deliveries`) and only three effect kinds:
`stage.set`, `run.start`, and `run.cancel`. Every tracker, code host, executor, agent harness, journal,
notification transport, event source, and hosting surface is a plugin registered in `core.Registry`.

```mermaid
flowchart TB
    subgraph Def["Definition (YAML)"]
        FY["factory.yaml<br/>trackers, vcs, envs, agents, surfaces"]
        WY["workflow.yaml<br/>stages, nodes, rules, outcomes"]
    end

    subgraph Host["Host (cmd/factory · factorycmd · internal/cli · internal/ui)"]
        CLI["CLI & Progress UI"]
    end

    subgraph Core["core (no vendor names, no I/O in Compile/Decide)"]
        Comp["Compile + CEL"]
        Eng["Engine<br/>ReadFacts → Decide → Apply"]
        Del["Deliveries<br/>durable replay + effect ledger"]
        Reg["Registry<br/>providers · slots · domains"]
    end

    subgraph Kits["Domain & Infrastructure Kits (plugins/*)"]
        TK["trackerkit<br/>labels, comments, request & state rules"]
        VCS["vcs<br/>pr facts, PR effects, output modes, vcs.adapter slot"]
        TGK["triggerkit<br/>schedule, webhooks, native trigger mappers"]
        Notif["notifications · logs · redact<br/>notify, log.put, redaction"]
        Infra["statekit · workspacekit · runtimekit · askkit · executors/common<br/>locks/leases, workspaces, agents/executors/run store, ask, isolation"]
        EvalObs["evalkit · observerkit<br/>eval & observer contracts"]
    end

    subgraph Plugins["Concrete Plugins"]
        Tr["Trackers<br/>github-issues · youtrack · sqlite · markdown · exec"]
        VcsP["VCS<br/>github · local-git · exec"]
        Eh["Handlers & Channels<br/>slack · webhook · jsonl · air · exec"]
        Ev["Event Sources<br/>cron · webhook · github-vcs · exec"]
        Jrn["Journals<br/>sqlite · none"]
    end

    subgraph Exec["Surfaces & Execution"]
        Surf["Surfaces<br/>local · air · kubernetes"]
        Ex["Executors<br/>worktree · docker · docker-sandbox"]
        Ag["Agents<br/>claude · codex · pi · junie · shell · command · human"]
    end

    FY & WY --> Comp --> Eng
    CLI --> Surf
    Reg --> Comp & Eng
    Kits --> Reg
    Plugins --> Reg
    Exec --> Reg
    Surf --> Del --> Eng
    Del --> Jrn
    Surf --> Ex --> Ag
```

### Runtime loop

An event is only a wake hint — it never carries task state. On each wake, the engine re-reads fresh facts,
decides idempotent effects purely in memory, checks preconditions, and applies each effect through the
matching plugin.

```mermaid
sequenceDiagram
    participant Src as Tracker Poll / EventSource
    participant Surf as Surface (e.g. local)
    participant Del as core.Deliveries + DeliveryJournal
    participant Eng as core.Engine
    participant Prov as Tracker & FactProviders
    participant Exec as Executor + Agent

    Src->>Surf: Event (wake hint)
    Surf->>Del: Accept(Delivery)
    Surf->>Del: Process(Engine, Delivery, RunControl)
    Del->>Eng: ProcessEvent (with EffectLedger)
    Eng->>Prov: ReadFacts (task + domain namespaces)
    Eng->>Eng: Decide (pure CEL, no I/O)
    Eng->>Prov: Apply effects (check preconditions, skip applied)
    Eng->>Surf: RunControl.StartRun / CancelRun
    Surf->>Exec: Prepare workspace → Start agent
    Del->>Del: Settle (complete or retry up to 5×)
    Exec->>Surf: factory outcome → tracker transition
```

Key architectural rules (enforced by `internal/archtest`):

- **Strict layers:** `core` imports only the standard library, `cel-go`, and `yaml.v3`. The 13 public
  kits (`trackerkit`, `vcs`, `notifications`, `logs`, `redact`, `executors/common`, `evalkit`,
  `observerkit`, `statekit`, `workspacekit`, `runtimekit`, `askkit`, `triggerkit`) may import `core`, other kits, and
  `internal` helpers. Concrete plugins import only `core` and kits — never another concrete plugin.
  `plugins/register.go` is the only package that bundles every built-in plugin.
- **No vendor config or types in `core`:** `core.ProviderConfig`, `core.SurfaceConfig`, and
  `core.EnvironmentSpec` carry opaque maps that each plugin decodes with `.Decode(&cfg)`, while
  domain-owned `factory.yaml` sections and `workflow.yaml` node keys (`schedule`, `webhook`, `output`,
  `min_isolation`, etc.) live in `FactoryConfig.Config` and `NodeSpec.Config`. Capabilities are
  exposed via optional interfaces (`core.JournalSurface`, `core.HaltSurface`, `core.PlacementSurface`,
  `core.TaskCreator`, and from `plugins/runtimekit`: `RuntimeSurface`, `ExecutorSurface`,
  `SkillDirProvider`, `LocalOnlyAgent`, `UsageParser`).
- **One driver per task & durable recovery:** `Engine` is read-only after `NewEngine`; per-call
  dependencies go in `core.ProcessOpts`. Surfaces lock each task before applying events, disambiguate
  colliding parallel branches (`vcs.DisambiguateNodeBranch`), settle waves promptly, and mark a run
  that a restart interrupted lost so reconcile starts it again (`core.DeliveryJournal` and
  `runtimekit.RunStore`).

### Packages

| Path | Contents |
| --- | --- |
| `core/` | Config structs, provider/capability interfaces, `Registry` and `Domain`, event declarations, trigger plan & placement, CEL `Compile` & AST analysis, pure `Decide`, `EffectDispatcher`, `Engine`, `Deliveries`, `DeliveryJournal` interface. |
| `plugins/` | Bundle (`register.go`) registering every built-in plugin, plus `plugins.LoadDefinition`. |
| `plugins/trackerkit` | Issue-tracker domain kit (tracker & request events, effect specs, `hasLabel`/`hasPrefix` CEL macros, `state_rules`, local store base, `kittest`). |
| `plugins/vcs` | Code-host / PR domain kit (`vcs.VCS`, `PRFacts`, `Review`, `vcs.adapter` slot, `pr` fact namespace, PR effects, `output` modes, `kittest`). |
| `plugins/notifications` | `notify` effect handler with redaction/dedup and the `notifications.channel` slot. |
| `plugins/logs`, `plugins/redact` | Run-log domain kit (`log.put` handlers in `jsonl`/`air`) and secret redaction for messages, URLs, and logs. |
| `plugins/triggerkit` | Trigger domain kit: schedule grammar (cron and Air `interval:`), node keys `schedule`/`timezone`/`webhook`, the `webhooks` section, `ParseWebhookEvent`, and the native trigger mapper slot. |
| `plugins/statekit`, `plugins/workspacekit`, `plugins/runtimekit`, `plugins/askkit` | Reusable plugin kits for state dir & flock locks/leases, multi-repo workspaces & hygiene, agents/executors/run store/prompt/MCP/skills runtime, and interactive `ask` IPC server. |
| `plugins/evalkit`, `plugins/observerkit`, `plugins/executors/common` | Shared kits for evaluation adapters, observers (`otel`/`jsonl`/`decisions`), and executor process helpers (`executors/kittest` for executor conformance). |
| `plugins/github`, `plugins/youtrack` | Trackers `github-issues` and `youtrack`, VCS `github`, and the `github-vcs` event source. |
| `plugins/sqlite`, `plugins/markdown` | Local trackers `sqlite` (default) and `markdown`. `plugins/sqlite` also provides the durable `sqlite` journal (`journals/kittest`). |
| `plugins/journals/none` | Stateless `none` journal (default for `air`). |
| `plugins/localgit` | Offline VCS `local-git` over local bare repositories. |
| `plugins/slack`, `plugins/webhook` | Notification channels `slack` and `webhook`, plus the `webhook.post` effect handler. |
| `plugins/triggers/cron`, `plugins/triggers/webhook` | Event sources `cron` (`schedule.tick`) and `webhook` (inbound HTTP webhooks). |
| `plugins/execplugin` | External stdio JSON-RPC 2.0 `exec` adapter for trackers, VCS, effect handlers, notification channels, and event sources. |
| `plugins/agents` | Agent harnesses `claude`, `codex`, `pi`, `junie`, `shell`, and config-only `command`. |
| `plugins/executors` | Executors `worktree` (host), `docker` (container), and `docker-sandbox` (microVM via `sbx`). |
| `plugins/dmn` | [DMN decision tables](docs/dmn.md): the effect `decision.make` stores what a table says as a process value. |
| `plugins/processkit` | Subtasks, messages, signals and the step log: the effects of every way to describe a process. |
| `plugins/groupkit` | Groups of agents and people (`groups:`), the conditions about them, and steps that a group performs. |
| `plugins/orchestratorkit` | The orchestrator runtime a hosting surface embeds: driver, loop, deliveries, recovery, `Submit`, `RunTask`. |
| `plugins/surfaces/local`, `plugins/surfaces/kubernetes`, `plugins/surfaces/air` | Surfaces `local` (hosts the orchestratorkit runtime as a daemon; one-shot runs), `kubernetes` (hosts the same runtime in a one-replica StatefulSet with its state on a PVC and agent runs as pods; image from the `Dockerfile`, example in [docs/kubernetes](docs/kubernetes), smoke test `scripts/k8s-smoke.sh`) and `air` (JetBrains Air env-configs and automations). |
| `factorycmd/`, `cmd/factory` | Embeddable CLI entrypoint (`factorycmd.Main(extra...)`) and default binary. |
| `internal/cli`, `internal/ui`, `internal/state`, `internal/analyze`, `internal/embedded`, `internal/archtest` | CLI commands, read-only progress UI, host registry, static/replay analysis, embedded templates/skills, and AST import boundary tests. |

## Set up a factory

You can run the guided `factory-setup` skill inside an agent, or scaffold and edit the files by hand.

### With the `factory-setup` skill

1. Install the embedded engine skills into your target repository:

```sh
./factory skills install --agent claude --dir /path/to/repo
```

Supported values for `--agent` are `claude`, `codex`, `pi`, and `junie`. The command writes
`factory-setup/SKILL.md` (along with `factory-deploy`, `factory-orchestrator`, `factory-step`, and `factory-troubleshoot`)
under `.<agent>/skills/`.

2. Invoke the `factory-setup` skill in your agent. The skill runs `factory plugins` to inspect every
   tracker, VCS, surface, executor, agent, journal, and trigger compiled into the binary (including any
   custom plugins that register a `core.ProviderDoc`), interviews you one round at a time, writes
   `factory.yaml`, `workflow.yaml`, and `roles/`, checks the definition with `factory doctor`, and
   previews `factory deploy --plan` before applying anything.

### By hand

1. Inspect the providers and core config guides compiled into the binary:

```sh
./factory plugins
./factory plugins tracker youtrack
./factory plugins surface air
./factory plugins core factory
./factory plugins core workflow
```

2. Scaffold a starter directory (`--template minimal` or `--template multi-repo`):

```sh
./factory -C /path/to/factory init my-factory --tracker markdown --surface local --template minimal
```

3. Edit `factory.yaml`, `workflow.yaml`, and `roles/`. Reference secrets by environment variable
   name, never as literal values. `environments.<env>.setup` names a script file relative to the
   definition; a definition that still holds inline shell there is refused at load, so move inline
   `setup:` into a script and name it instead.
4. Validate the definition, preview the deploy diff, and apply once the plan looks right:

```sh
./factory -C /path/to/factory doctor
./factory -C /path/to/factory deploy --plan
./factory -C /path/to/factory deploy
```

## Open the progress UI

Start the local progress UI whenever you want to inspect tickets, stages, runs, and logs:

```sh
./factory -C /path/to/factory ui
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

## Change a running process

The factory runs one version of its definition, a commit, and a merge to `main` applies the next one: with
`follow: main` the local daemon takes it by itself, for Kubernetes and Air a CI job runs `factory deploy`. A started run
finishes on its version, a broken version is refused, and a stage that still has tasks cannot be removed. See
[docs/versions.md](docs/versions.md).

## Commands

Lifecycle:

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

Agent and automation:

| Command | Action |
| --- | --- |
| `begin --node <N>` | Verify node eligibility, branch, and valid outcomes (exits `10` if ineligible). |
| `script --node <N>` | Run the command of a `harness: shell` node here and report `failed` when it fails. Air uses it. |
| `describe [--node <N>]` | Print the factory summary (environments, stages, workflow, capabilities), or one node's outcomes, effects, guards, and CLI flags. |
| `outcome <name>` | Validate inputs and apply the node outcome transition synchronously (or via `Surface.Submit` outside a run). |
| `do <action>` | Apply an action of the node at once while its agent goes on working. |
| `tick`, `reconcile` | Run one tick, node sweep, or full reconcile sweep (`reconcile` is an alias for `tick --all`). |
| `mcp [--node <N>]` | Serve stdio JSON-RPC MCP tools: `factory_outcome`, one `factory_do_<action>` for each action of the node, `factory_status`. |
| `mcp --operator [--only <N>]` | Serve MCP tools for the agent that a person talks to. See [One agent for all tasks](#one-agent-for-all-tasks). |

Setup and observability:

| Command | Action |
| --- | --- |
| `init <name>` | Create a new definition from an embedded template. |
| `validate [--surface S \| --all-surfaces] [--json]` | Check the definition offline (no credentials, no network): load, compile, registry and runtime checks, and where each trigger runs on the surface (`native`, `bridged`, `unsupported`). Exit 1 on any error. |
| `doctor` | Run `validate`, then check skills, prompts, notifications, and required env vars. |
| `skills install --agent <A>` | Install embedded engine skills (`claude`, `codex`, `pi`, `junie`). |
| `plugins [<kind> [name] \| core [topic]]` | List registered plugins or show config guides. |
| `ui` | Serve the read-only progress UI or export a static snapshot. |
| `logs (--run <run_id> \| --daemon)` | Print the raw output of one agent run or the daemon log. |
| `trace [<task>] [--steps] [--since 7d] [--out <dir>]` | Show how each step of a task came to what it handed in: prompt, tool calls, reported actions and outcome. See [docs/observability.md](docs/observability.md). |
| `analyze` | Aggregate journal and telemetry data and print deterministic improvement suggestions. |
| `eval` | Export tickets, run optional evaluation suites (`harbor`), and compare baseline vs candidate reports. |
| `replay` | Replay recorded decisions against the current workflow and show diffs. |

## One agent for all tasks

`factory mcp --operator` lets one agent be your single entry point: you tell it what you need, it puts the
task into the right factory, tells you what waits for you, and carries your answers back. It does none of the
work itself, so a small model is enough. Register the factories first (`factory registry add <dir>`), then put
this in a file, here `operator.json`:

```json
{ "mcpServers": { "factory": { "command": "factory", "args": ["mcp", "--operator"] } } }
```

Start Claude Code with these tools and no others:

```sh
claude --model haiku --tools "" --strict-mcp-config --mcp-config operator.json --allowedTools "mcp__factory"
```

| Tool | Action |
| --- | --- |
| `list_factories`, `list_tasks`, `show_task` | What there is, where each task stands and what it waits for. |
| `submit_tasks` | Create one or more tasks, which can block each other. |
| `reply_to_task` | Send your answer to a question. |
| `move_task`, `control_factory` | Change the stage of a task. Start, stop, halt or resume a factory. |
| `watch` | Wait, up to 25 minutes, until something needs you. |

An answer that decides something (a merge, any comment that can choose an outcome), a move and a change of a
factory open a dialog that only you can accept. The server asks for it through MCP elicitation, not through the
model. A client without elicitation gets a refusal with the command to run by hand, and so does `claude -p`, where
nobody can answer. This holds only while the agent has no shell: with one it can run `factory task reply` itself.
On GitHub and YouTrack the answer is a comment from your own account, so a group sees your login. When the factory
works with an account of its own, name the variable with your token in the tracker:

```yaml
trackers:
  gh: { adapter: github-issues, repo: acme/app, token_env: GITHUB_TOKEN, reply_token_env: MY_GITHUB_TOKEN }
```

How the agent words your tasks and answers is a setting of the factory, the role with the name `operator`:

```yaml
roles:
  operator: { prompt: roles/operator.md } # such as "In Russian, one or two sentences, as in a chat."
```

Export the token only where you start the agent, never in the cluster. Without `reply_token_env` the token of the
factory is used, or your `gh` login. A review of a pull request is still yours to give on the site.

`--only` limits the server to some factories, and two agents at a time need a `--cursor` each.

## Keep process state in the tracker

`task.create` opens a task for an event that has none, and `state.set` stores data on it that rules read as
`state.<key>`. See [docs/process-state.md](docs/process-state.md).

## See how a step came to its result

`factory trace <task>` shows every step of a task: what its agent did, and what it reported. `--out` exports the
trajectories in Harbor's format (ATIF) for another process, such as an optional retro that proposes improvements of
the factory. See [docs/observability.md](docs/observability.md).

## Describe a process in BPMN

`workflow: [workflow.yaml, process.bpmn]` in `factory.yaml` takes the order of the steps from a BPMN 2.0 diagram: the plugin turns it
into stages, nodes and rules when the definition loads. Agents, outputs and effects stay in `workflow.yaml` under
the IDs of the diagram. Sub-processes, called processes, several instances, messages, signals, timers, compensation,
[DMN decisions](docs/dmn.md) and steps that an agent picks are supported. See [docs/bpmn.md](docs/bpmn.md) and the example in [docs/bpmn](docs/bpmn).

## Extend behavior and add a plugin

Pick the lightest mechanism that fits what you need:

| Need | Mechanism | Go code? |
| --- | --- | --- |
| Run a custom agent CLI | `command` harness in `factory.yaml` | No |
| Add a tracker, VCS, effect handler, notification channel, or event source in any language | `exec` adapter (stdio JSON-RPC 2.0) | No |
| Add a compiled provider or plug into an existing slot | `core.Plugin` + `factorycmd.Main` | Yes |
| Add new effect kinds, event kinds, config sections, node keys, fact namespaces, CEL functions, or reconcile logic | `core.Plugin` calling `r.RegisterDomain` | Yes |

### 1. Bring your own agent CLI or script (no Go code)

Any CLI or script can act as an agent through the `command` harness (omit `role:` on the agent for a
scripted step that runs without prompt rendering, skills, or MCP servers). Arguments support placeholders
(`{model}`, `{reasoning}`, `{prompt_file}`, `{prompt}`, `{mcp_config}`, `{run_id}`, `{node}`,
`{out_dir}`, `{skills_dir}`, `{work_dir}`, `{task_id}`, `{env}`, `{branch}`, and `{session_id}`).
A nested list in `args` or `resume_args` is optional and dropped whole if any placeholder inside it is empty.

```yaml
agents:
  mycli:
    role: coder
    harness: command
    settings:
      binary: mycli
      args: [run, ["--model", "{model}"], ["--mcp-config", "{mcp_config}"], "--out={out_dir}"]
      resume_args: [resume, "{session_id}", "--out={out_dir}"]
      session_regex: '^session: (\S+)$'
      env:
        MY_FLAG: "1"
      stdin: true          # pass rendered prompt on stdin
      mcp_format: typed    # write MCP config in this format ("standard" or "typed")
```

The process reports its outcome synchronously via `factory outcome`. Run `factory plugins agent command` for all options.

### 2. Add an external plugin in any language (`exec`)

The built-in `exec` plugin starts an external binary on first use and speaks newline-delimited
JSON-RPC 2.0 over stdin and stdout. It works as a tracker (`trackers.<name>.adapter: exec`, including
`issue.create` / `core.TaskCreator`), VCS (`vcs.<name>.adapter: exec`), effect handler
(`effects.<name>.adapter: exec`), notification channel (`notifications.channels.<name>.type: exec`),
or event source (`surfaces.<name>.extra.exec_event_source`). JSON-RPC error code `-32001` maps back to
`core.PreconditionError` so optimistic expectations trigger decision stale-replay cleanly.

```yaml
effects:
  audit:
    adapter: exec
    command: ./plugins/audit-hook
    kinds: [log.put, audit.record]
    timeout: 15s
```

Keep stdout strictly for JSON-RPC lines; stderr (up to 4 KiB) is attached to call errors. Run
`factory plugins effect_handler exec` for the full list of JSON-RPC methods and schemas.

### 3. Write a compiled Go plugin (`core.Plugin`)

A compiled plugin implements `core.Plugin` (`Name() string` and `Register(*core.Registry) error`) and
registers one or more providers, slots, or domains:

| Extension point | Registration call | Interface / type |
| --- | --- | --- |
| Tracker | `r.RegisterTracker(adapter, fn)` | `core.Tracker` (optional `core.TaskCreator`) |
| VCS adapter | `vcs.RegisterAdapter(r, adapter, fn)` | `vcs.VCS` |
| Surface | `r.RegisterSurface(kind, fn)` | `core.Surface` (optional `core.PlacementSurface`, `core.JournalSurface`, `core.HaltSurface`, `runtimekit.RuntimeSurface`, `runtimekit.ExecutorSurface`) |
| Executor | `runtimekit.RegisterExecutor(r, kind, fn)` | `runtimekit.Executor` |
| Agent harness | `runtimekit.RegisterAgent(r, agent)` | `runtimekit.Agent` (optional `runtimekit.LocalOnlyAgent`, `runtimekit.SkillDirProvider`, `runtimekit.UsageParser`) |
| Journal | `r.RegisterJournal(name, fn)` | `core.DeliveryJournal` (plus `core.StageEntryJournal` for the stage-entry count, and `runtimekit.RunStore` for agent-running surfaces) |
| Effect handler | `r.RegisterEffectHandler(name, fn)` | `core.EffectHandler` |
| Notification channel | `notifications.RegisterChannel(r, name, fn)` | `notifications.Channel` |
| Event source | `core.RegisterEventSource(r, name, fn)` | `core.EventSource` |
| Native trigger mapper | `triggerkit.Register(r, domain, adapter, fn)` (the domain that owns the event kind; adapter `""` for any) | `triggerkit.Mapper` |
| New domain | `r.RegisterDomain(core.Domain{...})` | Effects, events, sections, `NodeKeys`/`Node` hook, facts, CEL options, hooks, `Extension` |

Rules every plugin must follow:

- **No duplicate or empty names:** `Registry.Register` returns an error atomically on any collision across
  plugins or domains. Pick a distinct name; never work around a conflict.
- **No order dependence and no `init()`:** registration order must not matter; do not register from Go
  `init` functions.
- **Concurrency safety:** `Tracker`, `EffectHandler`, `TargetEffectHandler`, `FactProvider`, `vcs.VCS`,
  and `notifications.Channel` are called concurrently from multiple goroutines. Guard shared state inside
  the adapter.
- **Idempotent effects:** a crash between applying an effect and recording it in the ledger repeats that
  effect once on replay. Handlers must tolerate repeats.
- **Self-describing config & capabilities:** call `core.RegisterProviderDoc` in `Register` so
  `factory plugins` and `factory-setup` show your plugin's config keys and caps, and implement optional
  interfaces (`core.JournalSurface`, `core.HaltSurface`, `core.PlacementSurface`, `core.TaskCreator`,
  and from `plugins/runtimekit`: `RuntimeSurface`, `ExecutorSurface`, `SkillDirProvider`,
  `LocalOnlyAgent`, `UsageParser`) rather than switching on provider names.
- **Conformance suites:** verify every adapter against its kit suite — `plugins/trackerkit/kittest` for
  trackers, `plugins/vcs/kittest` for VCS adapters, `plugins/executors/kittest` for executors, and
  `plugins/journals/kittest` for durable journals.

#### Example A: Plug into an existing slot (`notifications.channel`)

This plugin adds an `email` notification channel into `notifications.channel`, so existing `notify`
effects route to it with redaction and deduplication handled by `plugins/notifications`:

```go
package email

import (
	"context"
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
)

func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "email" }

func (plugin) Register(r *core.Registry) error {
	notifications.RegisterChannel(r, "email", newChannel)
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind:       core.DocKindNotificationChannel,
		Name:       "email",
		ConfigPath: "factory.yaml: notifications.channels.<name>",
		Summary:    "Sends notifications over SMTP.",
		Doc:        "# email\n\nSet `to: owner@example.com`.\n",
	})
	return nil
}

type channel struct{ name, to string }

func newChannel(name string, cfg map[string]any) (notifications.Channel, error) {
	to, _ := cfg["to"].(string)
	if to == "" {
		return nil, fmt.Errorf("channel %q: to is required", name)
	}
	return &channel{name: name, to: to}, nil
}

func (c *channel) Name() string { return c.name }

func (c *channel) Send(ctx context.Context, msg notifications.Message) error {
	// Replace with a real transport.
	return ctx.Err()
}
```

Select it in `factory.yaml`:

```yaml
notifications:
  default_channel: email
  channels:
    email:
      to: owner@example.com
```

#### Example B: Add new effects, events, node keys, and CEL rules (`core.Domain`)

When you need new effect kinds, event kinds (`Domain.Events`), node keys (`Domain.NodeKeys` +
`Domain.Node`), fact namespaces, CEL variables/functions, precondition aliases, target resolvers, or
reconcile hooks, register one `core.Domain` instead of modifying `core`:

```go
func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{
		Name:     "deploy",
		Sections: []string{"deploy"}, // factory.yaml `deploy:` block, read with FactoryConfig.Section
		Events: []core.EventSpec{{
			Kind:        "deploy.failed",
			Description: "a deployment failed",
			Taskless:    true,
			Filters:     []string{"service"},
		}},
		Effects: []core.EffectSpec{{
			Kind:          "deploy.trigger",
			DefaultTarget: "env",
			NaturalKey: func(eff core.Effect, facts core.Facts, _ core.Event) string {
				return fmt.Sprintf("deploy:%s:%v", facts.Task.ID, eff.Args["service"])
			},
		}},
		NodeKeys:            []string{"deploy_service"},
		Node:                deployNodeHook, // returns core.NodePlan{Triggers, StartArgs, Manual}
		FactNamespaces:      []string{"deploy"},
		PreconditionAliases: map[string]string{"release": "deploy.release"},
		Extension: func(cw *core.CompiledWorkflow, reg *core.Registry) (core.Extension, error) {
			return core.Extension{
				Facts:   newDeployFactProvider(cw),   // fills facts.Namespaces["deploy"]
				Effects: newDeployEffectHandler(cw),  // applies "deploy.trigger"
			}, nil
		},
	})
	core.RegisterEventSource(r, "deploy", newDeploySource)        // local surface: emits deploy.failed; emit returns an error when the event was not stored (answer 503 / keep the cursor)
	triggerkit.Register(r, "deploy", "", newDeployAirMapper)      // Air surface, keyed by owning domain
	return nil
}
```

`core.Compile` validates every `on:` event kind and `filters:` key against registered `Domain.Events`,
rejects undeclared effect kinds, and publishes every domain `NodeTrigger` into `CompiledWorkflow.Triggers`.
Run `factory validate --all-surfaces` to verify trigger placement and runtime requirements before deploy.

#### Ship a binary with your plugins

Do not edit `internal/cli` to add external plugins. Create your own `main` package and pass your plugins to
`factorycmd.Main`:

```go
package main

import (
	"example.com/myorg/factoryplugins/email"
	"github.com/zaharchenko-evgeny/go-slop-factory/factorycmd"
)

func main() {
	factorycmd.Main(email.Plugin())
}
```

`factorycmd.Main` loads all built-in plugins first, then registers each extra plugin you pass.

### 4. Teach the `factory-setup` skill how to use your plugin

You do not need to edit `factory-setup/SKILL.md` to make the setup skill configure a new plugin. The
skill queries your compiled binary directly through `factory plugins`:

1. `factory plugins` (or `--json`) lists every registered provider with its one-line `Summary` and
   `ConfigPath`.
2. `factory plugins <kind>` compares providers of one kind along with their live `Caps` / `CapsFunc`
   (for example executor `isolation` and `network_policy`, or surface `trigger_mappers`).
3. `factory plugins <kind> <name>` prints your plugin's embedded Markdown guide (`ProviderDoc.Doc`):
   config keys, required env vars, caveats, and YAML examples.
4. `factory plugins core <factory|workflow|effects|events>` prints core schema plus any effect kinds,
   fact namespaces, CEL variables, and event sources registered via `core.Domain` or
   `core.RegisterEventSource`.

To make your plugin discoverable and accurately configured by `factory-setup`, register a
`core.ProviderDoc` inside `Plugin.Register(r)` using an embedded `doc.md`:

```go
//go:embed doc.md
var docMD string

func (plugin) Register(r *core.Registry) error {
	notifications.RegisterChannel(r, "email", newChannel)
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind:       core.DocKindNotificationChannel,
		Name:       "email", // must match the registered provider name
		ConfigPath: "factory.yaml: notifications.channels.<name>",
		Summary:    "Sends notifications over SMTP.",
		// Use Caps (static) or CapsFunc (computed from *core.Registry) when relevant:
		Caps: map[string]any{"tls": true},
		Doc:  docMD,
	})
	return nil
}
```

Structure `doc.md` so both people and `factory-setup` can copy directly from it:

- **Config options table:** key, type, required, default, description.
- **Environment variables:** name every secret by env var (for example `SMTP_PASSWORD`), never literal values.
- **Caveats:** limits, prerequisites, and failure behavior.
- **Typed YAML examples:** include at least one ```` ```yaml factory ```` or ```` ```yaml workflow ```` fenced block
  that configures the provider:

````markdown
## Example

```yaml factory
name: demo
notifications:
  default_channel: email
  channels:
    email:
      type: email
      to: owner@example.com
      password_env: SMTP_PASSWORD
```
````

Valid `Kind` values are the `core.DocKind*` constants (`tracker`, `vcs`, `surface`, `journal`,
`executor`, `agent`, `effect_handler`, `observer`, `evaluator`, `run_stats`, `notification_channel`,
`event_source`). Keep `Name` identical to the registered provider name — docs without a matching
provider are omitted from `factory plugins`.

For built-in plugins, `plugins/register_test.go` (`TestEveryRegisteredProviderHasValidDocAndExamples`)
automatically extracts every ```` ```yaml factory ```` and ```` ```yaml workflow ```` block via
`core.ExtractFencedYAML`, decodes it with strict field checks (`KnownFields(true)`), constructs the
provider, and compiles workflow examples. Use the same check in external plugin tests so the guide
`factory-setup` reads never drifts from your config struct.

## Integrate with surfaces

A **surface** (`core.Surface`) is the runtime host behind `deploy`, `undeploy`, `start`, `stop`, `status`,
`run`, and `Submit`. The same `factory.yaml` and `workflow.yaml` can target multiple surfaces; pick one
with `surface:` in `factory.yaml` or `--surface <name>` on the CLI.

### Built-in surfaces

| Aspect | `local` | `air` |
| --- | --- | --- |
| Execution | Local daemon (`start`) or one-shot (`run`) via `runtimekit.Executor` (`worktree`, `docker`, `docker-sandbox`) | JetBrains Air env-configs (`environments.*`) and automations (`nodes.*`) |
| Journal & delivery | Durable `sqlite` journal (`core.DeliveryJournal` + `runtimekit.RunStore`) via `core.Deliveries` (optional: `journal: none` keeps runs in memory and drops the guarantee) | Stateless `none` journal; Air schedules and runs automations directly |
| Event sources | Tracker polling + every registered `event.source` (`cron`, `webhook`, `github-vcs`, `exec`) | Compiled trigger plan (`CompiledWorkflow.Triggers`) mapped to Air triggers via `triggerkit.MapperSlot` (node starts native-only; pollable rules bridged via reconcile) |
| MCP bindings | `mcps.<name>.local` (`command` or `url`) | `mcps.<name>.air.connector` |
| Notification bindings | Channel plugins (`slack`, `webhook`) | `notifications.channels.<name>.air` (`slack_channel_id`, `slack_user_id`, `outbound_webhook`) |
| Node heartbeats (`schedule.tick` in `on:` without `schedule:`) | Sent by the daemon pass | Only with `surfaces.<name>.heartbeat: "<cron>"` (one Air session per node per tick); otherwise `validate` fails |
| Extra env config | Uses standard `repos`, `tools`, `network` | Decodes `environments.<name>.vm` (`instanceTypeKey`) |

All mutating CLI commands (`outcome` and `do` outside an agent run, `task handback --outcome`, `tick`, and local `trigger`)
submit their event through `Surface.Submit` rather than building a separate engine. Inside an agent run,
`outcome` first pushes the commits of a node that publishes and then applies its effects synchronously, because the driver holds the task lock while it waits for the run; `do` applies the same way and pushes nothing. On `local`, if another
driver already holds the task lock, `Submit` stores the delivery as pending and returns
`SubmitResult{Queued: true}` for the daemon to apply on its next pass.

### Integrate a plugin with existing surfaces

- **Wake the `local` daemon from a new source:** register a `core.EventSource` with
  `core.RegisterEventSource(r, "my-source", factory)`. `Run(ctx, emit)` gets `emit func(core.Event) error`: a
  non-nil error means the event was not stored, so a webhook answers 503 and a poller keeps its cursor. The `local` daemon starts every registered event
  source alongside tracker polling and passes `surfaces.<name>.extra` as `cfg`. Emit events with stable,
  non-empty `Event.Key` values so `Deliveries` deduplicates retries.
- **Map triggers for a domain, tracker, or VCS on `air`:** register a mapper with
  `triggerkit.Register(r, domain, adapter, fn)`, where `domain` is the domain that declares the event
  kind (`cw.EventOwner(kind)`) and `adapter` is `""` for a domain's own kinds or the tracker/VCS adapter
  name. When `factory validate` or `deploy` places triggers from `CompiledWorkflow.Triggers`, `air`
  looks up the mapper by owning domain and converts the returned `triggerkit.Native` triggers to Air
  `EVENT` triggers.
- **Expose surface-specific MCP, notification, or environment settings:** put surface-scoped keys under
  `mcps.<name>.<surfaceType>` (read with `runtimekit.MCPSpec.DecodeBinding(surfaceType, &dst)`),
  `notifications.channels.<name>.<surfaceType>` (read with `notifications.DecodeBinding`), and
  `environments.<name>.<key>` (read with `EnvironmentSpec.Decode(&dst)`).

### Build a new surface (`core.Surface`)

Implement `core.Surface` to host factories on another orchestrator (for example Kubernetes, Nomad, or a
custom CI platform):

1. **Implement `core.Surface`:**
   - `Plan(ctx, def)` and `Apply(ctx, def, plan)`: compute a diff first (`deploy --plan` must not write),
     then apply infrastructure and call `tracker.EnsureStages`.
   - `Remove(ctx, def, purge)`: tear down resources (`purge == false` keeps logs/history where applicable).
   - `Start`, `Stop`, `Status`: control and report the running loop or remote automations.
   - `RunTask(ctx, def, ref, opts)`: drive one task once (supporting `opts.Step` and `opts.DryRun`).
   - `Submit(ctx, def, delivery)`: apply one externally submitted event under the same lock and delivery
     rules as the surface's own loop; never start an agent directly from `Submit`.
2. **Implement optional capability interfaces:**
   - `runtimekit.RuntimeSurface` (`Isolation`, `RunsHarness`): required when the workflow has agent
     nodes; `ValidateAgainstRegistry` fails closed when it is absent, when `min_isolation` exceeds the
     surface's isolation tier, or when a node's harness is rejected.
   - `runtimekit.ExecutorSurface` (`ExecutorName`, `DefaultExecutorType`): if your surface runs agents
     through a `runtimekit.Executor`.
   - `core.PlacementSurface` (`Place`): if your surface cannot fire every declared trigger kind natively,
     report `native`, `bridged`, or `unsupported` per trigger site so `factory validate` and `deploy`
     fail on unsupported triggers.
3. **Wire `core.Engine`, `core.Deliveries`, and `core.RunControl`:**
   - Compile with `core.Compile(def, reg)`, construct the engine with `core.NewEngine(cw, reg, core.EngineOptions{})`, and always
     `defer eng.Close()`.
   - Pass a `core.RunControl` (`StartRun`, `CancelRun`) in `core.ProcessOpts.Runs` so the engine delegates
     `run.start` and `run.cancel` back to your surface.
   - If your surface runs an event loop locally or in a controller, wrap a durable `core.DeliveryJournal`
     (check `j.Durable()`) with `core.NewDeliveries(j)` and drive every durable event through `Accept` →
     `Process` → `Settle` (and `Recover` on startup). Open a journal that also implements
     `runtimekit.RunStore` and use
     `RunStore.ClaimRun` instead of tracking started runs in memory.
   - Process synthetic probes and reconcile ticks with `Deliveries.ProcessProbe`, never with a ledger
     (`ProcessOpts.Ledger`) of your own; their keys repeat across passes.
4. **Register the surface and its docs:**

```go
package mysurface

import (
	"context"
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

const Type = "my-surface"

type Config struct {
	core.SurfaceConfig `yaml:"-"`
	Cluster            string         `yaml:"cluster"`
	Extra              map[string]any `yaml:"extra,omitempty"`
}

func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "surface-" + Type }

func (plugin) Register(r *core.Registry) error {
	r.RegisterSurface(Type, func(name string, raw core.SurfaceConfig, reg *core.Registry) (core.Surface, error) {
		var cfg Config
		if err := raw.Decode(&cfg); err != nil {
			return nil, fmt.Errorf("surface %q: %w", name, err)
		}
		cfg.SurfaceConfig = raw
		return &Surface{name: name, cfg: cfg, reg: reg}, nil
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind:       core.DocKindSurface,
		Name:       Type,
		ConfigPath: "factory.yaml: surfaces.<name>",
		Summary:    "Runs the factory on MyPlatform.",
		Doc:        "# my-surface\n\nSet `cluster:` in `surfaces.<name>`.\n",
	})
	return nil
}

type Surface struct {
	name string
	cfg  Config
	reg  *core.Registry
	// Implement core.Surface methods (Name, Plan, Apply, Remove,
	// Start, Stop, Status, RunTask, Submit) on *Surface.
}

// driveOne shows how a durable surface wires Engine, Deliveries, and RunControl.
func (s *Surface) driveOne(ctx context.Context, def core.Definition, j core.DeliveryJournal, rc core.RunControl, d core.Delivery) error {
	if !j.Durable() {
		return fmt.Errorf("surface %q requires a durable journal", s.name)
	}
	cw, err := core.Compile(def, s.reg)
	if err != nil {
		return fmt.Errorf("compile workflow: %w", err)
	}
	eng, err := core.NewEngine(cw, s.reg, core.EngineOptions{})
	if err != nil {
		return fmt.Errorf("init engine: %w", err)
	}
	defer eng.Close()

	q := core.NewDeliveries(j)
	fresh, err := q.Accept(ctx, d)
	if err != nil || !fresh {
		return err
	}
	_, procErr := q.Process(ctx, eng, d, core.ProcessOpts{Runs: rc})
	_, settleErr := q.Settle(ctx, d.Event.Key, procErr)
	if procErr != nil {
		return procErr
	}
	return settleErr
}
```

## Example: the factory for go-slop-factory

`factory/` is a self-delivering factory: it delivers tickets for this repo.

| Path | Contents |
| --- | --- |
| `factory/factory.yaml` | What exists: surfaces, trackers, environments, roles, and skills. |
| `factory/workflow.yaml` | How nodes and outcomes connect. |
| `factory/roles/` | Role prompts. |
| `factory/skills/` | Skills the roles load. |
| `factory/lessons/` | Shared lessons. |
| `factory/validate_test.go` | Checks that the definition loads and compiles. |

Check the definition and plan a local deploy without writing anything:

```sh
go build -o factory ./cmd/factory
./factory -C factory validate --all-surfaces
./factory -C factory doctor
./factory -C factory --surface local deploy --plan
```

`factory -C factory validate` runs the definition, runtime, and placement checks and prints the
placement of every trigger; `deploy` and `deploy --plan` run it for the selected surface first and
refuse on an error before any remote call. Undeclared effect kinds fail at `Compile`; a trigger the
surface cannot serve (on `air`, node starts are native-only and pollable rules are bridged by the
reconcile pass) fails validation. `deploy --plan` prints the planned diff for the `local` surface,
which uses the `sqlite` journal.

# How the factory is built

For the rules that a change of the code must keep, read [AGENTS.md](../AGENTS.md). For the design of each part,
read [architecture.md](architecture.md). Terms are in [GLOSSARY.md](../GLOSSARY.md).

## Architecture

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
        Proc["processkit · groupkit · bpmn · dmn<br/>subtasks, groups of people and agents, diagrams, decisions"]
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
        Ex["Executors<br/>worktree · docker · docker-sandbox · pod"]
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

## Runtime loop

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

- **Strict layers:** `core` imports only the standard library, `cel-go`, and `yaml.v3`. The public kits
  (listed in [AGENTS.md](../AGENTS.md#layers)) may import `core`, other kits, and `internal` helpers. Concrete plugins import only `core` and kits — never another concrete plugin.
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

## Packages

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
| `plugins/dmn` | [DMN decision tables](dmn.md): the effect `decision.make` stores what a table says as a process value. |
| `plugins/processkit` | Subtasks, messages, signals and the step log: the effects of every way to describe a process. |
| `plugins/groupkit` | Groups of agents and people (`groups:`), the conditions about them, and steps that a group performs. |
| `plugins/orchestratorkit` | The orchestrator runtime a hosting surface embeds: driver, loop, deliveries, recovery, `Submit`, `RunTask`. |
| `plugins/surfaces/local`, `plugins/surfaces/kubernetes`, `plugins/surfaces/air` | Surfaces `local` (hosts the orchestratorkit runtime as a daemon; one-shot runs), `kubernetes` (hosts the same runtime in a one-replica StatefulSet with its state on a PVC and agent runs as pods; image from the `Dockerfile`, example in [docs/kubernetes](kubernetes), smoke test `scripts/k8s-smoke.sh`) and `air` (JetBrains Air env-configs and automations). |
| `factorycmd/`, `cmd/factory` | Embeddable CLI entrypoint (`factorycmd.Main(extra...)`) and default binary. |
| `internal/cli`, `internal/ui`, `internal/state`, `internal/analyze`, `internal/embedded`, `internal/archtest` | CLI commands, read-only progress UI, host registry, static/replay analysis, embedded templates/skills, and AST import boundary tests. |

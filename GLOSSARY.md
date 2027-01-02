# Glossary

Terms as they appear in `core/` and in `factory.yaml` / `workflow.yaml`. Code names are in backticks.

**Factory.** A named automation: one definition plus its trackers, environments, and agents. `FactoryConfig.Name` is required.

**Definition.** The loaded pair of `factory.yaml` and `workflow.yaml` in one directory (`core.Definition`). Hosts load definitions with `plugins.LoadDefinition(dir)` (which defaults the `local` tracker), while `core.LoadDefinition(dir)` performs pure loading with no plugin defaults.

**Version.** One state of the definition, named by the last commit that changed it (`Definition.Version`). A local daemon runs a copy of it (`Definition.Dir`) while the tracker files and the git identity come from the checkout (`Definition.Home`). Each run record names its version. See [docs/versions.md](docs/versions.md).

**Environment.** A named set of repository checkouts where agents run. `EnvironmentSpec` lists `repos`; at most one repo may have `write: true`. It also names a `tracker`, a `vcs`, a `scope`, and a `network` policy. Other keys belong to the plugin that reads them and are decoded with `EnvironmentSpec.Decode`: `ci` (`plugins/vcs`, exposed as `pr.ci_mode`) and `vm` (the `air` surface).

**Workspace.** A prepared multi-repo directory for one run: a root, an agent working directory, and one path per repo. `runtimekit.Workspace` is made by a `runtimekit.Executor` from a `runtimekit.WorkspaceSpec`.

**Local Lease.** A human reservation on one task's persistent local checkout, stored outside the engine `core.DeliveryJournal` under `<state>/<factory>/leases/`. While leased, the local daemon skips automated runs on that task and non-purge `undeploy` preserves the checkout; `task handback` releases the lease.

**Stage.** The tracked state of one task, stored as a tracker label or field. `StagesConfig` puts each stage in one of three kinds:
- **Final.** Terminal. No node runs and nothing moves the task out.
- **Waiting.** Blocked until a `wait` CEL condition becomes true.
- **Working.** Has a primary `node` for timeout recovery, a `timeout`, an optional `evidence` CEL that shows the work is done, an optional `next_on_evidence` stage, and an optional `paused_when` CEL under which the timeout does not count. Several parallel nodes may run concurrently in one working stage (fan-out).

**Rule.** A flat `when` + `do` entry in `workflow.yaml` `rules`. It fires on the listed `on` events and applies its effects, with no agent involved. `RawRule` is the authored form and `CompiledRule` the compiled one.

**Node.** An agent step in `workflow.yaml` `nodes`. `NodeSpec` names an `agent`, its environments, its core triggers (`on`, `after`), `filters`, a `when` guard, `outcomes` and `actions`; plugin-claimed node keys (`schedule`/`timezone`/`webhook` from `plugins/triggerkit`, `output`/`results_branch_prefix` from `plugins/vcs`, `min_isolation` from `plugins/executors/common`) live in `NodeSpec.Config` and are decoded via `NodeSpec.Decode`. `Compile` turns each node into start rules (one per trigger, or none when `Manual`) and one rule per outcome and per action.

**Outcome.** A named result an agent reports for a run, such as `done` or `ask`. `OutcomeSpec` lists the effects for that name. An optional `if` / `else` pair picks between two effect lists.

**Action.** A named, declared effect list of a node that its agent applies while it works with `factory do <name>` or the MCP tool `factory_do_<name>`, as often as it needs. An outcome ends the step; an action leaves it running, so `ActionSpec` may not set the stage of the task, start a run or cancel one. It compiles to one rule on `run.action` with the same launch-stage guard as an outcome.

**Run record.** What a run leaves for people and for the processes that improve the factory: `prompt.md`, `output.log` and `reports.jsonl` (`runtimekit.RunReport`, one per `factory outcome` or `factory do`) in `<state>/<factory>/logs/<run-id>/`. `factory trace` joins it with the journal. No decision is made from it.

**Fact.** Freshly read state passed to `Decide`: `Facts` with `Task`, `Run`, `Env`, `Namespaces` (plugin-owned fact namespaces such as `pr` from `plugins/vcs`), and `Extras`. CEL sees core vars (`task`, `run`, `env`, `event`, `extras`, `stage_age_minutes`) plus plugin-registered namespaces and variables (such as `pr` and `labels`). Facts are always re-read, never taken from the event.

**Event.** A wake hint, `core.Event`, with a `Kind` such as `label.added`, `stage.changed`, `pr.opened`, `pr.merged`, `run.finished`, `webhook`, or `schedule.tick`. An event says that something may have changed. It does not carry the state. A plugin declares every kind it emits or derives (see Event declaration).

**Event declaration.** A `core.EventSpec` (`Kind`, `Description`, `Data`, `Filters`, `Pollable`, `Probed`, `WakesWaiting`, `Taskless`) that a domain lists in `Domain.Events` (or `Domain.EventsFrom` when only the definition knows the kinds, as for an exec event source). `Kind` may end in `.*` to declare a family. `Compile` rejects an `on:` kind (nodes and rules) that no domain declares, with the closest declared name, and a `filters:` key that no declared event lists. `Pollable` means the kind can be found by probing a task's fresh facts. `Probed` (every probe pass sends it) and `WakesWaiting` (a waiting stage whose wait condition holds is woken with it) imply `Pollable`; they fill `CompiledWorkflow.ProbeKinds` and `WaitWakeEvents`. `Taskless` means the event carries no task and creates new work (a webhook): it is never pollable, so a surface that cannot fire it natively cannot bridge it. `cw.EventOwner(kind)` names the declaring domain (`core.DomainCore` for the kernel's kinds).

**Placement.** The verdict of a surface for one trigger kind of one node or rule in one environment: `core.Placement` with `Verdict` `native` (the surface fires the trigger itself), `bridged` (the surface cannot fire it natively, but the reconcile pass finds it by probing fresh facts: `factory tick --all` sends `schedule.tick` and `core.BridgedProbes` for pollable workflow rules; on `air`, node starts are native-only and unmapped node trigger kinds are `unsupported`), or `unsupported`. A surface that implements `core.PlacementSurface` answers for triggers; effects are not placed, they run wherever the engine runs. `ValidateAgainstRegistry` turns every `unsupported` placement into an error, and `factory validate` prints the table.

**Process state.** What a process knows between runs. It lives on the task: the stage, labels, fields, and `state.<key>` values that `state.set` writes as comments people can read and edit. An event without a task gets one from `task.create`.

**WorkflowFormat.** A way to describe a process, `core.WorkflowFormat`: a plugin that turns files listed under `workflow:` in `factory.yaml` into a `WorkflowConfig`, the only thing the kernel runs. YAML is built in, `bpmn` is a plugin.

**DMN decision.** A table of business rules in a `.dmn` file listed under `workflow:`. The effect `decision.make` evaluates it on the process values of a task and stores the result there.

**BPMN process.** A `.bpmn` file listed under `workflow:`. The format translates it into stages, nodes and rules when the definition is loaded, so the kernel, the surfaces and the UI see an ordinary workflow. The position in the process is the stage of the task. An entry of `workflow.yaml` with the ID of an element says how that step works.

**Subtask.** A task that `subtask.start` of `plugins/processkit` opens for work beside its parent: an instance of a step, a called process, a sub-process in a branch. One task is in one stage, so a second token is always a second task. The parent keeps the list as a `state` value and reads the subtasks as the fact `subtasks.<step>`. A subtask whose parent no longer waits for it ends in the stage `cancelled`.

**Message and signal.** A message wakes one task and a signal every task that waits for it. Both are a label on the task (`message:<name>`, `signal:<name>`), so a message that comes early is kept and a person can send one by hand.

**Start event.** The webhook, schedule tick or plugin event that began a chain of runs without a task. It is their only input, so each run of the chain gets it in `FACTORY_EVENT` and in its prompt (`runtimekit.StartedBy`), and `run.finished` carries it as `started_by`.

**Trigger plan.** `CompiledWorkflow.Triggers`: one `core.CompiledTrigger` for every way a node starts (core's `on:` and `after:`, then each domain's `NodeTrigger`) and one for every authored workflow rule (`Node` is `rule:<id>`). It carries the node, suffix, kinds, owning domain (`""` for core), `Data` (the `NodeTrigger.Probe` data: the node's filters for `on:`, the schedule and timezone, the webhook name), the node's filters, the upstream nodes of an `after:`, `Taskless`, the environments and the start rule that carries it (`Manual` for a human node, which has no start rule). `TriggerSites`, `NodeProbeEvents`, `factory begin` and `factory tick` (`NodeTaskless`, `NodeProbeKinds`), the `cron` source and the Air deploy read this plan and never the raw `on`, `after`, `schedule` or `webhook` keys of a node, so every consumer sees the triggers a third-party domain adds. A trigger mapper (`triggerkit.Register`) is keyed by the domain that owns the event kind and optionally by a tracker or VCS adapter, so a plugin that declares a kind registers the mapper that lets a hosting surface subscribe to it.

**Event Source.** A pluggable wake producer, `core.EventSource`, registered into the `event.source` slot (`cron`, `webhook`, `github-vcs`). The `local` surface runs every registered event source alongside tracker polling; the `air` surface places node triggers (see Placement) and translates the native ones (`on`, `schedule` + `timezone`, `webhook`, `after`, `filters`) into Air Automations triggers.

**Effect.** One idempotent mutation decided by `Decide`: `core.Effect` with a `Key`, a `Kind` (for example `stage.set`, `review.put`, `merge`), a `Target`, and `Args`. Effects are applied by the engine and each has a stable key.

**Precondition (`Expect`).** An optimistic check on an effect, written as `expect:` in YAML. Core checks `stage` (`task.stage`) and any dotted fact path; domain kits map shorthand keys via `core.Domain.PreconditionAliases` (for example `plugins/vcs` maps `head` to `pr.head`). If the check fails, the engine returns a `PreconditionError` and does not apply the effect.

**Tracker.** An adapter for an issue or task system, `core.Tracker` (with optional `core.TaskCreator` for `issue.create`). It reads core stage facts plus tracker-specific fields in `TaskFacts.Data`, applies effects, and polls for events. Rich issue-tracker types (`Comment`, `Lesson`, `ChildIssueSpec`), effect specs, request rules (`tracker.field_set`, `tracker.stage_set`, `tracker.label_set`, `tracker.label_unset`), `hasLabel`/`hasPrefix` CEL macros, and `state_rules` live in `plugins/trackerkit`. Built-in adapters (`youtrack`, `github-issues`, `sqlite`, `markdown`, `exec`) are verified by `plugins/trackerkit/kittest`.

**VCS.** An adapter for a code host, `vcs.VCS` in `plugins/vcs` (registered into the `vcs.adapter` slot). It reads `vcs.PRFacts`, pushes branches, and applies PR effects such as `pr.open`, `review.put`, `merge`. Built-in adapters (`github`, `local-git`, `exec`) are verified by `plugins/vcs/kittest`.

**Surface.** A lifecycle host for the factory, `core.Surface`: `deploy`, `undeploy`, `start`, `stop`, `run`, and `Submit` (`SurfaceConfig.type` picks `air` or `local`). Surfaces expose optional capabilities through `runtimekit.RuntimeSurface` (isolation tier and supported harnesses; validation fails closed for agent-running nodes when absent), `core.PlacementSurface`, `runtimekit.ExecutorSurface`, `core.JournalSurface`, and `core.HaltSurface`.

**Executor.** Prepares a `Workspace` and runs agent commands in it, `runtimekit.Executor`. Its `Caps()` report the isolation it enforces (`host`, `container`, `microvm`), which the `local` surface exposes via `runtimekit.RuntimeSurface.Isolation`. Built-in executors (`worktree`, `docker`, `docker-sandbox`) are verified by `plugins/executors/kittest`.

**Agent (Harness).** In config, `runtimekit.AgentSpec` binds a role (optional for scripted nodes), a model alias, a `harness`, a reasoning budget, and agent-scoped runtime access (`tools`, `mcps`, `env`). The harness is the CLI adapter that runs it: `runtimekit.Agent` turns a `runtimekit.AgentRunSpec` into a `runtimekit.AgentCmd`, optionally exposes a repo skill path via `runtimekit.SkillDirProvider`, and optionally marks itself local-only via `runtimekit.LocalOnlyAgent` (`shell`, `command`). Built-in harnesses are `claude`, `codex`, `pi`, `junie`, `shell`, `command` (YAML-configurable CLI harness), and `human` (a person, never run).

**Role.** A pure identity and guidance, `runtimekit.RoleSpec`. It names a `description`, a `prompt` file of plain Markdown (default `roles/<name>/role.md`, the same on every surface; `{{ include "path" }}` is the only directive), `skills`, and `settings`. Runtime access (`tools`, `mcps`, `env`) belongs on `agents`, `environments`, or `defaults`.

**Group.** `groupkit.Group`, a named list of agents and people under `groups:` in `factory.yaml`: who answers for something, where a role says how an agent works. Conditions such as `approvedBy("owners")` name it, and a node or a BPMN lane may have it as its performer. See docs/groups.md.

**Hand-over.** The outcome `hand-over` that `groupkit.Expand` adds to a node that a group with an agent and people performs. The agent reports it when it cannot decide, and the people of the group answer with a comment that names an outcome.

**Outsider.** The author of a comment or a review who has no access to the repository, as its tracker or VCS reports (`Comment.Outsider`, `Review.Outsider`). Nothing happens because of an outsider unless a group takes them.

**Skill.** A file package the agent can read, `runtimekit.SkillSpec`. It is either local (`path`) or from a `source`, with an optional `sha256` pin that is checked when the factory is set up.

**MCP.** A Model Context Protocol server, `runtimekit.MCPSpec`. It has a `local` binding (`command` or `url`, with `${VAR}` expanded) that agent harnesses start, `read_only`, and one binding per surface type that the surface decodes, such as `air` (an Air Cloud `connector`).

**Tool Bundle.** A reusable set of installed tools, `runtimekit.ToolSpec`: `uv` and `npm` packages, checksum-pinned `bin` downloads, or a `script`. Defaults, environments, and agents name bundles in `tools`.

**Default Tool.** The tool bundle a harness installs for itself, `runtimekit.ToolProvider`: `claude`, `codex`, `pi` and `junie` return an npm package pinned in Go, and `command` returns none. The tools of a run are `defaults.tools`, the environment's `tools`, the agent's `tools` and the harness's default tool, and a `tools` entry with the same name (`tools.claude`) replaces the default spec. `factory setup` installs that union under one root.

**Notification Channel.** A transport that delivers a `notifications.Message`, such as Slack. `notifications.Channel` is the interface. Channels register into the `notifications.channel` slot, and the `notifications` effect handler routes `notify` effects to them. Each channel entry may also carry per-surface binding blocks (`channels.<name>.<surface>`) decoded with `notifications.DecodeBinding` by that surface alone (for example `air` for Air Slack snapshot notifications and outbound webhooks).

**Journal.** The durable record of deliveries: a pluggable `core.DeliveryJournal`, selected per surface by `SurfaceConfig.Journal` (or `JournalSurface.DefaultJournal`). It stores accepted deliveries (`AcceptEvent`, `CompleteEvent`, `FailEvent`, `PendingEvents`) and the effect ledger with stored decisions (`Decision`, `StoreDecision`, `EffectApplied`, `MarkEffectApplied`). It knows no runs. A journal that records stage entries implements `core.StageEntryJournal` (`StageEntries`, `EnterStage`); the engine takes the attempt count of a task whose tracker has no history from there. A journal that also keeps agent runs implements `runtimekit.RunStore` (**Run store**: run records and claims, `ClaimRun` unique per active `(task, node)` and per `run.start` key); the `local` surface needs it, and adds in-memory runs to a journal that is not durable. `sqlite` (`plugins/sqlite/`, verified by `plugins/journals/kittest`) implements both for `local`; `none` (`plugins/journals/none/`) implements only the delivery journal, for `air` and optionally `local`.

**Delivery.** One durable event, `core.Delivery`: the event and the run facts it is decided with. `core.Deliveries` accepts it, processes it through `EffectDispatcher` and the effect ledger, and completes it or records a failed attempt. A pending delivery is replayed after a crash. Each tick of its chain resumes the effects it stored when it first decided, see Stored decision, and effects the ledger holds for it are skipped. After `core.MaxDeliveryAttempts` failed attempts it is retired. On `local`, each consumed `run.finished` delivery settles as soon as all runs launched by its tick complete or are superseded (`waveTracker`). Probe events and reconcile ticks are not deliveries.

**Fan-out.** Multiple nodes matching the same event and stage for one task so they run concurrently (as separate Air automations or parallel `local` runs), each using its own agent and settings. When multiple writable nodes in the same parallel wave on `local` resolve to the same branch, `resolveWaveBranches` automatically scopes colliding branches using `vcs.DisambiguateNodeBranch`.

**Candidate.** One parallel node run inside a fan-out that writes its result (a label, comment slot, review, or candidate branch) without advancing the canonical PR directly.

**Join.** A deterministic rule watching candidate completion labels (wait-for-all or wait-for-first) that moves the task to the next stage (for example a selector stage) once the join condition holds.

**Superseded run.** An in-flight candidate whose task moved to a different stage before it finished. The `local` surface gives it three seconds to end by itself and then cancels it, and compiled outcome rules ignore late `run.finished` events when `--launch-stage` (set automatically on `local` and returned by `factory begin` for Air/CLI) no longer matches `task.stage`. The agent that reports such an outcome, or calls an action, gets exit 10.

**Stage entry.** One durable `stage.set` of a task, counted by the journal: a task no journal recorded yet counts 1, every durable `stage.set` that moves the task records one more, and every tick reads the count. A tracker without history reports no attempt count, so the `run.start` key of its nodes appends this count (`TaskFacts.StageAttempts`) and a node the task re-enters starts again, while a replay of one delivery resumes its stored key. The count is not entries into one stage: on a tracker without history `task.stage_attempts` is the task's total, while a history tracker keeps its own count of entries into the current stage, so a guard such as `task.stage_attempts > 3` means different things per tracker. A stage move the engine did not apply, such as a human relabel or a `stage.set` applied by a synthetic tick, does not advance the count until the next durable move.

**Stored decision.** The effects one tick of a delivery's chain decided, stored when they are first decided and keyed by the delivery key and the tick's environment and event key. A replay of the tick resumes them in order instead of deciding again, so an effect that turned its own rule's guard false cannot drop the effects after it. Preconditions are still checked against fresh facts. When one fails for a resumed effect, the decision is stale: the tick is decided again from fresh facts, once, and the new decision replaces it. A stored `run.start` of a task expects the stage it was decided in, so a replay does not launch it after the task left that stage. The journal deletes the stored decisions when the delivery completes or is retired. Probes and reconcile ticks store nothing.

**Outbox.** Not used. Stored decisions belong to a delivery and are resumed only with it, see Stored decision. The `sqlite` journal drops the old `outbox` table and keeps old `inbox` keys as completed events.

**Effect ledger.** The record of effects applied for one delivery, keyed by (event key, effect key), together with its stored decisions. The engine checks it through `ProcessOpts.Ledger` before each effect. An effect it holds is skipped but still counts as applied, so follow-up events derive from it again. `run.start` is not recorded: a replay hands it to the surface again. `ClaimRun` stores the `run.start` key on the run record and refuses a key that a run holds unless that run was cancelled or lost, so a replay never runs an agent twice for one key. It also allows one active run per task and node.

**Observer.** A read-only telemetry plugin, `core.Observer`, configured under `observers:` in `factory.yaml`. Observers receive ticks, effects, stage transitions, and agent runs. They can provide agent trace context through environment variables such as `TRACEPARENT`. The observer kit defines an optional callback for evaluation results. Built-in observers are `otel` (OTLP/HTTP JSON), `jsonl`, and `decisions` (append-only redacted SQLite snapshots).

**Kill switch (Halt).** A fail-closed runtime brake checked by `Engine.ApplyEffects` (`CheckHalt`) before each effect unless its domain marks it `AllowWhenHalted`. When halted, the engine returns `core.HaltError` (wrapping `core.ErrHalted`, so `errors.Is(err, core.ErrHalted)` works across wrappers). `factory halt`, `factory resume`, and `factory halt --status` delegate to `core.HaltSurface`. Pending deliveries resume without spending retry attempts.

**Kit.** A shared package under `plugins/` that concrete adapters and hosts may import (while remaining decoupled from other concrete plugins): `trackerkit`, `triggerkit`, `vcs`, `notifications`, `logs`, `redact`, `executors/common`, `evalkit`, `observerkit`, `statekit`, `workspacekit`, `runtimekit`, and `askkit`.

**Domain.** A `core.Domain` value registered into `core.Registry` that contributes effect kinds, fact namespaces, precondition aliases, CEL functions, rules, post-apply hooks, owned `factory.yaml` sections and node keys, and a per-node hook without adding domain-specific logic or vendor imports to `core/`.

**Section.** A top-level `factory.yaml` key that a domain claims in `Domain.Sections` (for example `notifications`, `logs`, `observers`, `evaluators`). Core keeps it raw in `FactoryConfig.Config`; the owning kit decodes it with `FactoryConfig.Section`. `Compile` rejects a top-level key that core does not type and no domain claims. A node key works the same way (`Domain.NodeKeys`, `NodeSpec.Config`, `NodeSpec.Decode`).

**Node hook (`Domain.Node`).** A function `Compile` calls once per workflow node. It returns a `NodePlan`: extra start triggers (`NodeTrigger` with suffix, events, CEL `When`, `Probe` data and `Taskless`), extra `run.start` args, and `Manual` to drop the node's start rules. `NodeProbeEvents` builds the wake events of `factory begin` from the Trigger plan.

**External Plugin (`execplugin`).** A stdio JSON-RPC 2.0 bridge (`adapter: exec`) allowing external binaries in any language to implement `core.Tracker` (and `core.TaskCreator`), `vcs.VCS`, `core.EffectHandler`, `notifications.Channel`, or `core.EventSource`.

**Conformance Suite (`kittest`).** A test-only behavioral suite (`plugins/trackerkit/kittest`, `plugins/vcs/kittest`, `plugins/executors/kittest`, `plugins/journals/kittest`) verifying adapters through their public interfaces. Non-test code is forbidden from importing `kittest` packages by `internal/archtest`.

**Run stats.** A pluggable read interface, `core.RunStatsProvider`, that supplies accumulated per-task `AgentRuns`, `FixRounds`, and `CostUSD` into `Engine.ReadFacts` for pure cap enforcement in `Decide`. Built-in adapters are `sqlite` (local) and `air` (Air REST API). Set `settings.limits.fix_nodes` to identify which nodes count toward `fix_rounds`. Set `settings.limits.on_exceeded` to run effects when a cap blocks a start.

**Replay.** Offline re-evaluation (`factory replay`) of recorded `observerkit.DecisionRecord` snapshots from the `decisions` observer against a candidate `workflow.yaml`, diffing old versus new effect keys with zero external calls.

**Evaluator.** An optional evaluation plugin, `evalkit.Evaluator`, configured under `evaluators:` in `factory.yaml` (disabled by default via `enabled: false`). Evaluators export factory tickets as evaluation tasks, run suites, and compare baseline versus candidate reports. The built-in adapter is `harbor`.

**Reconcile.** A sweep that re-reads every active task in every environment and decides its effects again with `ReconcileDecide`. The daemon's pass and `factory tick --all` run it. It catches events that were missed. The daemon's pass skips a task at rest.

**Rest.** The state of a task that is not in a working stage and whose last drive left nothing to do, when everything its facts are read from reports its changes as events (`core.Watcher`). The daemon keeps the facts in memory and drives the task again when an event comes, a task it depends on changes, the rules decide something else because time has passed, or 10 minutes are over.

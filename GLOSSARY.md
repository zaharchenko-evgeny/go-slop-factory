# Glossary

Terms as they appear in `core/` and in `factory.yaml` / `workflow.yaml`. Code names are in backticks.

**Factory.** A named automation: one definition plus its trackers, environments, and agents. `FactoryConfig.Name` is required.

**Definition.** The loaded pair of `factory.yaml` and `workflow.yaml` in one directory. `core.Definition`, made by `core.LoadDefinition(dir)`.

**Environment.** A named set of repository checkouts where agents run. `EnvironmentSpec` lists `repos`; at most one repo may have `write: true`. It also names a `tracker`, a `vcs`, a `scope`, and a `network` policy. Other keys belong to the plugin that reads them and are decoded with `EnvironmentSpec.Decode`: `ci` (`plugins/vcs`, exposed as `pr.ci_mode`) and `vm` (the `air` surface).

**Workspace.** A prepared multi-repo directory for one run: a root, an agent working directory, and one path per repo. `core.Workspace` is made by an `Executor` from a `WorkspaceSpec`.

**Local Lease.** A human reservation on one task's persistent local checkout, stored outside the engine `Journal` under `<state>/<factory>/leases/`. While leased, the local daemon skips automated runs on that task and non-purge `undeploy` preserves the checkout; `task handback` releases the lease.

**Stage.** The tracked state of one task, stored as a tracker label or field. `StagesConfig` puts each stage in one of three kinds:
- **Final.** Terminal. No node runs and nothing moves the task out.
- **Waiting.** Blocked until a `wait` CEL condition becomes true.
- **Working.** Has a primary `node` for timeout recovery, a `timeout`, an optional `evidence` CEL that shows the work is done, and an optional `next_on_evidence` stage. Several parallel nodes may run concurrently in one working stage (fan-out).

**Rule.** A flat `when` + `do` entry in `workflow.yaml` `rules`. It fires on the listed `on` events and applies its effects, with no agent involved. `RawRule` is the authored form and `CompiledRule` the compiled one.

**Node.** An agent step in `workflow.yaml` `nodes`. `NodeSpec` names an `agent`, its environments, its triggers (`on`, `schedule`), a `when` guard, an `output` mode, and `outcomes`. `Compile` turns each node into one start rule and one rule per outcome.

**Outcome.** A named result an agent reports for a run, such as `done` or `ask`. `OutcomeSpec` lists the effects for that name. An optional `if` / `else` pair picks between two effect lists.

**Fact.** Freshly read state passed to `Decide`: `Facts` with `Task`, `Run`, `Env`, `Namespaces` (plugin-owned fact namespaces such as `pr` from `plugins/vcs`), and `Extras`. CEL sees core vars (`task`, `run`, `env`, `event`, `extras`, `stage_age_minutes`) plus plugin-registered namespaces and variables (such as `pr` and `labels`). Facts are always re-read, never taken from the event.

**Event.** A wake hint, `core.Event`, with a `Kind` such as `label.added`, `stage.changed`, `pr.opened`, `pr.merged`, `run.finished`, `webhook`, or `schedule.tick`. An event says that something may have changed. It does not carry the state.

**Event Source.** A pluggable wake producer, `core.EventSource`, registered into the `event.source` slot (`cron`, `webhook`, `github-vcs`). The `local` surface runs every registered event source alongside tracker polling; the `air` surface translates node triggers (`on`, `schedule` + `timezone`, `webhook`, `after`, `filters`) into Air Automations triggers.

**Effect.** One idempotent mutation decided by `Decide`: `core.Effect` with a `Key`, a `Kind` (for example `stage.set`, `review.put`, `merge`), a `Target`, and `Args`. Effects are applied by the engine and each has a stable key.

**Precondition (`Expect`).** An optimistic check on an effect, written as `expect:` in YAML. Core checks `stage` (`task.stage`) and any dotted fact path; domain kits map shorthand keys via `core.Domain.PreconditionAliases` (for example `plugins/vcs` maps `head` to `pr.head`). If the check fails, the engine returns a `PreconditionError` and does not apply the effect.

**Tracker.** An adapter for an issue or task system, `core.Tracker`. It reads core stage facts plus tracker-specific fields in `TaskFacts.Data`, applies effects, and polls for events. Rich issue-tracker types (`Comment`, `Lesson`, `ChildIssueSpec`), effect specs, `hasLabel`/`hasPrefix` CEL macros, and `state_rules` live in `plugins/trackerkit`. Adapters are named by `adapter`: `youtrack`, `github-issues`, `sqlite`, `markdown`.

**VCS.** An adapter for a code host, `vcs.VCS` in `plugins/vcs` (registered into the `vcs.adapter` slot). It reads `vcs.PRFacts`, pushes branches, and applies PR effects such as `pr.open`, `review.put`, `merge`. Adapters are named by `adapter`: `github`, `local-git`.

**Surface.** A lifecycle host for the factory, `core.Surface`: `deploy`, `undeploy`, `start`, `stop`, and `run`. `SurfaceConfig.type` names the kind (`air`, `local`).

**Executor.** Prepares a `Workspace` and runs agent commands in it, `core.Executor`. Its `Caps()` report the isolation it enforces (`host`, `container`, `microvm`). `ExecutorConfig.type` names it (`worktree`, `docker`, `docker-sandbox`).

**Agent (Harness).** In config, `AgentSpec` binds a role, a model alias, a `harness`, and a reasoning budget. The harness is the CLI adapter that runs it: `core.Agent` turns an `AgentRunSpec` into an `AgentCmd`. Built-in harnesses are `claude`, `codex`, `pi`, `junie`, `shell`, and `human` (a person, never run).

**Role.** A prompt and its permissions, `RoleSpec`. It names a `prompt` template (default `roles/<name>/role.md`), plus `skills`, `mcps`, `tools`, and role-scoped `env`.

**Skill.** A file package the agent can read, `SkillSpec`. It is either local (`path`) or from a `source`, with an optional `sha256` pin that is checked when the factory is set up.

**MCP.** A Model Context Protocol server, `MCPSpec`. It has a `local` binding (`command` or `url`, with `${VAR}` expanded) that agent harnesses start, `read_only`, and one binding per surface type that the surface decodes, such as `air` (an Air Cloud `connector`).

**Tool Bundle.** A reusable set of installed tools, `ToolSpec`: `uv` and `npm` packages, checksum-pinned `bin` downloads, or a `script`. Environments and roles name bundles in `tools`.

**Notification Channel.** A transport that delivers a `notifications.Message`, such as Slack. `notifications.Channel` is the interface. Channels register into the `notifications.channel` slot, and the `notifications` effect handler routes `notify` effects to them.

**Journal.** The durable record: a pluggable `core.Journal` interface, selected per surface by `SurfaceConfig.Journal`. It stores run records and claims (`ClaimRun`, unique per active `(task, node)` and per `run.start` key), accepted deliveries (`AcceptEvent`, `CompleteEvent`, `FailEvent`, `PendingEvents`) and the effect ledger (`Decision`, `StoreDecision`, `EffectApplied`, `MarkEffectApplied`). `sqlite` (`plugins/sqlite/`) is the journal for `local`, a SQLite file in the state directory. `none` (`plugins/journals/none/`) is the journal for `air`, which keeps no local record.

**Delivery.** One durable event, `core.Delivery`: the event and the run facts it is decided with. `core.Deliveries` accepts it, processes it with the effect ledger, and completes it or records a failed attempt. A pending delivery is replayed after a crash. Each tick of its chain resumes the effects it stored when it first decided, see Stored decision, and effects the ledger holds for it are skipped. After `core.MaxDeliveryAttempts` failed attempts it is retired. The `local` surface makes tracker poll events, event-source events, `run.finished` and `run.lost` deliveries. Probe events and reconcile ticks are not deliveries.

**Fan-out.** Multiple nodes matching the same event and stage for one task so they run concurrently (as separate Air automations or parallel `local` runs), each using its own agent and settings. Concurrent write nodes in the same stage must use `output: push-to-source` with a `{node}` `branch_pattern` so their worktrees and pushes never collide.

**Candidate.** One parallel node run inside a fan-out that writes its result (a label, comment slot, review, or candidate branch) without advancing the canonical PR directly.

**Join.** A deterministic rule watching candidate completion labels (wait-for-all or wait-for-first) that moves the task to the next stage (for example a selector stage) once the join condition holds.

**Superseded run.** An in-flight candidate whose task moved to a different stage before it finished. The `local` surface cancels it, and compiled outcome rules ignore late `run.finished` events when `--launch-stage` (set automatically on `local` and returned by `factory begin` for Air/CLI) no longer matches `task.stage`.

**Stored decision.** The effects one tick of a delivery's chain decided, stored when they are first decided and keyed by the delivery key and the tick's environment and event key. A replay of the tick resumes them in order instead of deciding again, so an effect that turned its own rule's guard false cannot drop the effects after it. Preconditions are still checked against fresh facts. When one fails for a resumed effect, the decision is stale: the tick is decided again from fresh facts, once, and the new decision replaces it. A stored `run.start` of a task expects the stage it was decided in, so a replay does not launch it after the task left that stage. The journal deletes the stored decisions when the delivery completes or is retired. Probes and reconcile ticks store nothing.

**Outbox.** Not used. Stored decisions belong to a delivery and are resumed only with it, see Stored decision. The `sqlite` journal drops the old `outbox` table and keeps old `inbox` keys as completed events.

**Effect ledger.** The record of effects applied for one delivery, keyed by (event key, effect key), together with its stored decisions. The engine checks it through `ProcessOpts.Ledger` before each effect. An effect it holds is skipped but still counts as applied, so follow-up events derive from it again. `run.start` is not recorded: a replay hands it to the surface again. `ClaimRun` stores the `run.start` key on the run record and refuses a key that a run holds unless that run was cancelled or lost, so a replay never runs an agent twice for one key. It also allows one active run per task and node.

**Observer.** A read-only telemetry plugin, `core.Observer`, configured under `observers:` in `factory.yaml`. Observers receive ticks, effects, stage transitions, and agent runs. They can provide agent trace context through environment variables such as `TRACEPARENT`. The observer kit defines an optional callback for evaluation results. Built-in observers are `otel` (OTLP/HTTP JSON), `jsonl`, and `decisions` (append-only redacted SQLite snapshots).

**Kill switch (Halt).** A fail-closed runtime brake checked by `Engine.ApplyEffects` (`CheckHalt`) before each effect unless its domain marks it `AllowWhenHalted`. `factory halt` and `factory resume` toggle the local sentinel (`halt.json`). Pending deliveries resume without spending retry attempts. Air deployments pause via `factory stop`.

**Run stats.** A pluggable read interface, `core.RunStatsProvider`, that supplies accumulated per-task `AgentRuns`, `FixRounds`, and `CostUSD` into `Engine.ReadFacts` for pure cap enforcement in `Decide`. Built-in adapters are `sqlite` (local) and `air` (Air REST API). Set `settings.limits.fix_nodes` to identify which nodes count toward `fix_rounds`. Set `settings.limits.on_exceeded` to run effects when a cap blocks a start. Scripts can report run usage through the optional `usage` object in `outcome.json` with `input_tokens`, `output_tokens`, `cache_tokens`, and `cost_usd`.

**Replay.** Offline re-evaluation (`factory replay`) of recorded `DecisionRecord` snapshots from the `decisions` observer against a candidate `workflow.yaml`, diffing old versus new effect keys with zero external calls.

**Evaluator.** An optional evaluation plugin, `core.Evaluator`, configured under `evaluators:` in `factory.yaml` (disabled by default via `enabled: false`). Evaluators export factory tickets as evaluation tasks, run suites, and compare baseline versus candidate reports. The built-in adapter is `harbor`.

**Reconcile.** A sweep that re-reads every active task in every environment and decides its effects again with `ReconcileDecide`. The daemon's pass and `factory tick --all` run it. It catches events that were missed.

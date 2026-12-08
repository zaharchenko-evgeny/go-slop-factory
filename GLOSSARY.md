# Glossary

Terms as they appear in `core/` and in `factory.yaml` / `workflow.yaml`. Code names are in backticks.

**Factory.** A named automation: one definition plus its trackers, environments, and agents. `FactoryConfig.Name` is required.

**Definition.** The loaded pair of `factory.yaml` and `workflow.yaml` in one directory. `core.Definition`, made by `core.LoadDefinition(dir)`.

**Environment.** A named set of repository checkouts where agents run. `EnvironmentSpec` lists `repos`; at most one repo may have `write: true`. It also names a `tracker`, a `vcs`, a `scope`, a `ci` mode, and a `network` policy.

**Workspace.** A prepared multi-repo directory for one run: a root, an agent working directory, and one path per repo. `core.Workspace` is made by an `Executor` from a `WorkspaceSpec`.

**Local Lease.** A human reservation on one task's persistent local checkout, stored outside the engine `Journal` under `<state>/<factory>/leases/`. While leased, the local daemon skips automated runs on that task and non-purge `undeploy` preserves the checkout; `task handback` releases the lease.

**Stage.** The tracked state of one task, stored as a tracker label or field. `StagesConfig` puts each stage in one of three kinds:
- **Final.** Terminal. No node runs and nothing moves the task out.
- **Waiting.** Blocked until a `wait` CEL condition becomes true.
- **Working.** Has a primary `node` for timeout recovery, a `timeout`, an optional `evidence` CEL that shows the work is done, and an optional `next_on_evidence` stage. Several parallel nodes may run concurrently in one working stage (fan-out).

**Rule.** A flat `when` + `do` entry in `workflow.yaml` `rules`. It fires on the listed `on` events and applies its effects, with no agent involved. `RawRule` is the authored form and `CompiledRule` the compiled one.

**Node.** An agent step in `workflow.yaml` `nodes`. `NodeSpec` names an `agent`, its environments, its triggers (`on`, `schedule`), a `when` guard, an `output` mode, and `outcomes`. `Compile` turns each node into one start rule and one rule per outcome.

**Outcome.** A named result an agent reports for a run, such as `done` or `ask`. `OutcomeSpec` lists the effects for that name. An optional `if` / `else` pair picks between two effect lists.

**Fact.** Freshly read state passed to `Decide`: `Facts` with `Task`, `PR`, `Run`, `Env`, and `Extras`. CEL sees facts as `task`, `pr`, `run`, `env`, `extras`, and `labels`. Facts are always re-read, never taken from the event.

**Event.** A wake hint, `core.Event`, with a `Kind` such as `label.added`, `stage.changed`, `pr.opened`, `pr.merged`, `run.finished`, `webhook`, or `schedule.tick`. An event says that something may have changed. It does not carry the state.

**Event Source.** A pluggable wake producer, `core.EventSource`, registered into the `event.source` slot (`cron`, `webhook`, `github-vcs`). The `local` surface runs every registered event source alongside tracker polling; the `air` surface translates node triggers (`on`, `schedule` + `timezone`, `webhook`, `after`, `filters`) into Air Automations triggers.

**Effect.** One idempotent mutation decided by `Decide`: `core.Effect` with a `Key`, a `Kind` (for example `stage.set`, `review.put`, `merge`), a `Target`, and `Args`. Effects are applied by the engine and each has a stable key.

**Precondition (`Expect`).** An optimistic check on an effect, written as `expect:` in YAML. Today it checks `head` (the PR head SHA) and `stage`. If the check fails, the engine returns a `PreconditionError` and does not apply the effect.

**Tracker.** An adapter for an issue or task system, `core.Tracker`. It reads task facts, applies effects, and polls for events. Adapters are named by `TrackerConfig.adapter`: `youtrack`, `github-issues`, `sqlite`, `markdown`.

**VCS.** An adapter for a code host, `core.VCS`. It reads PR facts, pushes branches, and applies PR effects such as `pr.open`, `review.put`, `merge`. Adapters are named by `VCSConfig.adapter`: `github`, `local-git`.

**Surface.** A lifecycle host for the factory, `core.Surface`: `deploy`, `undeploy`, `start`, `stop`, and `run`. `SurfaceConfig.type` names the kind (`air`, `local`).

**Executor.** Prepares a `Workspace` and runs agent commands in it, `core.Executor`. Its `Caps()` report the isolation it enforces (`host`, `container`, `microvm`). `ExecutorConfig.type` names it (`worktree`, `docker`, `docker-sandbox`).

**Agent (Harness).** In config, `AgentSpec` binds a role, a model alias, a `harness`, and a reasoning budget. The harness is the CLI adapter that runs it: `core.Agent` turns an `AgentRunSpec` into an `AgentCmd`. Built-in harnesses are `claude`, `codex`, `pi`, `junie`, `shell`, and `human` (a person, never run).

**Role.** A prompt and its permissions, `RoleSpec`. It names a `prompt` template (default `roles/<name>/role.md`), plus `skills`, `mcps`, `tools`, and role-scoped `env`.

**Skill.** A file package the agent can read, `SkillSpec`. It is either local (`path`) or from a `source`, with an optional `sha256` pin that is checked when the factory is set up.

**MCP.** A Model Context Protocol server, `MCPSpec`. It has an `air` binding (an Air Cloud `connector`), a `local` binding (`command` or `url`, with `${VAR}` expanded), and `read_only`.

**Tool Bundle.** A reusable set of installed tools, `ToolSpec`: `uv` and `npm` packages, checksum-pinned `bin` downloads, a `script`, or a `docker_layer`. Environments and roles name bundles in `tools`.

**Notification Channel.** A transport that delivers a `notifications.Message`, such as Slack. `notifications.Channel` is the interface. Channels register into the `notifications.channel` slot, and the `notifications` effect handler routes `notify` effects to them.

**Journal.** The run record: a pluggable `core.Journal` interface, selected per surface by `SurfaceConfig.Journal`. It stores run records and claims (`ClaimRun`, unique per active `(task, node)`). `sqlite` (`plugins/sqlite/`) is the journal for `local`, a SQLite file in the state directory. `none` (`plugins/journals/none/`) is the journal for `air`, which keeps no local record.

**Fan-out.** Multiple nodes matching the same event and stage for one task so they run concurrently (as separate Air automations or parallel `local` runs), each using its own agent and settings. Concurrent write nodes in the same stage must use `output: push-to-source` with a `{node}` `branch_pattern` so their worktrees and pushes never collide.

**Candidate.** One parallel node run inside a fan-out that writes its result (a label, comment slot, review, or candidate branch) without advancing the canonical PR directly.

**Join.** A deterministic rule watching candidate completion labels (wait-for-all or wait-for-first) that moves the task to the next stage (for example a selector stage) once the join condition holds.

**Superseded run.** An in-flight candidate whose task moved to a different stage before it finished. The `local` surface cancels it, and compiled outcome rules ignore late `run.finished` events when `--launch-stage` (set automatically on `local` and returned by `factory begin` for Air/CLI) no longer matches `task.stage`.

**Outbox.** An optional seam, `core.OutboxStore`. The engine calls `RecordPending` before applying effects and `MarkApplied` after each one, so effects survive a crash. The `sqlite` Journal implements it.

**Observer.** A read-only telemetry plugin, `core.Observer`, configured under `observers:` in `factory.yaml`. Observers receive ticks, effects, stage transitions, agent runs (returning trace context env vars such as `TRACEPARENT`), and evaluation runs without mutating workflow state. Built-in observers are `otel` (OTLP/HTTP JSON), `jsonl`, and `decisions` (append-only redacted SQLite snapshots).

**Kill switch (Halt).** A fail-closed runtime brake checked by `Engine.ApplyEffects` (`CheckHalt`) before every non-`log.put` mutation. `factory halt` and `factory resume` toggle the local sentinel (`halt.json`); Air deployments pause via `factory stop`.

**Run stats.** A pluggable read interface, `core.RunStatsProvider`, that supplies accumulated per-task `AgentRuns`, `FixRounds`, and `CostUSD` into `Engine.ReadFacts` for pure cap enforcement in `Decide`. Built-in adapters are `sqlite` (local) and `air` (Air REST API).

**Replay.** Offline re-evaluation (`factory replay`) of recorded `DecisionRecord` snapshots from the `decisions` observer against a candidate `workflow.yaml`, diffing old versus new effect keys with zero external calls.

**Evaluator.** An optional evaluation plugin, `core.Evaluator`, configured under `evaluators:` in `factory.yaml` (disabled by default via `enabled: false`). Evaluators export factory tickets as evaluation tasks, run suites, and compare baseline versus candidate reports. The built-in adapter is `harbor`.

**Reconcile.** A sweep, `ReconcileAll` / `ReconcileDecide`, that re-reads every active task in every environment and decides its effects again. It catches events that were missed.

# Core/plugin decoupling plan

Goal: a small core decision kernel, every domain, vendor, and agent-runtime concern in a plugin,
no file or function a reader cannot hold in their head, and both real factories
(`factory/` and `offline-eval-factory`) still deploy and dry-run the same way.

Inputs: five reviews in `/tmp/gsf-review/` (compiler, engine, air, wip-local, wip-core).

## Definition of done (falsifiable)

1. `go build ./... && go vet ./... && go test -race -count=1 ./...` and `gofmt -l .` are clean.
2. `internal/archtest` passes with these new rules and an empty allowlist (status: runtime-identifier
   exclusion in core is met; the 35-entry size allowlist from 66 [S10] and `vcs.HostProvider` [S7] are
   deferred to the next wave):
   - no non-test `.go` file over 450 lines, no function over 80 lines;
   - core has no `Executor`, `Agent`, `Workspace*`, `AgentRunSpec`, `Caps`, `OutputMode`,
     `HarnessHuman`, branch formatting, schedule grammar, `EvaluatorConfig`, `NotificationsConfig`,
     `WebhookConfig`, `SkillSpec`, `MCPSpec`, `ToolSpec`, `RoleSpec`, `AgentSpec`;
   - no concrete plugin and no kit names a vendor that is not its own.
3. The equivalence lever `/tmp/gsf-review/lever/capture.sh` on the final tree matches the baseline
   for both factories (doctor, local plan, describe per node, Air deploy requests, live
   `tick --all --dry-run`), except deltas listed in `LOG.md` as intended.
4. A fresh Opus review finds no blocker.

## Target architecture

```
core (kernel)            definition load (open sections), compile (stages, rules, nodes,
                         outcomes, CEL), Domain registry, Decide/ReconcileDecide, Engine
                         (read facts, apply with preconditions, ledger, ordering, derived events),
                         Deliveries + DeliveryJournal, Surface/Tracker/EffectHandler/FactProvider/
                         EventSource (emit returns error), run.start/run.cancel + RunControl,
                         Observer hook, run caps (guard core's own run.start).
kits                     trackerkit, vcs (+ branch naming, node output, run publication),
                         runtimekit (agents, roles, skills, MCPs, tools, executors registry,
                         run store, prompt data, settings), triggerkit (schedule grammar, webhooks,
                         native trigger mapper slot), notifications, observerkit, evalkit,
                         statekit, workspacekit, askkit, executors/common, logs, redact.
concrete plugins         github, youtrack, markdown, sqlite, localgit, slack, agents, executors/*,
                         triggers/*, observers/*, eval/harbor, surfaces/local, surfaces/air ...
                         Each knows only its own vendor. github and youtrack register their own
                         Air-native trigger mappers through triggerkit.
hosts                    internal/cli (one file per command), internal/ui, factorycmd, cmd/factory.
```

Seams added (each has at least two implementations, except `PlacementSurface` until S4):
- `Domain.Node` hook returning `NodePlan{Triggers, StartArgs, Manual}`: vcs (output),
  executors/common (isolation), triggerkit (schedule, webhook), runtimekit (human harness).
- `Domain.Sections`: top-level factory.yaml keys a domain owns; compile rejects unclaimed keys.
- `Domain.Events` (`core.EventSpec`) + `CompiledWorkflow.Triggers` (single compiled trigger plan read by
  Air deploy, placement, `begin`, `tick`, `cron`).
- `triggerkit` native mapper slot keyed by owning domain: github, youtrack (and any third-party domain).
- `core.PlacementSurface` (`native`/`bridged`/`unsupported`, Air today; local deferred to S4) and
  `runtimekit.RuntimeSurface` (`Isolation`, `RunsHarness`, local + air) + `runtimekit.LocalOnlyAgent`.
- `core.DeliveryJournal` (inbox, ledger, stored decisions) split from the run store (`runtimekit.RunStore`)
  and the run-completion store (`runtimekit.RunCompletionStore`).
- Agent contract generated from `DescribeNode` plus effect field specs (`factory outcome` flags, MCP tool
  schema, per-run node skill) and a plugin command slot (`factory ask`): **deferred to next wave (S6)**.

## Waves

Each wave runs its units in parallel, one worktree and branch per unit, on disjoint files.
A unit is merged into `arch/decouple-core` only after build, vet, race tests, gofmt, archtest,
and the capture lever pass on the merged tree.

- **W0 (done)** pins: compiled-IR golden for `factory/` and the templates, Air Apply golden for `factory/`,
  size gate in archtest with a shrinking allowlist.
- **W1 (done)** fixes on the WIP base: engine ledger/stage-move and DispatchEffect guard; local surface
  completion cleanup, publish retry cap, wave settle, cross-process claim re-check, idempotent
  Submit, flaky test; event-source nack (emit returns error, webhook 503); dead-code subtraction.
- **W2 (done)** core structure: compile split into a compiler struct; engine/decide split into named steps;
  then `Domain.Node` + `Sections` + open `FactoryConfig`/`NodeSpec`, with each kit taking its keys;
  journal split; executor/agent interfaces to runtimekit; branch/settings helpers to vcs/runtimekit.
- **W3 (done, except S6)** plugin boundaries: triggerkit and native mappers; Air typed wire and file split plus its
  bugs (unrendered role prompt, null mcpConnectors, duplicate triggers); local publication to vcs,
  one prompt-data builder; `internal/cli` split. (Generated agent contract and command slot deferred to W4 / S6.)
- **W3b (done for accepted scope)** plugin authoring and surface validation:
  `Domain.Events` (`EventSpec`), unknown `on:` kinds and filter keys rejected; `core.PlacementSurface`
  (`native`/`bridged`/`unsupported`), Air reconcile probing via `core.BridgedProbes`, `factory validate`
  and deploy preflight. (Rejected in review-1: `surfacekit`/`Provide` capability algebra and
  `SupportedEffects`; deferred to W4: `plugins/plugintest` and the S6 generated agent contract.)
- **R (done)** review-1 fixes (`docs/decouple/review-1.html`), on top of the validate unit:
  - **R1 (done)**: one compiled trigger plan (`CompiledWorkflow.Triggers`) read by every consumer (Air deploy,
    placement, begin, tick, cron); Air finds a mapper by the domain that owns the kind, taskless kinds are
    never "bridged" by probing; ProbeKinds / WaitWakeEvents / Pollable fold into `EventSpec`.
  - **R2 (done)**: delete `Surface.SupportedEffects`; Compile rejects undeclared effect kinds; `effects.<n>.kinds`
    becomes typed `EffectPluginConfig.Kinds`.
  - **R3 (done)**: Air reads per-surface settings only from `air:` blocks on the plugin's own config entries
    (notification channels: slack ids, outbound webhooks); no lookup by channel name or `air_outbound` flag.
  - **R4 (done)**: prompt data built from every declared fact namespace, one builder for local and `begin`.
  - **R5 (done)**: shrink ARCHITECTURE §7 to the three real requirements (trigger kind, isolation tier,
    harness), one fail-closed `runtimekit.RuntimeSurface` check; GLOSSARY/AGENTS for the trigger plan.
  - Rejected: §7's general capability-string system and plugins pushing deploy code into Air (review: no
    second user; ties plugins to Air's wire format).
  - Final Opus review completed at `b71480d` (`/tmp/gsf-review/final-review.md`): fix units F1–F3 address
    blocker B1 (Air node starts native-only; bridged rules only), S1/S2/S3/S5, and S8 docs.
- **W4 (next wave — deferred from final review)**:
  - **S4**: implement `core.PlacementSurface` (`Place`) on `local` so unproduced/unpolled kinds fail
    `factory validate` on `local` too (gives `PlacementSurface` a second implementation).
  - **S6**: generated agent contract (`factory outcome` flags, MCP schema, per-run node skill from
    `DescribeNode` + effect field specs, or at least `--field k=v`) and plugin command slot (`factory ask`).
  - **S7**: remove `vcs.HostProvider` vendor names (`github`/`gitlab`) from `plugins/vcs/host.go`
    (move into Air's wire vocabulary or github plugin hint) so no kit names a vendor outside its own.
  - **S9**: slim `core.Domain` (currently 18 fields, 7 single-adapter) and collapse duplicate spellings
    for target resolution, run keys, and handler attachment.
  - **S10**: size allowlist sweep (35 remaining entries: 17 files, 18 functions → 0) to satisfy DoD 2.
  - Also deferred: `plugins/plugintest` harness (from W3b) and typed inbound webhook event kinds (from R).

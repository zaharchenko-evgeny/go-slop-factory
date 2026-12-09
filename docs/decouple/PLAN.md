# Core/plugin decoupling plan

Goal: a small core decision kernel, every domain, vendor, and agent-runtime concern in a plugin,
no file or function a reader cannot hold in their head, and both real factories
(`factory/` and `offline-eval-factory`) still deploy and dry-run the same way.

Inputs: five reviews in `/tmp/gsf-review/` (compiler, engine, air, wip-local, wip-core).

## Definition of done (falsifiable)

1. `go build ./... && go vet ./... && go test -race -count=1 ./...` and `gofmt -l .` are clean.
2. `internal/archtest` passes with these new rules and an empty allowlist:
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

Seams added (each has at least two implementations):
- `Domain.Node` hook returning `NodePlan{Triggers, StartArgs, Manual}`: vcs (output),
  executors/common (isolation), triggerkit (schedule, webhook), runtimekit (human harness).
- `Domain.Sections`: top-level factory.yaml keys a domain owns; compile rejects unclaimed keys.
- `triggerkit` native mapper slot: github, youtrack.
- `core.DeliveryJournal` (inbox, ledger, stored decisions) split from the run store (runtimekit)
  and the run-completion store (an optional interface the local surface asserts).
- Agent contract generated from `DescribeNode` plus effect field specs: `factory outcome` flags,
  the MCP tool schema, and the per-run node skill. Plugin commands register in a command slot
  (`factory ask` is the first).

## Waves

Each wave runs its units in parallel, one worktree and branch per unit, on disjoint files.
A unit is merged into `arch/decouple-core` only after build, vet, race tests, gofmt, archtest,
and the capture lever pass on the merged tree.

- W0 pins: compiled-IR golden for `factory/` and the templates, Air Apply golden for `factory/`,
  size gate in archtest with a shrinking allowlist.
- W1 fixes on the WIP base: engine ledger/stage-move and DispatchEffect guard; local surface
  completion cleanup, publish retry cap, wave settle, cross-process claim re-check, idempotent
  Submit, flaky test; event-source nack (emit returns error, webhook 503); dead-code subtraction.
- W2 core structure: compile split into a compiler struct; engine/decide split into named steps;
  then `Domain.Node` + `Sections` + open `FactoryConfig`/`NodeSpec`, with each kit taking its keys;
  journal split; executor/agent interfaces to runtimekit; branch/settings helpers to vcs/runtimekit.
- W3 plugin boundaries: triggerkit and native mappers; Air typed wire and file split plus its
  bugs (unrendered role prompt, null mcpConnectors, duplicate triggers); local publication to vcs,
  one prompt-data builder; generated agent contract and command slot; `internal/cli` split.
- W3b plugin authoring and surface capabilities:
  `Domain.Events` (`EventSpec` with `Delivery`), `EffectSpec.Description/Args/Needs`, unknown `on:` kinds and
  filter keys rejected; `plugins/surfacekit` (capability set, `Capable`, `Provide` bindings, placement check,
  bridges); `SupportedEffects` and executor isolation folded into the set; triggerkit mapper → bindings;
  Air builds triggers from compiled start rules and refuses unsupported parts; `air:` binding blocks for MCP,
  Slack and outbound webhooks; `surfaces/kittest`; `plugins/plugintest` harness; placement matrix in
  `deploy --plan`. Then the agent contract (generated flags, MCP schema, node skill, command slot).
- R (review-1 fixes, docs/decouple/review-1.html), on top of the validate unit:
  - R1 Sonnet: one compiled trigger plan (`CompiledWorkflow.Triggers`) read by every consumer (Air deploy,
    placement, begin, tick, cron); event declarations name their producers per surface, Air finds a mapper
    by the domain that owns the kind, taskless kinds are never "bridged" by probing; ProbeKinds /
    WaitWakeEvents / Pollable fold into `EventSpec` (candidates 1, 2, part of 4).
  - R2 Haiku: delete `Surface.SupportedEffects`; Compile rejects undeclared effect kinds; `effects.<n>.kinds`
    becomes typed `EffectPluginConfig.Kinds` (candidate 3).
  - R3 Neon: Air reads per-surface settings only from `air:` blocks on the plugin's own config entries
    (notification channels: slack ids, outbound webhooks); no lookup by channel name or `air_outbound` flag (6).
  - R4 Haiku: prompt data built from every declared fact namespace, one builder for local and `begin` (7, first half).
  - R5 Neon: docs — shrink ARCHITECTURE §7 to the three real requirements (trigger kind, isolation tier,
    harness), one fail-closed requirement check; GLOSSARY/AGENTS for the trigger plan (5).
  - Rejected: §7's general capability-string system and plugins pushing deploy code into Air (review: no
    second user; ties plugins to Air's wire format). Deferred: typed event kinds from inbound webhooks (7b).
  - Then a fresh Opus review, fix its blockers, merge to main.
- W4 size sweep to an empty allowlist, docs (AGENTS.md, GLOSSARY.md, README), lever compare,
  fresh Opus review.

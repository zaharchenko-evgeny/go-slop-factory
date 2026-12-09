# Final pre-merge review: `arch/decouple-core` @ b71480d

Scope: `git diff 4b8e03b..HEAD` (390 files, +32k/−11k). I also read `af35f01..HEAD` (331 files) for the work of this run. I read AGENTS.md, GLOSSARY.md, docs/decouple/{PLAN,ARCHITECTURE,LOG}.md and review-1.html. The review was read-only. I wrote the reproduction tests in a `git archive` copy under `/tmp/gsf-review/scratch` and deleted them after the runs.

## Verdict: MERGE AFTER FIXES

There is one blocker: B1, Air "bridged" node triggers. The kernel split, the delivery guarantee, the layering and the plugin seams are in good shape. I found no correctness bug on the local delivery path: Accept/Process/Settle/Recover, the ledger, stored decisions with `DecidedStage`, `ClaimRun`, completion and publication, and task locks. I found no regression against main that a user would hit.

B1 is not a regression either: on main these nodes also never fired on Air. It blocks because the headline guarantee of this branch is false on both real factories. `factory validate` says "bridged: the reconcile automation probes it" for node triggers that Air can never start.

## 1. Verification (run at b71480d)

| Check | Result |
|---|---|
| `go build ./...` | exit 0 |
| `go vet ./...` | exit 0 |
| `go test -race -count=1 -timeout 30m ./...` | exit 0, 48 packages `ok`, 0 FAIL (`/tmp/gsf-review/test.log`) |
| `gofmt -l .` | empty |
| `go run ./cmd/factory -C factory validate --all-surfaces` | exit 0. air/local/local-sbx are OK. On Air, 15 rule rows and `intake comment.by_person` are **bridged** (`/tmp/gsf-review/validate-slop.txt`) |
| `go run ./cmd/factory -C …/offline-eval-factory validate --all-surfaces` | exit 0. On Air, 48 bridged rows, including `answers comment.by_person` and `docs-follow-up ticket.closed` (`/tmp/gsf-review/validate-offline.txt`) |
| deadcode, scratch copy | `core/placement.go:66 ruleEnvironments` and `plugins/vcs/vcs.go:378 NewRuntime` are unreachable even from tests |

## 2. Blockers

### B1. On Air, "bridged" is false for node triggers: the reconcile pass never starts the node, and a node whose kinds are all bridged is not deployed

Evidence:
- Placement calls a node kind bridged when it is pollable, not taskless, and some environment exists: `plugins/surfaces/air/place.go:83-95`. It does not check that the reconcile pass can start a run.
- The reconcile pass (`factory --surface air tick --all`, `plugins/surfaces/air/compile.go:265-266`) submits the bridged probes (`internal/cli/tick.go:178`, `core/placement.go:95-136`) through `Surface.Submit`. That gives `ProcessOpts{Runs: s.runs(def, env, false)}` (`plugins/surfaces/air/air.go:517`).
- `runs` sets `def` only outside an Air session and only with `AIR_GATEWAY_INVOKE=1` or `extra.gateway_invoke` (`air.go:528-535`). Otherwise `airRuns.StartRun` returns nil (`air.go:546-550`): the run.start is "applied" and nothing runs. Neither real factory sets `gateway_invoke` (I grepped both `factory.yaml` files).
- A node whose kinds are all bridged has no Air trigger, so `desired` never deploys its automation (`compile.go:360-374`, note "skipped: no Air trigger"). With the gateway on, run.start then fails with `air: no automation "fx/poll@main" to run: deploy first` (`air.go:588`). `tickResults` returns that error (`internal/cli/tick.go:121-124`), which aborts the whole reconcile pass for every remaining task.

Reproduction (scratch copy, `newEnv` fixture, a pollable `acme.poll` kind with no mapper):
- Bridged-only node: `deployed=false`, run.start decided 1, gateway runs 0. With gateway on: `submit err=apply effect run.start …: air: no automation "fx/poll@main" to run: deploy first`.
- Mixed node (`stage.changed` plus `acme.poll`): `gateway=false deployed=true starts=1 gatewayRuns=0`. `gateway=true … gatewayRuns=1`.

Failure a user hits: on slop's Air surface, a person comments on a `triage` ticket. `intake` is placed bridged on `comment.by_person`, so validate and deploy pass. The reconcile pass decides `run.start intake`, Air acknowledges it, and the router never runs. offline-eval `answers` has the same failure: a human answers in `needs-answers` and nothing starts. LOG row "Gap found" names this gap. The W3b row says it is fixed, but it is only relabelled.

Fix (choose one):
- (a) Honest verdict, small. In `serve`, a non-rule trigger kind with no native trigger is `unsupported`, detail "the reconcile pass cannot start a node run on Air". Rules stay bridged, because their effects do apply in the reconcile session. Validate then fails for slop `intake` and offline `answers`, and the owner adds a native trigger or drops the kind.
- (b) Make bridged nodes work:
  - The reconcile pass starts runs through `runNow` (the reconcile session is not the node's run, so `AIR_SESSION` must not suppress it).
  - `desired` counts a bridged kind as making the automation live.
  - `tickResults` logs a failed submit and continues with the next task.
  - Fix S1 at the same time. Otherwise (b) starts wrong runs.
- Either way, add a test: a bridged node, then one reconcile pass, then one gateway run, or a validate error for (a).

## 3. Should-fix

### S1. A bridged node probe carries the node's filters as event data, so filters always match
- `coreTriggers` sets probe data to `node.Filters` (`core/compile_node.go:82-86`). `NodeProbeEvents` copies it into each probe (`core/probe.go:23`). `BridgedProbes` sends those probes in the reconcile pass (`core/placement.go:129`).
- The matchers prefer event data over facts: the default matcher at `core/filters.go:28-29`, and trackerkit at `plugins/trackerkit/domain.go:281-292` ("A value in the event wins"). `filters: {label: ready}` therefore matches a task without the label.
- Reproduced: a task without `ready` → `run.start decided: 1`.
- Today the run.start is only acknowledged (B1), and no real node combines filters with a bridged kind. After fix B1(b), wrong runs start.
- Fix: send plain probes (no filter data) from `BridgedProbes`, so filters read facts. Keep the filter data only for `begin` eligibility, which was already like this on main.

### S2. The reconcile pass sends one action per task, so earlier effects starve the bridged probes
- `tickResults` submits only the first event of a task that has effects, then breaks (`internal/cli/tick.go:110-133`). The reconcile `schedule.tick` goes first (`tick.go:174-178`).
- Any always-true `schedule.tick` rule wins every pass. Example: offline `mirror-stage` (`pr != null && task.stage != ""`, env `team`) decides `pr.mirror_stage` for every team task with a PR, so those tasks never get their bridged probes (`answers comment.by_person`, `rule:human-push pr.pushed`).
- Fix: submit every event that has effects in the pass. Or merge the probes into one submit per task. Keep the dedupe.

### S3. Two domains can declare the same event kind and the last one silently wins
- `bindEvents` overwrites `EventSpecs` and `eventOwners` with no check (`core/events.go:53-54`). A domain can also redeclare a core kind.
- Scenario: an exec source lists `label.added` in `EventsFrom`. Ownership moves from `trackerkit` to `exec`. Air's `mapEvent` (`air/compile.go:398-412`) then asks the `exec` mappers, and nodes that were native turn bridged or unsupported with no error.
- Fix: a duplicate kind is a compile error, as duplicate Sections and NodeKeys already are.

### S4. The local surface places every kind as native, producer or not
- `TriggerPlacements` falls back to `NativePlacements` when a surface has no `Place` (`core/placement.go:83-88`). Only Air implements it (`plugins/surfaces/air/place.go:26`).
- Local probes only `Probed` kinds (`plugins/surfaces/local/drive.go:302`, `cw.ProbeKinds`). A `Pollable` kind, or a plugin kind with no registered EventSource, is reported native and never fires. Example: `on: [pr.merged]` with `vcs: local-git`.
- This breaks the operator rule "a trigger the selected surface cannot host fails validate" for local. It also leaves `PlacementSurface` with a single implementation (AGENTS "How to extend" 9).
- Fix: local `Place`. A kind is native when it is Probed or WakesWaiting, when a registered EventSource or the env's tracker or VCS produces it, or when it is derived. Otherwise it is unsupported.

### S5. `factory validate` and Air deploy skip checks that local deploy runs
- Local `validate` adds `runtimekit.CheckPromptBudgets` and `VerifySkillChecksums` (`plugins/surfaces/local/local.go:109-111`).
- `factory validate` (`internal/cli/validate.go:55`) and Air `validate` (`plugins/surfaces/air/air.go:120-129`) do not. So validate says OK while local deploy fails, and Air deploys a skill whose pin does not match.
- Fix: make both checks a `runtimekit` `Domain.Validate` hook, so every path runs them.

### S6. New effect args still need host edits (authoring gap; W3d not done)
- The `factory outcome` flags are hand-wired domain fields: `--verdict`, `--failing-check`, `--size-estimate`, `--reviewers`, `--children-file`, `--lesson` (`internal/cli/outcome.go:84-105`, trackerkit types at `:144-158`). There is no generic field flag.
- The MCP schema hand-lists 8 properties with `additionalProperties: true` (`internal/cli/mcp.go:56-71`).
- `factory ask` is a host command (`internal/cli/ask.go`, which imports askkit and trackerkit). `begin` imports askkit and vcs.
- Effect: a plugin effect that reads `$run.<field>` works over MCP locally. On Air the agent uses the CLI, so the field cannot be set without editing `internal/cli`. ARCHITECTURE §6 and §3 still call this "planned W3d".
- Fix: build the flags and the MCP schema from `DescribeNode` plus a field spec on `EffectSpec`. Or at least add a generic `--field k=v`.

### S7. A kit names vendors for Air's wire format
- `vcs.HostProvider` returns `"github"` or `"gitlab"` (`plugins/vcs/host.go:5-14`). Its only caller is Air (`plugins/surfaces/air/compile.go:151`).
- `TestAirNamesNoHostingVendor` passes only because the names live in the kit. This breaks PLAN DoD 2 ("no kit names a vendor that is not its own").
- Fix: move the function into Air as Air's own wire vocabulary, or into the github plugin as a mapper-side hint.

### S8. Docs that are now false
- **README.md** names APIs this branch moved or deleted, for example `core.ExecutorSurface` (lines 115-116, 336, 359, 594), `core.Executor` (337, 556, 594) and `core.Journal` (339, 602, 662).
- **GLOSSARY.md**:
  - line 11 `core.Workspace` is now `runtimekit.Workspace`;
  - line 82 `core.IsHalt` does not exist;
  - line 100 `core.Evaluator` is now `evalkit.Evaluator`.
- **ARCHITECTURE.md**:
  - §8 "Today" rows 219-222 claim Air drops domain NodeTriggers, maps only tracker and VCS kinds, and does not validate `on:`. All three are false now.
  - §8 "Target" (224-251) uses `Delivery: core.Push`, `EffectSpec.Description/Args/Needs`, `surfacekit.Provide` and `plugins/plugintest`. None of these exist, and §7 records the surfacekit design as rejected.
  - §1 line 37 says archtest enforces the 450/80 size limits, but a 35-entry allowlist holds.
- **`core/core_docs.go:62-97`**: the core factory guide still hand-lists every plugin section (models, defaults, skills, mcps, tools, roles, agents, executors, notifications, logs, observers, evaluators, webhooks, harness "human"), so a new section cannot document itself (review-1 leak ledger). It also documents `effects:` without the `kinds` key that Compile now needs (`core/effect_template.go:19-23`).
- **PLAN.md**: DoD 2 (empty size allowlist, no kit vendor names) is not met, and LOG records no waiver.

### S9. `core.Domain` is still 18 fields, and 7 of them have one adapter
- `core/registry.go:16-50`. One adapter each: `EventsFrom` (exec), `Reconcile`, `CELOptions` and `CELVars` (trackerkit), `PreconditionAliases`, `RunKey` and `TargetResolvers` (vcs).
- Duplicate spellings remain:
  - target resolution: `Domain.TargetResolvers`, `EffectSpec.ResolveTarget`, `Extension.Target`;
  - run key: `RunKey`, `EffectSpec.NaturalKey`;
  - handler attachment: `Extension.Effects`, `RegisterEffectHandler`, `EngineOptions.Handlers`.
- `Extension.Value any` is an escape hatch.
- Review-1 C4 was only partly accepted. Fold these into `EffectSpec`, or mark them kit-only in the doc comment.

### S10. Size allowlist: 35 entries (17 files, 18 functions); PLAN DoD 2 wants 0
- The worst entries are `trackerkit/kittest RunWithOptions` (418 lines), `local/execute.go executeAgent` (180), `local/drive.go drive` (163), `execplugin/serve.go dispatch` (158) and `air/compile.go desired` (125).
- The work shrank the list from 66 to 35 and added no entry. It is a planned W4 item. Record it in LOG as deferred, or do the sweep.

## 4. Nits

- `runtimekit` has two harness rules. `Declared.HarnessOf` uses agent → defaults (`plugins/runtimekit/config.go:114-116`). `ResolveRunIdentity` uses agent → surface → defaults (`runstore.go:118-134`). `checkSurfaceRuntime` also skips a node with an empty or unknown harness (`runtime_surface.go:92-99`), which fails open.
- Hosts default the surface to `"local"` in 4 places (`internal/cli/registry.go:30,133,177`, `open.go:102`). `trigger.go:58-61` infers "has a daemon" from `ExecutorSurface`. The base already had this (review-1 leak ledger). Put the default in `plugins.LoadDefinition`.
- `placeSite` drops `serve` errors (`air/place.go:45`). A bad schedule reads as "unsupported: no trigger lists it". Compile already rejects bad schedules, so only the message misleads.
- `checkFilters` accepts a filter key that *any* declared event lists, not only the node's own kinds (`core/events.go:147-153`).
- Air's `validateChannelBindings` checks the adapter name `"slack"` to produce moved-key errors (`air/channels.go:29-39`). This is a migration shim. Delete it after one release.
- Core observer records still carry `Model`, `Harness` and `Executor` (`core/observer.go:76-78,91-93`). Review-1 listed this leak.
- `internal/ui/server.go:325` shows raw `n.On`. The UI misses `schedule:`, `webhook:` and `after:` starts. This is the one raw trigger-key reader left outside the plan.
- Dead code: `core/placement.go:66-71 ruleEnvironments` duplicates `compiler.environments` (`core/trigger_plan.go:73-78`). `plugins/vcs/vcs.go:378 NewRuntime` is also dead.
- `triggerkit` still imports `trackerkit` only to hand the tracker config to mappers (`plugins/triggerkit/mapper.go:8,34`).
- Human nodes with `human_automations: true` deploy triggers (`air/triggers.go:36`) that placement never reports, because `TriggerSites` skips Manual triggers (`core/placement.go:50`). A kind they cannot serve is only a plan note.
- Stored decisions from before the upgrade keep `decided_stage` in Args (LOG intended delta). The handler sees an unknown arg, and a stage.set that was already applied replays as a no-op. This only affects a replay in flight during the upgrade; acceptable.

## 5. Boundaries

- **Core**:
  - It imports only stdlib, cel-go and yaml (archtest). Its identifiers and strings name no vendor (`TestCoreNamesNoVendor`, debt list empty), and the runtime identifiers are banned (`internal/archtest/kernel_test.go:15-23`).
  - Leftover plugin concepts: `NewTaskSpec.Labels` (`core/interfaces.go:26`, on main too), observer Harness, Model and Executor, and the hand-written plugin-section guide (S8).
- **Concrete plugins**: none imports another (archtest). Vendor names outside their owners:
  - `vcs/host.go` (S7);
  - `redact` token patterns (a redaction catalog, fine);
  - Air's own `SLACK` wire type (fine) plus the `"slack"` adapter check (nit).
- **Surfaces**:
  - Air names no tracker or code-host vendor itself (`TestAirNamesNoHostingVendor`). It reaches mappers through `triggerkit.Map` keyed by the owning domain (`air/compile.go:398-412`).
  - Local names none.
  - Air depends on triggerkit's data keys `schedule` and `timezone` (`air/place.go:66-68`). That is a kit dependency, acceptable.
- **Trigger plan as the only reader**: yes, except `internal/ui/server.go:325`. Air deploy (`air/triggers.go:36`), placement (`air/place.go:41`), `begin` (`internal/cli/begin.go:42,84`), `tick --node` (`tick.go:191`) and cron (`plugins/triggers/cron/cron.go:64`) all read `cw.Triggers` or `TriggersOf`.
- **Single-implementation seams**: `PlacementSurface` (Air only, S4). Seven `Domain` fields (S9).
- **Shims**: Air moved-key errors (nit) and `sqlite migrateLegacy` (a data migration that prevents loss, keep it). I found no API compatibility layer.

## 6. Plugin authoring trace: "pagerduty" adds `pagerduty.ack` and `pagerduty.incident.triggered`

1. **Package and bundle**: `plugins/pagerduty`, registered through `factorycmd.Main(extra...)`. No edits to core or hosts.
2. **Effect**: an `EffectSpec` in `Domain.Effects`, a handler through `Domain.Extension`, and `RegisterProviderDoc`. Compile rejects an undeclared kind (`core/effect_template.go:10-38`).
   - Local: works.
   - Air: runs in the session, but the secret and egress are not provisioned. The author hand-edits the roles env and `network.allow` (there is no `Needs`).
3. **Event kind**: an `EventSpec` in `Domain.Events`. `on:` typos are rejected with a suggestion (`core/events.go:136-144`).
4. **Local trigger**: `core.RegisterEventSource`. `emit` errors propagate: Accept errors return to the source (`local/daemon.go:236-252`), webhook answers 503, cron retries, the pollers keep their cursor. It works end to end (`local/plugin_event_test.go`).
   - The source gets the surface's shared `extra` map, not its own section (`daemon.go:214-215`).
5. **Air trigger**: `triggerkit.Register(r, "pagerduty", "", mapper)`. Air finds it by owner with no Air edit (`air/trigger_plan_test.go:41-60`). Without a mapper:
   - a taskless kind is unsupported (correct);
   - a pollable kind is "bridged", which is false for node starts (B1).
6. **Agent contract**: `describe` lists outcomes and effects. CLI flags for new fields need edits to `internal/cli/outcome.go` (S6). MCP passes extra fields through.
7. **Still hand-wired in hosts**: outcome flags, the MCP property list, the `factory ask` command, and the surface default `"local"`.

## 7. Organization

- The size gate is in place and only shrinks; 35 entries remain (S10). The core split is clean: no core file is over 351 lines (`core_docs.go`), and core totals 5,935 non-test lines.
- `core.Domain` has 18 fields. It is a grab-bag in shape, with duplicate spellings (S9).
- Duplicated logic:
  - harness resolution (nit);
  - environment listing (dead copy);
  - probe builders: `ProbeEvents` (`core/binding.go:98`) and `NodeProbeEvents` (`core/probe.go:9`) use different data rules, which is the root of S1.

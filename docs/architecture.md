# Target architecture

Parts marked **not built** are planned but not in the code yet.

## 1. Layers

```mermaid
flowchart TB
  subgraph Hosts
    CLI["internal/cli (one file per command)"]
    UI[internal/ui]
    FCMD["factorycmd.Main(extra...)"]
  end
  subgraph Bundle
    REG["plugins/register.go: All()"]
  end
  subgraph Concrete["Concrete plugins (each knows only its own vendor)"]
    GH[github] & YT[youtrack] & MD[markdown] & SQ[sqlite] & LG[localgit] & SL[slack]
    AG[agents] & EX["executors/*"] & TR["triggers/cron, webhook"] & OB["observers/*"]
    SLOC[surfaces/local] & SAIR[surfaces/air]
  end
  subgraph Kits
    TK[trackerkit] & VK["vcs (branch, output, publish)"] & RK["runtimekit (agents, roles, skills, MCPs, tools, executors, run store)"]
    TGK["triggerkit (schedule, webhooks, native mappers)"] & NK[notifications] & OK[observerkit] & EK[evalkit]
    SK[statekit] & WK[workspacekit] & AK[askkit] & CK[executors/common]
    OCK["orchestratorkit (runtime that surfaces host: driver, loop, deliveries, recovery)"]
  end
  subgraph Core["core (kernel)"]
    K["Definition + Compile · Domain registry · Decide · Engine · Deliveries"]
  end
  Hosts --> Bundle --> Concrete --> Kits --> Core
  Hosts --> Kits
  Hosts --> Core
```

Rules (enforced by `internal/archtest`): core imports nothing from the module; kits import core and kits;
concrete plugins import core and kits, never another concrete plugin; hosts never import a concrete plugin;
core declares no runtime, VCS, or schedule identifiers; no new or grown file over 450 lines and no new or
grown function over 80 (a shrinking allowlist currently holds 35 legacy entries: 17 files, 18 functions;
not built yet).

## 2. What core owns

```
Definition ──Compile──▶ CompiledWorkflow ──▶ Decide(facts, event) ──▶ []Effect ──▶ Engine.apply ──▶ handlers
  │  kernel keys only        rules, stages,        pure, no I/O               preconditions, ledger,
  │  (name, trackers,        start/outcome rules                              halt, observer, ordering,
  │  environments,           (from nodes + Domain                             derived events → next tick
  │  surfaces, effects)      Node hooks)
  └─ every other key is claimed by a Domain (Sections / NodeKeys) or rejected
```

Core effect kinds: `stage.set`, `run.start`, `run.cancel`. Core event kinds: `stage.changed`,
`run.finished`, `run.lost`, `schedule.tick`, `manual`. Everything else comes from a plugin.

## 3. How a plugin extends the factory

One `Register(r *core.Registry)` method. A plugin uses any of these:

| Extension | API | Example |
|---|---|---|
| Effect kinds | `core.Domain.Effects []EffectSpec` (kind, default target, ordering, optional, derived events) + an `EffectHandler` (via `Domain.Extension` or `RegisterEffectHandler`) | vcs: `pr.open`, `review.put`, `merge` |
| Event kinds | `Domain.Events` (`core.EventSpec`: `Data`, `Filters`, `Pollable`, `Probed`, `WakesWaiting`, `Taskless`; `Domain.EventsFrom`), `EffectSpec.Derived`, `EventSource` in `event.source` (local) | trackerkit `label.added`; github VCS poller `pr.merged` |
| Facts for CEL | `Domain.FactNamespaces` + `FactProvider`, `CELVars`, `CELOptions` | vcs `pr.*`, trackerkit `labels`, `hasLabel()`; groupkit `approvedBy()` |
| Node triggers | `Domain.NodeKeys` + `Domain.Node` hook → `NodePlan{Triggers, StartArgs, Manual}` (published to `CompiledWorkflow.Triggers`) | triggerkit `schedule:`/`webhook:`; vcs `output:`; runtimekit human harness |
| Config sections | `Domain.Sections` + typed accessor | `notifications:`, `observers:`, `roles:`, `groups:` |
| Filters / preconditions | `Domain.Filter`, `Domain.PreconditionAliases` | vcs `review_state`, `expect: {head: ...}` |
| Pure rules | `Domain.Rules` | trackerkit request events |
| Validation | `Domain.Validate` | executors/common isolation vs caps |
| Authoring formats | A translation into `WorkflowConfig` that `plugins.LoadDefinition` runs before `Compile` | bpmn `.bpmn` files, on the effects of `processkit` (subtasks, messages, signals, counted events, step log); dmn `.dmn` decision tables, behind the effect `decision.make` |
| Providers | `RegisterTracker`, `RegisterSurface`, `RegisterJournal`, `RegisterObserver`, `RegisterRunStats`, slots (`runtimekit.RegisterExecutor/Agent`, `triggerkit.Register` native mapper) | sqlite journal, docker executor, github native trigger |
| Agent commands | command slot (**not built**) | `factory ask slack "..."` |

### Example: a plugin that adds a trigger and an effect

```go
func (p) Register(r *core.Registry) error {
    r.RegisterDomain(core.Domain{
        Name: "approvals",
        Events: []core.EventSpec{{Kind: "approval.granted", Description: "approval granted",
            Data: map[string]string{"channel": "approval channel"}}},
        Effects: []core.EffectSpec{{Kind: "approval.request", DefaultTarget: "task",
            Derived: func(e core.Effect) []core.DerivedEventSpec { return nil }}},
        NodeKeys: []string{"approval"},                  // node key `approval: <channel>`
        Node: func(def core.Definition, name string, n core.NodeSpec) (core.NodePlan, error) {
            var k struct{ Approval string `yaml:"approval"` }
            if err := n.Decode(&k); err != nil || k.Approval == "" { return core.NodePlan{}, err }
            return core.NodePlan{Triggers: []core.NodeTrigger{{
                Suffix: "approval", On: []string{"approval.granted"},
                When: `event.data.channel == "` + k.Approval + `"`,
                Probe: map[string]any{"channel": k.Approval}}}}, nil
        },
        Extension: func(cw *core.CompiledWorkflow, r *core.Registry) (core.Extension, error) {
            return core.Extension{Effects: newHandler(cw)}, nil // applies approval.request
        },
    })
    core.RegisterEventSource(r, "approvals", newSource) // local surface: emits approval.granted
    triggerkit.Register(r, "approvals", "", nativeMapper) // air surface, keyed by the owning domain: maps to an Air event trigger
    return nil
}
```

```yaml
nodes:
  ship:
    agent: releaser
    approval: release-channel        # claimed by the plugin's NodeKeys
    outcomes:
      waiting: { do: [ { approval.request: "Ship {{task.id}}?" } ] }
      done:    { do: [ { stage.set: done } ] }
```

## 4. How triggers reach each surface

```mermaid
flowchart LR
  subgraph Plugin
    ES[EventSource]
    NM[triggerkit native mapper]
    NH[Node hook → NodeTrigger]
  end
  NH --> CR[compiled start rule node:n:start:suffix]
  subgraph Local surface
    ES -- "emit(ev) error" --> ACC[Deliveries.Accept]
    POLL[tracker Poll] --> ACC
    ACC --> J[(DeliveryJournal: inbox, ledger, stored decisions)]
    ACC --> DRV[task driver, one per task lock]
    DRV --> ENG[Engine.ProcessEvent]
    CR --> ENG
    ENG --> SET[Settle complete / retry / retire]
  end
  subgraph Air surface
    CR --> DES[desired automations]
    NM --> DES
    DES --> AIR[Air automations + triggers]
    AIR -- "agent runs factory begin / outcome" --> SUB[Surface.Submit]
    SUB --> ENG2[Engine, no journal]
  end
```

- Local: the plugin's `EventSource` emits events; `emit` returns an error so a webhook can answer 503
  and a poller keeps its cursor. Accepted events are durable deliveries, replayed after a crash.
- The daemon polls one list for each tracker scope and repository, not each task. A waiting task, also one whose step asked people, rests without a
  request until something it depends on changes, so the cost follows the changes, not the number of tasks. A
  tracker or fact provider allows this by implementing `core.Watcher`; without it, each pass reads the task.
- Air: Air runs the triggers itself. The surface asks `triggerkit` for the vendor's native mapper
  (github, youtrack, or a third-party plugin) and deploys Air triggers; it never names a vendor.

### What each surface guarantees

| If this happens | `local` and `kubernetes` with the `sqlite` journal | `air` |
| --- | --- | --- |
| The factory dies after it accepted an event | The event is in the journal and is processed again | Nothing is queued. `factory outcome` applies at once, and reports an error the agent can retry |
| The factory dies between two effects | Applied effects are in the ledger and are skipped. The one that was applied but not yet written down is repeated once, so a handler must tolerate that | A repeated `factory outcome` applies all effects again |
| An agent dies while its outcome applies | The stage moves last, so the task is still in its stage and the node runs again. The rules that follow from the outcome are the factory's and not the agent's, so none of them stays half-applied. The exception is a rule that reads the data of its event, such as `event.label`: no probe can repeat it | The stage moves last, so a new session can repeat the node. A rule that follows from the outcome may stay half-applied |
| An agent is lost | The run is marked lost, the agent is stopped, and the task's stage starts a new run | Nobody starts it again, unless the node lists `schedule.tick` and the surface has a `heartbeat` |
| The tracker does not answer, or answers 429, 502, 503 or 504 | The event waits and uses no attempt | The command fails |
| An event fails in another way five times | It is retired and logged. The task itself goes on, because each reconcile pass reads its stage again. An event without a task, such as a webhook, is lost | The command fails |
| The same event arrives twice | The second one is dropped by its key | `factory begin` refuses a task that left the stage, and a late `factory outcome` or `factory do` changes nothing and exits 10. Two sessions that begin at the same moment both work |
| Two factories start for one state directory | The lock lets one run | There is no lock |

An agent can therefore do the same work twice, but its outcome moves the task once. `journal: none` gives up the
middle column. The `kubernetes` journal is on the volume claim, so it survives the pod, not the volume.

## 5. How effects are applied

```
outcome / rule `do:` ──Decide──▶ Effect{Key, Kind, Target, Args, Expect, DecidedStage}
   │
   ▼ Engine.apply (one tick)
   1. halt check (unless EffectSpec.AllowWhenHalted)
   2. preconditions against fresh facts (Expect, Domain.PreconditionAliases)
   3. ledger skip if applied for this delivery (durable deliveries only)
   4. order: non-commit effects, then CommitLast (stage.set), then run.start only if the stage did not move
   5. handler: EffectHandler by kind, or TargetEffectHandler by target kind; run.start/run.cancel → RunControl
   6. observer hooks, ledger mark
   7. EffectSpec.Derived → follow-up events → next tick of the same delivery
```

`RunControl` belongs to the surface: local starts the agent through a runtimekit executor and claims the
run in the runtimekit `RunStore` (one active run per task and node, one run per `run.start` key);
Air triggers its automation.

## 6. Agent contract

The agent is told its node, task, branch and stage (`FACTORY_NODE`, `FACTORY_TASK`, `FACTORY_STAGE`, ...).

| Command | Job | Status |
|---|---|---|
| `factory begin --node N` | eligibility, branch, launch stage, valid outcomes with effects and inputs | built |
| `factory script --node N` | runs the command of a `shell` node where no executor can, and reports `failed` when it fails | built |
| `factory describe --node N` | outcomes, effects, guards, inputs | built |
| `factory outcome <name> [--field value]` | inside an agent run (`FACTORY_RUN_ID` set) applies the effects of the outcome synchronously through the engine and leaves the rules that react to them to the surface; outside one (`--task`, `--node`) submits through `Surface.Submit`; flags and MCP `factory_outcome` schema generated from `DescribeNode` + `EffectSpec.Args` | built |
| `factory do <action> [--field value]` | applies an action of the node the same way while the agent works; nothing is pushed and the run goes on; one MCP tool `factory_do_<action>` for each action | built |
| `factory ask [channels] "q"` | plugin command | **not built** (still a host command in `internal/cli/ask.go`, not yet in a command slot) |
| per-run node skill | `factory-node/SKILL.md` generated from `DescribeNode` (node, stage, outcomes, actions, effects, commands) | built |

## 7. Surfaces and runtime requirements

A factory may declare several surfaces (`surfaces:` = deployment targets, `surface:` = default, `--surface` picks).
`workflow.yaml` and plugin config stay surface-neutral: no per-surface node overrides, no `if surface`.
Where surfaces differ, `factory validate`, `doctor`, and `deploy` (`core.ValidateAgainstRegistry`) check
the three requirements that actually vary across `local`, `air` and `kubernetes` today, one fail-closed check each:

| Requirement | Interface / declaration | `local` | `air` | `kubernetes` | Fail-closed rule |
|---|---|---|---|---|---|
| Trigger kind | `core.PlacementSurface` (`Place`) | `native` (runtime, probed, waiting-wake, registered `EventProducer`, or workflow-derived) or `unsupported` | `native` (mapped trigger, schedule, webhook, or `after:`), `bridged` (pollable workflow rule via reconcile; node starts are native-only), or `unsupported` | the same as `local` (the kit's `Place`) | any `unsupported` placement fails validation |
| Isolation tier (`min_isolation`: `host < container < microvm`) | `runtimekit.RuntimeSurface.Isolation(def)` | delegates to its configured/default executor's `Caps().Isolation` (`worktree`=`host`, `docker`=`container`, `docker-sandbox`=`microvm`) | `container` | delegates to its executor, which is a `pod` executor: `container`, or `microvm` with a `runtimeClassName` | `min_isolation` above the surface's tier, an error, or an invalid tier fails validation |
| Agent harness | `runtimekit.RuntimeSurface.RunsHarness(agent)` + `runtimekit.LocalOnlyAgent` | runs every registered harness | rejects harnesses where `LocalOnly() == true` (`command`), never by name; one that runs a script (`ScriptAgent`, `shell`) is a session that runs `factory script` | runs every registered harness | any node whose harness `RunsHarness` rejects fails validation |

`local` and `kubernetes` host the same runtime, `plugins/orchestratorkit`; they differ only in hosting. `local` runs the
loop in a detached process on this machine. `kubernetes` runs it in a one-replica StatefulSet whose state directory is a
PVC, so the one-driver rule holds by structure: the loop starts only inside its own pod (`POD_NAME` is
`factory-<factory>-0`), and `start` from any other machine scales the StatefulSet. The manifests are embedded
templates rendered by a pure function, and every call to the cluster is a `kubectl` subprocess (`plugins/surfaces/kubernetes`).

A surface whose state lives elsewhere implements `runtimekit.RemoteSurface`. The CLI's command table (`internal/cli/commands.go`)
sorts each command into laptop, state or agent placement; a state command is handed to `Forward`, which runs the same CLI
next to the journal (`kubectl exec` into the orchestrator pod) and returns its exit code. Inside that pod `Forward` reports
`forwarded: false` and the command runs in process. `describe` reports this as `capabilities.remote`. `runtimekit.RemoteUISurface`
serves the progress UI the same way, with a port-forward to a read-only `ui` container of the pod.

Fail-closed contract for `runtimekit.RuntimeSurface`: when a workflow has agent-running (non-human)
nodes and the selected surface does not implement `runtimekit.RuntimeSurface`, validation fails closed
naming the surface and its type rather than silently skipping isolation or harness checks. (A human-only
workflow with `min_isolation` also fails closed when `RuntimeSurface` is absent.)

Per-surface plugin bindings (such as `mcps.<name>.air`) stay pull-style: the owning plugin carries a
`<surface-type>:` block that only that surface decodes.

### Rejected: general capability-string algebra

The earlier §7 proposal — an open namespaced capability set (`built-in ∪ configured ∪ contributed`,
`surfacekit.Capable`, `effect:*`, `durable`, `notify:*`, `tool:mcp`, `secret:*`, `egress:*`) and
push-style `surfacekit.Provide(..., Binding{Deploy})` — is rejected:

- `effect:*` does not vary across surfaces today (both apply every declared effect kind).
- `durable` has no workflow requirement today.
- `notify:*` and `tool:mcp` are per-surface binding shapes, better handled by pull-style `<surface>:` blocks.
- Push-style `Binding{Deploy}` would couple every plugin to a surface's wire format.

Keep the three direct checks above until a fourth varying requirement with at least two surface
implementations exists.

Adding a surface: implement `core.Surface`, `runtimekit.RuntimeSurface` (if it runs agents), and
`core.PlacementSurface` (if it cannot fire every declared trigger kind natively). Reuse `runtimekit`
(agents, executors), `triggerkit` (schedule grammar), `core.Deliveries` + a journal plugin (for the
delivery guarantee), and `vcs` (publication).

## 8. Writing a plugin that adds effects and triggers

### What a plugin touches today

| Step | Effort | Works on `local` | Works on `air` |
|---|---|---|---|
| New package under `plugins/<name>` (core + kits only) + one line in `plugins/register.go` or `factorycmd.Main(extra...)` | 1 package, 0 core edits, 0 host edits | — | — |
| Effect: `Domain.Effects` (`EffectSpec` with `Args` + `Needs`/`NeedsFrom`) + handler (`Domain.Extension` or `RegisterEffectHandler`) + `RegisterProviderDoc` | ~40 lines | yes (`Compile` rejects undeclared effect kinds; `factory outcome`, MCP schema, and per-run `factory-node` skill generated from `DescribeNode`) | yes (engine runs in the session; Air provisions `secret:X` into env variables and `egress:host` into `allowedDomains` when allowlisted) |
| Event kind declaration: `Domain.Events` (`core.EventSpec`: `Data`, `Filters`, `Pollable`, `Probed`, `WakesWaiting`, `Taskless`; `Domain.EventsFrom` for definition-driven kinds) | ~10 lines | yes (`Compile` rejects unknown `on:` kinds and `filters:` keys with closest-name suggestions) | yes (same compile check, plus `cw.EventOwner(kind)` routes to the domain's Air mapper) |
| Local trigger: `core.RegisterEventSource` + `core.RegisterEventProducer` (`emit` returns error so webhooks answer 503 and pollers keep cursor; reads `surfaces.<name>.extra`) | ~60 lines | yes (`local.Place` marks unproduced kinds `unsupported`) | — |
| Air native trigger: `triggerkit.Register(r, "<domain>", "", mapper)` keyed by owning domain | ~30 lines | — | yes, with 0 edits to Air (`CompiledWorkflow.Triggers` + `cw.EventOwner(kind)`). Without a mapper: node starts and taskless kinds are `unsupported`; pollable workflow rules are `bridged` via `factory tick --all` (`core.BridgedProbes`) |
| Custom node key trigger: `Domain.NodeKeys` + `Domain.Node` hook returning `NodePlan{Triggers, StartArgs, Manual}` | ~30 lines | yes | yes (published into `CompiledWorkflow.Triggers`; Air deploy, placement, `begin`, `tick`, and `cron` all read the trigger plan) |
| Surface validation: `factory validate [--surface S \| --all-surfaces]` and `deploy` preflight | 0 extra lines | checks `core.PlacementSurface` (`native`/`unsupported`) and `runtimekit.RuntimeSurface` (isolation tier, harness) fail-closed | checks `core.PlacementSurface` (`native`/`bridged`/`unsupported`, with node starts native-only) and `runtimekit.RuntimeSurface` fail-closed before any remote call |

```go
func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{
		Name:     "pagerduty",
		Sections: []string{"pagerduty"},
		Events: []core.EventSpec{{
			Kind:        "pagerduty.incident.triggered",
			Description: "a PagerDuty incident opened",
			Taskless:    true,
			Data:        map[string]string{"incident": "id", "urgency": "high|low"},
			Filters:     []string{"urgency"},
		}},
		Effects: []core.EffectSpec{{
			Kind:          "pagerduty.ack",
			DefaultTarget: "task",
		}},
		Extension: func(cw *core.CompiledWorkflow, r *core.Registry) (core.Extension, error) {
			return core.Extension{Effects: ackHandler{}, Facts: incidentFacts{}}, nil
		},
	})
	core.RegisterEventSource(r, "pagerduty", newSource) // local: native wake producer
	triggerkit.Register(r, "pagerduty", "", func(req triggerkit.Request) ([]triggerkit.Native, bool) {
		return triggerkit.One("pagerduty", req.Event, triggerkit.Pick(req.Filters, "urgency")), true
	}) // air: native mapper looked up by owning domain, 0 edits to Air
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind:       core.DocKindEventSource,
		Name:       "pagerduty",
		ConfigPath: "factory.yaml: pagerduty",
		Summary:    "PagerDuty incidents and acknowledgements.",
		Doc:        docMD,
	})
	return nil
}
```

What the author gets today: `on:`/`filters:` validation with suggestions, undeclared effect rejection at
`Compile`, unified trigger plan across local/Air/`begin`/`tick`/`cron`, native Air trigger mapping with
zero Air edits, `factory validate` placement (`native`/`bridged`/`unsupported`, with Air node starts
native-only) and fail-closed `RuntimeSurface` checks, and `factory plugins` / `factory describe` discovery.

### Not built yet

- **Plugin command slot:** `factory ask` still lives in `internal/cli/ask.go`.
- **End-to-end plugin harness:** `plugins/plugintest` is not built; plugins test directly against
  `core.Compile`, `core.NewEngine`, and the surface test fixtures.

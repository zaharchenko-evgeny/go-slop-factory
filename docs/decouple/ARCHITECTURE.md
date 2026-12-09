# Target architecture

Status marks: **done** = merged on `arch/decouple-core`; **W3** = in progress; **planned** = later wave.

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
    TGK["triggerkit (schedule, webhooks, native mappers) W3"] & NK[notifications] & OK[observerkit] & EK[evalkit]
    SK[statekit] & WK[workspacekit] & AK[askkit] & CK[executors/common]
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
core declares no runtime, VCS, or schedule identifiers; no file over 450 lines, no function over 80.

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
| Event kinds | `EffectSpec.Derived` (events that follow an applied effect), an `EventSource` in the `event.source` slot (local), `Domain.ProbeKinds` | trackerkit `label.added`; github VCS poller `pr.merged` |
| Facts for CEL | `Domain.FactNamespaces` + `FactProvider`, `CELVars`, `CELOptions` | vcs `pr.*`, trackerkit `labels`, `hasLabel()` |
| Node triggers | `Domain.NodeKeys` + `Domain.Node` hook → `NodePlan{Triggers, StartArgs, Manual}` | triggerkit `schedule:`/`webhook:`; vcs `output:`; runtimekit human harness |
| Config sections | `Domain.Sections` + typed accessor | `notifications:`, `observers:`, `roles:` |
| Filters / preconditions | `Domain.Filter`, `Domain.PreconditionAliases` | vcs `review_state`, `expect: {head: ...}` |
| Pure rules | `Domain.Rules` | trackerkit request events |
| Validation | `Domain.Validate` | executors/common isolation vs caps |
| Providers | `RegisterTracker`, `RegisterSurface`, `RegisterJournal`, `RegisterObserver`, `RegisterRunStats`, slots (`runtimekit.RegisterExecutor/Agent`, `triggerkit.Register` native mapper) | sqlite journal, docker executor, github native trigger |
| Agent commands | command slot (planned W3d) | `factory ask slack "..."` |

### Example: a plugin that adds a trigger and an effect

```go
func (p) Register(r *core.Registry) error {
    r.RegisterDomain(core.Domain{
        Name: "approvals",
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
    triggerkit.Register(r, "approvals", nativeMapper)   // air surface: maps to an Air event trigger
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
    AIR -- "agent runs factory begin / outcome --apply" --> SUB[Surface.Submit]
    SUB --> ENG2[Engine, no journal]
  end
```

- Local: the plugin's `EventSource` emits events; `emit` returns an error so a webhook can answer 503
  and a poller keeps its cursor. Accepted events are durable deliveries, replayed after a crash.
- Air: Air runs the triggers itself. The surface asks `triggerkit` for the vendor's native mapper
  (github, youtrack, or a third-party plugin) and deploys Air triggers; it never names a vendor.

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
| `factory begin --node N` | eligibility, branch, launch stage, valid outcomes with effects and inputs | done |
| `factory describe --node N` | outcomes, effects, guards, inputs | done |
| `factory outcome <name> [--field value]` | report; `--apply` submits through `Surface.Submit` | flags and MCP schema generated from `DescribeNode` + effect field specs: planned W3d |
| `factory ask [channels] "q"` | plugin command | moves to the command slot: planned W3d |
| per-run node skill | node, stage, outcomes, effects, commands | generated: planned W3d |

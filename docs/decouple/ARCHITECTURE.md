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
| Event kinds | `EffectSpec.Derived` (events that follow an applied effect), an `EventSource` in the `event.source` slot (local), `EventSpec.Probed` / `Pollable` / `WakesWaiting` / `Taskless` | trackerkit `label.added`; github VCS poller `pr.merged` |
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

## 7. Surfaces and runtime requirements

A factory may declare several surfaces (`surfaces:` = deployment targets, `surface:` = default, `--surface` picks).
`workflow.yaml` and plugin config stay surface-neutral: no per-surface node overrides, no `if surface`.
Where surfaces differ, `factory validate`, `doctor`, and `deploy` (`core.ValidateAgainstRegistry`) check
the three requirements that actually vary across `local` and `air` today, one fail-closed check each:

| Requirement | Interface / declaration | `local` | `air` | Fail-closed rule |
|---|---|---|---|---|
| Trigger kind | `core.PlacementSurface` (`Place`) | all declared kinds `native` | `native` (mapped trigger), `bridged` (pollable via reconcile), or `unsupported` | any `unsupported` placement fails validation |
| Isolation tier (`min_isolation`: `host < container < microvm`) | `runtimekit.RuntimeSurface.Isolation(def)` | delegates to its configured/default executor's `Caps().Isolation` (`worktree`=`host`, `docker`=`container`, `docker-sandbox`=`microvm`) | `container` | `min_isolation` above the surface's tier, an error, or an invalid tier fails validation |
| Agent harness | `runtimekit.RuntimeSurface.RunsHarness(agent)` + `runtimekit.LocalOnlyAgent` | runs every registered harness | rejects harnesses where `LocalOnly() == true` (`shell`, `command`), never by name | any node whose harness `RunsHarness` rejects fails validation |

Fail-closed contract for `runtimekit.RuntimeSurface`: when a workflow has agent-running (non-human)
nodes and the selected surface does not implement `runtimekit.RuntimeSurface`, validation fails closed
naming the surface and its type rather than silently skipping isolation or harness checks. (A human-only
workflow with `min_isolation` also fails closed when `RuntimeSurface` is absent.)

Per-surface plugin bindings (such as `mcps.<name>.air`) stay pull-style: the owning plugin carries a
`<surface-type>:` block that only that surface decodes.

### Rejected: general capability-string algebra

The earlier §7 proposal — an open namespaced capability set (`built-in ∪ configured ∪ contributed`,
`surfacekit.Capable`, `effect:*`, `durable`, `notify:*`, `tool:mcp`, `secret:*`, `egress:*`) and
push-style `surfacekit.Provide(..., Binding{Deploy})` — was rejected in review-1 (candidates 5 and 6):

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

### Today (measured on `arch/decouple-core`)

| Step | Effort | Works on local | Works on Air |
|---|---|---|---|
| New package under `plugins/<name>` (core + kits only) + one line in `plugins/register.go` or `factorycmd.Main(extra...)` | 1 package, 0 core edits | — | — |
| Effect: `Domain.Effects` entry + handler (`Domain.Extension` or `RegisterEffectHandler`) + `RegisterProviderDoc` | ~40 lines | yes | yes (engine runs in the session); secrets/egress must be added by hand to roles env / Air env-config |
| Trigger via `on: [my.event]` + `EventSource` | ~60 lines | yes | **no**: Air maps only kinds of the env's tracker/VCS adapter |
| Trigger via own node key (`NodeKeys` + `Node` hook) | ~30 lines | yes | **no**: Air reads only `node.On` and triggerkit keys (`plugins/surfaces/air/triggers.go:33-40`) and drops other domains' NodeTriggers |
| Event kind validation and discovery | none | a typo in `on:` never fires; `doctor` passes | same |
| Agent learns the effect's args | none | `describe` shows the template, no field meaning | same |

### Target (after W3b)

```go
func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{
		Name:     "pagerduty",
		Sections: []string{"pagerduty"},
		Events: []core.EventSpec{{Kind: "pagerduty.incident.triggered", Delivery: core.Push,
			Data: map[string]string{"incident": "id", "urgency": "high|low"}, Filters: []string{"urgency"}}},
		Effects: []core.EffectSpec{{Kind: "pagerduty.ack", DefaultTarget: "task",
			Description: "acknowledge the incident", Args: map[string]string{"note": "text"},
			Needs: []string{"secret:PD_TOKEN", "egress:api.pagerduty.com"}}},
		Extension: func(cw *core.CompiledWorkflow, r *core.Registry) (core.Extension, error) {
			return core.Extension{Effects: ackHandler{}, Facts: incidentFacts{}}, nil
		},
	})
	core.RegisterEventSource(r, "pagerduty", newSource)          // local: native
	surfacekit.Provide(r, "air", surfacekit.Binding{             // air: optional native binding,
		Capability: "trigger:pagerduty.incident.triggered",       // else bridged through ingress
		Deploy:     airTrigger})
	return nil
}
```

What the author gets for free: `on:`/`filters:` validation and suggestions, events and effects listed in
`describe` / `plugins` / the generated node skill, `factory outcome` flags and MCP schema from `Args`,
secrets and egress provisioned per surface from `Needs`, a placement verdict per surface, and
`plugins/plugintest` (a harness that drives a plugin end to end on the local surface with a fake tracker).

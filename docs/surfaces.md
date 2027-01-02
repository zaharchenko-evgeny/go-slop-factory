# Surfaces: where a factory runs

A **surface** (`core.Surface`) is the runtime host behind `deploy`, `undeploy`, `start`, `stop`, `status`,
`run`, and `Submit`. The same `factory.yaml` and `workflow.yaml` can target multiple surfaces; pick one
with `surface:` in `factory.yaml` or `--surface <name>` on the CLI.

## Built-in surfaces

`kubernetes` hosts the same runtime as `local`, with the same journal and guarantee, in one pod of the cluster, and starts
each run as a pod of its own. Read `factory plugins surface kubernetes` and the [example](kubernetes/README.md). The other
two compare like this:

| Aspect | `local` | `air` |
| --- | --- | --- |
| Execution | Local daemon (`start`) or one-shot (`run`) via `runtimekit.Executor` (`worktree`, `docker`, `docker-sandbox`) | JetBrains Air env-configs (`environments.*`) and automations (`nodes.*`) |
| Journal & delivery | Durable `sqlite` journal (`core.DeliveryJournal` + `runtimekit.RunStore`) via `core.Deliveries` (optional: `journal: none` keeps runs in memory and drops the guarantee) | Stateless `none` journal; Air schedules and runs automations directly |
| Event sources | Tracker polling + every registered `event.source` (`cron`, `webhook`, `github-vcs`, `exec`) | Compiled trigger plan (`CompiledWorkflow.Triggers`) mapped to Air triggers via `triggerkit.MapperSlot` (node starts native-only; pollable rules bridged via reconcile) |
| MCP bindings | `mcps.<name>.local` (`command` or `url`) | `mcps.<name>.air.connector` |
| Notification bindings | Channel plugins (`slack`, `webhook`) | `notifications.channels.<name>.air` (`slack_channel_id`, `slack_user_id`, `outbound_webhook`) |
| Node heartbeats (`schedule.tick` in `on:` without `schedule:`) | Sent by the daemon pass | Only with `surfaces.<name>.heartbeat: "<cron>"` (one Air session per node per tick); otherwise `validate` fails |
| Extra env config | Uses standard `repos`, `tools`, `network` | Decodes `environments.<name>.vm` (`instanceTypeKey`) |

All mutating CLI commands (`outcome` and `do` outside an agent run, `task handback --outcome`, `tick`, and local `trigger`)
submit their event through `Surface.Submit` rather than building a separate engine. Inside an agent run,
`outcome` first pushes the commits of a node that publishes and then applies its effects synchronously, because the driver holds the task lock while it waits for the run; `do` applies the same way and pushes nothing. On `local`, if another
driver already holds the task lock, `Submit` stores the delivery as pending and returns
`SubmitResult{Queued: true}` for the daemon to apply on its next pass.

## Integrate a plugin with existing surfaces

- **Wake the `local` daemon from a new source:** register a `core.EventSource` with
  `core.RegisterEventSource(r, "my-source", factory)`. `Run(ctx, emit)` gets `emit func(core.Event) error`: a
  non-nil error means the event was not stored, so a webhook answers 503 and a poller keeps its cursor. The `local` daemon starts every registered event
  source alongside tracker polling and passes `surfaces.<name>.extra` as `cfg`. Emit events with stable,
  non-empty `Event.Key` values so `Deliveries` deduplicates retries.
- **Map triggers for a domain, tracker, or VCS on `air`:** register a mapper with
  `triggerkit.Register(r, domain, adapter, fn)`, where `domain` is the domain that declares the event
  kind (`cw.EventOwner(kind)`) and `adapter` is `""` for a domain's own kinds or the tracker/VCS adapter
  name. When `factory validate` or `deploy` places triggers from `CompiledWorkflow.Triggers`, `air`
  looks up the mapper by owning domain and converts the returned `triggerkit.Native` triggers to Air
  `EVENT` triggers.
- **Expose surface-specific MCP, notification, or environment settings:** put surface-scoped keys under
  `mcps.<name>.<surfaceType>` (read with `runtimekit.MCPSpec.DecodeBinding(surfaceType, &dst)`),
  `notifications.channels.<name>.<surfaceType>` (read with `notifications.DecodeBinding`), and
  `environments.<name>.<key>` (read with `EnvironmentSpec.Decode(&dst)`).

## Build a new surface (`core.Surface`)

Implement `core.Surface` to host factories on another orchestrator (for example Nomad or a
custom CI platform):

1. **Implement `core.Surface`:**
   - `Plan(ctx, def)` and `Apply(ctx, def, plan)`: compute a diff first (`deploy --plan` must not write),
     then apply infrastructure and call `tracker.EnsureStages`.
   - `Remove(ctx, def, purge)`: tear down resources (`purge == false` keeps logs/history where applicable).
   - `Start`, `Stop`, `Status`: control and report the running loop or remote automations.
   - `RunTask(ctx, def, ref, opts)`: drive one task once (supporting `opts.Step` and `opts.DryRun`).
   - `Submit(ctx, def, delivery)`: apply one externally submitted event under the same lock and delivery
     rules as the surface's own loop; never start an agent directly from `Submit`.
2. **Implement optional capability interfaces:**
   - `runtimekit.RuntimeSurface` (`Isolation`, `RunsHarness`): required when the workflow has agent
     nodes; `ValidateAgainstRegistry` fails closed when it is absent, when `min_isolation` exceeds the
     surface's isolation tier, or when a node's harness is rejected.
   - `runtimekit.ExecutorSurface` (`ExecutorName`, `DefaultExecutorType`): if your surface runs agents
     through a `runtimekit.Executor`.
   - `core.PlacementSurface` (`Place`): if your surface cannot fire every declared trigger kind natively,
     report `native`, `bridged`, or `unsupported` per trigger site so `factory validate` and `deploy`
     fail on unsupported triggers.
3. **Wire `core.Engine`, `core.Deliveries`, and `core.RunControl`:**
   - Compile with `core.Compile(def, reg)`, construct the engine with `core.NewEngine(cw, reg, core.EngineOptions{})`, and always
     `defer eng.Close()`.
   - Pass a `core.RunControl` (`StartRun`, `CancelRun`) in `core.ProcessOpts.Runs` so the engine delegates
     `run.start` and `run.cancel` back to your surface.
   - If your surface runs an event loop locally or in a controller, wrap a durable `core.DeliveryJournal`
     (check `j.Durable()`) with `core.NewDeliveries(j)` and drive every durable event through `Accept` →
     `Process` → `Settle` (and `Recover` on startup). Open a journal that also implements
     `runtimekit.RunStore` and use
     `RunStore.ClaimRun` instead of tracking started runs in memory.
   - Process synthetic probes and reconcile ticks with `Deliveries.ProcessProbe`, never with a ledger
     (`ProcessOpts.Ledger`) of your own; their keys repeat across passes.
4. **Register the surface and its docs:**

```go
package mysurface

import (
	"context"
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

const Type = "my-surface"

type Config struct {
	core.SurfaceConfig `yaml:"-"`
	Cluster            string         `yaml:"cluster"`
	Extra              map[string]any `yaml:"extra,omitempty"`
}

func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "surface-" + Type }

func (plugin) Register(r *core.Registry) error {
	r.RegisterSurface(Type, func(name string, raw core.SurfaceConfig, reg *core.Registry) (core.Surface, error) {
		var cfg Config
		if err := raw.Decode(&cfg); err != nil {
			return nil, fmt.Errorf("surface %q: %w", name, err)
		}
		cfg.SurfaceConfig = raw
		return &Surface{name: name, cfg: cfg, reg: reg}, nil
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind:       core.DocKindSurface,
		Name:       Type,
		ConfigPath: "factory.yaml: surfaces.<name>",
		Summary:    "Runs the factory on MyPlatform.",
		Doc:        "# my-surface\n\nSet `cluster:` in `surfaces.<name>`.\n",
	})
	return nil
}

type Surface struct {
	name string
	cfg  Config
	reg  *core.Registry
	// Implement core.Surface methods (Name, Plan, Apply, Remove,
	// Start, Stop, Status, RunTask, Submit) on *Surface.
}

// driveOne shows how a durable surface wires Engine, Deliveries, and RunControl.
func (s *Surface) driveOne(ctx context.Context, def core.Definition, j core.DeliveryJournal, rc core.RunControl, d core.Delivery) error {
	if !j.Durable() {
		return fmt.Errorf("surface %q requires a durable journal", s.name)
	}
	cw, err := core.Compile(def, s.reg)
	if err != nil {
		return fmt.Errorf("compile workflow: %w", err)
	}
	eng, err := core.NewEngine(cw, s.reg, core.EngineOptions{})
	if err != nil {
		return fmt.Errorf("init engine: %w", err)
	}
	defer eng.Close()

	q := core.NewDeliveries(j)
	fresh, err := q.Accept(ctx, d)
	if err != nil || !fresh {
		return err
	}
	_, procErr := q.Process(ctx, eng, d, core.ProcessOpts{Runs: rc})
	_, settleErr := q.Settle(ctx, d.Event.Key, procErr)
	if procErr != nil {
		return procErr
	}
	return settleErr
}
```

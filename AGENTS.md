# Agent guide

Read this file before you change code in this repository. It states the rules that keep the architecture in shape. `GLOSSARY.md` defines the terms.

## Check your change

Run these commands before you report a change as done.

```
go build ./... && go vet ./... && go test -race -count=1 ./...
gofmt -l .
```

`internal/archtest` fails when an import breaks a layering rule below, when non-test code imports a `kittest` package, when core code names a vendor, when a package has an `init` function, or when unguarded package-level mutable state is added. Fix the code. Do not relax the test without a decision from the owner.

## Layers

| Layer | Packages | May import |
|---|---|---|
| Core | `core` | The standard library, `cel-go`, `yaml.v3`. Nothing else from this module. |
| Kits | `plugins/statekit`, `plugins/workspacekit`, `plugins/runtimekit`, `plugins/askkit`, `plugins/triggerkit`, `plugins/orchestratorkit`, `plugins/trackerkit`, `plugins/vcs`, `plugins/notifications`, `plugins/logs`, `plugins/redact`, `plugins/executors/common`, `plugins/kubekit`, `plugins/evalkit`, `plugins/observerkit` | Core, other kits, `internal` helpers. |
| Conformance suites (`kittest`) | `plugins/trackerkit/kittest`, `plugins/vcs/kittest`, `plugins/executors/kittest`, `plugins/journals/kittest` | Test-only; non-test code must never import them. |
| Concrete plugins | Every other package under `plugins/` | Core and kits. Never another concrete plugin. |
| Bundle | `plugins` (`register.go`) | Everything under `plugins/` (except `kittest`). It is the only package that names every built-in plugin. |
| Hosts | `internal/cli`, `internal/ui`, `internal/embedded`, `internal/state`, `internal/analyze`, `internal/archtest`, `factorycmd`, `cmd/factory` | Core, kits, the bundle, `internal/*`. Never a concrete plugin. |

## Core holds no plugin details

1. Core owns the decision kernel: `Compile`, `Decide`, `Engine`, `Deliveries`, `EffectDispatcher`, and the interfaces that plugins implement.
2. Core owns three effect kinds: `stage.set`, `run.start`, and `run.cancel`. Every other effect kind belongs to a domain kit.
3. Core does not name a tracker, a code host, an agent CLI, a container tool, or a hosting platform. If you need such a name in core, the code belongs in a plugin. `TestCoreNamesNoVendor` in `internal/archtest` enforces this rule, and its `coreVendorDebt` list is empty. Do not add an entry.
4. A plugin decodes its own config. `ProviderConfig`, `SurfaceConfig`, and `EnvironmentSpec` carry an opaque map that the plugin reads with `Decode`. Add a config key to the struct of the plugin that reads it, not to `core/config.go`. A top-level `factory.yaml` key that core does not type belongs to a domain: it lands in `FactoryConfig.Config`, the domain claims it in `Domain.Sections`, and its kit reads it with `FactoryConfig.Section` behind a typed accessor (`evalkit.Evaluators`, `notifications.Of`, `logs.Sinks`, `observerkit.Observers`, `triggerkit.Webhooks`, `vcs.Providers` for `vcs`, and `runtimekit.Config` for `models`, `defaults`, `skills`, `mcps`, `tools`, `roles`, `agents`, `executors`). A node key works the same way (`min_isolation` belongs to `plugins/executors/common`, `output` and `results_branch_prefix` to `plugins/vcs`, `schedule`, `timezone` and `webhook` to `plugins/triggerkit`) through `NodeSpec.Config`, `Domain.NodeKeys` and `NodeSpec.Decode`. `Compile` rejects a key that no domain claims and fails registration when two domains claim one key. `EnvironmentSpec` types only the keys that core or several packages read (`tracker`, `vcs`, `scope`, `repos`, `roles`, `tools`, `network`, `setup`, `settings`). The air surface decodes `vm` and the VCS kit decodes `ci`.
5. Load a definition in a host with `plugins.LoadDefinition`. It adds the default `local` tracker that core does not know. `core.LoadDefinition` adds no default.
6. Do not compare bare strings for stage kinds or output modes. Use `core.StageKind` and `vcs.OutputMode`. The human harness is `runtimekit.HarnessHuman`; its Node hook makes a human node manual, and `Declared.IsHuman` answers the question.
7. Hosts and core discover plugin capabilities through typed interfaces (`core.JournalSurface`, `core.HaltSurface`, `core.TaskCreator`, `core.HaltError`, and from `plugins/runtimekit` `RuntimeSurface`, `LocalOnlyAgent`, `ExecutorSurface`, `TaskWorkSurface`, `SkillDirProvider`, `UsageParser`, and the host-only surface capabilities `RemoteSurface`, `RemoteUISurface`, `EnvSupplyingSurface`, `RunStatsSurface`), never by hardcoding surface, agent, or plugin names.

## How to extend

1. To add a domain, which means effect kinds, facts, CEL functions, reconcile logic, `factory.yaml` sections, or node keys, register one `core.Domain` value. Do not add a registration method to `Registry`. `Domain.Node` runs once per workflow node at `Compile`: it validates the domain's node keys and returns a `NodePlan` with start triggers (`NodeTrigger`, each becomes the start rule `node:<n>:start:<suffix>` with the node's `when` ANDed after the trigger's), `run.start` args (a key set twice is a compile error) and `Manual` (no start rules). `Domain.Extension` is how a domain adds per-engine runtime, such as the `logs` fan-out handler. A plugin that emits or derives an event kind must declare it in `Domain.Events` (`core.EventSpec`: kind, data keys, filter keys, `Pollable`, `Probed`, `WakesWaiting`, `Taskless`; `Domain.EventsFrom` when only the definition knows the kinds). `Compile` rejects an `on:` kind or a `filters:` key that no domain declares, and a kind that is both `Taskless` and pollable. Mark a kind `Pollable` only when a task's fresh facts show it: a surface that cannot fire it natively then serves it through the reconcile pass. Mark a kind `Taskless` when it creates new work (it carries no task): only a native trigger serves it. The compiled trigger plan (`CompiledWorkflow.Triggers`, `core.CompiledTrigger`) is the one list of how nodes and rules start; read it, never the raw `on`, `after`, `schedule` or `webhook` keys of a node. To let a hosting surface subscribe to a kind your domain declares, register a mapper with `triggerkit.Register(r, <your domain>, "", fn)` (a tracker or VCS adapter registers one per domain it hosts, with its adapter name); the surface finds it through `cw.EventOwner(kind)`, with no edit to the surface.
2. A surface that cannot serve every declared kind natively implements `core.PlacementSurface` (`Place` returns a `native`, `bridged` or `unsupported` verdict per trigger site); `ValidateAgainstRegistry` turns every `unsupported` trigger into an error (undeclared effect kinds fail at `Compile`), so `factory validate` and `factory deploy` fail with a clear message instead of deploying a node that never fires. A `bridged` kind must be probed by the reconcile pass (`core.BridgedProbes`). On a surface, `native` means the trigger plan yields a trigger on that surface (a mapper, schedule, webhook or `after:`), `bridged` applies to workflow rules whose kind is pollable, not taskless, and probed by the reconcile pass (on `air`, node starts are native-only: a node trigger kind without a native trigger is `unsupported`), and everything else is `unsupported`. Placement and deploy must call the same function (as `air` does with `serve`), so validate never reports a trigger that deploy does not build. A surface that runs agents implements `runtimekit.RuntimeSurface` (`Isolation`, `RunsHarness`); `ValidateAgainstRegistry` fails closed when a workflow has agent nodes and the selected surface lacks `RuntimeSurface`, when a node's `min_isolation` exceeds the surface's tier, or when a node's harness is rejected by `RunsHarness` (remote surfaces check `runtimekit.IsLocalOnlyAgent`, never harness names).
3. To add a provider, use the existing typed registration (`RegisterTracker`, `RegisterSurface`, `RegisterEffectHandler`, `RegisterJournal`) or a slot (`ProvideSlot`, with typed helpers such as `runtimekit.RegisterExecutor` and `runtimekit.RegisterAgent`), and register documentation with `core.RegisterProviderDoc` (checked by `plugins.TestEveryRegisteredProviderHasValidDocAndExamples`).
4. A duplicate or empty name makes `Registry.Register` fail atomically without leaving partial registrations. Do not work around the failure; rename the provider.
5. Plugin registration must not depend on order. `plugins.TestRegistrationOrderDoesNotMatter` checks this rule.
6. To add an agent CLI or scripted step, write YAML for the `command` harness (supporting `session_regex`, `env`, `stdin`, `{work_dir}`/`{task_id}`/`{env}`/`{branch}` placeholders, nested optional arg lists, and roleless scripted agents). Write a Go harness only when the CLI needs logic that settings cannot express.
7. To add an out-of-process tracker, VCS, effect handler, notification channel, or event source in any language, implement the stdio JSON-RPC 2.0 protocol for `plugins/execplugin` (`adapter: exec`, returning `-32001` for optimistic precondition failures).
8. To ship extra compiled plugins, call `factorycmd.Main(extra...)` from your own `main` package. Do not edit `internal/cli`.
9. Add a new seam only when two implementations exist. One implementation is a guess about the future.

## Delivery guarantee

`core.Deliveries` owns the guarantee. A surface must not build its own. The guarantee holds on the `local` surface. Its orchestrator runtime (driver, loop, recovery, `Submit`, `RunTask`) lives in `plugins/orchestratorkit`, which a hosting surface embeds; `local` only hosts it. The agent runtime and the run store are not core: they live in `plugins/runtimekit`. The `air` surface keeps no journal, applies an event at once, and has no guarantee, because Air runs the automations itself.

1. On the `local` surface, every durable event goes through `Deliveries.Accept`, `Process`, and `Settle`. Durable events are tracker poll events, event-source events, `run.finished`, and `run.lost`.
2. An accepted delivery stays pending until `Settle` completes it or retires it. `Recover` returns it again after a crash.
3. The journal stores the effects that each tick of a durable delivery first decided, keyed by the delivery key and the environment and event key of the tick. A replay resumes them in order. Preconditions are checked against fresh facts. When a precondition fails for a resumed effect, the decision is stale, and that tick is decided again from fresh facts, once. The journal deletes the stored decisions when the delivery completes or is retired.
4. The effect ledger skips an effect that was already applied for the same delivery key.
5. Synthetic events, which are probes and reconcile ticks, do not use the ledger. Their keys repeat across drives.
6. `run.start` does not use the ledger. The run record stores its `run.start` key, and `runtimekit.RunStore.ClaimRun` refuses a key that a run holds unless that run was cancelled or lost. `ClaimRun` also keeps one active run for each task and node. A task whose tracker reports no stage attempt count takes it from the journal's stage entries (`core.StageEntryJournal`, passed on `EngineOptions.StageEntries` when the surface builds the engine, so no tick path can forget it). The engine both reads that count and records an entry for every `stage.set` that moves the task, from a synthetic tick too, so a durable tick and a probe derive one token: a node the task re-enters gets a new key, an entry a probe dropped cannot reuse the key of the entry before it, and a replay keeps its stored one. A stage move made outside the engine (a human relabel) does not advance the count. `ClaimRun` is the run store's contract, not core's: a surface that runs agents opens a journal that is also a `RunStore` and must not track started runs in memory. `core.DeliveryJournal` knows no runs.
7. An event is a wake hint. Read state from fact providers. Do not carry state in an event.
8. An effect handler must tolerate a repeat of the same effect. A crash between the apply and the ledger write repeats one effect.
9. A command that applies effects hands its event to `Surface.Submit`. The commands `factory outcome` outside an agent run (an operator passing `--task` and `--node`), `factory trigger` in local mode, `factory tick`, and `factory task handback --outcome` do this. The one exception is `factory outcome` inside an agent run (`FACTORY_RUN_ID` set): the driver holds the task lock while it waits for that run, so a `Submit` would only queue the outcome; the command applies it synchronously through an engine, the driver keeps the run's observer session, and the `launch_stage` guard of the outcome rules drops an outcome the task already moved past. Do not build an engine in any other command to apply effects.
10. The `local` surface takes `journal: sqlite` (the default, durable, keeps the guarantee) or `journal: none`. A journal whose `Durable` method reports false gets in-memory runs (`memRuns` in `plugins/orchestratorkit`, the one exception to rule 6): the tracker holds the task state, a restart forgets runs and pending deliveries, and the guarantee does not hold. A durable journal must also be a `runtimekit.RunStore`. A new journal that stores data must pass `plugins/journals/kittest` (`Run`, plus `RunStoreSuite` when it keeps runs).
11. A run finishes in one pass: `completeAgent` publishes, records usage, accepts the `run.finished` delivery and calls `FinishRun`. Nothing about an unfinished run is checkpointed; the run record keeps only `SessionID` and `Branch` for `factory task followup`. Do not add checkpoint files or columns.
12. A run is never resumed. A shutdown, crash or host sleep leaves it active; `recoverStale` (on start and on every pass, or for one task on a manual drive) skips a run whose agent process still holds its lock, finishes a run whose `run.finished` is pending, and otherwise stops the orphan, accepts `run.lost`, marks the run lost and removes its workspace, so reconcile starts the node again from the tracker state. On `local`, each wave of `run.finished` deliveries settles as soon as all runs launched by its tick finish or are superseded (`waveTracker` in `plugins/orchestratorkit`).

## Concurrency

1. One task has one driver at a time. The daemon and `factory run` hold the task lock in `<state>/task-locks/` for the whole drive.
2. `Surface.Submit` applies a task event only while it holds the lock of that task, and a taskless event only while it holds the state lock. When another driver holds the lock, the event stays pending and the daemon applies it on its next pass. `Submit` starts no agent. Do not add a path that applies effects without the lock.
3. Adapters must be safe for concurrent use by several goroutines. This rule covers `core.Tracker`, `core.EffectHandler`, `core.TargetEffectHandler`, `core.FactProvider`, `vcs.VCS`, and `notifications.Channel`.
4. An adapter guards its own shared state. Do not add a lock around the engine.
5. `Engine` is read-only after `NewEngine`. Pass per-call dependencies through `ProcessOpts`. Do not add mutable fields to `Engine`. `CompiledWorkflow.NeedsRunStats` inspects CEL AST identifiers so stats providers load only when needed.
6. Parallel writable nodes in the same wave on `local` automatically disambiguate colliding branch names via `vcs.DisambiguateNodeBranch` so concurrent worktrees never race over one branch ref.
7. Call `Engine.Close` when you discard an engine. It closes adapters that hold processes or connections.

## Go rules

1. Pass `context.Context` as the first parameter of every function that does I/O.
2. Wrap errors with `%w` and name the operation that failed.
3. Do not write an `init` function. A plugin registers in its `Register` method.
4. Do not add package-level mutable state. Tests may replace a package variable only when it is a function such as a clock or a logger. One exception exists: `active` in `plugins/orchestratorkit` (`plugins/orchestratorkit/serve.go`) maps a state directory to the cancel function of the serve loop in this process.
5. Keep `Decide` and `Compile` free of I/O.
6. Test behavior through the interface that callers use. Every adapter must pass its kit conformance suite: `plugins/trackerkit/kittest` (`markdown`, `sqlite`, `github`, `youtrack`, `exec`), `plugins/vcs/kittest` (`localgit`, `github`, `exec`), `plugins/executors/kittest` (`worktree`, `docker`, `sandbox`, `pod`), and `plugins/journals/kittest` (`sqlite`).
7. When you change an API, move every caller and delete the old API in the same change. Do not leave a compatibility layer.
8. Write a comment only for what a reader cannot get from the code.

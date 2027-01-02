# Write a plugin

Pick the lightest mechanism that fits what you need:

| Need | Mechanism | Go code? |
| --- | --- | --- |
| Run a custom agent CLI | `command` harness in `factory.yaml` | No |
| Add a tracker, VCS, effect handler, notification channel, or event source in any language | `exec` adapter (stdio JSON-RPC 2.0) | No |
| Add a compiled provider or plug into an existing slot | `core.Plugin` + `factorycmd.Main` | Yes |
| Add new effect kinds, event kinds, config sections, node keys, fact namespaces, CEL functions, or reconcile logic | `core.Plugin` calling `r.RegisterDomain` | Yes |

## 1. Bring your own agent CLI or script (no Go code)

Any CLI or script can act as an agent through the `command` harness (omit `role:` on the agent for a
scripted step that runs without prompt rendering, skills, or MCP servers). Arguments support placeholders
(`{model}`, `{reasoning}`, `{prompt_file}`, `{prompt}`, `{mcp_config}`, `{run_id}`, `{node}`,
`{out_dir}`, `{skills_dir}`, `{work_dir}`, `{task_id}`, `{env}`, `{branch}`, and `{session_id}`).
A nested list in `args` or `resume_args` is optional and dropped whole if any placeholder inside it is empty.

```yaml
agents:
  mycli:
    role: coder
    harness: command
    settings:
      binary: mycli
      args: [run, ["--model", "{model}"], ["--mcp-config", "{mcp_config}"], "--out={out_dir}"]
      resume_args: [resume, "{session_id}", "--out={out_dir}"]
      session_regex: '^session: (\S+)$'
      env:
        MY_FLAG: "1"
      stdin: true          # pass rendered prompt on stdin
      mcp_format: typed    # write MCP config in this format ("standard" or "typed")
```

The process reports its outcome synchronously via `factory outcome`. Run `factory plugins agent command` for all options.

## 2. Add an external plugin in any language (`exec`)

The built-in `exec` plugin starts an external binary on first use and speaks newline-delimited
JSON-RPC 2.0 over stdin and stdout. It works as a tracker (`trackers.<name>.adapter: exec`, including
`issue.create` / `core.TaskCreator`), VCS (`vcs.<name>.adapter: exec`), effect handler
(`effects.<name>.adapter: exec`), notification channel (`notifications.channels.<name>.type: exec`),
or event source (`surfaces.<name>.extra.exec_event_source`). JSON-RPC error code `-32001` maps back to
`core.PreconditionError` so optimistic expectations trigger decision stale-replay cleanly.

```yaml
effects:
  audit:
    adapter: exec
    command: ./plugins/audit-hook
    kinds: [log.put, audit.record]
    timeout: 15s
```

Keep stdout strictly for JSON-RPC lines; stderr (up to 4 KiB) is attached to call errors. Run
`factory plugins effect_handler exec` for the full list of JSON-RPC methods and schemas.

## 3. Write a compiled Go plugin (`core.Plugin`)

A compiled plugin implements `core.Plugin` (`Name() string` and `Register(*core.Registry) error`) and
registers one or more providers, slots, or domains:

| Extension point | Registration call | Interface / type |
| --- | --- | --- |
| Tracker | `r.RegisterTracker(adapter, fn)` | `core.Tracker` (optional `core.TaskCreator`) |
| VCS adapter | `vcs.RegisterAdapter(r, adapter, fn)` | `vcs.VCS` |
| Surface | `r.RegisterSurface(kind, fn)` | `core.Surface` (optional `core.PlacementSurface`, `core.JournalSurface`, `core.HaltSurface`, `runtimekit.RuntimeSurface`, `runtimekit.ExecutorSurface`) |
| Executor | `runtimekit.RegisterExecutor(r, kind, fn)` | `runtimekit.Executor` |
| Agent harness | `runtimekit.RegisterAgent(r, agent)` | `runtimekit.Agent` (optional `runtimekit.LocalOnlyAgent`, `runtimekit.SkillDirProvider`, `runtimekit.UsageParser`) |
| Journal | `r.RegisterJournal(name, fn)` | `core.DeliveryJournal` (plus `core.StageEntryJournal` for the stage-entry count, and `runtimekit.RunStore` for agent-running surfaces) |
| Effect handler | `r.RegisterEffectHandler(name, fn)` | `core.EffectHandler` |
| Notification channel | `notifications.RegisterChannel(r, name, fn)` | `notifications.Channel` |
| Event source | `core.RegisterEventSource(r, name, fn)` | `core.EventSource` |
| Native trigger mapper | `triggerkit.Register(r, domain, adapter, fn)` (the domain that owns the event kind; adapter `""` for any) | `triggerkit.Mapper` |
| New domain | `r.RegisterDomain(core.Domain{...})` | Effects, events, sections, `NodeKeys`/`Node` hook, facts, CEL options, hooks, `Extension` |

Rules every plugin must follow:

- **No duplicate or empty names:** `Registry.Register` returns an error atomically on any collision across
  plugins or domains. Pick a distinct name; never work around a conflict.
- **No order dependence and no `init()`:** registration order must not matter; do not register from Go
  `init` functions.
- **Concurrency safety:** `Tracker`, `EffectHandler`, `TargetEffectHandler`, `FactProvider`, `vcs.VCS`,
  and `notifications.Channel` are called concurrently from multiple goroutines. Guard shared state inside
  the adapter.
- **Idempotent effects:** a crash between applying an effect and recording it in the ledger repeats that
  effect once on replay. Handlers must tolerate repeats.
- **Self-describing config & capabilities:** call `core.RegisterProviderDoc` in `Register` so
  `factory plugins` and `factory-setup` show your plugin's config keys and caps, and implement optional
  interfaces (`core.JournalSurface`, `core.HaltSurface`, `core.PlacementSurface`, `core.TaskCreator`,
  and from `plugins/runtimekit`: `RuntimeSurface`, `ExecutorSurface`, `SkillDirProvider`,
  `LocalOnlyAgent`, `UsageParser`) rather than switching on provider names.
- **Conformance suites:** verify every adapter against its kit suite — `plugins/trackerkit/kittest` for
  trackers, `plugins/vcs/kittest` for VCS adapters, `plugins/executors/kittest` for executors, and
  `plugins/journals/kittest` for durable journals.

### Example A: Plug into an existing slot (`notifications.channel`)

This plugin adds an `email` notification channel into `notifications.channel`, so existing `notify`
effects route to it with redaction and deduplication handled by `plugins/notifications`:

```go
package email

import (
	"context"
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
)

func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "email" }

func (plugin) Register(r *core.Registry) error {
	notifications.RegisterChannel(r, "email", newChannel)
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind:       core.DocKindNotificationChannel,
		Name:       "email",
		ConfigPath: "factory.yaml: notifications.channels.<name>",
		Summary:    "Sends notifications over SMTP.",
		Doc:        "# email\n\nSet `to: owner@example.com`.\n",
	})
	return nil
}

type channel struct{ name, to string }

func newChannel(name string, cfg map[string]any) (notifications.Channel, error) {
	to, _ := cfg["to"].(string)
	if to == "" {
		return nil, fmt.Errorf("channel %q: to is required", name)
	}
	return &channel{name: name, to: to}, nil
}

func (c *channel) Name() string { return c.name }

func (c *channel) Send(ctx context.Context, msg notifications.Message) error {
	// Replace with a real transport.
	return ctx.Err()
}
```

Select it in `factory.yaml`:

```yaml
notifications:
  default_channel: email
  channels:
    email:
      to: owner@example.com
```

### Example B: Add new effects, events, node keys, and CEL rules (`core.Domain`)

When you need new effect kinds, event kinds (`Domain.Events`), node keys (`Domain.NodeKeys` +
`Domain.Node`), fact namespaces, CEL variables/functions, precondition aliases, target resolvers, or
reconcile hooks, register one `core.Domain` instead of modifying `core`:

```go
func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{
		Name:     "deploy",
		Sections: []string{"deploy"}, // factory.yaml `deploy:` block, read with FactoryConfig.Section
		Events: []core.EventSpec{{
			Kind:        "deploy.failed",
			Description: "a deployment failed",
			Taskless:    true,
			Filters:     []string{"service"},
		}},
		Effects: []core.EffectSpec{{
			Kind:          "deploy.trigger",
			DefaultTarget: "env",
			NaturalKey: func(eff core.Effect, facts core.Facts, _ core.Event) string {
				return fmt.Sprintf("deploy:%s:%v", facts.Task.ID, eff.Args["service"])
			},
		}},
		NodeKeys:            []string{"deploy_service"},
		Node:                deployNodeHook, // returns core.NodePlan{Triggers, StartArgs, Manual}
		FactNamespaces:      []string{"deploy"},
		PreconditionAliases: map[string]string{"release": "deploy.release"},
		Extension: func(cw *core.CompiledWorkflow, reg *core.Registry) (core.Extension, error) {
			return core.Extension{
				Facts:   newDeployFactProvider(cw),   // fills facts.Namespaces["deploy"]
				Effects: newDeployEffectHandler(cw),  // applies "deploy.trigger"
			}, nil
		},
	})
	core.RegisterEventSource(r, "deploy", newDeploySource)        // local surface: emits deploy.failed; emit returns an error when the event was not stored (answer 503 / keep the cursor)
	triggerkit.Register(r, "deploy", "", newDeployAirMapper)      // Air surface, keyed by owning domain
	return nil
}
```

`core.Compile` validates every `on:` event kind and `filters:` key against registered `Domain.Events`,
rejects undeclared effect kinds, and publishes every domain `NodeTrigger` into `CompiledWorkflow.Triggers`.
Run `factory validate --all-surfaces` to verify trigger placement and runtime requirements before deploy.

### Ship a binary with your plugins

Do not edit `internal/cli` to add external plugins. Create your own `main` package and pass your plugins to
`factorycmd.Main`:

```go
package main

import (
	"example.com/myorg/factoryplugins/email"
	"github.com/zaharchenko-evgeny/go-slop-factory/factorycmd"
)

func main() {
	factorycmd.Main(email.Plugin())
}
```

`factorycmd.Main` loads all built-in plugins first, then registers each extra plugin you pass.

## 4. Teach the `factory-setup` skill how to use your plugin

You do not need to edit `factory-setup/SKILL.md` to make the setup skill configure a new plugin. The
skill queries your compiled binary directly through `factory plugins`:

1. `factory plugins` (or `--json`) lists every registered provider with its one-line `Summary` and
   `ConfigPath`.
2. `factory plugins <kind>` compares providers of one kind along with their live `Caps` / `CapsFunc`
   (for example executor `isolation` and `network_policy`, or surface `trigger_mappers`).
3. `factory plugins <kind> <name>` prints your plugin's embedded Markdown guide (`ProviderDoc.Doc`):
   config keys, required env vars, caveats, and YAML examples.
4. `factory plugins core <factory|workflow|effects|events>` prints core schema plus any effect kinds,
   fact namespaces, CEL variables, and event sources registered via `core.Domain` or
   `core.RegisterEventSource`.

To make your plugin discoverable and accurately configured by `factory-setup`, register a
`core.ProviderDoc` inside `Plugin.Register(r)` using an embedded `doc.md`:

```go
//go:embed doc.md
var docMD string

func (plugin) Register(r *core.Registry) error {
	notifications.RegisterChannel(r, "email", newChannel)
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind:       core.DocKindNotificationChannel,
		Name:       "email", // must match the registered provider name
		ConfigPath: "factory.yaml: notifications.channels.<name>",
		Summary:    "Sends notifications over SMTP.",
		// Use Caps (static) or CapsFunc (computed from *core.Registry) when relevant:
		Caps: map[string]any{"tls": true},
		Doc:  docMD,
	})
	return nil
}
```

Structure `doc.md` so both people and `factory-setup` can copy directly from it:

- **Config options table:** key, type, required, default, description.
- **Environment variables:** name every secret by env var (for example `SMTP_PASSWORD`), never literal values.
- **Caveats:** limits, prerequisites, and failure behavior.
- **Typed YAML examples:** include at least one ```` ```yaml factory ```` or ```` ```yaml workflow ```` fenced block
  that configures the provider:

````markdown
## Example

```yaml factory
name: demo
notifications:
  default_channel: email
  channels:
    email:
      type: email
      to: owner@example.com
      password_env: SMTP_PASSWORD
```
````

Valid `Kind` values are the `core.DocKind*` constants (`tracker`, `vcs`, `surface`, `journal`,
`executor`, `agent`, `effect_handler`, `observer`, `evaluator`, `run_stats`, `notification_channel`,
`event_source`). Keep `Name` identical to the registered provider name — docs without a matching
provider are omitted from `factory plugins`.

For built-in plugins, `plugins/register_test.go` (`TestEveryRegisteredProviderHasValidDocAndExamples`)
automatically extracts every ```` ```yaml factory ```` and ```` ```yaml workflow ```` block via
`core.ExtractFencedYAML`, decodes it with strict field checks (`KnownFields(true)`), constructs the
provider, and compiles workflow examples. Use the same check in external plugin tests so the guide
`factory-setup` reads never drifts from your config struct.

# go-slop-factory

go-slop-factory runs a factory: a set of agents that take tickets from a tracker, do the work in
isolated multi-repo checkouts, open pull requests, and move each ticket through stages until it is done.
A factory is defined by two YAML files, `factory.yaml` (what exists) and `workflow.yaml` (how it connects).
Terms are defined in [GLOSSARY.md](GLOSSARY.md).

`factory/` in this repo is the canonical example: the factory that delivers `go-slop-factory` itself.

## Build and test

```sh
CGO_ENABLED=0 go build -o factory ./cmd/factory
go test ./...
```

`CGO_ENABLED=0` works because the SQLite driver (`modernc.org/sqlite`) is pure Go.

## Set up a factory

You can run the guided `factory-setup` skill inside an agent, or scaffold and edit the files by hand.

### With the `factory-setup` skill

1. Install the embedded engine skills into your target repository:

```sh
./factory skills install --agent claude --dir /path/to/repo
```

Supported values for `--agent` are `claude`, `codex`, `pi`, and `junie`. The command writes
`factory-setup/SKILL.md` (along with `factory-deploy`, `factory-step`, and `factory-troubleshoot`)
under `.<agent>/skills/`.

2. Invoke the `factory-setup` skill in your agent. The skill runs `factory plugins` to inspect every
   tracker, VCS, surface, executor, agent, journal, and trigger compiled into the binary, interviews
   you one round at a time, writes `factory.yaml`, `workflow.yaml`, and `roles/`, checks the
   definition with `factory doctor`, and previews `factory deploy --plan` before applying anything.

### By hand

1. Inspect the providers and core config guides compiled into the binary:

```sh
./factory plugins
./factory plugins tracker youtrack
./factory plugins surface air
./factory plugins core factory
./factory plugins core workflow
```

2. Scaffold a starter directory (`--template minimal` or `--template multi-repo`):

```sh
./factory -C /path/to/factory init my-factory --tracker markdown --surface local --template minimal
```

3. Edit `factory.yaml`, `workflow.yaml`, and `roles/`. Reference secrets by environment variable
   name, never as literal values.
4. Validate the definition, preview the deploy diff, and apply once the plan looks right:

```sh
./factory -C /path/to/factory doctor
./factory -C /path/to/factory deploy --plan
./factory -C /path/to/factory deploy
```

## Open the progress UI

Start the local progress UI explicitly whenever you want to inspect tickets, stages, runs, and logs:

```sh
./factory -C /path/to/factory ui
```

Open `http://127.0.0.1:8765` in a browser. Press `Ctrl-C` to stop the server.

Options:

- `--addr <host:port>` binds a different address or port (default `127.0.0.1:8765`).
- `--all` adds an overview across every factory with state on this machine.
- `--export <dir>` writes a self-contained static HTML snapshot into `<dir>` and exits without
  starting a server.

The UI is read-only. It serves `GET` endpoints only and never mutates trackers, pull requests, or
factory files. Setup and deploy never start the UI automatically.

## Packages

| Path | Contents |
| --- | --- |
| `core/` | Config structs (`config.go`), provider interfaces (`interfaces.go`), plugin registry and `Domain` (`registry.go`), types (`types.go`), CEL compiler (`compiler.go`), pure decision function (`decide.go`), engine (`engine.go`). No I/O of its own. |
| `plugins/github` | Tracker `github-issues` and VCS `github`. |
| `plugins/youtrack` | Tracker `youtrack`. |
| `plugins/sqlite`, `plugins/markdown` | Local trackers `sqlite` and `markdown`. `plugins/sqlite` also provides the `sqlite` journal. |
| `plugins/trackerkit` | Issue-tracker domain kit (tracker events, effect specs, `hasLabel`/`hasPrefix` CEL macros, `state_rules`, `Comment`/`Lesson`/`ChildIssueSpec`, HTTP client, local store base). |
| `plugins/vcs` | Code-host / PR domain kit (`vcs.VCS`, `PRFacts`, `Review`, `vcs.adapter` slot, `pr` fact provider, PR effect specs and target handler). |
| `plugins/localgit` | VCS `local-git`. |
| `plugins/notifications` | `notify` effect handler and the `notifications.channel` slot. |
| `plugins/slack` | Notification channel `slack`. |
| `plugins/agents` | Agent harnesses `claude`, `codex`, `pi`, `junie`, `shell`, and the config-only `command`. |
| `plugins/logs` | Run-log domain kit (`log.put` effect spec). |
| `plugins/logs/air`, `plugins/logs/jsonl` | Run-log effect handlers `air` and `jsonl`. |
| `plugins/observers/otel`, `plugins/observers/jsonl` | Read-only telemetry observers: zero-dep OTLP/HTTP JSON (`otel`, enabled in `factory/`) and local JSONL (`jsonl`). |
| `plugins/eval/harbor` | Optional Harbor evaluator plugin (`harbor`, disabled by default). |
| `internal/analyze` | Deterministic run and telemetry aggregator with improvement suggestions and optional Prometheus queries. |
| `deploy/observability` | Local `grafana/otel-lgtm` Docker Compose stack and provisioned Grafana dashboard. |
| `plugins/redact` | Secret redaction for messages and logs. |
| `plugins/executors/worktree` | Executor `worktree`: host git worktrees, agent run as a child process. Not yet committed, and not yet registered with `RegisterExecutor`. |
| `plugins/executors/common` | Helpers shared by executors: workspace bookkeeping, logs, environment, network policy. Not yet committed. |
| `internal/ui` | Read-only progress UI: embedded HTML page (`static/index.html`), JSON API, multi-factory overview, and static snapshot export. |
| `internal/state` | State directory and lock. The SQLite journal is `state.OpenJournal`. |
| `core.Journal` | Pluggable run-record seam, selected per surface by `SurfaceConfig.Journal`: `sqlite` (`plugins/sqlite/`) for `local`, `none` (`plugins/journals/none/`) for `air`. |
| `internal/workspace` | Multi-repo workspace preparation. |
| `internal/runtime` | Prompt rendering, skills, MCP config, tools, outcome files. |
| `internal/embedded` | Templates and skill docs shipped inside the binary. |

Executors: only `worktree` exists. `docker` and `docker-sandbox` are named in config and are not in the tree.
Surfaces: none. The `Registry` accepts them (`RegisterSurface`), but no provider registers one yet.

Extension points: `core.Journal` is pluggable like the other providers. `SurfaceConfig.Journal` picks the
implementation per surface: `sqlite` for `local`, `none` for `air`.

## Execution modes

A factory runs in one of two modes. Both use the same definition and the same stage rules.

1. **Engine-driven loop.** The engine wakes on events, reads fresh facts, runs `Decide`, and applies the
   effects. `factory start` runs this loop on the deployed surface. `factory run <task>` runs one task once.
2. **Agent-driven CLI transitions.** An agent works one node by hand, for testing or recovery.
   `factory begin` opens a run record for the node. The agent does the work and reports one outcome with
   `factory outcome <name>`. The name must be one of the node's `outcomes` in `workflow.yaml`.

Both modes use the same compiled rules from `workflow.yaml`.

## Commands

Lifecycle:

| Command | Action |
| --- | --- |
| `deploy` | Plan (`Surface.Plan`), then apply (`Surface.Apply`) the definition to a surface. `deploy --plan` prints the diff and writes nothing. |
| `undeploy` | Remove the factory from its surface (`Surface.Remove`). |
| `start` | Start the engine loop on a surface (`Surface.Start`). |
| `stop` | Stop the engine loop (`Surface.Stop`). |
| `run <task>` | Run one task once (`Surface.RunTask`). |

Support:

| Command | Action |
| --- | --- |
| `init` | Create a new definition from an embedded template. |
| `doctor` | Check the definition. Run it as `factory -C factory doctor`. |
| `tick` | Run one engine pass. |
| `mcp` | Serve the local MCP tool server over stdio (`internal/runtime`). |
| `skills` | Install embedded engine skills (`factory skills install --agent <claude\|codex\|pi\|junie>`). |
| `plugins` | List registered plugins, show a provider's config guide (`plugins <kind> <name>`), or show a core config guide (`plugins core <topic>`). |
| `ui` | Serve the read-only progress UI or export a static snapshot (`internal/ui`). |
| `analyze` | Aggregate journal and telemetry data and print deterministic improvement suggestions. |
| `eval` | Export tickets, run optional evaluation suites (`harbor`), and compare baseline vs candidate reports. |

## Bring your own agent

Any CLI or script can be an agent through the `command` harness. No Go code is needed. Arguments take
placeholders (`{model}`, `{reasoning}`, `{prompt_file}`, `{prompt}`, `{mcp_config}`, `{run_id}`, `{node}`,
`{out_dir}`, `{skills_dir}`). A list inside `args` is optional: it is dropped whole when a placeholder in it is empty.

```yaml
agents:
  mycli:
    role: coder
    harness: command
    settings:
      binary: mycli
      args: [run, ["--model", "{model}"], ["--mcp-config", "{mcp_config}"], "--out={out_dir}"]
      stdin: true          # send the rendered prompt on stdin
      mcp_format: typed    # write the MCP config file in this format (standard or typed)
```

The process must write `outcome.json` to `$FACTORY_OUT`. Run `factory plugins agents command` for the full guide.

To add compiled plugins, build your own binary. `factorycmd.Main` runs the CLI with the built-in plugins plus yours:

```go
package main

import "github.com/zaharchenko-evgeny/go-slop-factory/factorycmd"

func main() { factorycmd.Main(email.Plugin()) }
```

## Writing a plugin

A plugin is a `core.Plugin`: a `Name()` and a `Register(*core.Registry)`. Providers register with the
typed `Register*` methods or a slot; a domain kit registers one `core.Domain` with `RegisterDomain` (effect
specs, fact namespaces, CEL options, hooks, engine extension). Every name is registered once:
`Registry.Register` fails for a duplicate or empty name, and plugin order does not matter. This example adds an `email`
notification channel. It registers into the `notifications.channel` slot, so the existing `notify` effect
routes to it.

```go
package email

import (
	"context"
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
)

// Plugin registers an "email" notification channel into the notifications.channel slot.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "email" }

func (plugin) Register(r *core.Registry) error {
	notifications.RegisterChannel(r, "email", newChannel)
	return nil
}

type channel struct {
	name string
	to   string
}

func newChannel(name string, cfg map[string]any) (notifications.Channel, error) {
	to, _ := cfg["to"].(string)
	if to == "" {
		return nil, fmt.Errorf("channel %q: cfg.to is required", name)
	}
	return &channel{name: name, to: to}, nil
}

func (c *channel) Name() string { return c.name }

// Send delivers msg to c.to. Replace the body with a real transport.
func (c *channel) Send(ctx context.Context, msg notifications.Message) error {
	return ctx.Err()
}
```

The host registers the plugins it uses, then the channel is selectable in `factory.yaml`:

```go
reg := core.NewRegistry()
_ = reg.Register(notifications.Plugin()) // needed for the notify effect
_ = reg.Register(email.Plugin())
```

```yaml
notifications:
  default_channel: email
  channels:
    email: { to: owner@example.com }
```

The snippet compiles against this tree (checked with `go build`, not with `go test`).

## Example: the factory for go-slop-factory

`factory/` is a self-delivering factory: it delivers tickets for this repo.

| Path | Contents |
| --- | --- |
| `factory/factory.yaml` | What exists: surfaces, trackers, environments, roles, and skills. |
| `factory/workflow.yaml` | How nodes and outcomes connect. |
| `factory/roles/` | Role prompts. |
| `factory/skills/` | Skills the roles load. |
| `factory/lessons/` | Shared lessons. |
| `factory/validate_test.go` | Checks that the definition loads and compiles. |

Check the definition and plan a local deploy without writing anything:

```sh
go build -o factory ./cmd/factory
./factory -C factory doctor
./factory -C factory --surface local deploy --plan
```

`factory -C factory doctor` runs the definition checks. `deploy --plan` prints the planned diff for the
`local` surface, which uses the `sqlite` journal.

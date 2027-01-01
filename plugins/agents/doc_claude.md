# claude harness

Runs Claude Code in print mode: `claude -p --output-format stream-json --verbose [--model M] [--effort R] [--mcp-config <run config dir>/mcp-config.json]`. The prompt arrives on stdin.

## Config options (`agents.<name>`)

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `role` | string | no | | Optional key in `roles`. Supplies the prompt, skills, and role settings. |
| `harness` | string | no | surface `harness`, then `defaults.harness` | Set `claude` to use Claude Code. |
| `model` | string | no | `defaults.model` | Alias in `models`, else passed as-is to `--model`. |
| `reasoning` | string | no | | Passed as-is to `--effort`. |
| `tools` | list | no | | Tool bundle names from `tools`, merged after `defaults.tools` and `environments.<env>.tools`. |
| `mcps` | list | no | | MCP server names from `mcps`, merged after `defaults.mcps` and `environments.<env>.mcps`. |
| `env` | map | no | | Agent-scoped environment variables (`EnvVarSpec`), merged after `defaults.env` and `environments.<env>.env`. |
| `settings` | map | no | | Merged into node settings: `defaults.settings`, environment, role, agent, workflow, node. Later layers win. |

## Environment

- Set on every run: `FACTORY_DIR`, `FACTORY_SURFACE`, `FACTORY_ENV`, `FACTORY_TRACKER`, `FACTORY_TASK`, `FACTORY_NODE`, `FACTORY_STAGE`, `FACTORY_RUN_ID`, `FACTORY_SKILLS_DIR`.
- The local surface also sets `GIT_TERMINAL_PROMPT=0` and a git identity (`GIT_AUTHOR_NAME`, `GIT_AUTHOR_EMAIL`, `GIT_COMMITTER_NAME`, `GIT_COMMITTER_EMAIL`) from `defaults.git`, else host `GIT_*` env or `git config` evaluated in the factory definition directory, falling back to `factory <factory@localhost>`.
- `defaults.env`, `environments.<env>.env`, and `agents.<name>.env` add variables: `value`, else the host variable of the same name. A `required` variable that is unset fails the run.
- Executors pass only an allowlist of host variables. Put agent credentials in `executors.<name>.secrets` or `env`, or in `defaults.env`.

## Prerequisites

- `claude` is a tool of the run: the engine installs it from npm (`@anthropic-ai/claude-code`, pinned in Go) unless `factory.yaml` declares a `tools.claude` entry, which replaces the default. On `worktree`, the installed default tool goes first on `PATH` and shadows a `claude` CLI the user installed.
- MCP servers from defaults, the environment, and the agent are written to `mcp-config.json` (mode 0600) and passed with `--mcp-config`.

## Example

```yaml factory
name: demo
roles:
  developer:
    prompt: roles/developer.md
agents:
  dev:
    role: developer
    harness: claude
    model: sonnet
    reasoning: high
models:
  sonnet: claude-sonnet-4-5
```

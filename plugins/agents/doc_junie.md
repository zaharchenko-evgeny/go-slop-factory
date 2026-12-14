# junie harness

Runs `junie --task=<rendered prompt> --output-format json-stream`. The prompt text goes in the argument, not only on stdin.

## Config options (`agents.<name>`)

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `role` | string | no | | Optional key in `roles`. Supplies the prompt, skills, and role settings. |
| `harness` | string | no | surface `harness`, then `defaults.harness` | Set `junie` to use the Junie CLI. |
| `model` | string | no | `defaults.model` | Not applied. The adapter has no model flag. |
| `reasoning` | string | no | | Not applied. |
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

- `junie` is a tool of the run: the engine installs it from npm (`@jetbrains/junie`, pinned in Go) unless `factory.yaml` declares a `tools.junie` entry, which replaces the default. On `worktree`, the installed default tool goes first on `PATH` and shadows a `junie` CLI the user installed.

## Caveats

- An empty rendered prompt fails the run.
- `model` and `reasoning` are ignored.
- The whole prompt is a command-line argument, so it shows in the host process list.

## Example

```yaml factory
name: demo
roles:
  developer:
    prompt: roles/developer.md
agents:
  dev:
    role: developer
    harness: junie
```

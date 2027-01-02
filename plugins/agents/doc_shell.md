# shell harness

Runs `sh -c <settings.command>`. Use it for tests and scripted nodes.

## Config options (`agents.<name>`)

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `role` | string | no | | Optional key in `roles`. Supplies the prompt, skills, and role settings. |
| `harness` | string | no | surface `harness`, then `defaults.harness` | Set `shell` to run a shell command instead of an agent. |
| `model` | string | no | `defaults.model` | Not applied. |
| `reasoning` | string | no | | Not applied. |
| `tools` | list | no | | Tool bundle names from `tools`, merged after `defaults.tools` and `environments.<env>.tools`. |
| `mcps` | list | no | | MCP server names from `mcps`, merged after `defaults.mcps` and `environments.<env>.mcps`. |
| `env` | map | no | | Agent-scoped environment variables (`EnvVarSpec`), merged after `defaults.env` and `environments.<env>.env`. |
| `settings` | map | no | | Merged into node settings: `defaults.settings`, environment, role, agent, workflow, node. Later layers win. |

## Environment

- Set on every run: `FACTORY_DIR`, `FACTORY_SURFACE`, `FACTORY_ENV`, `FACTORY_TRACKER`, `FACTORY_TASK`, `FACTORY_NODE`, `FACTORY_STAGE`, `FACTORY_RUN_ID`, `FACTORY_SKILLS_DIR`.
- A run without a task (webhook, schedule, or an `after:` node behind one) also gets `FACTORY_EVENT`: the JSON of the event that began the chain, `{"kind", "at", "data"}`. Over 64 KiB, `data` is dropped and `"truncated": true` is set. It is untrusted: quote it, never evaluate it.
- The local surface also sets `GIT_TERMINAL_PROMPT=0` and a git identity (`GIT_AUTHOR_NAME`, `GIT_AUTHOR_EMAIL`, `GIT_COMMITTER_NAME`, `GIT_COMMITTER_EMAIL`) from `defaults.git`, else host `GIT_*` env or `git config` evaluated in the factory definition directory, falling back to `factory <factory@localhost>`.
- `defaults.env`, `environments.<env>.env`, and `agents.<name>.env` add variables: `value`, else the host variable of the same name. A `required` variable that is unset fails the run.
- Executors pass only an allowlist of host variables. Put agent credentials in `executors.<name>.secrets` or `env`, or in `defaults.env`.

## Settings

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `command` | string | yes | | Shell command run with `sh -c`. Set it in `agents.<name>.settings` or any merged settings layer. |

## Caveats

- An empty `command` fails the run.
- On a surface without an executor, such as Air, an agent session runs it with `factory script`.
- MCP servers are not supported. No config file is written.
- The command reports its outcome synchronously via `factory outcome <name> [flags]`.
- `factory do <action> [flags]` applies an action of the node while the script goes on.
- On a node that declares outcomes, exiting 0 reports none of them: call `factory outcome`. On a node without a task and without outcomes, exit 0 is `done` and any other code is `failed`, so a script can gate an `after:` node.

## Example

```yaml factory
name: demo
roles:
  scripted:
    prompt: roles/scripted.md
agents:
  script:
    role: scripted
    harness: shell
    settings:
      command: ./scripts/check.sh
```

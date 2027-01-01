# command harness

Runs any CLI or script as the agent. The binary and its arguments come from `settings`, so a new agent needs only YAML. The process is started directly, not through a shell.

## Config options (`agents.<name>`)

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `role` | string | no | | Optional key in `roles`. Supplies the prompt, skills, and role settings. |
| `harness` | string | no | surface `harness`, then `defaults.harness` | Set `command`. |
| `model` | string | no | `defaults.model` | Available as `{model}`. |
| `reasoning` | string | no | | Available as `{reasoning}`. |
| `tools` | list | no | | Tool bundle names from `tools`, merged after `defaults.tools` and `environments.<env>.tools`. |
| `mcps` | list | no | | MCP server names from `mcps`, merged after `defaults.mcps` and `environments.<env>.mcps`. |
| `env` | map | no | | Agent-scoped environment variables (`EnvVarSpec`), merged after `defaults.env` and `environments.<env>.env`. |
| `settings` | map | no | | Merged into node settings: `defaults.settings`, environment, role, agent, workflow, node. Later layers win. |

## Settings

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `binary` | string | yes | | Executable to run. |
| `args` | list | no | empty | Arguments. Each item is a string or a list of strings (an optional group). |
| `stdin` | bool | no | `false` | Feed the rendered prompt file to the process on stdin. |
| `env` | map | no | empty | Extra environment variables passed to the process (`FACTORY_*` variables take precedence). |
| `session_regex` | string | no | empty | Regular expression matched line-by-line against stdout when `track_session` is enabled; first capturing group becomes the resumed session ID. |
| `mcp_format` | string | no | none | Write the MCP config file in this format: `standard` (servers have no `type` field) or `typed` (each server has `"type": "http"` or `"stdio"`). Without it no file is written and `{mcp_config}` is empty. |

## Placeholders

`{model}`, `{reasoning}`, `{prompt_file}` (path of the rendered prompt), `{prompt}` (prompt text), `{mcp_config}` (path of the MCP config file), `{run_id}`, `{node}`, `{skills_dir}` (path of the run's generated `factory-step` and `factory-node` skills, same as `$FACTORY_SKILLS_DIR`; team skills are read in place and listed in the prompt), `{work_dir}`, `{task_id}`, `{env}`, `{branch}`.

- An unknown lowercase placeholder such as `{modle}` fails the run. Text like `{"a":1}` is not a placeholder.
- A plain string argument keeps an empty expansion as an empty argument.
- A list is an optional group. If any placeholder in the group expands to an empty value, the whole group is dropped. `["--model", "{model}"]` adds nothing when no model is set.

## Prompt delivery

- `stdin: true` sends the prompt on stdin.
- `{prompt_file}` passes the path, and `{prompt}` passes the text, as arguments.
- The modes can be combined.

## Environment

Same as the other harnesses: `FACTORY_DIR`, `FACTORY_SURFACE`, `FACTORY_ENV`, `FACTORY_TRACKER`, `FACTORY_TASK`, `FACTORY_NODE`, `FACTORY_STAGE`, `FACTORY_RUN_ID`, `FACTORY_SKILLS_DIR`, `FACTORY_EVENT` (a run without a task: the JSON of the event that began it), `GIT_TERMINAL_PROMPT=0`, resolved git identity (`defaults.git`, else host `GIT_*` env or `git config` in the factory definition directory, else `factory <factory@localhost>`), plus `defaults.env`, `environments.<env>.env`, and `agents.<name>.env`.

## Caveats

- A missing `binary` fails the run.
- `mcp_format` with MCP servers needs a config directory; an unsupported format fails the run.
- The process reports its outcome synchronously via `factory outcome <name> [flags]`, and applies actions of the node on the way with `factory do <action> [flags]`.

## Session resume

A command can opt in by defining `settings.resume_args` and using `{session_id}` in both argument lists. The CLI must accept the supplied ID on its initial invocation and save a session under that ID. Factory saves the ID in the journal; `factory task followup` expands `resume_args` with it to continue the latest session. An interrupted run is not resumed: it is marked lost and a fresh run starts.

## Example

```yaml factory
name: demo
roles:
  coder:
    prompt: roles/coder.md
agents:
  mycli:
    role: coder
    harness: command
    model: small
    settings:
      binary: mycli
      args:
        - run
        - ["--model", "{model}"]
        - ["--effort", "{reasoning}"]
        - ["--mcp-config", "{mcp_config}"]
      stdin: true
      mcp_format: typed
```

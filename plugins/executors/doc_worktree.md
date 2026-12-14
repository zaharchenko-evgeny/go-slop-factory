# worktree executor

Runs the agent as a child process on the host, inside git worktrees the factory prepares.
The local surface uses it with zero config when `surfaces.<name>.executor` is empty.

## Config options

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `type` | string | yes | | Must be `worktree`. |
| `timeout` | int (seconds) | no | none | Kills the agent's process group with SIGKILL after this many seconds. The run fails. |
| `env` | list of string | no | | `NAME` copies the host value. `NAME=value` sets a literal value. |
| `secrets` | map NAME to host variable | no | | Sets `NAME` from the named host variable. An empty host variable name means `NAME`. Unset variables are skipped. |

`image`, `dockerfile`, `sbx_version`, `cpus`, `memory`, `auth_files` and `network` are not read.

## Environment

- The agent sees only an allowlist of host variables: `PATH`, `HOME`, `USER`, `LOGNAME`, `SHELL`, `TMPDIR`, `TERM`, `LANG`, `TZ` and `LC_*`.
- Order of precedence, lowest first: allowlist, `env`, `secrets`, the harness env (`FACTORY_*`, git identity, `defaults.env`, `environments.<env>.env`, `agents.<name>.env`).
- The running `factory` binary is symlinked to `<run config dir>/bin/factory`, and that dir is first on `PATH`. Tool bin dirs from `tools` come next.
- The environment's `setup` script, a path relative to the definition, runs in the workspace root after the checkout; a failing script fails the run with its output. Inline shell there is refused at load. The script inherits the factory process's environment, not the agent's allowlist.

## Caveats

- No isolation. The agent has the same file system and network access as the factory process.
- A network policy is not enforced. Nodes with `min_isolation` above `host` refuse this executor.
- Stop sends SIGTERM to the process group, then SIGKILL after 3 seconds.
- stdout and stderr are captured up to 1 MiB each and also written to `<state>/logs/<run>/output.log`.

## Example

```yaml factory
name: demo
surface: dev
surfaces:
  dev:
    type: local
    executor: host
executors:
  host:
    type: worktree
    timeout: 3600
    env:
      - GOPATH
      - CGO_ENABLED=0
    secrets:
      ANTHROPIC_API_KEY: ANTHROPIC_API_KEY
```

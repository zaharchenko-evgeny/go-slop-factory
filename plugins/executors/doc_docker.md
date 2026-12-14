# docker executor

Runs the agent in a Docker container on top of host git worktrees.
Every path is mounted at its host location, so worktree gitdir pointers and `FACTORY_DIR` work unchanged.

The container gets the definition read-only at its host path and the engine binary read-only at
`/opt/factory/bin/factory`, with `/opt/factory/bin` first on the agent's `PATH`. The binary is the
running one on a Linux host; elsewhere it is the release pinned by `engine.version`, downloaded
into `$XDG_CACHE_HOME/factory` (or `~/.cache/factory`) and checked against its `.sha256`.
`FACTORY_LINUX_BIN` overrides it with an explicit host path.

Before every agent run, in both checkout modes, the container installs the run's tools with
`factory setup --env <env> --role <role> --agent <agent> --root /opt/factory/tools`, which does
nothing when the target already holds them, and then checks that the agent CLI is on the `PATH` the
agent gets. Every installed tool's `bin/` goes first on that `PATH`. Under `network.mode: none` a
missing tool fails the run by name; a missing agent CLI fails it with the binary, the image and the
executor. In `checkout: host` the install runs as a prologue of the container command, because the
agent starts inside `docker run`; there a failed install or a missing CLI stops the shell before the
agent, so the run fails with its message in the log.

After the tools, the container runs the environment's `setup` script from the mounted definition, in
the workspace root as its working directory (`/workspace`, or the host worktree under `checkout:
host`), and only then checks the agent CLI. The script runs in a subshell, so the agent's own working
directory is unchanged. `setup` is a script path relative to the definition; inline shell there is
refused at load.

The target mounts a writable tools directory at `/opt/factory/tools`, so the tools install as the
container user; `/opt/factory` itself belongs to root in an image. A tool directory baked into the
image at that path is therefore hidden by the mount. The host side of that mount is one directory
per reused task and one per run otherwise, so tearing a run's container down leaves a reused
container of the same task untouched.

## Config options

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `type` | string | yes | | Must be `docker`. |
| `checkout` | string | no | `host` | `host` bind-mounts host worktrees; `container` clones repositories inside `/workspace` inside the container (no host mirrors or worktrees). |
| `reuse` | bool | no | `false` | Requires `checkout: container`. Reuses one container per task across runs until the task reaches a final stage. Idle reused containers are stopped once the task drive finishes to release RAM. |
| `reuse_ttl` | duration | no | none | Requires `reuse: true`. Must be positive (for example `2h`). Removes exited reused task containers idle longer than this Go duration (dropping any unpushed in-container commits on non-leased tasks) during periodic daemon sweeps. |
| `image` | string | one of `image`, `dockerfile` | | Image to run. Wins over `dockerfile`. |
| `dockerfile` | string | one of `image`, `dockerfile` | | Dockerfile built once per process as `factory-<factory name>:latest`. The build context is the Dockerfile's directory. |
| `cpus` | int | no | unlimited | Passed as `--cpus`. |
| `memory` | string | no | unlimited | Passed as `--memory`, for example `4g`. |
| `timeout` | int (seconds) | no | none | Stops the container (`docker stop -t 5`) after this many seconds. The run fails. |
| `env` | list of string | no | | `NAME` copies the host value. `NAME=value` sets a literal value. Passed with `-e`. |
| `secrets` | map NAME to host variable | no | | Written to a 0600 env file `<run config dir>/secrets.env` and passed with `--env-file`, so values stay out of `ps`. |
| `network.mode` | string | no | open | `none` adds `--network=none`. `open` uses the Docker default. `allowlist` is refused. |
| `network.allow` | list of string | no | | Not supported by this executor. |

`sbx_version` and `auth_files` are not read.

## Environment

- The container gets no host variables except those from `env`, `secrets` and the harness env (`FACTORY_*`, git identity, `defaults.env`, `roles.<name>.env`).
- `environments.<name>.network` wins over the executor's `network`.

## Prerequisites

- The `docker` CLI on `PATH` and a running daemon.
- The image must contain the agent CLI and every tool the role needs, or the preflight installs them: a container run installs the run's tools into `/opt/factory/tools` and checks the agent CLI is on `PATH`. Host `tools` are not installed for container runs.

## Caveats

- The container runs as the host user (`--user uid:gid`).
- Writable repos mount `rw`, sibling repos `ro`. The git mirrors dir mounts `rw`.
- The definition and the engine binary mount read-only, so agent edits cannot reach them.
- Containers are named `factory-<factory>-<run>` and labelled `factory.name` and `factory.run`.
- `EvictIdle` is a no-op: a stopped container cannot be inspected for unpushed commits, so only `reuse_ttl` prunes idle containers.

## Example

```yaml factory
name: demo
surface: dev
surfaces:
  dev:
    type: local
    executor: box
executors:
  box:
    type: docker
    image: ghcr.io/example/agent:latest
    cpus: 2
    memory: 4g
    timeout: 3600
    network:
      mode: none
    secrets:
      ANTHROPIC_API_KEY: ANTHROPIC_API_KEY
```

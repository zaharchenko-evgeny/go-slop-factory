# docker-sandbox executor

Runs the agent in a Docker Sandbox microVM through the `sbx` CLI.
Host worktrees are bind-mounted at their own paths. The agent command runs with `sbx exec` in a `shell` sandbox.

The sandbox gets the definition read-only at its host path and the engine binary read-only at
`/opt/factory/bin/factory`, with `/opt/factory/bin` first on the agent's `PATH`. The binary is the
running one on a Linux host; elsewhere it is the release pinned by `engine.version`, downloaded
into `$XDG_CACHE_HOME/factory` (or `~/.cache/factory`) and checked against its `.sha256`.
`FACTORY_LINUX_BIN` overrides it with an explicit host path.

Before every agent run the sandbox installs the run's tools with `factory setup --env <env>
--agent <agent> --root /opt/factory/tools`, which does nothing when the target
already holds them, and then checks that the agent CLI is on the `PATH` the agent gets. Every
installed tool's `bin/` goes first on that `PATH`. Under `network.mode: none` a missing tool fails
the run by name; a missing agent CLI fails it with the binary, the template and the executor.

After the tools, the sandbox runs the environment's `setup` script from the mounted definition, in
the workspace root as its working directory (`/workspace`, or the host worktree under `checkout:
host`), and only then checks the agent CLI. The script runs in a subshell, so the agent's own working
directory is unchanged. `setup` is a script path relative to the definition; inline shell there is
refused at load.

The sandbox mounts a writable tools directory at `/opt/factory/tools`, so the tools install as the
sandbox user; a tool directory baked into the template at that path is hidden by the mount. The host
side of that mount is one directory per reused task and one per run otherwise.

When the environment declares tools and a `template` or `dockerfile` names the base, the sandbox
starts from an image that already carries the environment's tool union (`defaults.tools`,
`environments.<env>.tools` and the tools of every agent that runs in `<env>`): the builder in
`plugins/executors/common` layers them onto the base and tags the result
`factory-<factory>-<env>:<hash>`, which is published with `docker image save` and `sbx template
load`. The hash covers the base and the tool specs. Such a run does not mount the host tools dir, so
the image's tools stay visible; the preflight still installs the agent's default tool into
`/opt/factory/tools` inside the sandbox. Without a base there is nothing to layer the tools onto,
and the run-time preflight installs them all as before.

## Config options

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `type` | string | yes | | Must be `docker-sandbox`. |
| `template` | string | no | agent default | Container image or `sbx template` tag passed as `--template`. Wins over `dockerfile`. With environment tools it is the base of the tool image, so it must be a docker image reference the daemon can build from (it pulls the reference when the daemon has no such image). |
| `dockerfile` | string | no | | Dockerfile (for example extending `docker.io/sbx/shell-image:latest`) built with `docker build` + `docker image save` + `sbx template load` into a content-addressed `factory-<name>:<hash>` tag (reused across restarts and pruned when the build context changes). With environment tools the tool image is layered on top of it. |
| `pull` | string | no | `never` (with `dockerfile`) | Image pull policy passed as `--pull` (`always`, `missing`, `never`). |
| `checkout` | string | no | `host` | `host` bind-mounts host worktrees; `container` clones repositories inside `/workspace` inside the microVM (no host mirrors or worktrees). |
| `reuse` | bool | no | `false` | Requires `checkout: container`. Reuses one sandbox per task across runs until the task reaches a final stage (applies only to environments with a writable repo; read-only environments tear down after each run). Idle reused sandboxes are stopped once the task drive finishes to release microVM RAM. |
| `reuse_ttl` | duration | no | none | Requires `reuse: true`. Must be positive (for example `2h`). Removes stopped reused task sandboxes idle longer than this Go duration (dropping any unpushed in-container commits on non-leased tasks) and prunes unreferenced template images when sandboxes are removed. |
| `env_templates` | bool | no | `false` | Requires `checkout: container`. Bakes one shared read-only template per environment (`factory-<name>-env-<env>:<hash>`) layered on top of the base template with pre-cloned repos and the `environments.<name>.setup` script's caches via `sbx template save`. The hash covers the script's content, so editing it rebuilds the template. |
| `env_template_ttl` | duration | no | `24h` | How long a baked per-environment template is reused before refreshing (`0s` disables age expiry). |
| `cpus` | int | no | sbx default | Passed as `--cpus` to `sbx create`. |
| `memory` | string | no | sbx default | Passed as `--memory` to `sbx create`. |
| `timeout` | int (seconds) | no | none | Cancels `sbx exec` and runs `sbx stop` after this many seconds. The run fails. |
| `env` | list of string | no | | `NAME` copies the host value. `NAME=value` sets a literal value. |
| `secrets` | map NAME to host variable | no | | Sets `NAME` from the named host variable. An empty host variable name means `NAME`. When the tool union holds a `script` tool, each value also becomes a `docker build` secret of the tool image, so a build can read it at `/run/secrets/<name>` and no layer stores it. |
| `auth_files` | string | no | | Comma-separated absolute host paths, each mounted read-only. `~` is not expanded. Use it for agent login files. |
| `network.mode` | string | no | open | `none` denies all hosts. `allowlist` denies all, then allows `network.allow`. |
| `network.allow` | list of string | no | | Hosts allowed with `sbx policy allow network` in `allowlist` mode. |

`image` and `sbx_version` are not read.

## Environment

- The sandbox gets no host variables except those from `env`, `secrets` and the harness env (`FACTORY_*`, git identity, `defaults.env`, `environments.<env>.env`, `agents.<name>.env`).
- `FACTORY_NAME` and `FACTORY_RUN` are set on create.
- `factory outcome`, `factory do` and `factory ask` reach the orchestrator through a socket in the sandbox (`FACTORY_REPORT_SOCKET`, `FACTORY_ASK_SOCKET`) that one `sbx exec -i` stream of `factory relay` carries. The orchestrator applies the effects, for the task and the node of the run only, so the agent needs neither the tracker nor its token, also with `network.mode: none`. When the stream drops, the command waits up to 30 seconds for the next one; a report that was on its way then fails, and the agent reports again. Any other `factory` command that reads the tracker still needs access to it.
- Before an outcome of a node that publishes applies, its commits are pushed. With `checkout: host` the orchestrator pushes the worktree from the host, with the access of the host. With `checkout: container` the command pushes from the sandbox, which needs the network and `GH_TOKEN` or `GITHUB_TOKEN`.
- `environments.<name>.network` wins over the executor's `network`.

## Prerequisites

- The `sbx` CLI on `PATH`, and the `docker` CLI when a `template` or `dockerfile` names the base.
- The environment's tool union (`defaults.tools`, `environments.<env>.tools` and the agent tools of
  every agent that runs in the environment) is baked into the tool image when a base is configured,
  so that base needs the installers those tools use (`uv`, `npm`) and a `linux/<arch>` engine binary
  is resolved as above. Only the agent's default tool is installed at run time into
  `/opt/factory/tools`, and the agent CLI is checked on `PATH`.

## Caveats

- The tool image build needs BuildKit, which `docker build` uses by default: it mounts the
  definition and the `linux/<arch>` engine binary with `RUN --mount=type=bind` and the build secrets
  with `RUN --mount=type=secret`, so no layer holds either.
- `env` and `secrets` are passed as `sbx exec -e NAME=value` arguments, so values show in the host process list.
- The writable repo is the primary workspace. Sibling repos, the skills dir, the config dir, the definition and the engine binary mount read-only.
- Sandboxes are named `factory-<factory>-<run>`.
- `EvictIdle` is a no-op: a stopped sandbox cannot be inspected for unpushed commits, so only `reuse_ttl` prunes idle sandboxes.

## Example

```yaml factory
name: demo
surface: dev
surfaces:
  dev:
    type: local
    executor: vm
executors:
  vm:
    type: docker-sandbox
    cpus: 4
    memory: 8g
    timeout: 3600
    auth_files: /home/me/.claude.json,/home/me/.codex/auth.json
    network:
      mode: allowlist
      allow:
        - api.anthropic.com
        - github.com
```

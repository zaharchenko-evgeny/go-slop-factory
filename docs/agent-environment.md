# Agent environment: engine, definition, tools, and pod capacity

Status: accepted spec, 2026-12-11. It combines the engine-delivery draft with the agent-images proposal, revised after an architecture review. Each task that implements a part of it names its decision ids.

## Goal

Every agent run gets the following on `worktree`, `docker`, `docker-sandbox`, `pod` and `air`:

- the exact `factory` binary;
- the trusted definition at `FACTORY_DIR`;
- its agent CLI;
- the pinned tools from `factory.yaml`;
- the environment's dependency warm-up.

A team declares roles, agents, environments, tools and a base image or Dockerfile. The team writes no install steps and no shell in YAML. On a cluster with fixed capacity, a run that cannot get a pod waits instead of failing.

## Current gaps

- **No engine version.** `internal/cli` has no `version` command, there is no `engine` key, and `.github/workflows/` holds only `ci.yml`. Yet `pi-extension/binary.ts` already expects release assets `v<version>/factory-<goos>-<goarch>` with `.sha256` files.
- **No definition in docker or sandbox runs.** `FACTORY_DIR` is set to the host definition path, but those executors do not mount that path. Docker and sandbox get no `factory` binary unless it is baked into the image. The pod executor already copies the binary with an init container (`plugins/executors/pod/render.go`).
- **No tools in container runs.** `plugins/orchestratorkit/execute.go` installs `tools` only for host isolation.
- **Agent CLIs installed by hand.** Every harness doc says its CLI must be "on the executor `PATH` (host or image)".
- **Pods fail on capacity.** On a full namespace, the pod executor fails a run on quota rejection, or after `ready_timeout` when the pod is unschedulable. Idle reused pods of waiting tasks keep their quota.

## Decisions

### D1. Pin one engine version

- **Pin.** `engine: "0.2.0"`, or `engine: {version, repo}`, is a section that `plugins/runtimekit` claims through `SectionNames`. A pin without `repo` names the engine's own repository, `zaharchenko-evgeny/go-slop-factory`.
- **Version command.** `factory version [--json]` prints `internal/cli.Version`. The build sets it with `-ldflags`, and a source build reports `dev`. The command placement table runs it on the laptop.
- **Mismatch check.** `validate`, `start`, `run` and `deploy` compare the binary's version with `engine.version`. A `dev` build warns. A release build with a different version fails unless `FACTORY_ALLOW_VERSION_MISMATCH=1` is set.
- **Release workflow.** `.github/workflows/release.yml` runs on `v*` tags and publishes:
  - `CGO_ENABLED=0` binaries `factory-<goos>-<goarch>` with `.sha256` sidecars, for linux and darwin on amd64 and arm64;
  - the orchestrator image `ghcr.io/<owner>/factory:<version>` from the repo `Dockerfile`.
- **Default image.** The kubernetes surface's `image` defaults to that tag when `engine` is set.

### D2. The engine and the definition reach every run at their host paths

- **Definition.** The orchestrator already sets `FACTORY_DIR` to `def.Dir`, and docker and sandbox mount every path at its own location. `common.Mounts` and `common.ContainerMounts` add `def.Dir` read-only.
- **Engine binary.** `WorkspaceSpec` gains `EngineBinary`, the path of a `linux/<arch>` binary on the host. Docker and sandbox mount it read-only at `/opt/factory/bin/factory`, and that directory goes first on `PATH`.
- **Resolving the binary.** `runtimekit.EnsureEngineBinary` uses the running binary when the host is Linux. Otherwise it downloads the pinned release for `linux/<arch>` into `<cache>/engine/<version>/<os>-<arch>/factory`. It checks the `.sha256` sidecar and installs through a temp file plus rename. Without `engine`, a non-Linux host fails with a message that names `engine` and `FACTORY_LINUX_BIN`.
- **Pod executor.** The pod executor keeps its init container for the binary. It mounts the definition ConfigMap read-only at the orchestrator's definition path, `/etc/factory/definition`. `plugins/kubekit` owns the ConfigMap name and its items, so the surface and the executor share them without importing each other.
- **Worktree.** The worktree executor symlinks `os.Executable()` into `<run config dir>/bin/factory`, at the front of `PATH`.

The engine and the definition are read-only, so a pull request checkout cannot replace them during a run.

### D3. An agent CLI is a tool

- **Default tool.** An optional `runtimekit.ToolProvider` interface, next to `SkillDirProvider`, returns `(name string, spec ToolSpec)`. The spec is declarative (`npm`, `bin` or `uv`) and pinned in Go. `claude`, `codex`, `pi` and `junie` implement it, and the `command` harness does not.
- **Override.** A `tools` entry with the same name, for example `tools.claude`, replaces the default. That is how a team pins another version, or installs through `script: <path>`.
- **Which tools a run needs.** A run needs the union of `defaults.tools`, `environments.<env>.tools`, `agents.<agent>.tools`, and its harness's default tool.
- **Worktree caveat.** On `worktree`, an installed default tool goes first on `PATH` and shadows a CLI the user installed. The harness docs say so.

### D4. One tool installer with one directory per tool

- **Layout.** Each tool installs into `<root>/<tool>/<tool hash>/`, with its own `.ready` marker, and `bin/` goes on `PATH`. The hash covers that tool's spec only. An image can then hold the union of tools while a run checks only its own tools, and both see the same markers.
- **Platform URLs.** `BinToolSpec` gains `urls` keyed by `os/arch`. `url` stays for single-platform tools, and there is no URL templating.
- **Installer.** `runtimekit.EnsureHostTools` becomes `EnsureTools`, which takes a root dir, a tool list and a work dir. A `script` tool runs in that work dir: a run passes its workspace (`ws.WorkDir`), after `Prepare`, so a dirty definition checkout cannot fail a run, and the tool's bin dirs go on `PATH` from there. `factory setup` passes the definition dir, because it has no workspace.
- **`factory setup`.** `factory setup --env E [--role R] [--agent A] --root D [--skills-dir S] [--offline] [--json]` calls it and prints the tools' bin directories, one per line or as `{"bin_dirs": [...]}` with `--json`. Without `--agent` it covers the whole environment's tools (and without `--role`, every role's skills), so a shared target starts before its agent or role is known. The placement table runs `setup` as an agent command, so a remote surface never forwards it. `--skills-dir` is for Air only.
- **`setup.sh`.** `factory init` writes the team's one setup entry point beside `factory.yaml`. Run as `FACTORY_ENV=E ./setup.sh [COMMAND...]` on a target with no factory installed, it downloads the pinned `factory-<os>-<arch>` release asset, verifies it against its `.sha256` sidecar, caches it under `${XDG_CACHE_HOME:-$HOME/.cache}/factory/engine/<version>/<os>-<arch>/` (re-verified on every run), runs `factory setup` with `--root` under the same cache, and prints the engine and tool bin directories or runs COMMAND with them first on `PATH`. `FACTORY_OFFLINE=1` fails instead of downloading, `FACTORY_SKILLS_DIR` adds `--skills-dir`, and `FACTORY_RELEASE_URL` replaces the download root. A corrupt asset, an unsupported platform or a tool missing offline fails before COMMAND runs. It writes nothing into a checkout.
- **Loud dirty tree.** `factory doctor` reports a dirty definition checkout as a `warn` finding. A `script` tool is a smoke test with a global `.ready` marker, so it measures the first run's workspace only; a check that must gate every run belongs in the workflow, not in a tool.
- **Download hosts.** One `runtimekit` function lists the hosts of the tool downloads, for the Air and sandbox allowlists.

### D5. One preflight before every container agent

`common.Containers.Preflight(ctx, ws, cmd)` runs in the target in three steps:

1. `factory setup` for the run's tools under `/opt/factory/tools`. It does nothing when every marker exists, for example when the image already holds the tools. Under `network.mode: none` with a missing tool, it fails with a message that names the tool. It needs the engine binary and the definition, so a target with neither skips it and the image must carry the tools.
2. The environment's setup script, when the environment declares one, with the run's secrets in its environment. It needs only the definition, not the engine binary, so a target that does not mount the definition fails the run instead of starting without the script.
3. `command -v <cmd.Binary>`. A miss fails the run with the binary, the image and the executor in the message.

Each executor's `Start` calls `Preflight` after the container is ready and the checkout is done. The pod executor calls it before it applies the NetworkPolicy. There is no `setup: auto|always|baked` key.

### D6. Warm-up is a script that runs after checkout

- **Script path.** `environments.<env>.setup` is a path to a script, relative to the definition dir, resolved like `tools.<name>.script`. Inline shell is refused at load.
- **Purpose.** It is for dependency warm-up inside `/workspace`, such as `go mod download` or `uv sync`. CLIs belong in `tools`.
- **When it runs.** It runs after checkout on every container executor, with the run's secrets in its environment on every one of them: a private module, a private index or `GH_TOKEN` works the same in the preflight as in the sandbox template bake and a host checkout. Sandbox env templates keep baking it with the repos present, and the template hash covers the script's content.
- **Working directory.** The workspace root: `/workspace` in a container checkout, the host worktree in a host checkout. The container preflight runs it in a subshell, so the agent's own working directory is unchanged.
- **Commands that stay argv.** The `command` harness `binary` and `args`, MCP `command` and `args`, and the `exec` notification channel's `command` and `args` each name a program, not a shell line.
- **Migration.** Every definition with inline `setup:` must move it into a script. AGENTS.md rule 7 allows no compatibility layer.

### D7. Images carry tools only

- **Image contents.** The builder in `plugins/executors/common` turns the executor's base (`image` or `dockerfile`) plus the environment's tool union (`defaults.tools`, `environments.<env>.tools` and the tools of every agent that runs in the environment) into an image tagged `factory-<factory>-<env>:<hash>`. The hash covers the base reference or the build context, and the tool specs. The Dockerfile installs that union with `factory setup` and no `--agent`, so the tag and the build secrets cover exactly what the image holds.
- **What stays out.** The image holds no engine binary, definition or warm-up script, because those are mounted or run per run.
- **Dockerfile.** The builder generates it, and it contains no shell from YAML. It copies a `linux/<arch>` `factory` into the build context only to run `factory setup --root /opt/factory/tools`.
- **Build secrets.** Secrets that a `script` tool needs are passed as build secrets and never land in a layer.
- **Publish adapters.**

  | Executor | Publish |
  |---|---|
  | `docker` | the local daemon |
  | `docker-sandbox` | `docker image save`, then `sbx template load`; env templates layer on top |
  | `pod` | `factory deploy` builds and pushes to the pod executor's `registry:`, and writes an env-to-tag map into the definition ConfigMap |

  `plugins/kubekit` owns the map's key and format, and the pod executor reads it. The orchestrator never builds images. A local surface with a pod executor has no deploy step, so it relies on `Preflight`.

### D8. Task pods under a capacity limit

- **Waiting and failing.** The pod adapter classifies what it sees:

  | Pod state | Action |
  |---|---|
  | Quota rejection at create, Pending, Unschedulable, SchedulingGated | Wait, up to `queue_timeout` (default 1h, replaces `ready_timeout`) |
  | ErrImagePull, ImagePullBackOff, InvalidImageName, CreateContainerConfigError, CrashLoopBackOff | Fail at once, with the reason and message |

- **Evicting idle pods.** After `evict_after` (default 30s) of waiting, the pod adapter calls `common.Containers.EvictIdle`. It deletes idle reused task pods, oldest first, with the guards `PruneIdle` uses: never an active run, and never a pod whose workspace has unpushed commits. Evicting a pod of an active task also drops the agent session that the task could have resumed. The log names every evicted pod.
- **Timeouts and slots.** Queue time must not count against `run_timeout_minutes`, which today wraps `Start`. It must also not trip a working stage's timeout (`core/reconcile.go`), which fires `run.lost` while the pod waits. A queued run holds a `max_parallel` slot. The task that implements D8 settles how queue time is excluded and writes it into `doc_pod.md`.
- **Kueue.** Kueue is optional. It is enabled with the `kueue.x-k8s.io/queue-name` label in `pod_template`. The executor does not switch to Jobs.

### D9. Air parity

- `FACTORY_ENV` is added to every Air env-config.
- Under `allowlist`, the tool and engine download hosts from D4 are added to `allowedDomains`.
- `factory init` scaffolds `.air/cloud/startup.sh` for Air, and `factory doctor` checks that it exists and is executable.
- The script runs the team's `setup.sh` with `FACTORY_SKILLS_DIR="$HOME/.agents/skills"`, writes the bin directories it prints into `~/.config/factory/env.sh`, and links their binaries into `$HOME/.jbcontext/bin` so a non-interactive agent command finds them.
- Air clones only the environment's primary repository, so an environment with additional repos is rejected at validate and deploy.

## Order

| Task | Decisions | Depends on |
|---|---|---|
| A | D1 | |
| B | D2, docker and sandbox, worktree | A, for the release download only |
| C | D2, pod | |
| D | D3, D4 | |
| E | D5 | B, C, D |
| F | D6 | E |
| G | D7, builder with docker and sandbox | D, E |
| H | D7, pod | C, G |
| I | D8 | |
| J | D9 | A, D |

## Non-goals

- Building images inside the cluster.
- Running pod agents as Jobs.
- Requiring Kueue.
- A `sha256` map for the engine in `factory.yaml`.
- Agent login, which stays a Secret or `auth_files`.
- A boot step injected into Air prompts.

## Rollout status (2026-12-14)

- Single team setup entry point (`setup.sh` beside `factory.yaml`) shipped for worktree, Docker, Docker Sandbox, Kubernetes pod, and Air (`.air/cloud/startup.sh` delegates to `setup.sh`).
- Checked-in skills resolve in place with `sha256` verification; source skills cache outside repositories; no project checkout receives `.factory/`, skills, or `run-context.json`.
- Runtime access (`tools`, `mcps`, `env`) lives on `agents`, `environments`, and `defaults`; roles carry only identity and guidance.
- Every run exports `FACTORY_*` env vars and reports transitions synchronously via `factory outcome <name> [flags]`. On a node that publishes, the command first pushes the commits with the git access of the agent (`GH_TOKEN` or `GITHUB_TOKEN` in a container, the host's git configuration in a worktree; declare `SSH_AUTH_SOCK` in the agent's `env` to use an SSH agent). Without access it fails and applies nothing. In a container, a sandbox or a pod the orchestrator applies the rest, so an agent there needs no tracker token, and it also pushes a `checkout: host` worktree, so that agent needs no git access either.
- Crash and host-sleep recovery is stateless (dead runs are marked `lost`, workspaces cleaned, and reconcile restarts from tracker state); `journal: none` is supported alongside `journal: sqlite` on `local`.
- Operator action remaining: publish a tagged engine release (`v*`) to pin `engine:` in `factory/factory.yaml`, and verify `#30` against a local registry on kind via `scripts/k8s-smoke.sh`.

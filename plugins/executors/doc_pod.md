# pod executor

Runs the agent in a Kubernetes pod, one pod per run or, with `reuse`, one per task.
Repositories are cloned into an `emptyDir` at `/workspace` inside the pod, as `docker` does with `checkout: container`.
The orchestrator talks to the cluster through the `kubectl` CLI, so any kubeconfig works.

## Config options

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `type` | string | yes | | Must be `pod`. |
| `namespace` | string | no | kubeconfig default | Namespace of the pods. Inside a cluster it must be empty or the orchestrator's namespace, or the pods get no definition mount. |
| `context` | string | no | current context | kubeconfig context. Leave empty in a cluster. |
| `image` | string | one of `image`, `pod_template` | | Agent image. Overrides the image of the agent container in the template. |
| `registry` | string | no | | Registry that the `kubernetes` surface's `deploy` pushes per-environment tool images to; see Tool images. Requires `image`, the base they build from. |
| `pod_template` | string | no | | Path to a v1 `Pod` or `PodTemplate` YAML, relative to the definition directory. |
| `container` | string | no | `agent` | Name of the agent container in the template. |
| `isolation` | string | no | `container` | `container`, or `microvm` which needs `spec.runtimeClassName` in the template. |
| `factory_image` | string | no | `$FACTORY_IMAGE` | Legacy fallback when the definition has no `setup.sh`: adds an init container from this image that copies `/usr/local/bin/factory` to `/opt/factory/bin`, put first on the agent's `PATH`. Omitted when `setup.sh` is staged in the definition. |
| `queue_timeout` | int (seconds) | no | `3600` | How long `Start` waits for capacity: a create the namespace `ResourceQuota` rejects, or a pod that is Pending, Unschedulable, or held by a scheduling gate. |
| `evict_after` | int (seconds) | no | `30` | After this long of waiting for capacity, the executor deletes idle reused task pods. |
| `resources` | `{requests, limits}` | no | none | Default Kubernetes container `resources` (`requests`/`limits` maps of quantities such as `cpu`, `memory`, `ephemeral-storage`) overlaid onto the agent container when the environment's resource profile sets no `pod` binding. |
| `checkout` | string | no | `container` | Only `container` is supported; `host` is refused. |
| `reuse` | bool | no | `false` | One pod per task across runs, until `ReleaseTask`. |
| `reuse_ttl` | duration | no | none | Requires `reuse: true`. Deletes reused pods idle longer than this. |
| `timeout` | int (seconds) | no | none | Stops the agent after this many seconds. The run fails. |
| `env` | list of string | no | | `NAME` copies the host value. `NAME=value` sets a literal value. |
| `secrets` | map NAME to host variable | no | | Written to a 0600 file inside the pod and sourced by the agent. Never on a command line. |
| `network_enforced` | bool | no | `false` | Your acknowledgement that the cluster's CNI enforces `NetworkPolicy`. The executor cannot check it. Without it `network.mode` `none` and `allowlist` are refused. |
| `network.mode` | string | no | open | `open` adds no policy. `none` and `allowlist` need `network_enforced: true`; see Network policy. `environments.<name>.network` wins over this key. |
| `network.allow` | list of string | no | | With `allowlist`: `CIDR`, `CIDR:port` (TCP), `[IPv6CIDR]:port`, or `kube-dns`. Host names are refused. |

## Waiting for capacity

A namespace of task pods is finite. The executor classifies what `Start` sees:

| Pod state | Action |
| --- | --- |
| `exceeded quota` at create, `Pending`, `Unschedulable`, `SchedulingGated` | Wait, retrying the create, until `queue_timeout`. |
| `ErrImagePull`, `ImagePullBackOff`, `InvalidImageName`, `CreateContainerConfigError`, `CrashLoopBackOff` | Fail at once, with the reason and message. |
| phase `Failed` or `Succeeded` before Ready | Fail at once. |

After `evict_after` of waiting, the executor calls `common.Containers.EvictIdle`: it deletes idle reused task pods, oldest first, and logs each pod it deleted.
It never deletes a pod with an active run, and never one whose `/workspace` holds an unpushed commit; a pod whose workspace cannot be inspected keeps its work.

Queue time is not agent time:
- `settings.limits.run_timeout_minutes` starts when the executor has started the run, so the wait for capacity, an image build and the checkout do not consume it. `queue_timeout` bounds the wait itself.
- The working stage's `timeout` cannot fire during the wait: the drive holds the run and the task lock, and it only probes the stage when no run of the drive is active. A run that already used more than the stage timeout therefore still reports its outcome first, and only a later probe can call `run.lost`.
- A queued run holds its `max_parallel` slot: the semaphore is taken before `Start`, and the wait happens inside it. Take `queue_timeout < stage timeout` (or raise the stage timeout) if you want the stage to outlast the queue.
- A `run.cancel` that arrives while the pod waits for capacity takes effect when `Start` returns, so the run keeps its slot until then. Shorten `queue_timeout` for work you often cancel.

## Kueue and other queues

Kueue is optional. Enabling it means one label in `pod_template`:

```yaml
metadata:
  labels:
    kueue.x-k8s.io/queue-name: factory-agents
```

The pods stay bare pods, not Jobs: the executor keeps its own create/exec/delete lifecycle, and Kueue admits a pod as it does any other workload. `queue_timeout` covers the admission wait, and `SchedulingGated` is one of the waiting states above.

## Pod template

The executor owns these fields and refuses a template that sets them: `metadata.name`, any `factory.*` label or annotation, the agent container's `command` and `args`, the `workspace` volume and its `/workspace` mount, the `factory-state` volume (see below), and the `definition` volume and its `/etc/factory/definition` mount (see Definition).
Everything else passes through: resources, `nodeSelector`, `tolerations`, volumes, sidecars, `envFrom` secrets, `runtimeClassName`, `serviceAccountName`, `imagePullSecrets`.
Sidecars may mount the `workspace` volume.
The executor sets `automountServiceAccountToken: false` and `restartPolicy: Never` unless the template sets them.

## Per-environment pod template

`environments.<name>.pod.template` is a path, relative to the definition directory, to a `Pod` or `PodTemplate` YAML.
For runs in that environment it replaces the executor's `pod_template`, with the same refusals. `image` and the other executor keys still apply.

```yaml
environments:
  heavy:
    pod:
      template: pods/heavy.yaml
```

## Resources

Declare named compute tiers under top-level `resources:` with a `pod:` binding (`requests` and/or `limits` maps of Kubernetes quantities), and assign them via `defaults.resources` or `environments.<name>.resources`:

```yaml
resources:
  small:
    pod:
      requests: { cpu: "1", memory: "2Gi" }
      limits:   { cpu: "2", memory: "4Gi" }
  heavy:
    pod:
      requests: { cpu: "4", memory: "16Gi", ephemeral-storage: "40Gi" }
      limits:   { cpu: "8", memory: "16Gi", ephemeral-storage: "60Gi" }
defaults:
  resources: small
environments:
  heavy:
    resources: heavy
```

Resolution order for the agent container is `resources.<profile>.pod` → `executors.<name>.resources` → `pod_template` container `resources`. Configured keys overlay onto the agent container without disturbing other keys on a shared `pod_template` (such as extended GPU resources or sidecar limits).

## Network policy

With `network_enforced: true`, a run whose effective network mode (the environment's, else the executor's) is `none` or `allowlist` gets a `NetworkPolicy` named like its pod. It selects the pod by `factory.run`, or by `factory.task` for a reused pod, and always denies all ingress.
- `none` denies all egress.
- `allowlist` allows egress only to the listed CIDRs, on any port or on the one port after the CIDR. DNS is allowed to the cluster's kube-dns pods (`kube-system`, `k8s-app=kube-dns`, port 53) only when the list contains `kube-dns`; without it the agent cannot resolve names. Host names in `allow` are refused at config load: a `NetworkPolicy` matches IPs. Use Cilium FQDN policies (`CiliumNetworkPolicy` `toFQDNs`) outside this executor for that.
- The policy is applied after the checkout and before the agent starts, because the clone runs inside the pod and needs the git host. A pushed branch needs egress too, so `none` agents cannot push from the pod: `PushBranch` runs `git push` in the pod.
- Start then waits 3 seconds, because CNIs program a new policy a moment after the API accepts it. A first policy on an idle kind node lagged once. This is not a proof of enforcement.
- The policy is deleted with the pod at `Teardown`, `ReleaseTask` and `PruneIdle` (`kubectl delete --ignore-not-found`). A reused pod keeps its policy between runs; a run that re-fetches deletes it first and applies it again after. A policy left by a crashed orchestrator carries the label `factory.name=<executor>`.
- `Caps().NetworkPolicy` is true only with `network_enforced`.

## Tools and the agent CLI

After the checkout and before the `NetworkPolicy`, the run prepares its tools inside the existing
agent container:

- When the mounted definition includes `setup.sh`, the pod runs `setup.sh` directly in the agent
  container (with `FACTORY_ENV`, `FACTORY_SKILLS_DIR=""`, `FACTORY_OFFLINE=1` under
  `network.mode: none`, and a writable cache under the run's state `emptyDir` whose `tools` entry
  links to `/opt/factory/tools`). Every bin directory `setup.sh` prints (the pinned `factory`
  binary and the environment's tools) goes first on the agent's `PATH`, and the `factory-bin` init
  container is omitted.
- Without `setup.sh`, the run falls back to `factory setup --env <env> --agent <agent> --root /opt/factory/tools`
  using the `factory_image` init container when set. The command does nothing when the tools are
  already there, so a reused pod skips it at once.

After tool setup, the pod runs the environment's `setup` script from the definition ConfigMap, with
`/workspace` as its working directory, and only then checks that the agent CLI is on `PATH`: a miss
fails with the binary, the image and the executor. Because setup runs before the policy, an
`allowlist` run installs its tools with the pod's default egress.

The tools root is an `emptyDir` (volume `factory-tools`) mounted at `/opt/factory/tools`, so a
non-root agent image can have its tools installed; `/opt/factory` itself may belong to root. A tool
directory baked into the image at that path is hidden by the volume.

Outside the orchestrator's namespace there is no definition mount (and without `setup.sh` or
`factory_image` there is no `/opt/factory/bin/factory`), so the run skips the install, logs it
once, and still checks the agent CLI: such a pod relies on its image carrying the tools.

## Tool images

With `registry` set, on the `kubernetes` surface, `factory deploy` builds and pushes one image per
environment with tools, `<registry>/factory-<factory>-<env>:<hash>`, and writes an
environment-to-image map into the definition ConfigMap. A run in such an environment uses that image
instead of `image`, with no `factory-tools` volume over the tools it carries; the preflight then
finds every tool installed. A run whose environment has tools but no entry in the map fails with
`run factory deploy`. On the `local` surface there is no deploy step and no ConfigMap, so the pod
keeps `image` and installs its tools in the preflight.

## Definition

In the orchestrator pod (`POD_NAMESPACE` set) the agent pod mounts the factory's definition ConfigMap read-only at `/etc/factory/definition`, the path the orchestrator uses, so `FACTORY_DIR` names the same files. The ConfigMap lives in the orchestrator's namespace, so this happens only when the executor's `namespace` is empty (the pod's own namespace) or equals `POD_NAMESPACE`; otherwise, and outside a cluster, the pod mounts nothing and the executor logs once that `FACTORY_DIR` is unavailable in pods.

## Environment

- The agent gets no variable except those from `env`, `secrets`, the template, and the harness env (`FACTORY_*`, git identity, `defaults.env`, `environments.<env>.env`, `agents.<name>.env`).
- The run's config and skills dirs are copied into the pod at the same absolute paths as on the orchestrator. The executor mounts an `emptyDir` (volume `factory-state`) at the orchestrator's state directory in the agent container, so a non-root agent image can create them; the orchestrator's PVC and journal are never mounted in agent pods.
- `factory outcome`, `factory do` and `factory ask` reach the orchestrator through a socket in the pod (`FACTORY_REPORT_SOCKET`, `FACTORY_ASK_SOCKET`) that one `kubectl exec` stream of `factory relay` carries. The orchestrator applies the effects, for the task and the node of the run only, so the agent needs neither the tracker nor its token, also with `network.mode: none`. When the stream drops, the command waits up to 30 seconds for the next one; a report that was on its way then fails, and the agent reports again.
- The agent runs detached with its output in `<config>/agent.log` and its exit code in `<config>/exit`. A dropped `kubectl` stream does not stop it; the orchestrator reconnects from the last byte it read.

## Idle pods under pressure

`reuse` keeps one pod per task, which is what makes a task wait for review without paying a clone again. Under a namespace quota those idle pods are capacity.
`EvictIdle` is the pressure valve: called by `Start` after `evict_after` of waiting, it removes idle task pods so the waiting run can be admitted. A pod with unpushed commits stays: its checkout is the only copy of that work. Pruning by age stays with `reuse_ttl` (`PruneIdle`).

## Prerequisites

- `kubectl` on `PATH` with rights to create, delete and exec into pods in the namespace.
- An image with `sh`, `tar`, `git` and, unless the run installs it, the agent CLI.

## Caveats

- Pods are named `factory-<executor>-<run>` and labelled `factory.name` and `factory.run`; reused pods also carry `factory.task`. Names over 63 characters get a hash suffix. Two factories that share a namespace need different executor names.
- `StopTask` only marks a reused pod idle. It keeps its checkout until `ReleaseTask`, `reuse_ttl`, or a capacity wait that evicts it.
- An orchestrator restart does not reattach to a running agent; the run is lost and retried. The old agent is stopped first, also in a pod that `reuse` keeps.

## Example

```yaml factory
name: demo
surface: dev
surfaces:
  dev:
    type: local
    executor: agents
executors:
  agents:
    type: pod
    namespace: factory-agents
    image: ghcr.io/example/agent:latest
    timeout: 3600
    secrets:
      ANTHROPIC_API_KEY: ANTHROPIC_API_KEY
```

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
| `pod_template` | string | no | | Path to a v1 `Pod` or `PodTemplate` YAML, relative to the definition directory. |
| `container` | string | no | `agent` | Name of the agent container in the template. |
| `isolation` | string | no | `container` | `container`, or `microvm` which needs `spec.runtimeClassName` in the template. |
| `factory_image` | string | no | `$FACTORY_IMAGE` | Adds an init container from this image that copies `/usr/local/bin/factory` to `/opt/factory/bin`, put first on the agent's `PATH`. In the `kubernetes` surface's orchestrator pod `$FACTORY_IMAGE` is the orchestrator image, so agent pods get the matching `factory` binary. |
| `ready_timeout` | int (seconds) | no | `300` | How long to wait for the pod to become Ready, image pull included. |
| `checkout` | string | no | `container` | Only `container` is supported; `host` is refused. |
| `reuse` | bool | no | `false` | One pod per task across runs, until `ReleaseTask`. |
| `reuse_ttl` | duration | no | none | Requires `reuse: true`. Deletes reused pods idle longer than this. |
| `timeout` | int (seconds) | no | none | Stops the agent after this many seconds. The run fails. |
| `env` | list of string | no | | `NAME` copies the host value. `NAME=value` sets a literal value. |
| `secrets` | map NAME to host variable | no | | Written to a 0600 file inside the pod and sourced by the agent. Never on a command line. |
| `network_enforced` | bool | no | `false` | Your acknowledgement that the cluster's CNI enforces `NetworkPolicy`. The executor cannot check it. Without it `network.mode` `none` and `allowlist` are refused. |
| `network.mode` | string | no | open | `open` adds no policy. `none` and `allowlist` need `network_enforced: true`; see Network policy. `environments.<name>.network` wins over this key. |
| `network.allow` | list of string | no | | With `allowlist`: `CIDR`, `CIDR:port` (TCP), `[IPv6CIDR]:port`, or `kube-dns`. Host names are refused. |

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

## Network policy

With `network_enforced: true`, a run whose effective network mode (the environment's, else the executor's) is `none` or `allowlist` gets a `NetworkPolicy` named like its pod. It selects the pod by `factory.run`, or by `factory.task` for a reused pod, and always denies all ingress.
- `none` denies all egress.
- `allowlist` allows egress only to the listed CIDRs, on any port or on the one port after the CIDR. DNS is allowed to the cluster's kube-dns pods (`kube-system`, `k8s-app=kube-dns`, port 53) only when the list contains `kube-dns`; without it the agent cannot resolve names. Host names in `allow` are refused at config load: a `NetworkPolicy` matches IPs. Use Cilium FQDN policies (`CiliumNetworkPolicy` `toFQDNs`) outside this executor for that.
- The policy is applied after the checkout and before the agent starts, because the clone runs inside the pod and needs the git host. A pushed branch needs egress too, so `none` agents cannot push from the pod: `PushBranch` runs `git push` in the pod.
- Start then waits 3 seconds, because CNIs program a new policy a moment after the API accepts it. A first policy on an idle kind node lagged once. This is not a proof of enforcement.
- The policy is deleted with the pod at `Teardown`, `ReleaseTask` and `PruneIdle` (`kubectl delete --ignore-not-found`). A reused pod keeps its policy between runs; a run that re-fetches deletes it first and applies it again after. A policy left by a crashed orchestrator carries the label `factory.name=<executor>`.
- `Caps().NetworkPolicy` is true only with `network_enforced`.

## Definition

In the orchestrator pod (`POD_NAMESPACE` set) the agent pod mounts the factory's definition ConfigMap read-only at `/etc/factory/definition`, the path the orchestrator uses, so `FACTORY_DIR` names the same files. The ConfigMap lives in the orchestrator's namespace, so this happens only when the executor's `namespace` is empty (the pod's own namespace) or equals `POD_NAMESPACE`; otherwise, and outside a cluster, the pod mounts nothing and the executor logs once that `FACTORY_DIR` is unavailable in pods.

## Environment

- The agent gets no variable except those from `env`, `secrets`, the template, and the harness env (`FACTORY_*`, git identity, `defaults.env`, `roles.<name>.env`).
- The run's config, skills and out dirs are copied into the pod at the same absolute paths as on the orchestrator. The executor mounts an `emptyDir` (volume `factory-state`) at the orchestrator's state directory in the agent container, so a non-root agent image can create them.
- The agent runs detached with its output in `<out>/agent.log` and its exit code in `<out>/exit`. A dropped `kubectl` stream does not stop it; the orchestrator reconnects from the last byte it read.

## Prerequisites

- `kubectl` on `PATH` with rights to create, delete and exec into pods in the namespace.
- An image with `sh`, `tar`, `git` and the agent CLI.

## Caveats

- Pods are named `factory-<executor>-<run>` and labelled `factory.name` and `factory.run`; reused pods also carry `factory.task`. Names over 63 characters get a hash suffix. Two factories that share a namespace need different executor names.
- `StopTask` only marks a reused pod idle. It keeps its checkout until `ReleaseTask` or `reuse_ttl`.
- An orchestrator restart does not reattach to a running agent; the run is lost and retried.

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

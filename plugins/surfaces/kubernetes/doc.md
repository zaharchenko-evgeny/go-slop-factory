# kubernetes surface

Runs the factory in a Kubernetes cluster, on its own, the way `air` does.
`factory deploy` puts the orchestrator in the cluster as a one-replica StatefulSet.
It runs the same loop as `local`, with the same delivery guarantee, and starts every agent run as a pod through the `pod` executor.
You manage it from a laptop with `kubectl` access only: no client library, no operator.

## What `deploy` creates

All objects carry `app.kubernetes.io/part-of=<factory>` and `app.kubernetes.io/managed-by=go-slop-factory`.

| Object | Name | Purpose |
| --- | --- | --- |
| ServiceAccount, Role, RoleBinding | `factory-<factory>` | Pods, `pods/exec`, `pods/log` and NetworkPolicies in the namespace: what the `pod` executor needs. |
| ConfigMap | `factory-<factory>-definition` | The definition directory, mounted read-only at `/etc/factory/definition` in the orchestrator pod and in every agent pod it starts in its own namespace. |
| StatefulSet | `factory-<factory>` | One pod, `replicas` 0 or 1 only. A volume claim `state` holds `/var/lib/factory`. |
| Service, Ingress | `factory-<factory>` | Only when `webhooks` is set. |
| your `manifests` | | Applied as they are, plus the two labels. |

The namespace is created when it is missing and is never deleted.
The pod template carries a hash of the definition as an annotation, so `deploy` after a definition change rolls the pod; active runs stop on SIGTERM first, and the new pod marks them lost and starts them again. The ConfigMap also names the commit, so run records, `trace` and `status` show the version. `deploy` fails while a stage that the new definition lacks still has tasks. To deploy after every merge, see [docs/versions.md](../../../docs/versions.md).
`deploy` never changes the replica count: a new factory is deployed with 0 replicas, `start` scales it to 1.

## Tool images

When the surface's `pod` executor sets `registry`, `deploy` publishes one image per environment that has tools: the executor's `image` plus the environment's tool union, tagged `factory-<factory>-<env>:<hash>`. `deploy --plan` lists each one as an `Image` item. `deploy` builds it with the local `docker`, pushes it to `<registry>/factory-<factory>-<env>:<hash>`, and only then writes the environment-to-image map into the definition ConfigMap (key `.factory-images.json`), where the executor reads it. An image the deployed ConfigMap already names is neither built nor pushed. The orchestrator never builds images. The build needs a `linux` engine binary (`engine.version` or `FACTORY_LINUX_BIN`) for the host's architecture, and `docker` logged in to the registry.

## Config options (`surfaces.<name>`)

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `type` | string | yes | | Must be `kubernetes`. |
| `image` | string | no | the pinned engine's release image | Orchestrator image: the `factory` binary with `sh`, `git` and `kubectl`. Build it from the `Dockerfile` in this repository, or set `engine.version` in `factory.yaml` to default to `ghcr.io/<engine repo owner>/factory:<engine.version>`; the owner is `engine.repo`'s, `zaharchenko-evgeny` unless set. |
| `context` | string | no | current kubectl context | kubeconfig context for `deploy`, `start`, `stop`, `status` and `undeploy`. Set it: a wrong current context deploys to the wrong cluster. |
| `namespace` | string | no | `default` | Namespace of the orchestrator and, by default, of the agent pods. |
| `storage.size` | quantity | no | `1Gi` | Size of the state PVC (journal, run dirs, logs, a sqlite or markdown tracker). |
| `storage.class` | string | no | cluster default | StorageClass of the PVC. |
| `resources` | `{requests, limits}` | no | none | Kubernetes `resources` (`requests`/`limits` maps of quantities) for the orchestrator `factory` container. |
| `grace_period` | duration | no | `10m` | `terminationGracePeriodSeconds`: how long the loop has to stop runs after SIGTERM. |
| `env_from` | list of string | no | | Secrets injected with `envFrom`: tracker, VCS and model tokens. The daemon never depends on a laptop shell. |
| `manifests` | list of string | no | | Kustomize directories in the definition directory, for shared services such as a model server. Applied with `kubectl kustomize`; `undeploy` deletes what carries the factory's labels, so keep them namespaced. |
| `webhooks.service` | bool | no | `false` | Adds a Service for the webhook event source and sets its `listen_addr` to `0.0.0.0:8080`, unless `extra.listen_addr` sets a port. |
| `webhooks.ingress.host` | string | no | | Adds an Ingress for this host; implies `webhooks.service`. |
| `executor` | string | yes | | Key in `executors`. Use a `pod` executor with an image or a `pod_template`. |
| `harness`, `max_parallel`, `poll_interval`, `reconcile_interval`, `extra` | | no | | The same as on the `local` surface. |
| `journal` | string | no | `sqlite` | Journal plugin. The journal lives on the PVC. A journal that is not durable fails. |

An unknown key fails. `worktree_root` is not read.

## Commands

| Command | What it does |
| --- | --- |
| `deploy [--plan]` | Renders the manifests and shows `kubectl diff --server-side`. Without `--plan` it applies them. A definition above 1 MiB fails: ConfigMaps cannot hold more, and so does a symlink that points outside the definition directory: only files inside it are shipped. |
| `start` | Scales the StatefulSet to 1 and waits for the rollout. The pod ensures the tracker stages, then runs the loop. |
| `start --foreground` | Runs the loop in this process. Only the orchestrator pod does it (`POD_NAME` must be `factory-<factory>-0`); anywhere else it fails, so a laptop never runs a second driver. |
| `stop [--now]` | Scales to 0. `--now` also force-deletes the pod. |
| `status` | StatefulSet state, the image, the deployed and local definition hashes, and when the pod is ready its own `status` (active runs). |
| `undeploy [--purge]` | Deletes everything labelled with the factory. The PVC, and with it the journal, stays unless `--purge`. |

## Commands that read the state

The journal, task locks and executor live on the PVC, in the orchestrator pod. The CLI therefore runs every state command there, with `kubectl exec -i` into `factory-<factory>-0` against the deployed definition, and streams its output and exit code back: `task *`, `run`, `tick`, `reconcile`, `halt`, `resume`, `outcome` outside an agent run, `replay`, `analyze`, `logs` and `tui`.
Laptop files named by `--body @file`, `--prompt @file`, `--batch file` and the `outcome` payload flags are read on the laptop and sent through stdin.
Run these with `factory --surface <name> ...` as for any other surface; the factory must be started, or the command fails and says to run `factory start`.

- `status`, `overview` and `watch` stay on the laptop and merge the StatefulSet with the pod's own `status` and `task list`.
- `ui` runs `kubectl port-forward` to the `ui` container of the pod and prints the local URL (`--addr`, default `127.0.0.1:8765`). That container mounts the state volume read-only; `ui --export` is forwarded.
- `task open` and `task handback` are refused: they would lease a checkout on the laptop, which the pod never sees. Use `task followup` and `task exec`, which run in the pod executor.
- `describe --json` reports `capabilities.remote: true`.

## Environment in the pod

- `FACTORY_STATE=/var/lib/factory`: each factory keeps its state in `/var/lib/factory/<factory>/` on the PVC.
- `POD_NAME`, `POD_NAMESPACE`: from the downward API.
- `FACTORY_IMAGE`: the orchestrator image. The `pod` executor uses it as its default `factory_image`, so agent pods get the matching `factory` binary.
- The container runs as uid 10001 with `fsGroup` 10001, which the supplied image expects.

## Liveness

The loop touches `<state>/heartbeat` at the start and end of every pass. The liveness probe fails when the file is older than three poll intervals, at least two minutes, and the kubelet restarts the pod. The daemon logs to stdout: `kubectl logs`.

## Caveats

- A fresh agent pod has no settings of the agent CLIs, and Claude Code then refuses most commands because nobody can approve them. Ship the settings with the definition, as [docs/kubernetes](../../../docs/kubernetes) does.
- The orchestrator needs `pods/exec` in its namespace. Run agents in a dedicated namespace. Anyone who can exec into the orchestrator pod can read every token it holds.
- A `sqlite` or `markdown` tracker lives on the PVC, where agent pods cannot read it, so `factory ask --wait` fails in agent pods. `plan` warns about it.
- The definition mount is read-only. Nothing may write into the definition directory.
- Changing `storage.size` of an existing factory is refused by Kubernetes: StatefulSet volume claim templates are immutable.
- `undeploy` also deletes agent pods and their NetworkPolicies that an interrupted run left behind, because the `pod` executor labels them `app.kubernetes.io/part-of=<factory>`. It cleans the surface's namespace only: when the executor's `namespace` differs, delete the leftovers there yourself with `kubectl -n <namespace> delete pods,networkpolicies -l app.kubernetes.io/part-of=<factory>`.
- An orchestrator restart does not reattach to a running agent pod; the run is recovered as lost and retried.

## Example

```yaml factory
name: demo
surface: cluster
surfaces:
  cluster:
    type: kubernetes
    context: prod-eu
    namespace: factory
    image: ghcr.io/example/factory:v1
    storage:
      size: 10Gi
    executor: agents
    max_parallel: 4
    poll_interval: 1m
    grace_period: 10m
    env_from: [factory-tokens]
    webhooks:
      service: true
executors:
  agents:
    type: pod
    image: ghcr.io/example/agent:latest
```

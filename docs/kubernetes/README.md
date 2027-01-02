# A factory in Kubernetes

Three agents, each in its own pod: one works on a model in the cluster, one with an API key, one on a subscription.

| Directory | Holds | Who applies it |
| --- | --- | --- |
| [`factory/`](factory) | Roles, process, agents | `factory deploy` |
| [`cluster/`](cluster) | The model server | you, with `kubectl` or your GitOps tool |
| [`deploy.yml`](deploy.yml) | The GitHub workflow that deploys after a merge | you copy it to your repository |

The factory knows two things about the cluster: the name of a Secret and the address of a model.

## Start

1. Write the keys to a file `keys.env` outside git and create the Secret from it.

   ```
   # tracker, clone and push
   GH_TOKEN=...
   # clone only, for the roles that read
   GITHUB_TOKEN=...
   ANTHROPIC_API_KEY=...
   CODEX_ACCESS_TOKEN=...
   # any string; the model server gets the same one
   LLM_KEY=...
   ```

   ```sh
   kubectl create namespace factory
   kubectl -n factory create secret generic factory-keys --from-env-file=keys.env
   ```

2. Start the model. It needs a node with a GPU of about 48 GB; for another card, change `--model` and `--max-model-len`.

   ```sh
   kubectl create namespace models
   kubectl -n models create secret generic model-key --from-literal=LLM_KEY=...
   kubectl apply -f cluster/model.yaml
   ```

3. Start the factory. Set `surfaces.cluster.context` first, so it never goes to another cluster.

   ```sh
   factory -C factory deploy
   factory -C factory start
   factory -C factory task submit --stage scope --title "..." --body "..."
   ```

## Change it

Change the definition in a pull request. After the merge, [`deploy.yml`](deploy.yml) runs `factory deploy`, which replaces the
orchestrator when the definition changed. It needs a kubeconfig of an account with rights in this namespace only, in the
secret `KUBECONFIG` of the GitHub environment `factory`. Allow that environment only for `main`, so no pull request can read it.
For Air, use the same file with the secret `AIR_API_TOKEN` in place of the kubeconfig. How the work in
progress is treated: [docs/versions.md](../versions.md).

## Keys and subscriptions

The Secret goes to the orchestrator (`env_from`). An agent pod gets only the variables its agent names in `env`, so the
scout never sees the key of the developer. A missing `required` variable fails the run and says which one.

| CLI | API key | Subscription |
| --- | --- | --- |
| `claude` | `ANTHROPIC_API_KEY` | `CLAUDE_CODE_OAUTH_TOKEN`, made with `claude setup-token`, valid for a year |
| `codex` | `CODEX_API_KEY` | `CODEX_ACCESS_TOKEN`, made in the admin page of a ChatGPT Business or Enterprise workspace |
| `pi` | the variable that `apiKey` names in `home/pi-models.json` | only plans that give a key; a sign-in needs a browser |

- To move an agent from a key to a subscription, name the other variable in its `env`. Leave the key out: Claude Code
  prefers `ANTHROPIC_API_KEY` when both are set.
- A subscription has one limit for all pods, and it belongs to its owner. Read the terms of the provider before a team
  works on the plan of one person; for a team, take an API key.
- Do not put `~/.codex/auth.json` or `~/.pi/agent/auth.json` into a Secret. The CLI renews the token in that file, so pods that
  share a copy can log each other out. Run such an agent on a machine where you are signed in.
- After a change of the Secret, restart the orchestrator: `kubectl -n factory rollout restart statefulset/factory-cluster-example`.
- With Vault, let the External Secrets Operator write the same Secret. Nothing changes in the factory.

An agent can read the keys in its own pod. Give each key the least rights and a spending limit, and keep people who may not see
the keys from `kubectl exec` in this namespace.

## Settings of the CLIs

A fresh pod has none of the settings a laptop has. [`factory/home`](factory/home) holds them and
[`factory/setup-env.sh`](factory/setup-env.sh) puts them in place before the agent starts: what Claude Code and Codex may run, and where
`pi` finds the model. Use the DNS name of the Service (`qwen.models.svc`), because the IP of a pod changes at every restart.

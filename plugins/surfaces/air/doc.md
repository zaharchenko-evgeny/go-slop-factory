# air surface

Deploys the factory to JetBrains Air. It manages one env-config per environment, one automation per node and environment, one per webhook that a workflow rule listens to, and a scheduled reconcile automation.
Only Air resources named `<factory>/...` are managed. Air keeps the state.

## Config options (`surfaces.<name>`)

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `type` | string | yes | | Must be `air`. |
| `project_id` | string | no | | Air project for env-configs, automations and bots. Required when `bots` is set. |
| `reconcile_cron` | string | no | `*/15 * * * *` | Schedule expression for the generated reconcile automation. |
| `reconcile_env` | string | no | definition-repo env, else first env | Environment the generated reconcile automation runs on. |
| `heartbeat` | string | no | | Cron for the nodes that list `schedule.tick` in `on:` without a `schedule:` of their own. Each tick starts one Air session per such node, which costs agent time even when no task qualifies. Without it those nodes fail validation on Air. |
| `human_automations` | bool | no | false | When true, human nodes deploy as `HUMAN` Air automations. |
| `outbound_webhooks` | list | no | | Outbound webhook URLs attached to generated automations. |
| `environments` | map | no | | Per-environment Air env-config overrides (e.g. `agentImage`, `exposedPorts`). |
| `bots` | map | no | | Air bot definitions managed under this factory. |
| `journal` | string | no | `none` | Journal plugin. The surface stores nothing by default. |
| `extra.base_url` | string | no | `AIR_API_URL`, then `https://api.jetbrains.cloud` | Air API host. |
| `extra.token_env` | string | no | `AIR_API_TOKEN` | Variable with the unified token, used when a per-service token is unset. |
| `extra.backend_token_env` | string | no | `AIR_BACKEND_TOKEN` | Variable with the air-backend (env-configs) token. |
| `extra.automations_token_env` | string | no | `AIR_AUTOMATIONS_TOKEN` | Variable with the air-automations-backend token. |
| `extra.gateway_token_env` | string | no | `AIR_GATEWAY_TOKEN` | Variable with the air-automations-gateway token. |
| `extra.token_cmd` | string | no | `jcp-mcp-bridge token --env prod --audience {audience}` | Command that mints a token for one audience, run only when the service and unified variables are both unset. `{audience}` becomes the service name. Split on spaces: no shell, no quoting. `none` disables minting. |
| `extra.token_ttl` | string or 0 | no | `10m` | How long a minted token is cached per audience (Go duration). `0` (or `"0s"`) mints on every call. |
| `extra.gateway_invoke` | bool | no | false | Outside an Air session, `run.start` fires the node's automation through the gateway (Run Now). |

`executor`, `harness`, `max_parallel`, `poll_interval` and `worktree_root` are not read.

`resources.<profile>.air` sets the Air predefined instance type (`instanceTypeKey`) of any environment using that profile (`environments.<name>.resources`, else `defaults.resources`). `environments.<name>.vm` remains accepted as a legacy alias (cannot be combined with `environments.<name>.resources`). `surfaces.<name>.environments.<env>.instanceTypeKey` overrides it for one Air surface.

An MCP reaches Air automations through its `air` binding: `mcps.<name>.air.connector` is the slug of an Air connector. MCPs without it are not passed to Air. Automations take the harness from `agents.<name>.harness`, else `defaults.harness`.

A notification channel reaches Air only through its `air` binding (`notifications.channels.<name>.air`), regardless of channel name or `type`:
- `slack_channel_id` or `slack_user_id`: attaches an Air Slack snapshot notification to each deployed automation (`slack_channel_id` wins when both are set; at most one channel may set a Slack target).
- `outbound_webhook: true`: attaches the channel's `url` as an Air outbound webhook on each automation (requires `notifications.channels.<name>.url`).

## Environment

- Tokens, in order: the service variable (`AIR_BACKEND_TOKEN`, `AIR_AUTOMATIONS_TOKEN`, `AIR_GATEWAY_TOKEN`), the unified `AIR_API_TOKEN`, then `extra.token_cmd` run for that service's audience. The first two win for CI and unattended runs; the command covers a developer machine where each Air backend has its own short-lived OAuth token.
  - The default command is `jcp-mcp-bridge token --env prod --audience {audience}` (JetBrains Air: audiences `air-backend`, `air-automations-backend`, `air-automations-gateway`). It needs `JCP_MCP_CONFIG_DIR` (or the bridge's default config) and a prior browser login (`jcp-mcp-bridge login`). Set `extra.token_cmd: none` to disable it. To use a pilot bridge config, put the variables in the command: `token_cmd: env JCP_MCP_API_URL=... JCP_MCP_CLIENT_ID=... JCP_MCP_REDIRECT_PATH=... jcp-mcp-bridge token --env prod --audience {audience}`.
  - A minted token is cached per audience for `extra.token_ttl` on the surface, so one `deploy`, `status` or daemon process mints once per service, not once per request. Every new process mints again.
  - A command that fails or prints nothing fails the call with an error naming the service, both variables and the command's last stderr line (the bridge prints its `login` hint there); no request is sent. The command is killed after 30s.
- `AIR_API_URL` overrides the API host when `extra.base_url` is empty.
- `FACTORY_ENV` and `FACTORY_SURFACE` (plus `FACTORY_DIR=/workspaces/<def-repo>` when the environment checks out a project repo with the definition repo as an additional repository) are set on every env-config, overriding any `defaults.env`, environment, or agent values. The Air startup script and `factory` CLI read them directly.
- Under `network.mode: allowlist`, `allowedDomains` also allows the download hosts Air needs before the orchestrator exists: the pinned engine's release hosts (`github.com`, `release-assets.githubusercontent.com`) and the tool download hosts of the environment (`runtimekit.ListDownloadHosts` over `runtimekit.EnvTools`).
- The startup script is `.air/cloud/startup.sh` in the repository root: Air runs it from the root of each checkout, so a definition kept in a subdirectory scaffolds it one level up. `factory init --surface air` scaffolds it, and `factory doctor` reports it for the selected Air surface when it is missing or not executable. Air runs it after checkout; it calls the team's `setup.sh` beside `factory.yaml`, which installs the pinned engine and the environment's tools. No prompt carries a boot step. It links the engine and the tools into `$HOME/.jbcontext/bin`, which the agent's non-interactive PATH already holds, and keeps the interactive loader at `~/.config/factory/env.sh`.
- Air supports at most 1 writable repository per environment. Each env-config checks out the primary repository (and runs only its `.air/cloud/startup.sh`); additional read-only repositories (plus the factory definition repository on project environments) are attached to each automation via `additionalRepositories` and cloned into `/workspaces/<repo>`.
- `AIR_SESSION=1` or a set `AIR_EVENT_KIND` marks an Air session. There `run.start` is only acknowledged, because the session is the agent run.
- `AIR_EVENT_KIND` also limits the event probed in `run`.
- `AIR_GATEWAY_INVOKE=1` has the same effect as `extra.gateway_invoke: true`.
- Air uses its own GitHub authored git identity by default (`defaults.git` is not uploaded to Air env-configs, and host git config is never read). To override it on Air, declare `GIT_AUTHOR_NAME`, `GIT_AUTHOR_EMAIL`, `GIT_COMMITTER_NAME`, or `GIT_COMMITTER_EMAIL` explicitly under `defaults.env`, `environments.<env>.env`, or `agents.<name>.env`.
- A `defaults.env`, `environments.<env>.env`, or `agents.<name>.env` variable with `provided_by: surface` is never uploaded to an env-config unless it also sets `value:`, so Air's own injected variables such as the `jetbrains-air[bot]` `GH_TOKEN` survive a deploy.
- Any other declared variable or secret whose value is empty (no `value:` and unset in the deployer's shell) is created on Air with placeholder value `"unset"` (and its `description`) so operators see what to fill in. On later updates, a placeholder secret that already exists on Air is skipped so real values configured in Air are never overwritten.

## Caveats

- Air keeps no journal, so there is no delivery guarantee: a node whose trigger or session is lost is not started again. For a node that has to finish, list `schedule.tick` in its `on:` and set `heartbeat`.
- Run Now needs a deployed automation named `<factory>/<node>@<env>`.
- `run.cancel` always stops the Air run.
- An environment `network.mode` without an Air equivalent fails the deploy.
- A node with `harness: shell` is a session of the default agent (`defaults.harness`) that runs `factory script`. The command, not the agent, does the work and reports. `harness: command` is rejected.
- A webhook that a workflow rule listens to, such as a BPMN message start event, gets the automation `<factory>/webhook-<name>`. Its session hands the payload to `factory trigger <name> --local`. Call the webhook URL that Air shows for it.
- A node starts on Air only from an Air trigger: a tracker or VCS mapper's event trigger, the node's own `schedule:` or `webhook:`, an `after:` chain, or the `heartbeat` cron. A kind with none of these fails `validate` and `deploy` ("unsupported"). The reconcile automation does not start nodes: inside an Air session `run.start` is only acknowledged, and Air has no listing of active runs to avoid duplicates. It still applies rules, which have no `run.start`, to the kinds it probes ("bridged").
- A heartbeat session carries no task. Its prompt tells the agent to list the tasks with `factory tick --node <node> --env <env> --dry-run` and handle each one.
- A node prompt prefixes `factory` commands with only the per-node/per-task variables (`FACTORY_NODE`, `FACTORY_TASK`, and after `factory begin` `FACTORY_STAGE=<launch_stage>`), never `export`, so tasks of one heartbeat batch never share one (`FACTORY_SURFACE`, `FACTORY_ENV`, and `FACTORY_DIR` come from the env-config). A task that `factory begin` rejects (exit 10) is left unchanged, and once the task left its launch stage `factory outcome` and `factory do` change nothing and exit 10.
- A person's comment starts a node through the tracker's native event (GitHub `issue_comment.created`), which also fires for bots and pull request comments. The node's `when` must read facts to tell who wrote last (for example `task.last_human_comment_after_bot`).

## Example

```yaml factory
name: demo
surface: cloud
defaults:
  harness: claude
surfaces:
  cloud:
    type: air
    project_id: my-project
    extra:
      token_env: MY_AIR_TOKEN
      gateway_invoke: true
notifications:
  channels:
    alerts:
      type: slack
      air:
        slack_channel_id: C0123456789
    relay:
      type: webhook
      url: https://hooks.example.com/air
      air:
        outbound_webhook: true
```

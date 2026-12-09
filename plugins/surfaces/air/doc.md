# air surface

Deploys the factory to JetBrains Air. It manages one env-config per environment, one automation per node and environment, and a scheduled reconcile automation.
Only Air resources named `<factory>/...` are managed. Air keeps the state.

## Config options (`surfaces.<name>`)

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `type` | string | yes | | Must be `air`. |
| `project_id` | string | no | | Air project for env-configs, automations and bots. Required when `bots` is set. |
| `reconcile_cron` | string | no | `*/15 * * * *` | Schedule expression for the generated reconcile automation. |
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
| `extra.gateway_invoke` | bool | no | false | Outside an Air session, `run.start` fires the node's automation through the gateway (Run Now). |

`executor`, `harness`, `max_parallel`, `poll_interval` and `worktree_root` are not read.

`environments.<name>.vm` sets the instance type (`instanceTypeKey`) of the environment's env-config.

An MCP reaches Air automations through its `air` binding: `mcps.<name>.air.connector` is the slug of an Air connector. MCPs without it are not passed to Air. Automations take the harness from `agents.<name>.harness`, else `defaults.harness`.

A notification channel reaches Air only through its `air` binding (`notifications.channels.<name>.air`), regardless of channel name or `type`:
- `slack_channel_id` or `slack_user_id`: attaches an Air Slack snapshot notification to each deployed automation (`slack_channel_id` wins when both are set; at most one channel may set a Slack target).
- `outbound_webhook: true`: attaches the channel's `url` as an Air outbound webhook on each automation (requires `notifications.channels.<name>.url`).

## Environment

- Tokens: `AIR_API_TOKEN`, or per service `AIR_BACKEND_TOKEN`, `AIR_AUTOMATIONS_TOKEN`, `AIR_GATEWAY_TOKEN`. A per-service token wins over the unified one.
- `AIR_API_URL` overrides the API host when `extra.base_url` is empty.
- `AIR_SESSION=1` or a set `AIR_EVENT_KIND` marks an Air session. There `run.start` is only acknowledged, because the session is the agent run.
- `AIR_EVENT_KIND` also limits the event probed in `run`.
- `AIR_GATEWAY_INVOKE=1` has the same effect as `extra.gateway_invoke: true`.

## Caveats

- Run Now needs a deployed automation named `<factory>/<node>@<env>`.
- `run.cancel` always stops the Air run.
- An environment `network.mode` without an Air equivalent fails the deploy.
- Nodes without an Air trigger are skipped.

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

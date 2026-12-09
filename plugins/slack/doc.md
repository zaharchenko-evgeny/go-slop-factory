# slack

Notification channel that posts to a Slack Workflow Builder webhook.
Select it with `type: slack`, or name the channel `slack`.

## Config options

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `type` | string | no | channel name | Set to `slack` when the channel has another name. |
| `webhook_url` | string | no | `SLACK_WEBHOOK_URL` | Workflow Builder webhook URL. |

## Environment variables

| Variable | Description |
|----------|-------------|
| `SLACK_WEBHOOK_URL` | Webhook URL used when `webhook_url` is empty. Read at startup and again at send time. |

## Caveats

- A missing URL is allowed at startup, so plans and dry runs need no secret. Sending then fails.
- The body is JSON `{recipient, title, text}`. Map these as variables in the Slack workflow.
- Requests time out after 10 seconds. A non-2xx reply fails the effect.
- Keep the URL in `SLACK_WEBHOOK_URL`. A `webhook_url` in `factory.yaml` is a committed secret.

## Example

```yaml factory
name: demo
notifications:
  default_channel: slack
  channels:
    slack: {}
```

With an explicit type under another channel name:

```yaml factory
name: demo
notifications:
  channels:
    alerts:
      type: slack
```

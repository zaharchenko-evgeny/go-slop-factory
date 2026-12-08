# webhook (notification channel)

Notification channel that POSTs each message as JSON to a URL.
Select it with `type: webhook`, or name the channel `webhook`.

## Config options

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `type` | string | no | channel name | Set to `webhook`. |
| `url` | string | yes | none | Target URL. Startup fails without it. |
| `token_env` | string | no | none | Name of an env var holding a bearer token. Sent as `Authorization: Bearer <token>`. |
| `headers` | map string -> string | no | none | Extra request headers. |

## Environment variables

| Variable | Description |
|----------|-------------|
| value of `token_env` | Bearer token. Sending fails if `token_env` is set and the variable is empty. |

## Caveats

- The body is JSON `{key, channel, recipient, title, text}`. All strings are redacted.
- Requests time out after 15 seconds. A non-2xx reply fails the effect.
- On the Air surface, the `url` of a channel with `type: webhook` is also registered as an Air outbound webhook.
- Do not put tokens in `headers`. Use `token_env`.

## Example

```yaml factory
name: demo
notifications:
  default_channel: ops
  channels:
    ops:
      type: webhook
      url: https://hooks.example.com/factory
      token_env: OPS_HOOK_TOKEN
```

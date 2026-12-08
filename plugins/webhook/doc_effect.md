# webhook (effect handler)

Applies `webhook.post` effects. It POSTs redacted JSON to an HTTP endpoint.

## Config options

Set under `effects.<name>` with `adapter: webhook` (or name the entry `webhook`).

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `adapter` | string | no | entry name | Set to `webhook`. |
| `kinds` | list of strings | yes | none | Must include `webhook.post`, or the surface rejects the effect at compile time. |
| `url` | string | no | none | Default target URL. An effect `url` arg overrides it. |
| `token_env` | string | no | none | Name of an env var holding a bearer token. Sent as `Authorization: Bearer <token>`. |
| `headers` | map string -> string | no | none | Extra request headers. |

## webhook.post effect args

| Arg | Description |
|-----|-------------|
| `url` | Target URL. Falls back to the handler `url`. One of them is required. |
| `payload` | JSON body. Without it, every other arg except `url` becomes the body. |

## Environment variables

| Variable | Description |
|----------|-------------|
| value of `token_env` | Bearer token. The effect fails if `token_env` is set and the variable is empty. |

## Caveats

- Every string in the body is redacted. URLs in errors lose their query string.
- Requests time out after 15 seconds. A non-2xx reply fails the effect.
- Do not put tokens in `headers`. Use `token_env`.

## Example

```yaml factory
name: demo
effects:
  ci-hook:
    adapter: webhook
    kinds: [webhook.post]
    url: https://ci.example.com/hooks/factory
    token_env: CI_HOOK_TOKEN
    headers:
      X-Source: slop-factory
```

```yaml workflow
nodes:
  release:
    agent: releaser
    on: [label.added]
    when: 'hasLabel("factory:release")'
    output: read-only
    outcomes:
      done:
        do: [{ webhook.post: { payload: { task: "$task.id", summary: "$run.summary" } } }]
```

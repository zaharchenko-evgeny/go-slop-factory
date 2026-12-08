# webhook (event source)

Serves inbound HTTP webhooks on the local surface and emits one `webhook` event per accepted request.
Declare endpoints under `webhooks:` in `factory.yaml`. A node starts on one with `webhook: <name>`.

## Config options

`factory.yaml: webhooks.<name>`:

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `description` | string | no | none | Free-form description. |
| `api_key_env` | string | no | none | Name of an env var holding the API key. Requests must send `Authorization: ApiKey <key>`. |
| `path` | string | no | `/events/<name>` | Request path. A leading `/` is added when missing. |

`factory.yaml: surfaces.<name>.extra` (local surface):

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `listen_addr` | string | no | `127.0.0.1:0` | TCP address to listen on. |

## Environment variables

| Variable | Description |
|----------|-------------|
| value of `api_key_env` | Expected API key. If unset, the endpoint replies 503. |

## Request contract

- Only `POST` is accepted (405 otherwise). Unknown paths get 404.
- The body must be empty or valid JSON, at most 1 MiB.
- A JSON object body may set `environment`, `task_id`, and `tracker` to target a task.
- The reply is 202 `{status, webhook, event_key}`.
- The event carries `webhook` (the name) and `payload` (the decoded body).

## Caveats

- Without `listen_addr`, the server picks a random port. Set it to receive real traffic.
- With no `webhooks:` and no `listen_addr`, no server starts.

## Example

```yaml factory
name: demo
surface: local
surfaces:
  local:
    type: local
    extra:
      listen_addr: 127.0.0.1:8787
webhooks:
  deploy-done:
    description: CD finished a deploy
    api_key_env: DEPLOY_HOOK_KEY
```

```yaml workflow
nodes:
  verify-deploy:
    agent: verifier
    webhook: deploy-done
    output: read-only
    outcomes:
      done: {}
```

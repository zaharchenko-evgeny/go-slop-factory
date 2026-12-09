# notifications

Applies `notify` effects. It routes each message to one or more named channels.
Channel transports are separate plugins: `slack`, `webhook`, `exec`.

The handler starts when `factory.yaml` has a `notifications:` block.

## Config options

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `default_channel` | string | no | the only channel, if exactly one is set | Channel used when a `notify` effect has no `channel` arg. Must name a key of `channels`. |
| `channels` | map name -> mapping | no | none | Named channels. Each mapping is passed to its transport plugin. |
| `channels.<name>.type` | string | no | `<name>` | Transport plugin: `slack`, `webhook`, `exec`. |
| `channels.<name>.<surface>` | mapping | no | none | Optional per-surface binding block read only by that surface type (for example `air`). |

## notify effect args

| Arg | Description |
|-----|-------------|
| `channel` | Channel name. Empty uses `default_channel`. |
| `recipient` | Free-form recipient passed to the channel. |
| `title` | Message title. Secrets are redacted. |
| `text` | Message body. Secrets are redacted. |

## Environment variables

None. Each channel reads its own (for example `SLACK_WEBHOOK_URL`).

## Caveats

- With no `channel` arg and no default, the message goes to every channel in name order.
- A `channel` arg that is not configured fails the effect.
- An unknown `type` fails startup and lists the registered transports.
- Effects with the same key are sent once per process.
- Without a `notifications:` block, `notify` effects are a no-op.

## Example

```yaml factory
name: demo
notifications:
  default_channel: team
  channels:
    team:
      type: slack
    audit:
      type: webhook
      url: https://hooks.example.com/factory
```

```yaml workflow
nodes:
  notify:
    agent: notify
    on: [stage.changed]
    when: 'task.stage == "blocked"'
    output: read-only
    outcomes:
      sent:
        do: [{ notify: { channel: team, recipient: "$task.assignee", title: "Factory needs you", text: "$run.message" } }]
```

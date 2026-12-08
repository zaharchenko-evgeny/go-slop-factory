# ask

Applies `ask` effects. Dispatches an agent's question to `tracker` (posting a marked comment on the task) and any configured `notifications` channel such as `slack`, and exposes `ask.*` facts to CEL rules.

## Config options

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `channels` | list or CSV | no | `[default_channel, tracker]` | Target channels (`tracker` plus any key of `notifications.channels`). |
| `wait_timeout` | duration | no | `30m` | Default wait window for `factory ask ... --wait`. |
| `poll_interval` | duration | no | `5m` | Default tracker poll cadence while waiting for an answer. |
| `fallback_outcome` | string | no | `ask` | Outcome recommended when a wait times out. |
| `recipient` | string | no | task assignee, else factory owner | Recipient passed to notification channels. |
| `title` | string | no | `Factory needs your input` | Notification title. |

Per-role overrides live under `roles.<role>.settings.ask` with `enabled: true`.

## CEL facts

- `ask.notified` (`bool`): true when the task has an `ask` comment marker.
- `ask.question_id` (`string`): ID of the latest asked question.
- `ask.asked_at` (`string`): RFC3339 timestamp of the latest asked question.
- `ask.channels` (`list<string>`): channels the latest question was sent to.
- `ask.node` (`string`): node that asked the latest question.

## Example

```yaml factory
name: demo
notifications:
  default_channel: slack
  channels:
    slack: {}
effects:
  ask:
    channels: [slack, tracker]
    wait_timeout: 30m
    poll_interval: 5m
    fallback_outcome: ask
roles:
  developer:
    settings:
      ask:
        enabled: true
```

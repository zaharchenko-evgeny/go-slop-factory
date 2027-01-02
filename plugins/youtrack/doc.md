# youtrack tracker

Tracks tasks as YouTrack issues in one project. The stage is a tag such as `stage:implement`.

## Options

Keys sit under `trackers.<name>`.

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| adapter | string | yes | | Must be `youtrack`. |
| url | string | yes | | YouTrack base URL. |
| project | string | yes | | Project short name. |
| token_env | string | no | | Name of the env var that holds the permanent token. |
| reply_token_env | string | no | | Name of the env var with the token of the person who answers through `factory task reply`, the TUI or the agent of `factory mcp --operator`. Without it these use the token of `token_env`. |
| label_prefix | string | no | `stage:` | Prefix of the stage tag. |
| done_state | string | no | | State set for stage `done` when `state_mirror` has no entry for it. |
| state_mirror | map | no | | Stage to `State` field value, written on each stage change. |
| state_rules | map | no | | `State` value to `stop` or `blocked`. |
| scoped_prefixes | list | no | | Tag prefixes that allow one tag each, such as `risk:`. |
| extra.bot_login | string | no | | Comments by this login count as bot comments. |
| extra.simple_fields | list | no | | Custom fields written as plain values. Others are enum fields. |
| extra.inherit_fields | list | no | | Parent fields copied to created child issues. |

## Environment variables

- The variable named by `token_env`, for example `YOUTRACK_TOKEN`. It is sent as a Bearer token.

## Behavior

- Queries are `project: <project>` plus one `<key>: <value>` term per `environments.<env>.scope` entry.
- YouTrack has no create that refuses a repeat. When the factory is killed while it creates a subtask, the request may still arrive and make a second issue. The oldest issue with the task's marker is the task; the other one stays open without a stage, for a person to close.
- Only unresolved issues carrying a tag that starts with `label_prefix` count as active tasks, so a shared project's other issues are not read or reconciled. Tags such as `factory:lesson` are never a stage.
- `State` is written as a state field and `Assignee` as a user field.
- Comments with a factory marker always count as bot comments.
- An answer given with `factory task reply` is a comment from the account of the person. It is written from their machine, also when the factory runs in a cluster, and the factory hears it at its next look at the issue. Set `reply_token_env` when the factory has an account of its own, and keep that variable out of the cluster and of the agents: whoever has the token can approve in the name of the person. The account of `extra.bot_login` is refused.
- Child issues are linked as subtasks. A child with an existing title is skipped.
- `factory task submit --blocked-by PRJ-1` adds a `Depend` INWARD link to each blocker, the link `ReadTask` counts as a blocker.

## Example

```yaml factory
name: demo
trackers:
  yt:
    adapter: youtrack
    url: https://youtrack.example.com
    project: APP
    token_env: YOUTRACK_TOKEN
    done_state: Fixed
    state_mirror:
      implement: In Progress
    state_rules:
      "Won't fix": stop
    extra:
      bot_login: factory-bot
      simple_fields: [Estimate]
      inherit_fields: [Subsystem]
environments:
  app:
    tracker: yt
    scope:
      Subsystem: Backend
```

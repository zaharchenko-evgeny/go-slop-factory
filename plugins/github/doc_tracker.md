# github-issues tracker

Tracks tasks as GitHub issues in one repository. The stage is a label such as `stage:implement`.

## Options

Keys sit under `trackers.<name>`.

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| adapter | string | yes | | Must be `github-issues`. |
| repo | string | yes | | Repository as `owner/name`. |
| url | string | no | `https://api.github.com` | REST API base URL. Set it for GitHub Enterprise. |
| token_env | string | no | | Name of the env var that holds the API token. |
| reply_token_env | string | no | | Name of the env var with the token of the person who answers through `factory task reply`, the TUI or the agent of `factory mcp --operator`. Without it these use the token of `token_env`, or the `gh` login. |
| label_prefix | string | no | `stage:` | Prefix of the stage label. |
| done_state | string | no | | A stage whose `state_mirror` value equals this closes the issue. |
| state_mirror | map | no | | Stage to state map. Used with `done_state` to decide when to close. |
| state_rules | map | no | | Issue state to `stop` or `blocked`. |
| scoped_prefixes | list | no | | Label prefixes that allow one label each, such as `risk:`. |

## Environment variables

- The variable named by `token_env`, for example `GITHUB_TOKEN`. It is sent as a Bearer token. Without it the adapter calls the API unauthenticated, so writes fail.

## Behavior

- Stage `done` always closes the issue as completed.
- `factory task submit --blocked-by N` appends a `Blocked by #N` line to the body; `ReadTask` reads those lines back as `blockers_closed`. The native issue-dependency and sub-issue APIs are not used, so those body lines are the whole edge.
- GitHub has no create that refuses a repeat. When the factory is killed while it creates a subtask, the request may still arrive and make a second issue. The oldest issue with the task's marker is the task; the factory closes the second one as not planned if it sees it. One that arrives later stays open without a stage and no subtask step runs it.
- `field.set` writes a `<field>:<value>` label and drops other labels with that prefix.
- `environments.<env>.scope` filters issues by `<key>:<value>` labels.
- Only open issues carrying a label that starts with `label_prefix` count as active tasks, so a shared repository's other issues are not read or reconciled. Labels such as `factory:lesson` are never a stage.
- Comments from Bot users or with a factory marker count as bot comments.
- An answer given with `factory task reply` is a comment from the account of the person. It is written from their machine, also when the factory runs in a cluster, and the factory hears it at its next look at the issue. Set `reply_token_env` when the factory has an account of its own, and keep that variable out of the cluster and of the agents: whoever has the token can approve in the name of the person. The token of an app is refused.
- Only comments of people with access to the repository wake a task and reach an agent: owners, members, collaborators, and whoever else has at least the triage role. Everyone else is an outsider, because on a public repository anyone can comment. A group can let them in, see [groups](../../docs/groups.md). Labels need the triage role on GitHub anyway. The title and the body of an issue reach the agent whoever wrote it, so start work on a label, not on a new issue.
- Label changes use add and delete calls, never a full replace.
- Polling always asks for the same page of recently changed issues, so it costs no quota while nothing changes. It pauses when less than 10% of the hourly limit is left, as `doc_vcs.md` describes.
- GET reads share the bounded ETag cache described in `doc_vcs.md`; `extra.cache_dir`, `extra.cache_ttl` and `extra.cache_entries` configure it. The PR snapshot cache is not used by the tracker.

## Example

```yaml factory
name: demo
trackers:
  gh:
    adapter: github-issues
    repo: acme/app
    token_env: GITHUB_TOKEN
    scoped_prefixes: ["risk:"]
environments:
  app:
    tracker: gh
    scope:
      team: core
```

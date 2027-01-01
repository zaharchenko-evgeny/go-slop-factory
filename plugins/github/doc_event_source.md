# github-vcs event source

Polls GitHub for pull request and CI changes and emits them as events.

## Options

Keys sit under `surfaces.<name>.extra`.

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| poll_interval | duration | no | `30s` | Poll period as a Go duration. Must be positive. |

## Environment variables

- None of its own. It uses the `token_env` of each `github` VCS.

## Behavior

- Only the `local` surface runs event sources.
- It polls every repo of every environment whose `vcs` uses the `github` adapter. With no such environment it does nothing.
- The first poll starts when the surface starts. Old history is not replayed.
- Each window overlaps the last one by one minute. Event keys remove the repeats.
- Poll GETs revalidate with `If-None-Match` from the shared GitHub cache. The requests are always the same, so when nothing changed, GitHub answers `304 Not Modified`, which costs no REST quota; the cached body is decoded instead. The same cache serves `factory overview` and the daemon, so a watching Pi session does not multiply the poll cost.
- Events: `pr.opened`, `pr.pushed`, `pr.reviewed`, `pr.merged`, `pr.updated`, `ci.updated`.
- `pr.updated` is any other change: a comment, a review that only comments, a label, or a workflow run that did not fail. It wakes the task of the branch, whose rules then see the new facts.
- `ci.updated` covers only failed workflow runs: `failure`, `timed_out`, `startup_failure`.
- A failed poll is logged once and retried on the next tick.
- When less than 10% of the hourly limit is left, polling pauses until the limit resets. See `doc_vcs.md`.

## Example

```yaml factory
name: demo
vcs:
  gh:
    adapter: github
    token_env: GITHUB_TOKEN
environments:
  app:
    vcs: gh
    repos:
      - name: acme/app
        url: https://github.com/acme/app.git
        write: true
surfaces:
  local:
    type: local
    extra:
      poll_interval: 1m
```

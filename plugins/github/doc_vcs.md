# github VCS

Opens, reviews and merges GitHub pull requests and reads their CI state.

## Options

Keys sit under `vcs.<name>`.

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| adapter | string | yes | | Must be `github`. |
| url | string | no | `https://api.github.com` | REST API base URL. Set it for GitHub Enterprise. |
| token_env | string | no | | Name of the env var that holds the API token. |
| extra.label_prefix | string | no | `stage:` | Prefix of the PR label set by `pr.mirror_stage`. |

## Environment variables

- The variable named by `token_env`, for example `GITHUB_TOKEN`. It is sent as a Bearer token.

## Behavior

- Supported effects: `pr.open`, `review.put`, `pr.request_reviewers`, `pr.mirror_stage`, `branch.update`, `merge`.
- Reads take `owner/name` from `repos[].name`, or derive it from `repos[].url`.
- Effects reject a target repo that is not `owner/name`. Set `repos[].name` to `owner/name`.
- Push runs `git push origin <branch>` in the worktree with `GIT_TERMINAL_PROMPT=0`. Git credentials come from the worktree, not from `token_env`.
- CI state combines check runs and the commit status.
- The `github-vcs` event source polls repos of environments that use this VCS.

## Example

```yaml factory
name: demo
vcs:
  gh:
    adapter: github
    token_env: GITHUB_TOKEN
    extra:
      label_prefix: "stage:"
environments:
  app:
    vcs: gh
    repos:
      - name: acme/app
        url: https://github.com/acme/app.git
        write: true
```

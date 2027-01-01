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
| extra.ci_token_env | string | no | | Optional env var holding a read-only CI token (fine-grained PAT with Actions + Commit statuses read, or Checks + Commit statuses read) used only for `check-runs`/`actions/runs` and `status` reads when the main token lacks those permissions. Ignored when empty or `"unset"`. |
| extra.user_map | map | no | | Optional tracker-login to GitHub-login mapping applied by `pr.assign`. Logins not in the map are passed through unchanged. |
| extra.cache_dir | string | no | per-user state cache | Directory shared by processes for ETag validators and PR snapshots. `FACTORY_GITHUB_CACHE_DIR` overrides it. |
| extra.cache_ttl | duration | no | `15s` | How long a PR snapshot is reused before it is read again. `0s` disables snapshots (ETag revalidation stays on). |
| extra.cache_entries | int | no | `2048` | Maximum cached URLs and PR snapshots. Oldest entries are evicted first. |

## Environment variables

- The variable named by `token_env`, for example `GITHUB_TOKEN`. It is sent as a Bearer token.

## Behavior

- Supported effects: `pr.open`, `review.put`, `pr.request_reviewers`, `pr.assign`, `pr.mirror_stage`, `branch.update`, `merge`.
- Reads take `owner/name` from `repos[].name`, or derive it from `repos[].url`.
- Effects reject a target repo that is not `owner/name`. Set `repos[].name` to `owner/name`.
- Push runs `git push origin <branch>` in the worktree with `GIT_TERMINAL_PROMPT=0`. Git credentials come from the worktree, not from `token_env`.
- CI state combines check runs and the commit status.
- GET responses are cached by URL with their `ETag` in a bounded, per-token cache on disk. Later reads send `If-None-Match`; a `304 Not Modified` costs no GitHub REST quota and is decoded from the cached body. The cache is shared by the daemon, the event source and a fresh `factory overview` process.
- `ReadPR` also keeps a short-lived snapshot (`extra.cache_ttl`, default 15s), including a cached "no PR" result, so repeated overview and reconcile reads do not hit REST. Any write through this VCS (open, review, merge, branch update, stage mirror, push) drops the snapshots, and so does a poll that observes a change; the next read is fresh.
- Bounded: each entry is at most 4 MiB and the cache keeps at most `extra.cache_entries` entries, evicting the oldest.
- Reviews and review threads of outsiders, people without access to the repository, do not count in `pr.*`: on a public repository anyone can approve. The tracker guide says who has access.
- `review.put` signs a review with a hidden marker that names the agent. The marker counts only in a review that the factory's own token wrote. When that is the token of a person, what the person writes with the same login looks like the factory, and what an agent writes with `gh` looks like the person: give the factory a GitHub App or an account of its own.
- `pr.unresolved_threads` comes from GraphQL. When it cannot be read, reading the PR fails and nothing is decided, so a merge never mistakes unread threads for resolved ones. Only a server without a GraphQL endpoint counts as having none.
- Once GitHub refuses requests because of a rate limit, no request of that kind goes out until the time GitHub names. Work that meets the limit stays pending and continues then. When less than 10% of the hourly REST limit is left, polling pauses first, so tasks under way can finish.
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

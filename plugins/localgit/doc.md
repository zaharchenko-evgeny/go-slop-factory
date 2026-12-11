# local-git VCS

Offline VCS for deterministic end-to-end tests. Repos are local bare git repos. Pull requests are JSON records.

## Options

Keys sit under `vcs.<name>`.

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| adapter | string | yes | | Must be `local-git`. |
| base_dir | string | yes | | Directory with `<repo>.git` bare repos and `<repo>.prs.json` PR files. Not resolved against the factory directory. |

## Environment variables

- None.

## Behavior

- The bare repo is `<base_dir>/<repos[].name>.git`. If that is missing, `repos[].url` is used when it is an existing directory.
- PR records live in `<base_dir>/<repos[].name>.prs.json`, created on first write.
- Supported effects: `pr.open`, `review.put`, `pr.request_reviewers`, `pr.mirror_stage`, `branch.update`, `merge`.
- Head, behind, conflicts, changed files and merges use real git. Merge and branch-update commits use host `GIT_AUTHOR_*`/`GIT_COMMITTER_*` env vars or `git config` (`user.name`/`user.email`), falling back to `factory <factory@localhost>` (they do not read `defaults.git`, matching how GitHub merges use the token identity).
- Push runs `git push origin <branch>` in the worktree.
- The PR base is the `base` effect arg, else the bare repo HEAD, else `main`. The branch must exist in the bare repo.
- CI is always `none`.

## Example

```yaml factory
name: demo
vcs:
  local:
    adapter: local-git
    base_dir: /tmp/factory-remotes
environments:
  app:
    vcs: local
    repos:
      - name: app
        url: /tmp/factory-remotes/app.git
        write: true
```

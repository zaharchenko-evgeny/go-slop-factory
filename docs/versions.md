# Change a process that is running

The factory always runs one version of its definition: a commit. A merge to `main` applies the next one.

1. A person or an agent opens a pull request to the repository of the definition.
2. CI validates it. A person merges it.
3. The factory takes the new commit:

| Surface | How a merge applies |
| --- | --- |
| `local` with `follow: main` | The daemon sees the commit on its next pass and changes over by itself. |
| `local` without `follow` | Run `factory deploy` in the checkout. The running daemon changes over, no restart. |
| `kubernetes`, `air` | CI runs `factory deploy` after the merge, as in [`docs/kubernetes/deploy.yml`](kubernetes/deploy.yml). |

```yaml
surfaces:
  local: { type: local, follow: main }
```

To go back, revert the commit (`git revert`) and merge. It is one more version, applied the same way.

## What happens to the work in progress

On `local`:

- **A run finishes on the version it started with**: its prompt, its outcomes, its rules. The next step of the task uses the
  new version.
- **An edit in the checkout changes nothing** until `deploy` or a commit on the followed branch. The daemon works on a copy
  in the state dir, and so do the commands `task`, `outcome`, `trigger` and `logs` while it runs.
- **A version that does not load or validate is refused.** The factory goes on with the one it has; with `follow`, so
  does a restart. `factory status` shows `update=failed (<reason>)`, and the daemon tries again.
- **A stage that still has tasks cannot be removed.** The daemon waits and `deploy` fails, and both list the tasks. Move them
  with `factory task stage`, or remove the stage in two steps: first stop new tasks from entering it, then drop it once it
  is empty. A renamed stage is a removed one. `factory deploy --plan` and `factory doctor` check this too.

On `kubernetes`, `deploy` makes the same check of the stages and then replaces the pod of the orchestrator. Runs in progress stop
and start again on the new version. On `air`, a session that has started goes on, and removed stages are not checked.

## Which version did what

A version is named by the last commit that changed the definition: `c46e84f255bc`. Uncommitted changes add
`-dirty-<hash>`, and a definition outside git is `files-<hash>`.

```sh
factory status        # version=c46e84f255bc follows=main
factory trace T-1     # the version of every step
factory analyze       # nodes by version: success, repeats and time before and after a change
```

`factory analyze` compares a node once it ran on two versions, so the retro that proposed a change, or the person who
merged it, can see whether it helped. A run that a deploy interrupted is `lost` and counts for neither version.

## Let agents propose, not apply

An agent that can write to `main` changes its own rules. Keep the merge with a person:

- Protect `main` of the definition repository: require a pull request with an approval, and leave the account of the
  agents out of those who may bypass it.
- Give the agents a token that can push branches and open pull requests, nothing more.
- Give the keys of the deploy only to the job that runs on `main`. A pull request can change its own workflow file, so a job
  on a pull request must see no keys.

## Limits

- Files that git ignores are not in a version. A role that needs one will not find it.
- Another journal, another type of surface or another `name` of the factory needs a restart.
- While the daemon changes over, its webhook port is closed for a moment. An event that arrives then can be lost; the next
  reconcile pass reads the state of the tasks again.
- The check for tasks in a removed stage looks once, just before the change. A task that enters the stage in those seconds
  stays there: move it with `factory task stage` or return the stage.
- `follow` reads `origin` with the git credentials of the daemon. When the remote cannot be reached, the factory goes on
  with the version it has.

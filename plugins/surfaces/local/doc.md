# local surface

Runs the factory on this machine. `start` runs a daemon that polls trackers and reconciles tasks. `run` drives one task once.
It applies every standard effect kind.

## Config options (`surfaces.<name>`)

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `type` | string | yes | | Must be `local`. |
| `executor` | string | no | zero-config `worktree` | Key in `executors`. An unknown key fails. |
| `harness` | string | no | `defaults.harness` | Harness for agents that set no `harness`. |
| `max_parallel` | int | no | 1 | Agent runs at the same time. Values below 1 mean 1. |
| `poll_interval` | duration | no | `30s` | Go duration between daemon passes, for example `1m`. Must be positive. |
| `reconcile_interval` | duration | no | `poll_interval` | Go duration between full active-task reconcile passes (`ListActive`), for example `5m`. Must be positive. A waiting task rests: the pass skips it, without a request, until an event, a task it depends on or the clock changes what the rules decide, and drives it every 10 minutes anyway. Only a task whose tracker and pull request host report every change as an event rests: GitHub does, other trackers do not. Tracker event polling still runs on every `poll_interval`; pollable/bridged rules (CI, PR state) and trackers whose `Poll` does not emit new tasks re-evaluate on `reconcile_interval`. Repeated synthetic reconcile failures back off exponentially up to `15m` until a durable event arrives or the task succeeds. |
| `follow` | string | no | | Branch of `origin` whose definition the daemon runs, for example `main`. It fetches the branch on every pass and changes over to a new commit without a restart. Without it, a new version comes from `factory deploy`. The checkout itself stays as it is. |
| `worktree_root` | string | no | `<state>/worktrees` | Where run worktrees are created. |
| `journal` | string | no | `sqlite` | Journal plugin. The journal file lives in the state dir. `none` keeps nothing on disk: the tracker holds the task state, runs live in memory, and the delivery guarantee does not hold. |
| `extra` | map | no | | Passed to the journal and to every event source. The `webhook` source reads `listen_addr`. |

`project_id` is not read.

## Environment

- `FACTORY_STATE` sets the state base dir. Else `$XDG_STATE_HOME/factory`. Else `~/.local/state/factory`.
- Each factory keeps state in `<base>/<factory name>/`: owner marker, lock, journal, run dirs, logs and worktrees.
- Git commits in agent runs use `defaults.git` (`name` and `email`) when configured, otherwise host `GIT_AUTHOR_*`/`GIT_COMMITTER_*` env vars or `git config` (`user.name`/`user.email`) evaluated in the factory definition directory, falling back to `factory <factory@localhost>` when none is set. `defaults.env`, `environments.<env>.env`, and `agents.<name>.env` override individual variables; `executors.<name>.env` does not override the harness git identity.

## Caveats

- The daemon runs a copy of the definition, kept in `<state>/definitions/` and named by its commit. An edit in the checkout applies with `factory deploy` or, with `follow`, once it is on the branch. A started run finishes on its version and the next step uses the new one. A version that does not validate, or that removes a stage with tasks, is refused: `status` shows `update=failed (<reason>)` and the daemon tries again. A copy unused for a week is removed. See [docs/versions.md](../../../docs/versions.md).
- A new version cannot change the journal, the surface type or the factory name: restart for that.
- One daemon per state dir. `start` runs in the foreground by default, streaming logs until Esc, Ctrl-C, SIGHUP (terminal close), or SIGTERM. Pass `--background` to detach it and log to `<state>/logs/daemon.log`.
- Nodes whose agent harness is `human` are not run.
- A node with `min_isolation` above the executor's isolation fails.
- Host `tools` are installed only for `host` isolation executors.
- `settings.limits.run_timeout_minutes` in the workflow bounds each agent run from the moment the executor has started it, so a pod that waits for capacity does not consume it. The executor bounds its own setup (`queue_timeout` for the pod executor).
- Tracker poll events, event-source events, `run.finished` and `run.lost` are journaled before they are processed. The daemon replays pending ones at start and on each pass. An event that fails 5 times is retired and logged; a network failure and the answers 429, 502, 503 and 504 use no attempt.
- `factory outcome` outside an agent run, `factory task handback --outcome`, `factory tick`, `factory task stage` and local `factory trigger` journal their event too, then apply it under the task lock. A taskless event takes the state lock instead. When another driver holds the lock, the command prints `queued` and the daemon applies the event on its next pass. These commands launch no agent: the daemon or `factory run` decides `run.start` again. A queued `factory task stage` names the stage it was asked for, not the stage the task still has.
- A delivery whose `run.start` could not launch stays pending for the next pass instead of being completed: a full `max_parallel`, a held task lock or a refused `ClaimRun` never retires the delivery. The journal's `run.start` key stops a retry from starting the same run twice.
- A reconcile pass re-derives a missing start: a task in a working stage with no pending or running run and no queued delivery is probed through the start triggers of the stage's node, with the node's filter values as event data. That covers a start lost to a retired delivery or to a restart between accept and execute.
- When one finished run of a task fails to process, the other runs of the task go on. Each `run.finished` is settled with its own result, and the drive returns the first error once no run is left.
- A run that a restart, crash or host sleep interrupted is not resumed. On start, on every pass and before a manual task run, Factory finishes a run whose `run.finished` delivery was already accepted, and otherwise stops the orphan, marks the run lost and removes its workspace, so the reconcile pass starts a fresh run from the tracker state. A run whose agent process still holds its run lock is left alone until it exits.
- The journal keeps each run's agent session ID and branch, so `factory task followup` can resume the latest session.

## Example

```yaml factory
name: demo
surface: dev
defaults:
  harness: claude
surfaces:
  dev:
    type: local
    executor: host
    max_parallel: 2
    poll_interval: 1m
    journal: sqlite
    extra:
      listen_addr: 127.0.0.1:8787
executors:
  host:
    type: worktree
```

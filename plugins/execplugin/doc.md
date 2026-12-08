# exec

Runs an external program as a tracker, VCS, effect handler, or notification channel.
The program speaks newline-delimited JSON-RPC 2.0 over stdin and stdout. Any language works.

## Where the config goes

| Use | Location | Selector |
|-----|----------|----------|
| Tracker | `trackers.<name>.extra` | `adapter: exec` |
| VCS | `vcs.<name>.extra` | `adapter: exec` |
| Effect handler | `effects.<name>` (inline) | `adapter: exec` |
| Notification channel | `notifications.channels.<name>` (inline) | `type: exec` |

## Config options

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `command` | string | yes | none | Executable to start. |
| `args` | list of strings | no | none | Command arguments. |
| `env` | list of `KEY=value` | no | none | Added to the inherited environment. |
| `dir` | string | no | current dir | Working directory of the process. |
| `timeout` | duration string | no | `30s` | Per-call timeout, for example `10s`. |
| `kinds` | list of strings | no | `[log.put]` | Effect handler only. Effect kinds the program handles. |

## JSON-RPC methods

| Use | Method | Params | Result |
|-----|--------|--------|--------|
| Tracker | `tracker.read_task` | `{ref}` | TaskFacts |
| Tracker | `tracker.list_active` | `{scope}` | list of TaskRef |
| Tracker | `tracker.ensure_stages` | `{stages}` | none |
| Tracker | `tracker.apply` | `{effect}` | none |
| Tracker | `tracker.poll` | `{scope, since}` | list of Event |
| VCS | `vcs.read_pr` | `{repo, branch}` | PRFacts or null |
| VCS | `vcs.push_branch` | `{worktree, branch}` | `{head_sha}` |
| VCS | `vcs.apply` | `{effect}` | none |
| Effect handler | `effect.apply` | `{effect}` | none |
| Channel | `channel.send` | `{message: {key, channel, recipient, title, text}}` | none |

A JSON-RPC `error` fails the call. Go programs can use `execplugin.Serve` to implement the server loop.

## Environment variables

None of its own. The process inherits the factory environment plus `env`.
Secrets reach the program through the inherited environment. Do not write secret values in `env`.

## Caveats

- The process starts on the first call and stays up. One call runs at a time.
- A timeout, crash, bad JSON, or mismatched response id kills the process. The next call restarts it.
- Up to 4 KiB of stderr is included in call errors. Stdout must carry only JSON-RPC lines.
- An exec effect handler takes precedence for its `kinds`, including built-in kinds.
- List custom kinds in `kinds` so the compiler accepts them on the surface.
- Tracker results with no `tracker` field get the tracker name.

## Example

```yaml factory
name: demo
trackers:
  jira:
    adapter: exec
    extra:
      command: ./plugins/jira-tracker
      args: [--project, OPS]
      timeout: 20s
vcs:
  gerrit:
    adapter: exec
    extra:
      command: python3
      args: [plugins/gerrit.py]
      dir: .
effects:
  audit:
    adapter: exec
    command: ./plugins/audit
    kinds: [log.put, audit.record]
notifications:
  channels:
    pager:
      type: exec
      command: ./plugins/pager
      env: [PAGER_LEVEL=high]
```

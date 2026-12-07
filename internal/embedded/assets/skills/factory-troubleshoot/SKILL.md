---
name: factory-troubleshoot
description: Diagnose a failing or stuck go-slop-factory. Use when a deploy, run, or node fails, a factory stops picking up tasks, or the logs show errors.
---

# factory-troubleshoot

Find the smallest failing layer first, then fix that layer.

## Steps

1. Re-run `go-slop-factory doctor`. Definition and registry errors show up here: unknown adapters, unknown roles, skills, or harnesses, and CEL conditions that do not compile.
2. Open the UI with `go-slop-factory ui` and find the stuck task or the failed run. Note its stage, node, and run id.
3. Check the run's outcome and log. A `blocked` outcome means the agent needs input; a missing outcome means the run timed out or was lost.
4. Check the agent command. Missing skills or MCP configs mean the harness cannot start. Check the harness binary is on `PATH`.
5. Check the effect sinks. `jsonl` and `air` log files should show the effect; a `slack` notification that is not sent usually means `SLACK_WEBHOOK_URL` is unset or the webhook returned an error.
6. After a fix, run `go-slop-factory doctor` again, then `go-slop-factory run` for the one task to confirm the path works before you restart the factory.

## Rules

- Quote the exact error line when you report a cause. Do not guess.
- Never print tokens, webhook URLs, or signed links. Redact them in anything you paste.
- Run `go-slop-factory <command> --help` for flags. Do not guess them.

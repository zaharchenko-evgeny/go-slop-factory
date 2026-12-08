---
name: retro
description: "Use when turning the tickets the factory closed and factory telemetry into lessons: which line earns a place in the knowledge base, and which one is a ticket instead."
---

# Retro

The knowledge base is a short set of rules, not a log. Every agent reads `lessons/_shared.md` on every run,
so each line costs tokens on every run. Keep a line only when it pays for that.

Start with `factory analyze --window 7d --json` to inspect failure rates, fix rounds, escalations, and stage
bottlenecks, then cross-check against the tickets the factory closed since the last retro: their runs,
reviews, fix rounds and comments. The run facts say where rounds and time went; you never count rounds by hand.

## Admission test

Keep a line only when all of these are true:

1. It tells a later agent what to do at a decision point (trigger → action).
2. It stays true until the code changes. A one-off incident fails this.
3. A later agent cannot find it in under a minute from the repository or its `AGENTS.md`.
4. It is not a bug and not a to-do. A crash, a wrong effect, a missing setup step, a grant to ask for: these
   are ticket candidates (below).
5. Its evidence shows it: a PR, a run, a file and line, or a command.

A lesson that fails test 4 goes to the PR body's `## Ticket candidates`. A lesson that fails another test is
dropped, with one word of reason in the PR table: `unsupported`, `already fixed`, `one-off`, `findable`,
`covered`.

## Line format

One line, one rule, with its reason:

```text
- <action at a decision point>, because <reason> (evidence).
```

Merge duplicates. Delete a line the code proves wrong. Never restate a rule the repository or a role already
states: cite it instead. Keep `lessons/_shared.md` under the line limit in `workflow.yaml`
(`limits.prompt_lines.lessons`); the factory check fails a file above it.

## Ticket candidates

A bug or a to-do never goes into a lesson file. List it in the PR body under `## Ticket candidates`, grouped:

- `Engine`: the `factory` command, effects, triggers, deploy.
- `Factory`: this definition — roles, `workflow.yaml`, `factory.yaml`, skills.
- `Project`: any other repository; name it.

One line per item: a proposed title, what is wrong, and the evidence. You never open a ticket.

## Hand off

Edit `lessons/_shared.md` only, open or update one pull request, and report `proposed` with the table of what
you kept, dropped and sent to tickets. Report `nothing` when no line survives the test.

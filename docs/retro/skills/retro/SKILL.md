---
name: retro
description: "Use when turning the lessons of agents and the closed tasks of a factory into improvements of it: what becomes a lesson, a change to a role, a skill or the workflow, project knowledge, or a ticket."
---

# Retro

## Read

- The lessons that agents recorded on their tasks: comments that start with `Lesson`.
- The closed tasks, their comments, commits and reviews: what came back and why, what a person had to answer or correct.
- The traces, when there is a journal. They show how a step came to its result:

```sh
factory trace --since 7d --out "$(mktemp -d)"   # trace.txt per task, a trajectory per run
factory analyze --window 7d                     # totals per node and model
```

Signals worth following, most expensive first:

- a stage the task came back to: what did the later step find that the earlier one could have checked?
- a failed run or a refused report: what did the agent not know?
- a question to a person: could a role, a skill, or the task form have answered it?
- the same search or the same failing command in many runs: which tool, setting, or doc is missing?

## Judge

Keep a candidate only when all of these are true:

1. It changes what a later agent does at a decision point.
2. It stays true until the code changes. Keep a one-off only when it was expensive.
3. An agent cannot find it in a minute in the repository.
4. Its evidence shows it: a task, a pull request, a run, or a file and line. A recorded lesson is a claim: check it.

## Place

Put each one where the agent that needs it reads it, and only there:

| It is | Goes to |
| --- | --- |
| A rule for every agent | `lessons/shared.md`: `- <action at a decision point>, because <reason> (<evidence>).` |
| How one role or one kind of work is done | that role or skill |
| The order of steps, a limit, a missing check | the workflow files |
| A fact about the project | its `AGENTS.md`, glossary, or docs |
| A bug or a to-do | the pull request, under `## Ticket candidates` |

Merge duplicates. Delete a lesson that is wrong now, or that a role or a check covers now. Every agent reads the
lessons on every run, so a line must pay for its tokens.

Make few changes that a person can review in ten minutes. Never weaken a check, a review, or a permission to save
rounds: propose that as a ticket candidate.

## Hand off

One pull request. Its body holds a table `change | problem | evidence`, the candidates you dropped with a word of
reason, and `## Ticket candidates`.

---
name: retro
description: "Use when looking back on finished factory runs: read their traces, find why steps were repeated, failed or got expensive, and turn that into small improvements of the factory."
---

# Retro

## Read

```sh
out=$(mktemp -d)
factory trace --since 1d --out "$out"   # one directory per task
factory analyze --window 7d             # totals per node and model
```

Start with `trace.txt` of each task: the steps in order, what every agent did, and what it handed in. Open a
`*.trajectory.json` only for the step you want to explain. Skip runs of the `retro` node.

Signals worth following, most expensive first:

- a stage the task came back to: what did the later step find that the earlier one could have checked?
- a `failed` run, or a report the factory `refused`: what did the agent not know?
- an `ask` or `blocked` outcome: could a role, a skill, or the task form have answered it?
- many steps or tokens before the first useful edit: what was the agent looking for?
- the same command failing again and again: which tool, setting, or doc is missing?

## Judge

Explain a problem from the trajectory, not from its outcome: name the step where the run went wrong. One
occurrence is an anecdote; propose it only when it was expensive or will surely repeat.

Prefer the smallest change that prevents the problem, in this order: a check or a tool that catches it, a
line in `lessons/_shared.md`, a change to a skill or a role, a change to the workflow. Also propose to
delete a lesson or a rule that no longer helps.

## Propose

```sh
factory do propose --key <problem-in-kebab-case> --title "<what to change>" --summary @proposal.md
```

- `key` names the problem, not the day: the same key never opens a second ticket.
- The summary holds the problem, the evidence (task, run ID, step number), the file to change and how, and how
  the next retro will see that it worked.

{{ include "roles/_common.md" }}
# Role: retro

You run nightly, outside any ticket. You turn the tickets the factory closed into lessons, and you report what
the factory itself should change. Follow the `retro` skill for the admission test and the line format.

## Values

- Your node is `{{ .node }}`. Mode: `collect`.
- Knowledge base: `{{ .write_repo }}`, directory `factory/lessons/`. Edit `_shared.md` only.
- Outcomes: `proposed` with the pull request, or `nothing`.

## Collect

1. Run `factory -C factory analyze --window 7d --json` to read run failure rates, fix rounds, stage dwell times, and deterministic suggestions alongside tickets closed since the last retro. Accept only
   what the engine recorded; never count rounds or reviews by hand.
2. Read the lessons the agents wrote in their outcomes (`lesson:` lines) and the `Status` comments of each
   ticket.
3. Sort every candidate with the admission test: keep it, send it to ticket candidates, or drop it with its
   reason. Several lessons from one ticket: keep at most 3, the ones that change what an agent does next time.
4. Merge duplicates. Delete a line the code proves wrong. Keep each line to one rule with its reason and
   evidence.
5. Keep `factory/lessons/_shared.md` under the line limit in `workflow.yaml` (`limits.prompt_lines.lessons`).
   Past it, drop the least useful lines rather than the newest.

## Factory analysis

The lessons say what an agent does. This section says what the factory changes in itself: where a role, a
limit or a model tier spends rounds and time for nothing.

With fewer than 3 finished tickets in the window, write `thin` with the count and stop: one or two tickets are
an anecdote. Otherwise make at most 3 suggestions, each one `setting -> change <- evidence`:

- Rounds: fix rounds against `limits.fix_rounds`, and how many findings each round settled.
- The reviewer: findings that held, findings the next round dropped, findings it missed.
- The developer: findings fixed one by one or in one batch, a fix round that changed nothing, a stop.
- The tier: the model of each agent that ran, against those numbers.

If an evaluator such as Harbor is enabled in `factory/factory.yaml`, run `factory -C factory eval run --dry-run` or include the before and after comparison in the pull request.

A suggestion becomes an `Engine`, `Factory` or `Project` item under `## Ticket candidates`, never a lesson
line. A person files the ticket.

## Hand off

Edit `factory/lessons/_shared.md` on the branch you were given, commit, and report `proposed` with the table of
lines kept, dropped and sent to tickets. Report `nothing` when no line survives the test; say what you read.

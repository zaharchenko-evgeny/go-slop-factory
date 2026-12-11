---
name: review-plan
description: "Cut a branch's change into units, prove the noise, group the units into concerns and list the uses the change can break (accio). Use when you review a PR, and before you write a PR body."
---

# Review plan

```bash
skills/review-plan/review-plan.py origin/<base> [--since <reviewed-head>] [--generated '<glob>']... [--json]
```

It reads the committed change `merge-base(origin/<base>, HEAD)..HEAD`; uncommitted files do not count, so commit
first. Pass each `limits.generated_paths` glob of the project descriptor as `--generated`. Exit `0`: the plan is
printed. Exit `2`: it could not run; the error is on stderr. Approach and lessons: Branch Deck's
[Change Review](https://github.com/develar/branch-deck/blob/main/docs/design/change-review.md).

## What it prints

- **shape**: the parts of the repository the change touches, with files, units and lines. Read it first.
- **concerns** in reading order, a concern that declares a name before the concerns that use it. Each holds its
  units; `joined by` names the evidence: a name the change declares (a new or changed form, a module-level
  binding) and its uses, a test and what it calls, a repeated edit, a doc or config that names a new identifier.
  A body change, a prose word or a library name joins nothing. Units no evidence joins stay in a concern of their
  file.
- **units** `U<n>`: each change is read once.
  - Python: a declaration `added` or `removed`, its form changed (`signature`), its form only extended by
    parameters with defaults (`widened`), or only its `body` changed; a module-level statement `changed`.
  - JSON and YAML: a changed key path. Markdown: a changed section. A new or deleted non-Python file: one unit.
    Any other file: its hunks.
  - `same edit as R<n>`: one edit repeated over several files; read it once.
  - `tests: n` or `untested`: the tests that reach the declaration (accio `tests`, only from a complete answer).
  - `*` with `--since`: new or changed since the reviewed head.
- **folded**: files with a proven reason that nothing in them needs reading: equal Python tokens and comments
  (formatting only), equal JSON or YAML data, Markdown equal without whitespace, a rename with equal content, a
  generated file (by `--generated` or its header). A file with no proof is never folded.
- **what can break**: for each public Python declaration whose form changed or that was removed, its uses left
  outside the change, each with `file:line`:
  - `breaks`: accio ties the use to the declaration and the call no longer binds its arguments.
  - `still binds`: accio ties the call and it still binds; no break.
  - `check`: accio ties the use but cannot say.
  - `name match only`: `git grep -w` finds the name and accio did not tie it (or accio is missing). Not a
    proof either way.
  The line after the name says how far to trust the list (`accio structural, complete`, or `git grep only`). A
  count is a lower bound; zero uses is never proof of safety. A `widened` form breaks no use and is not listed.
- **docs that name a changed declaration**: Markdown, reST and text files the PR did not change that name a
  public declaration whose form changed or that was removed, each `file:line`. A name match, not proof: read
  each and check that it still tells the truth.

## `--since`

`--since <reviewed-head>` compares the plan of the pair (merge-base, reviewed head) with the plan of (merge-base,
HEAD) by the fingerprints of the units. A merge of the base branch into the PR therefore adds nothing to read.
`dropped since review` lists units that were in the reviewed head and are gone.

## accio

The plan uses [accio](https://github.com/JetBrains/accio) (`skills/accio`) when it is installed and the working
tree equals `HEAD`; `install-accio.sh` installs it in role setup. Without it, the `what can break` line says why,
every use is `name match only` and no unit has tests. The rest of the plan does not need accio.

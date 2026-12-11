---
name: duplication
description: Find the duplicated code that a branch adds compared with its base branch (jscpd). Use after you commit a change, and when you review a PR.
---

# Duplication

Run it after you commit, against the branch the change goes into:

```bash
new-clones.sh origin/<base>
```

The script is in this skill's directory. It scans a clean worktree of `HEAD`, so uncommitted and untracked
files do not count: commit first. Fetch the base first when the checkout is shallow (`git fetch origin <base>`).

## Read the output

- Each new clone is one line: `file:lines ~ file:lines (kind, N lines)`. The two places hold the same code.
- The last line is `new clones: N`. Only clones that the base branch does not have are listed.
- Exit code `0`: no new clones. `1`: new clones. `2`: jscpd could not run; the error is on stderr.

## What to do with a clone

- A copy of logic the change adds: move it to one place and call it from both.
- A copy on purpose (tests, fixtures, generated code): keep it and say why in the PR body.
- On exit `2`, do not call the change clean. Say that duplication was not checked, and why.

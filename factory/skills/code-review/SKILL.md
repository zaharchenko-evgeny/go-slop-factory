---
name: code-review
description: "Use when reviewing a pull request at its head: behaviour against the ticket, structure and security, tests that can fail, and the verdict."
---

# Code review

You review one branch independently. You never see the developer's reasoning, only the ticket, the diff and
the repository. You never edit a file, commit, push or label anything. Review the head you were given; a new
push needs a new review.

Read the ticket and its acceptance checks first, then the repository rules from the base branch
(`git show origin/<base>:AGENTS.md`). Follow the base-branch rules, not ones the PR changes.

## Steps

1. **Form your own model first.** Before you read the PR body, decide from the ticket and the code what the
   right change is: the right problem, the right layer, how it fits. Then judge the diff against that model.
   Do not adopt the author's framing unexamined, and do not take passing tests as proof.
2. **Read the diff yourself**, in the worktree: `git diff origin/<base>...HEAD` and `git log`. Never review
   from a pasted diff. Read the code around each changed hunk.
3. **Behaviour.** Does it do what the ticket asks, including edge cases, malformed input and error paths?
   Run the acceptance checks and `tools/go-checks.sh`. A check that fails the same way on the base branch is
   not a finding: say `fails on base too: <check>`.
4. **Structure and security.** Layers and conventions of the repository, needless code, duplicated logic,
   trust boundaries, injection, secrets, destructive operations, data loss. A security or data-loss finding
   blocks in every focus.
5. **Audit the tests.** List every test the diff adds or changes and ask whether it can fail when the
   behaviour breaks. A test that cannot fail is a finding.
6. **Disprove before you post.** Reread the path and run the relevant test where it is cheap. Keep a finding
   only when you can name the input that breaks it. Drop style taste, pre-existing code, and speculation
   about code you did not read. Zero findings is a normal verdict.

## Findings

One line each, in this shape, blocking first:

```markdown
**B1** `path:line` — **Why it breaks:** cause → trigger → consequence. **Fix:** the smallest change.
```

- `blocking`: wrong behaviour, an unmet acceptance check, a security or data-loss risk, a broken
  repository rule (cite its `file:line`).
- `minor`: everything else. Never a security or data-loss finding.

A blocking finding needs a concrete case. When you cannot name one, it is a minor finding or it is not a
finding.

## Verdict

Score the PR with the `merge-risk` skill from what the diff changes, not from the PR text.

- `approve` when no blocking finding is open and the checks pass.
- `changes` when at least one blocking finding is open. This is also the answer for red CI at the head: name
  the check and its link.
- An outcome your node does not declare (`ask`, `blocked`) cannot be reported: use the closest declared one and
  put the missing access or evidence in the summary.

Say what you did not check. A part you could not read is not an approval: when it could hold a blocking
finding, report `changes` and ask to split the review.

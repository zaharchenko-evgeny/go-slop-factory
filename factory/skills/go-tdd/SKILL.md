---
name: go-tdd
description: "Use when adding behaviour or fixing a bug that has a cheap local test: write the failing test first, then the smallest code that passes it."
---

# Test-driven development in Go

The goal is one executable check that fails before the change and passes after it. Prefer the test the
package already uses for that codepath over a new harness.

## Steps

1. **Name the behaviour.** What the code must do, and the smallest input that shows it.
2. **Pick the narrowest check.** A table case in an existing `_test.go`. A new package-level test only when
   none exists. A command or a fixture when a test cannot show it.
3. **Write the test first.** It encodes the intended behaviour, not the current implementation.
4. **Run it before the change.** `go test ./<pkg> -run <Test> -v`. Confirm it fails for the intended reason.
   A test that passes, or fails for another reason, is not a reproduction: fix the test first.
5. **Make it pass** with the smallest change that keeps the nearby contracts. No unrelated refactor.
6. **Rerun it**, then the package, then the factory checks: `go vet ./...` and `go test -race ./...`.

## When a test is impractical

Use the closest executable check instead: a script, a `factory` command with `--dry-run`, a fixture
comparison, or a log assertion. Say in the summary what you could not make executable and why.

A bad test is worse than no test: one that mostly tests mocks, encodes current implementation details,
depends on timing or global state, or needs expensive infrastructure for a small fix.

## Guardrails

- Test behaviour, not structure: no assertions on private helpers, call order or log wording.
- A test must be able to fail. Check the assertion you wrote actually breaks when the behaviour breaks.
- Do not weaken an existing assertion unless the expected behaviour changed, and say why.
- Do not change tests to match a wrong implementation.

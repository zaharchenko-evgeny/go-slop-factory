# Shared lessons

Retro adds lessons here. Each lesson is one line: the rule and the reason.

- Run `go vet ./...` and `go test -race ./...` before every outcome. CI runs the same checks.
- Keep each change small and inside `factory/` unless the ticket names other paths.
- Pin a review verdict to the head you reviewed. A new push needs a new review.

# Shared brief for review-1 fix units (base b71480d on arch/decouple-core)

Goal of the whole run: a Go software factory where core/ is a tiny decision kernel, every domain, vendor and
agent-runtime concern lives in plugins, plugins easily declare their own effects and triggers (including
brand-new event kinds), and surfaces (local, air, future) integrate them through clear seams with no leakage.
A trigger or effect the selected surface cannot host fails `factory validate` and `deploy`.

Read first: AGENTS.md, GLOSSARY.md, docs/decouple/ARCHITECTURE.md, docs/decouple/PLAN.md (section "R"),
and the review: docs/decouple/review-1.html and the final review /tmp/gsf-review/final-review.md (findings cite file:line).

Rules for every unit:
- Work only in your own worktree and branch; commit in small steps (commit early); never push.
- Stay inside your file scope. Other units edit other files in parallel. If you must touch a file outside
  your scope, keep the edit minimal and list it in your reply.
- Migrate every caller and delete the old API in the same change (no shims). Name data shapes first.
- Pins, never -update unless the delta is intended and listed: go test ./factory -run 'TestCompiledIRGolden|TestAirApplyGolden'.
- Real factories stay valid: build ./cmd/factory and run `validate --all-surfaces` for
  -C factory and -C /Users/Evgenii.Zakharchenko/IdeaProjects/eval/offline-eval-factory (read-only); both exit 0.
- Equivalence: /tmp/gsf-review/lever/capture.sh <worktree> /tmp/gsf-review/<unit>-capture, then
  /tmp/gsf-review/lever/compare.sh /tmp/gsf-review/baseline /tmp/gsf-review/<unit>-capture prints nothing
  (run once, after your last commit; it reads live trackers read-only).
- Size gate internal/archtest TestCodeSize: after -update the allowlist may only lower/remove entries;
  new files <=450 lines, functions <=80.
- Bar: go build ./... && go vet ./... && go test -race -count=1 -timeout 30m ./... && gofmt -l . clean.
  A timing flake that passes alone may be reported, not fixed.
- Reply: commits, API changes, behavior deltas, golden/capture deltas, files touched outside scope, evidence.

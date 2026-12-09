# Handoff: core/plugin decoupling (2026-12-09)

## Where things are

- `main` (local, **not pushed**) = the decoupled architecture, HEAD `2c782b0`. 129 commits on top of the
  old main `4b8e03b`. Working tree clean.
- The pre-run uncommitted WIP of the main checkout is in `stash@{0}` (tracked) and
  `/tmp/gsf-main-untracked-backup` (untracked). Both are byte-identical to commit `af35f01`, which is in
  `main`, so they can be dropped (`git stash drop`).
- 23 worktrees `../gsf-*` and 25 `arch/*` branches from the run are merged and can be removed:
  `git worktree list | grep gsf- | awk '{print $1}' | xargs -n1 git worktree remove`, then
  `git branch --merged main | grep 'arch/' | xargs git branch -d`. `../go-slop-factory-arch` is the
  integration worktree (`arch/decouple-core` == main minus the last 2 doc commits).
- Trail: `docs/decouple/PLAN.md` (waves, done and next), `ARCHITECTURE.md` (target, as built),
  `LOG.md` (every decision with evidence), `review-1.html` (Opus architecture review),
  `review-final.md` (Opus pre-merge review). Read LOG.md first.

## What was built

- Core is the kernel: Compile, Decide, Engine, Deliveries + `core.DeliveryJournal`, `core.Domain`
  (Events, Effects, Sections, NodeKeys, Node hook, ...), compiled trigger plan `CompiledWorkflow.Triggers`,
  placement (`native` / `bridged` / `unsupported`), `PlacementSurface`. archtest forbids runtime, VCS,
  schedule and webhook identifiers in core, vendor names in core and the Air surface, and files >450 /
  functions >80 lines beyond a shrink-only allowlist (35 entries left).
- Kits: runtimekit (agents, roles, skills, MCPs, tools, executors, run store, `RuntimeSurface`), vcs
  (`vcs` section, `output`, branch naming), triggerkit (schedule grammar, webhooks, Air mapper slot keyed
  by the domain that owns the event kind), evalkit, observerkit, notifications (`air:` channel blocks).
- `factory validate [--surface S | --all-surfaces] [--json]`: offline; `doctor` and `deploy` use it and
  refuse unsupported triggers before any remote call.
- On Air, node starts are native-only (the reconcile session only acknowledges `run.start`, and Air has no
  active-run listing); rules can be bridged by reconcile probes. Opt-in `surfaces.<air>.heartbeat` cron
  for nodes that use `schedule.tick` as a heartbeat.

## Owner decisions waiting

1. **offline-eval on Air fails validate/deploy** (19 errors, intended truth; it never fired on Air):
   17 nodes list `schedule.tick` without `schedule:` → set `surfaces.air.heartbeat: "<cron>"`
   (one Air session per node per tick) or drop `schedule.tick` from their `on:`; `answers` and
   `docs-follow-up` in the YouTrack env need a YouTrack native mapping for `comment.by_person` /
   `ticket.closed` (event names not verified, so not guessed). Repo: `~/IdeaProjects/eval/offline-eval-factory`
   (not edited by this run).
2. Air isolation tier was set to `container` (Air docs name only an instance type): a node with
   `min_isolation: microvm` is refused on Air. Confirm.
3. Push `main`, or not.

## Next wave (why it was deferred is in the conversation summary: correctness first, no second user yet)

1. **Generated agent contract (S6) + `EffectSpec.Needs`** (biggest value). Add `EffectSpec.Args`
   (field → type, description) and `Needs` (`secret:X`, `egress:host`); fill them for every effect
   (trackerkit, vcs, ask, logs, notifications, plugins); generate `factory outcome` flags
   (`internal/cli/outcome.go`), the MCP `factory_outcome` schema (`internal/cli/mcp.go`) and a per-run node
   skill from `core.DescribeNode`; Air provisions secrets/egress from `Needs`. Delete the hand-wired lists.
2. **Local placement (S4)**: `EventSource` and trackers declare the kinds they emit; `local` implements
   `PlacementSurface` so a declared but unproduced kind is `unsupported`. Run both factories through validate
   and the lever; expect possible new failures.
3. Later, when a second user exists: plugin command slot (`factory ask` → askkit), `plugins/plugintest`.
4. Also open (review-final.md, air.md): Air agents get the unrendered role file (B1 in air.md); Air sends
   `"mcpConnectors": null`; `core.Domain` has 18 fields; vcs kit names github/gitlab for Air host provider
   (S7); size allowlist not empty (S10).

## How to verify any change

```
go build ./... && go vet ./... && go test -race -count=1 -timeout 30m ./... && gofmt -l .
go test ./factory -run 'TestCompiledIRGolden|TestAirApplyGolden'      # pins; -update only for intended deltas
go run ./cmd/factory -C factory validate --all-surfaces                # exit 0
go run ./cmd/factory -C ~/IdeaProjects/eval/offline-eval-factory validate --all-surfaces   # exit 1 until decision 1
```

Equivalence lever (doctor, local plans, describe per node, Air deploy requests against a fake Air, live
read-only `tick --all --dry-run`, for both factories):

```
docs/decouple/lever/capture.sh <worktree> /tmp/cap-new
docs/decouple/lever/compare.sh <baseline-dir> /tmp/cap-new     # prints DIFF/NEW lines; silence = identical
```

The original baseline (`/tmp/gsf-review/baseline`, from af35f01) may be gone after a reboot; regenerate a
baseline from the commit you compare against (`git worktree add /tmp/base <rev>` and capture it). The
current known deltas versus af35f01 are in LOG.md (offline-eval Air deploy now refused; slop intake trigger).
Capture needs `gh auth token` (GitHub) and `YOUTRACK_TOKEN` for the live dry tick; Air is faked.

## Gotchas

- Subagents: `google/gemini-4-neon` key is invalid, use `google-vertex/gemini-4-neon`. Opus reviews were
  twice blocked by a provider false positive; a narrower brief worked. Background jobs die on a session
  restart: brief units to commit early and keep uncommitted work recoverable.
- Parallel units: one worktree per unit, disjoint file scopes, shared brief template in
  `docs/decouple/lever/unit-brief-template.md`. Merge conflicts are usually in
  `internal/archtest/codesize_allowlist_test.go` (take either side, then
  `go test ./internal/archtest -run TestCodeSize -update` and confirm no entry was raised) and in test
  fixtures (moved keys go into `Config` maps; never overwrite `Factory.Config`, assign keys).
- Other Pi sessions share this repo; do branch work in a separate worktree.

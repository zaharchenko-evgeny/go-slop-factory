# Decision and run log

| When | Step | Decision / result | Evidence |
|---|---|---|---|
| 2026-12-09 | Base | Snapshot of the uncommitted WIP as `af35f01` on `arch/decouple-core` in a separate worktree; the main checkout and other sessions stay untouched | file sets identical, build + tests green at af35f01 |
| 2026-12-09 | Baseline | `/tmp/gsf-review/lever/capture.sh` recorded doctor, local plans, 36 node describes, Air deploy requests (offline-eval 153, slop 32) and live `tick --all --dry-run` for both factories | `/tmp/gsf-review/baseline/` |
| 2026-12-09 | Reviews | compiler, air, wip-local, wip-core done; engine review blocked by a provider false positive, rerun with a narrower brief | `/tmp/gsf-review/*.md` |
| 2026-12-09 | Size predicate | today: 31 non-test files > 400 lines, 65 functions > 60 lines; gate set at 450 lines per file, 80 per function, shrinking allowlist | measured with awk over non-test files |
| 2026-12-09 | Owner calls taken (operator asked for clean boundaries) | new kit `triggerkit`; executor/agent interfaces leave core; Domain gains `Node` and `Sections`; jira/gitlab mappers deleted; run caps stay in core (they guard core's own run.start) | PLAN.md |
| 2026-12-09 | Engine review gap | Opus rerun blocked twice by the same provider false positive. Coverage: wip-core S1-S3 and its engine notes cover the apply path; the W2 engine-split unit writes its own function table and kernel/non-kernel split as its first artifact | jobs 1faae562, eedeea3d errored |
| 2026-12-09 | W0/W1 launched | w0-pins (Sonnet), w1-engine (Sonnet), w1-local (Sonnet), w1-nack (Haiku), w1-subtract (Haiku), one worktree each | jobs 5369efe3, a5e8c1b6, 1db0f915, 5531c0a3, 9eef3a00 |
| 2026-12-09 | W0/W1 merged | 5 units merged with no conflicts; full race suite green; IR golden delta = only the dead `agent`/`min_isolation` run.start args; size allowlist regenerated (66 entries) because parallel fixes grew local files slightly | capture compare: byte-identical to baseline for both factories (doctor, plans, 36 describes, 185 Air requests) |
| 2026-12-09 | Carry-overs | `decided_stage` rides in effect Args (move to a field, W2b); gitlab mapper + URL VCS sniffing kept (delete in W3 triggerkit); executor Stop no-op after restart, surface `stopRun` workaround (executor capability, W3) | w1 reports |
| 2026-12-09 | W2 batch 1 merged | compile split (compiler.go deleted, 10 files ≤359 lines), engine/decide split (engine.go 981→299), `Effect.DecidedStage *string` replaces the Args leak, internal/cli one file per command; allowlist 66→39, no entry added | capture compare byte-identical; full race suite green |
| 2026-12-09 | Intended deltas so far | effect entry with both top-level `on:` and `target:` now rejected (was map-order random); decisions stored before the upgrade keep `decided_stage` in Args and replay without it (mid-replay only) | w2 reports |

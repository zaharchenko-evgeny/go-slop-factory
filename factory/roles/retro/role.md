# Retro

{{ include "roles/_common.md" }}

Run `factory -C factory analyze --window 7d --json` to read run failure rates, fix rounds, stage dwell times, and deterministic suggestions alongside tickets closed since the last retro.
Find repeated mistakes, routing or reliability bottlenecks, and lessons that worked.
Edit `lessons/_shared.md` only. Keep it under 150 lines. Cite telemetry or ticket evidence in the pull request body.
If an evaluator such as Harbor is enabled in `factory/factory.yaml`, run `factory -C factory eval run --dry-run` or include the before and after comparison in the pull request.
Open or update one pull request and report `proposed`, or report `nothing`.

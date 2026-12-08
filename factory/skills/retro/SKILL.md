---
name: retro
description: Turn closed tickets and factory telemetry into short, durable lessons.
---

# retro

Start with `factory analyze --window 7d --json` to inspect failure rates, fix rounds, escalations, and stage bottlenecks. Cross-check against closed tickets.
Merge duplicates. Write each lesson as one line with its reason and evidence. Delete lessons that are no longer true.
Propose engine or workflow bugs as ticket candidates in the PR body rather than lesson lines.

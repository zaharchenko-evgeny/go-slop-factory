# Background watcher reference

Use this reference when Pi's `factory_*` extension watch is unavailable (for example, another agent CLI or an `air` target) and your agent runtime supports async background subagents or background shell jobs.

## Single-writer state file

Store tracked tasks at `${FACTORY_STATE:-${XDG_STATE_HOME:-$HOME/.local/state}/factory}/<name>/workbench.json`. Only the main agent writes this file (write to a temp file and atomically rename). The background watcher reads it strictly read-only.

```json
{
  "tracked": {
    "local:T-1": {
      "stage": "in-dev",
      "notified_reply": false,
      "notified_waiting": false,
      "notified_overdue": false
    }
  }
}
```

- Submitting, attaching, or moving a task adds its `tracker:id` entry to `workbench.json`.
- If no watcher is running and `tracked` is non-empty, spawn one async background watcher running the script below, then return control to the user immediately.
- If a watcher is already running, do not kill or duplicate it when adding tasks or sending replies. It re-reads `workbench.json` on each 15s tick and picks up changes automatically.

## Read-only watch script

Works on both `local` and `air` targets by polling `factory status --json`, `factory task list --json`, and `factory task show <ref> --json` for tracked tasks that leave active stages. Pass either `-F <factory-name>` or `-C <dir>` via `TARGET_FLAG` and `TARGET_VAL`.

On `air`, every poll needs Air credentials. Export `AIR_BACKEND_TOKEN` / `AIR_AUTOMATIONS_TOKEN` / `AIR_GATEWAY_TOKEN` (or `AIR_API_TOKEN`) for the watcher's process, or make sure `jcp-mcp-bridge token --env prod --audience <audience>` works there (`JCP_MCP_CONFIG_DIR` set, browser login done). One `factory` process caches a minted token per audience for `extra.token_ttl` (default `10m`); each new `factory` invocation in the loop mints again, so a long watch is only cheap when the env token does not expire.

When a watch spans several factories, pass the same selection the Pi extension uses to every `overview` call: `factory --json overview --only <name>[,<name>]` (repeatable, and `-F <name> overview` means only that factory; an unknown name exits 2). Narrow the watch instead of running `factory registry remove`, which would silence the factory for every other session too. A factory that cannot initialize here (for example `air` without `AIR_BACKEND_TOKEN`) then no longer turns each tick into an error wake.

```sh
python3 - "$TARGET_FLAG" "$TARGET_VAL" "$SURFACE" "$WORKBENCH_JSON" <<'PY'
import json, os, subprocess, sys, time

target_flag, target_val, surface, state_path = sys.argv[1:5]
base = ["factory", target_flag, target_val] + (["--surface", surface] if surface else []) + ["--json"]
deadline = time.monotonic() + 600

def run_json(*args):
    p = subprocess.run(base + list(args), capture_output=True, text=True)
    if p.returncode != 0:
        return None, (p.stderr or p.stdout).strip()
    return json.loads(p.stdout), None

while True:
    tracked_cfg = {}
    if os.path.exists(state_path):
        with open(state_path) as f:
            tracked_cfg = (json.load(f) or {}).get("tracked") or {}
    refs = set(tracked_cfg.keys())
    if not refs:
        print(json.dumps({"wake": ["idle"], "tasks": {}})); sys.exit(0)

    st, err = run_json("status")
    if err:
        print(json.dumps({"wake": ["cli_error"], "error": err})); sys.exit(0)
    tl, err = run_json("task", "list")
    if err:
        print(json.dumps({"wake": ["cli_error"], "error": err})); sys.exit(0)

    live = {}
    for g in tl.get("stages") or []:
        for t in g.get("tasks") or []:
            key = f'{t["tracker"]}:{t["id"]}'
            if key in refs:
                live[key] = {
                    "stage": t["stage"], "kind": g.get("kind", "unknown"),
                    "title": t.get("title", ""), "url": t.get("url", ""),
                    "needs_reply": bool(t.get("needs_reply")),
                    "overdue": bool(t.get("overdue")), "age_m": round(t.get("stage_age_minutes", 0), 1),
                    "pr": t.get("pr"),
                }

    reasons = []
    if not st.get("running") or "halted=true" in (st.get("detail") or ""):
        reasons.append("factory_stopped_or_halted")
    if tl.get("errors"):
        reasons.append("task_list_errors")

    if not tl.get("errors"):
        for key in sorted(refs - set(live)):
            detail, derr = run_json("task", "show", key)
            if derr:
                reasons.append(f"show_error:{key}:{derr}")
                continue
            t = detail.get("task") or {}
            live[key] = {
                "stage": t.get("stage", ""), "kind": "final",
                "title": t.get("title", ""), "url": t.get("url", ""),
                "needs_reply": False, "overdue": False, "age_m": 0,
                "pr": detail.get("pr"),
            }

    for key, t in live.items():
        prev = tracked_cfg.get(key) or {}
        if t["needs_reply"] and not prev.get("notified_reply"):
            reasons.append(f"needs_reply:{key}")
        if t["overdue"] and not prev.get("notified_overdue"):
            reasons.append(f"overdue:{key}")
        if t["kind"] == "final":
            reasons.append(f"finished:{key}:{t['stage']}")
        elif prev.get("stage") and prev["stage"] != t["stage"]:
            reasons.append(f"stage_changed:{key}:{prev['stage']}->{t['stage']}")
        elif t["kind"] == "waiting" and not t["needs_reply"] and not prev.get("notified_waiting"):
            reasons.append(f"waiting:{key}:{t['stage']}")

    if reasons or time.monotonic() >= deadline:
        print(json.dumps({
            "wake": reasons or ["timeout"],
            "status": st, "errors": tl.get("errors") or [], "tasks": live,
        }))
        sys.exit(0)
    time.sleep(15)
PY
```

## Handling wakes

1. Update `workbench.json`:
   - Update `stage` for changed tasks.
   - Set `notified_reply: true`, `notified_waiting: true`, or `notified_overdue: true` for alerts just shown to the user so the next watcher keeps monitoring other tasks without re-firing on the same alert.
   - Clear `notified_reply: false` once a user reply is sent.
   - Remove finished tasks from `tracked`.
2. Route each wake event through Sections 4 and 6 of `SKILL.md`.
3. If `tracked` still has active tasks and `status.running` is true, spawn the next background watcher and yield control immediately.

#!/usr/bin/env bash
# Print the duplicated code that HEAD adds compared with <base-ref> (jscpd --baseline-from-ref).
# It scans a clean worktree of HEAD, so untracked and uncommitted files do not count: commit first.
# Output: one line per new clone, `file:lines ~ file:lines (kind, N lines)`, then `new clones: N`.
# Exit 0: no new clones. 1: new clones. 2: jscpd or the report could not run.
set -uo pipefail

base=${1:-}
[ -n "$base" ] || { echo "usage: new-clones.sh <base-ref>" >&2; exit 2; }
command -v jscpd >/dev/null 2>&1 || { echo "new-clones: jscpd is not installed (roles/<role>/setup.sh)" >&2; exit 2; }
command -v uv >/dev/null 2>&1 || { echo "new-clones: uv is not installed" >&2; exit 2; }
top=$(git rev-parse --show-toplevel 2>/dev/null) || { echo "new-clones: not in a git repository" >&2; exit 2; }

tmp=$(mktemp -d) || exit 2
cleanup() { git -C "$top" worktree remove --force "$tmp/tree" >/dev/null 2>&1; rm -rf "$tmp"; }
trap cleanup EXIT

git -C "$top" worktree add --quiet --detach "$tmp/tree" HEAD >"$tmp/log" 2>&1 ||
  { echo "new-clones: git worktree add failed: $(tail -n 3 "$tmp/log")" >&2; exit 2; }
if ! (cd "$tmp/tree" && jscpd . --baseline-from-ref "$base" --reporters json --output "$tmp/out") >"$tmp/log" 2>&1; then
  echo "new-clones: jscpd failed: $(tail -n 3 "$tmp/log")" >&2
  exit 2
fi

uv run --quiet --no-project --python 3.12 python - "$tmp/out/jscpd-report.json" <<'PY'
import json, sys

try:
    clones = [d for d in json.load(open(sys.argv[1]))["duplicates"] if d.get("isNew")]
except (OSError, ValueError, KeyError) as e:
    print(f"new-clones: cannot read the jscpd report: {e}", file=sys.stderr)
    sys.exit(2)
where = lambda f: f"{f['name']}:{f['start']}-{f['end']}"
for d in clones:
    print(f"{where(d['firstFile'])} ~ {where(d['secondFile'])} ({d.get('kind', 'exact')}, {d['lines']} lines)")
print(f"new clones: {len(clones)}")
sys.exit(1 if clones else 0)
PY

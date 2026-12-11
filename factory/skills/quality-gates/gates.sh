#!/usr/bin/env bash
# Run the quality gates that fit the files changed since a base ref.
# Usage: gates.sh <base-ref> [--with <tool>]...
#   --with enables an optional gate: ty deptry kubeconform check-jsonschema diff-cover lychee
# Output: one line per finding "tool path:line rule message"; then "not-run: <tool> <reason>" lines.
# Exit: 0 clean, 1 findings, 2 a selected gate could not run (and no findings).
# Word splitting of file lists is intended; normalisers run through "norm_$tool".
# shellcheck disable=SC2046,SC2086,SC2254,SC2317,SC2015
set -u

[ $# -ge 1 ] || { echo "usage: gates.sh <base-ref> [--with <tool>]..." >&2; exit 64; }
base=$1; shift
with=" "
while [ $# -gt 0 ]; do
  [ "$1" = "--with" ] && [ $# -ge 2 ] || { echo "usage: gates.sh <base-ref> [--with <tool>]..." >&2; exit 64; }
  with="$with$2 "; shift 2
done
git rev-parse --verify --quiet "$base^{commit}" >/dev/null || { echo "gates.sh: unknown ref: $base" >&2; exit 64; }
cd "$(git rev-parse --show-toplevel)" || exit 64
export PATH="$HOME/.local/bin:$PATH"

work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
findings=$work/findings; notrun=$work/notrun; : > "$findings"; : > "$notrun"

# vendored <file>: true when a directory above the file holds a `.vendored` file (an unchanged upstream copy)
vendored() {
  d=$(dirname "$1")
  while [ "$d" != . ] && [ "$d" != / ]; do [ -f "$d/.vendored" ] && return 0; d=$(dirname "$d"); done
  return 1
}

# Changed files: committed since the merge base, plus uncommitted and untracked ones. Deleted files and vendored
# copies are left out.
{ git diff --name-only --diff-filter=ACMR "$base...HEAD"
  git diff --name-only --diff-filter=ACMR HEAD
  git ls-files --others --exclude-standard; } | sort -u | while IFS= read -r f; do [ -f "$f" ] && ! vendored "$f" && echo "$f"; done > "$work/changed"

# pick <glob>...: the changed files matching one of the shell patterns (a "/" in a pattern may match across dirs)
pick() {
  while IFS= read -r f; do
    for g in "$@"; do case $f in $g) echo "$f"; break ;; esac; done
  done < "$work/changed"
}

# gate <tool> <command> <file>...  Runs the command on the files and turns the lines that match the tool's
# format (norm_<tool> below) into "tool path:line rule message". A failed run with no such line is "not-run".
gate() {
  tool=$1 cmd=$2; shift 2
  [ $# -gt 0 ] || return 0
  command -v "${cmd%% *}" >/dev/null 2>&1 || { echo "not-run: $tool not installed" >> "$notrun"; return 0; }
  out=$($cmd "$@" 2>&1); rc=$?
  lines=$(printf '%s\n' "$out" | "norm_$tool")
  if [ -n "$lines" ]; then printf '%s\n' "$lines" >> "$findings"
  elif [ $rc -ne 0 ]; then echo "not-run: $tool failed (exit $rc): $(printf '%s' "$out" | head -n 1)" >> "$notrun"; fi
}
# rawgate: for tools with no stable line format. A failing run is a finding: every output line is one.
rawgate() { # <tool> <command> <file>...
  tool=$1 cmd=$2; shift 2
  [ $# -gt 0 ] || return 0
  command -v "${cmd%% *}" >/dev/null 2>&1 || { echo "not-run: $tool not installed" >> "$notrun"; return 0; }
  out=$($cmd "$@" 2>&1) && return 0
  printf '%s\n' "${out:-failed}" | sed -E -e '/^[[:space:]]*$/d' -e "s/^/$tool - - /" >> "$findings"
}

# Normalisers: tool output on stdin; lines in the tool's format become findings, other lines are dropped.
norm_shellcheck()  { sed -E -n 's/^([^:]+):([0-9]+):[0-9]+: [a-z]+: (.*) \[(SC[0-9]+)\]$/shellcheck \1:\2 \4 \3/p'; }
norm_hadolint()    { sed -E -n 's/^([^ :]+):([0-9]+) ([A-Z0-9]+) [a-z]+: (.*)$/hadolint \1:\2 \3 \4/p'; }
norm_jactionlint() { sed -E -n 's/^([^ :]+):([0-9]+):[0-9]+: (.*) \[([^]]+)\]$/jactionlint \1:\2 \4 \3/p'; }
norm_rumdl()       { sed -E -n 's/^([^ :]+):([0-9]+):[0-9]+: \[([A-Za-z0-9]+)\] (.*)$/rumdl \1:\2 \3 \4/p'; }
norm_typos()       { sed -E -n 's/^([^ :]+):([0-9]+):[0-9]+: error: (.*)$/typos \1:\2 typo \3/p'; }
# JSON reports: one "key": value per line. jfield strips key, quotes and comma; a record is printed at its last field.
JF='function jfield(l) { sub(/^[^:]*: */, "", l); sub(/,$/, "", l); gsub(/^"|"$/, "", l); gsub(/\\"/, "\"", l); return l }'
norm_json_betterleaks() { awk "$JF"'
  /"RuleID":/ { r = jfield($0) } /"Description":/ { d = jfield($0) } /"StartLine":/ { n = jfield($0) }
  /^ *"File":/ { print "betterleaks " jfield($0) ":" n " " r " " d }'; }
norm_agnix() { awk "$JF"'
  /"level":/ { v = jfield($0) } /"file":/ { f = jfield($0) } /"line":/ { n = jfield($0) }
  /"message":/ { print "agnix " f ":" n " " v " " jfield($0) }'; }
norm_ty()          { sed -E -n \
  -e 's/^([^ :]+):([0-9]+):[0-9]+: [a-z-]+\[([^]]+)\]:? (.*)$/ty \1:\2 \3 \4/p' \
  -e 's/^([^ :]+):([0-9]+):[0-9]+: ([a-z-]+):? (.*)$/ty \1:\2 \3 \4/p'; }

# Mandatory gates, chosen by path.
gate shellcheck "shellcheck -f gcc" $(pick '*.sh')
gate hadolint "hadolint --no-color" $(pick 'Dockerfile*' '*/Dockerfile*' '*.dockerfile')
gate jactionlint "jactionlint" $(pick '.github/workflows/*')
gate rumdl "rumdl check --no-cache" $(pick '*.md')
gate typos "typos --format brief" $(cat "$work/changed")

gate agnix "agnix --format json" $(pick '*SKILL.md' '*AGENTS.md' '*CLAUDE.md' '*.mcp.json' '*mcp.json' '*mcp*.json')

# betterleaks scans the commits since the merge base, the uncommitted changes of tracked files, and untracked files.
if [ -s "$work/changed" ]; then
  if command -v betterleaks >/dev/null 2>&1; then
    bl() { betterleaks "$@" --no-banner --no-color -l error -f json -r "$work/one.json" >/dev/null 2>&1; [ -s "$work/one.json" ] && cat "$work/one.json" >> "$work/leaks.json"; rm -f "$work/one.json"; }
    : > "$work/leaks.json"
    bl git --log-opts="$(git merge-base "$base" HEAD)..HEAD" .
    bl git --pre-commit .
    for f in $(git ls-files --others --exclude-standard); do bl dir "$f"; done
    norm_json_betterleaks < "$work/leaks.json" >> "$findings"
  else echo "not-run: betterleaks not installed" >> "$notrun"; fi
fi

# osv-scanner reads the changed lock files.
for lock in $(pick 'uv.lock' '*/uv.lock' 'package-lock.json' '*/package-lock.json'); do
  rawgate osv-scanner "osv-scanner scan source -L" "$lock"
done

# Optional gates.
enabled() { case $with in *" $1 "*) return 0 ;; esac; return 1; }
{
  if enabled ty; then
    ty_files=$(pick '*.py')
    if [ -n "$ty_files" ]; then
      if [ -f uv.lock ] && [ ! -d .venv ]; then
        if ! uv sync --frozen --quiet > "$work/ty-sync" 2>&1; then
          first=$(sed -n '1p' "$work/ty-sync")
          echo "not-run: ty uv sync failed (${first:-no output})" >> "$notrun"
          ty_files=
        fi
      fi
      [ -z "$ty_files" ] || gate ty "ty check --output-format concise" $ty_files
    fi
  fi
  enabled deptry && [ -f pyproject.toml ] && [ -n "$(pick '*.py' 'pyproject.toml')" ] && rawgate deptry deptry .
  enabled kubeconform && rawgate kubeconform "kubeconform -ignore-missing-schemas -summary" $(pick 'k8s/*.y*ml' '*/k8s/*.y*ml' 'manifests/*.y*ml' '*/manifests/*.y*ml')
  enabled check-jsonschema && rawgate check-jsonschema "check-jsonschema --builtin-schema vendor.github-workflows" $(pick '.github/workflows/*')
  enabled lychee && rawgate lychee "lychee --offline --no-progress" $(pick '*.md')
  if enabled diff-cover; then
    if [ -f coverage.xml ]; then rawgate diff-cover diff-cover coverage.xml "--compare-branch=$base" --fail-under=100
    else echo "not-run: diff-cover no coverage.xml in the repository root" >> "$notrun"; fi
  fi
}
for t in $with; do case $t in ty|deptry|kubeconform|check-jsonschema|diff-cover|lychee) ;; *) echo "not-run: $t unknown --with tool" >> "$notrun" ;; esac; done

sort -u "$findings"
if [ -s "$notrun" ]; then echo; sort -u "$notrun"; fi
[ -s "$findings" ] && exit 1
[ -s "$notrun" ] && exit 2
exit 0

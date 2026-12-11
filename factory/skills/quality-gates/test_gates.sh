#!/usr/bin/env bash
# Test gates.sh in a temporary git repository: a bad .sh, a bad Dockerfile and a fake secret must be
# reported with exit 1 (the secret is committed); on a clean branch there is no finding. A tool that is not installed is skipped with a message.
# shellcheck disable=SC2016  # the printf formats hold literal $ on purpose
set -eu
here=$(cd "$(dirname "$0")" && pwd)
export PATH="$HOME/.local/bin:$PATH"
command -v shellcheck >/dev/null 2>&1 || { echo "FAIL: shellcheck is required (uv tool install shellcheck-py==0.10.0.1)" >&2; exit 1; }

repo=$(mktemp -d); test_home=$(mktemp -d); trap 'rm -rf "$repo" "$test_home"' EXIT
cd "$repo"
git init -q -b main
git config user.email t@example.com; git config user.name t
echo base > README.md
git add -A && git commit -q -m base
git checkout -q -b work

printf '#!/usr/bin/env bash\necho $1\n' > bad.sh                       # SC2086: unquoted
printf 'FROM ubuntu\nRUN apt-get install curl\n' > Dockerfile            # DL3006, DL3008, DL3015...
token="ghp_$(printf 'aB3dE5gH7jK9mN1pQ3sT5vW7yZ9bC1dE3fG5')"          # built here so this file holds no secret
printf 'token = "%s"\n' "$token" > config.toml
printf '# Skill\n' > SKILL.md                                           # no frontmatter
printf 'print("ty fixture")\n' > t.py
touch uv.lock
mkdir -p "$test_home/.local/bin"
ln -s "$(command -v shellcheck)" "$test_home/.local/bin/shellcheck"
cat > "$test_home/.local/bin/uv" <<'EOF'
#!/usr/bin/env bash
mkdir -p .venv
EOF
cat > "$test_home/.local/bin/ty" <<'EOF'
#!/usr/bin/env bash
cat <<'OUTPUT'
t.py:3:1: error[missing-attribute] Unresolved attribute `b` on type `A`
t.py:4:1: error[invalid-argument-type] Expected `str`, found `int`
Found 2 diagnostics
OUTPUT
EOF
chmod +x "$test_home/.local/bin/uv" "$test_home/.local/bin/ty"
HOME="$test_home"; export HOME
git add -A && git commit -q -m bad                                     # the secret is committed, not just changed

fails=0
expect() { # <tool> <pattern in findings>
  if command -v "$1" >/dev/null 2>&1; then
    if printf '%s\n' "$out" | grep -q "^$1 $2"; then echo "ok: $1 reported"
    else echo "FAIL: $1 did not report" >&2; fails=$((fails + 1)); fi
  else echo "skip: $1 not installed here"; fi
}

rc=0; out=$(bash "$here/gates.sh" main --with ty) || rc=$?
printf '%s\n' "$out"
[ "$rc" -eq 1 ] || { echo "FAIL: expected exit 1, got $rc" >&2; fails=$((fails + 1)); }
expect shellcheck 'bad.sh:2 SC2086'
expect hadolint 'Dockerfile:[0-9]* DL'
expect betterleaks 'config.toml:1'
expect agnix 'SKILL.md:1 error'
expect ty 't.py:3 missing-attribute Unresolved attribute'
expect ty 't.py:4 invalid-argument-type Expected'
if printf '%s\n' "$out" | grep -q '^not-run: ty'; then echo "FAIL: ty was not parsed" >&2; fails=$((fails + 1)); fi

git checkout -q -b clean main                                          # history holds no secret on this branch
printf '#!/usr/bin/env bash\necho "$1"\n' > bad.sh
printf 'FROM ubuntu:24.04\nRUN apt-get update && apt-get install -y --no-install-recommends curl=8.5.0-2ubuntu10.6 && rm -rf /var/lib/apt/lists/*\nUSER 65534\nHEALTHCHECK NONE\n' > Dockerfile
echo 'token = "from the environment"' > config.toml
printf -- '---\nname: skill\ndescription: Use when testing the gates, to check that a fixed tree is clean.\n---\n\n# Skill\n' > SKILL.md
git add -A && git commit -q -m fixed

rc=0; out=$(bash "$here/gates.sh" main) || rc=$?
printf '%s\n' "$out"
if printf '%s\n' "$out" | grep -qE '^[a-z]+ [^ ]+:[0-9]+ '; then echo "FAIL: findings after the fix" >&2; fails=$((fails + 1)); fi
# Exit 2 is fine only when every not-run gate is a tool missing on this machine.
if [ "$rc" -eq 2 ] && printf '%s\n' "$out" | grep '^not-run:' | grep -qv 'not installed'; then
  echo "FAIL: a gate failed to run" >&2; fails=$((fails + 1))
elif [ "$rc" -ne 0 ] && [ "$rc" -ne 2 ]; then echo "FAIL: expected exit 0 or 2, got $rc" >&2; fails=$((fails + 1)); fi

if [ "$fails" -ne 0 ]; then echo "$fails failure(s)" >&2; exit 1; fi
echo PASS

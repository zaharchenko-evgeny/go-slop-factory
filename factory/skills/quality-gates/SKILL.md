---
name: quality-gates
description: Run the linters and scanners that fit the files you changed (shellcheck, hadolint, jactionlint, rumdl, typos, agnix, betterleaks, osv-scanner). Use before you open a PR or approve one.
---

# Quality gates

Run the gates on a change before you open a PR, and when you review one.

```bash
skills/quality-gates/gates.sh <base-ref> [--with <tool>]...
```

`<base-ref>` is the branch the change goes into (for example `origin/main`). The script lists the files
changed since that ref, including uncommitted ones, and runs only the gates that fit their paths. Tools
come from `environments/setup.sh`; a tool that is not installed is reported, not skipped silently.

`--with` turns on a gate that is off by default: `ty`, `deptry`, `kubeconform`, `check-jsonschema`,
`diff-cover` (needs `coverage.xml`), `lychee` (offline link check). Use them when the change touches
Python, Kubernetes manifests, workflows, coverage or Markdown links.

## Read the output

- Each finding is one line: `tool path:line rule message`.
- After a blank line, `not-run: <tool> <reason>` lines name a gate that was selected but could not run.
- Exit code `0`: clean. `1`: findings. `2`: a gate could not run and there are no findings.

## What is in scope

Only a finding on a line you changed is in scope. A finding on an old line is not yours: leave it, and do
not fix it in this change. Fix the findings in scope, or say in the PR why one stays. A secret finding is
always in scope; remove the secret, and tell a person that it must be rotated.

On exit `2`, do not call the change clean. Say which gate did not run and why.

## Configure ty

When `ty` is selected and changed Python files are present, the gate runs
`uv sync --frozen --quiet` first if the repository has `uv.lock` but no `.venv`.
If sync fails, ty is reported as `not-run` with the first line of the error.

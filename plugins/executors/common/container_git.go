package common

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

const ContainerWorkspaceRoot = "/workspace"

// IdleUnpushedScript counts the unpushed commits of every repository under the workspace root of
// a target nobody is running in, whose workspace spec is no longer recorded. It prints one number
// and fails when a repository cannot be inspected, because an unread workspace is not an empty one.
const IdleUnpushedScript = `set -eu
_total=0
for _dir in ` + ContainerWorkspaceRoot + `/*/ ` + ContainerWorkspaceRoot + `/.[!.]*/; do
	[ -d "$_dir/.git" ] || continue
	_n="$(git -C "$_dir" rev-list --count HEAD --not --remotes)"
	_total=$((_total + _n))
done
printf '%s\n' "$_total"
`

func validateSparsePaths(repoName string, sparse []string) error {
	for _, p := range sparse {
		if p == "" {
			return fmt.Errorf("repo %q has empty sparse path", repoName)
		}
		if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
			return fmt.Errorf("repo %q sparse path %q must be relative", repoName, p)
		}
		if strings.ContainsAny(p, "\n\r\x00") {
			return fmt.Errorf("repo %q sparse path %q contains invalid control character", repoName, p)
		}
		norm := strings.ReplaceAll(p, `\`, "/")
		if slices.Contains(strings.Split(norm, "/"), "..") {
			return fmt.Errorf("repo %q sparse path %q escapes repository root", repoName, p)
		}
	}
	return nil
}

// ContainerWorkspace computes container-internal paths under /workspace/<repo> without creating
// any host git mirror or host worktree.
func ContainerWorkspace(spec runtimekit.WorkspaceSpec) (runtimekit.Workspace, error) {
	if spec.FactoryName == "" || spec.RunID == "" {
		return runtimekit.Workspace{}, errors.New("workspace spec needs factory name and run id")
	}
	ws := runtimekit.Workspace{
		RunID: spec.RunID, RootDir: ContainerWorkspaceRoot,
		RepoDirs: map[string]string{}, ReadOnlySet: map[string]bool{}, Meta: map[string]string{"checkout": "container"},
		SkillsDir: spec.SkillsDir, ConfigDir: spec.ConfigDir,
	}
	seen := map[string]bool{}
	for _, r := range spec.Environment.Repos {
		if r.Name == "" || r.URL == "" || strings.ContainsAny(r.Name, `/\`) || r.Name == "." || r.Name == ".." || r.Name == ".git" {
			return ws, fmt.Errorf("invalid repo spec %+v", r)
		}
		if seen[r.Name] {
			return ws, fmt.Errorf("duplicate repo name %q", r.Name)
		}
		if err := validateSparsePaths(r.Name, r.Sparse); err != nil {
			return ws, err
		}
		seen[r.Name] = true
		dir := path.Join(ContainerWorkspaceRoot, r.Name)
		ws.RepoDirs[r.Name] = dir
		if r.Write {
			ws.WriteRepos = append(ws.WriteRepos, r.Name)
		} else {
			ws.ReadOnlySet[r.Name] = true
		}
	}
	if len(ws.WriteRepos) > 0 && spec.Branch == "" {
		return ws, errors.New("a writable repo requires spec.Branch")
	}
	switch len(ws.WriteRepos) {
	case 0:
		ws.WorkDir = ContainerWorkspaceRoot
		if len(spec.Environment.Repos) > 0 {
			ws.WorkDir = ws.RepoDirs[spec.Environment.Repos[0].Name]
		}
	case 1:
		ws.WriteRepo = ws.WriteRepos[0]
		ws.WorkDir = ws.RepoDirs[ws.WriteRepo]
	default:
		ws.WriteRepo = ws.WriteRepos[0]
		ws.WorkDir = ContainerWorkspaceRoot
	}
	if spec.TaskKey != "" {
		ws.Meta["task_key"] = spec.TaskKey
	}
	return ws, nil
}

// ContainerMounts returns only the small host metadata mounts needed for container-local checkouts
// (never mounting host repos or host mirrors), plus the definition at its host path and the engine
// binary at EngineBinDir/factory, both read-only. mountTools works as it does for Mounts.
func ContainerMounts(spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace, cfg Config, mountTools bool) []RepoMount {
	var out []RepoMount
	seen := map[string]bool{}
	add := func(p string, ro bool) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, RepoMount{Path: p, ReadOnly: ro})
	}
	if spec.TaskRoot != "" {
		// Reused task containers mount the task metadata root once so every run's cfg/skills
		// subdirectories become visible without recreating the container.
		add(spec.TaskRoot, false)
	} else {
		add(ws.ConfigDir, false)
		add(ws.SkillsDir, true)
	}
	add(spec.DefinitionDir, true)
	if spec.EngineBinary != "" {
		out = append(out, RepoMount{Path: spec.EngineBinary, Target: EngineBinPath, ReadOnly: true})
	}
	if mountTools {
		out = append(out, RepoMount{Path: ToolsDir(spec, cfg), Target: ContainerToolsRoot})
	}
	return out
}

const askPassPrelude = `set -eu
export GIT_TERMINAL_PROMPT=0
_askpass=""
if [ -n "${GH_TOKEN:-}${GITHUB_TOKEN:-}" ]; then
  _askpass="$(mktemp)"
  cat > "$_askpass" <<'EOF'
#!/bin/sh
case "$1" in
  *Username*) printf '%s\n' "x-access-token" ;;
  *) printf '%s\n' "${GH_TOKEN:-${GITHUB_TOKEN:-}}" ;;
esac
EOF
  chmod 700 "$_askpass"
  export GIT_ASKPASS="$_askpass"
  trap 'rm -f "$_askpass"' EXIT
fi
`

func writeCloneAndSparse(b *strings.Builder, r core.RepoSpec, qdir, qurl string) {
	var flags []string
	if !r.Write {
		flags = append(flags, "--depth", "1")
	}
	if len(r.Sparse) > 0 {
		flags = append(flags, "--filter=blob:none", "--sparse")
	}
	flagStr := ""
	if len(flags) > 0 {
		flagStr = strings.Join(flags, " ") + " "
	}
	fmt.Fprintf(b, "if [ ! -d %s/.git ]; then git clone --quiet %s%s %s; fi\n", qdir, flagStr, qurl, qdir)
	if len(r.Sparse) > 0 {
		qsparse := make([]string, len(r.Sparse))
		for i, p := range r.Sparse {
			qsparse[i] = ShQuote(p)
		}
		fmt.Fprintf(b, "git -C %s sparse-checkout set --cone %s\n", qdir, strings.Join(qsparse, " "))
	}
}

func repoBaseExpr(r core.RepoSpec, qdir string) string {
	if r.Branch != "" {
		return ShQuote(r.Branch)
	}
	return `$(git -C ` + qdir + ` symbolic-ref --short refs/remotes/origin/HEAD | sed 's|^origin/||')`
}

// ContainerPrepareScript returns a POSIX sh script that clones/fetches all environment repos inside
// /workspace inside the container and records pre-run SHAs under ws.ConfigDir for hygiene checks.
func ContainerPrepareScript(spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace) string {
	var b strings.Builder
	b.WriteString(askPassPrelude)
	fmt.Fprintf(&b, "mkdir -p %s\n", ShQuote(ContainerWorkspaceRoot))
	metaDir := ws.ConfigDir
	if metaDir != "" {
		fmt.Fprintf(&b, "mkdir -p %s\n", ShQuote(metaDir))
	}
	for _, r := range spec.Environment.Repos {
		dir := ws.RepoDirs[r.Name]
		qdir, qurl := ShQuote(dir), ShQuote(r.URL)
		writeCloneAndSparse(&b, r, qdir, qurl)
		baseExpr := repoBaseExpr(r, qdir)
		if r.Write {
			fmt.Fprintf(&b, "git -C %s fetch --quiet --prune origin\n", qdir)
			qbr := ShQuote(spec.Branch)
			fmt.Fprintf(&b, "_base=%s\n", baseExpr)
			fmt.Fprintf(&b, "if git -C %s rev-parse --verify --quiet \"refs/remotes/origin/\"%s^{commit} >/dev/null; then _start=\"refs/remotes/origin/\"%s; else _start=\"refs/remotes/origin/$_base\"; fi\n", qdir, qbr, qbr)
			if spec.Detach {
				fmt.Fprintf(&b, "git -C %s checkout --quiet --detach \"$_start\"\n", qdir)
			} else {
				fmt.Fprintf(&b, "git -C %s checkout --quiet -B %s \"$_start\"\n", qdir, qbr)
			}
			if metaDir != "" {
				fmt.Fprintf(&b, "git -C %s rev-parse HEAD > %s\n", qdir, ShQuote(filepath.Join(metaDir, ".pre_write_head_"+r.Name)))
			}
		} else {
			if r.Branch != "" {
				refspec := ShQuote("+refs/heads/" + r.Branch + ":refs/remotes/origin/" + r.Branch)
				fmt.Fprintf(&b, "git -C %s fetch --quiet --depth 1 origin %s\n", qdir, refspec)
			} else {
				fmt.Fprintf(&b, "git -C %s fetch --quiet --depth 1 --prune origin\n", qdir)
			}
			fmt.Fprintf(&b, "_base=%s\n", baseExpr)
			fmt.Fprintf(&b, "_want=\"$(git -C %s rev-parse \"refs/remotes/origin/$_base\")\"\n", qdir)
			fmt.Fprintf(&b, "if [ \"$(git -C %s rev-parse --verify --quiet HEAD || true)\" != \"$_want\" ]; then git -C %s checkout --quiet --detach \"refs/remotes/origin/$_base\"; fi\n", qdir, qdir)
			if metaDir != "" {
				fmt.Fprintf(&b, "git -C %s rev-parse HEAD > %s\n", qdir, ShQuote(filepath.Join(metaDir, ".pre_ro_"+r.Name)))
			}
		}
	}
	return b.String()
}

// SetupScriptPath is the environment's setup script inside a target whose definition sits at def,
// or empty when the environment declares none.
func SetupScriptPath(def string, spec runtimekit.WorkspaceSpec) string {
	rel := strings.TrimSpace(spec.Environment.Setup)
	if rel == "" || def == "" {
		return ""
	}
	return filepath.Join(def, rel)
}

// SetupScript runs the environment's setup script at path p in the workspace root root, so it sees
// every checked-out repository. A host checkout roots at the host worktree, and the subshell keeps
// the agent's own working directory.
func SetupScript(root, p string) string {
	return "(cd " + ShQuote(root) + " && sh " + ShQuote(p) + ")"
}

// ContainerEnvBakeScript returns a POSIX sh script that clones/checkouts all environment repos
// into /workspace and runs the environment's setup script so the resulting sandbox can be saved as a shared template.
func ContainerEnvBakeScript(spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace) string {
	var b strings.Builder
	b.WriteString(askPassPrelude)
	fmt.Fprintf(&b, "mkdir -p %s\n", ShQuote(ContainerWorkspaceRoot))
	for _, r := range spec.Environment.Repos {
		dir := ws.RepoDirs[r.Name]
		if dir == "" {
			dir = path.Join(ContainerWorkspaceRoot, r.Name)
		}
		qdir, qurl := ShQuote(dir), ShQuote(r.URL)
		writeCloneAndSparse(&b, r, qdir, qurl)
		if !r.Write && r.Branch != "" {
			refspec := ShQuote("+refs/heads/" + r.Branch + ":refs/remotes/origin/" + r.Branch)
			fmt.Fprintf(&b, "git -C %s fetch --quiet --depth 1 origin %s\n", qdir, refspec)
		} else if r.Write {
			fmt.Fprintf(&b, "git -C %s fetch --quiet --prune origin\n", qdir)
		} else {
			fmt.Fprintf(&b, "git -C %s fetch --quiet --depth 1 --prune origin\n", qdir)
		}
		fmt.Fprintf(&b, "_base=%s\n", repoBaseExpr(r, qdir))
		fmt.Fprintf(&b, "git -C %s checkout --quiet --detach \"refs/remotes/origin/$_base\"\n", qdir)
	}
	if p := SetupScriptPath(spec.DefinitionDir, spec); p != "" {
		fmt.Fprintf(&b, "%s\n", SetupScript(ContainerWorkspaceRoot, p))
	}
	return b.String()
}

// ContainerHygieneScript checks no .factory entry exists in any repo, read-only repos were not
// modified, and (when detach is true) the writable repo was not modified either.
func ContainerHygieneScript(ws runtimekit.Workspace, detach bool) string {
	var b strings.Builder
	b.WriteString("set -eu\n")
	names := make([]string, 0, len(ws.RepoDirs))
	for n := range ws.RepoDirs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		qdir := ShQuote(ws.RepoDirs[n])
		fmt.Fprintf(&b, "if find %s -maxdepth 3 -name .factory -print -quit | grep -q .; then echo %s >&2; exit 1; fi\n", qdir, ShQuote("repo "+n+" contains .factory"))
		if ws.ReadOnlySet[n] {
			fmt.Fprintf(&b, "if [ -n \"$(git -C %s status --porcelain)\" ]; then echo %s >&2; exit 1; fi\n", qdir, ShQuote("read-only repo "+n+" was modified"))
			if ws.ConfigDir != "" {
				qsha := ShQuote(filepath.Join(ws.ConfigDir, ".pre_ro_"+n))
				fmt.Fprintf(&b, "if [ -f %s ] && [ \"$(cat %s)\" != \"$(git -C %s rev-parse HEAD)\" ]; then echo %s >&2; exit 1; fi\n", qsha, qsha, qdir, ShQuote("read-only repo "+n+" moved HEAD"))
			}
		} else if detach {
			fmt.Fprintf(&b, "if [ -n \"$(git -C %s status --porcelain)\" ]; then echo %s >&2; exit 1; fi\n", qdir, ShQuote("read-only run modified repo "+n))
			if ws.ConfigDir != "" {
				qsha := ShQuote(filepath.Join(ws.ConfigDir, ".pre_write_head_"+n))
				fmt.Fprintf(&b, "if [ -f %s ] && [ \"$(cat %s)\" != \"$(git -C %s rev-parse HEAD)\" ]; then echo %s >&2; exit 1; fi\n", qsha, qsha, qdir, ShQuote("read-only run moved HEAD in "+n))
			}
		}
	}
	return b.String()
}

func writableRepoDir(ws runtimekit.Workspace, name string) string {
	if dir := ws.RepoDirs[name]; dir != "" {
		return dir
	}
	return ws.WorkDir
}

// ContainerHeadSHAScript prints HEAD of the single writable repo (or ws.WorkDir), or sorted
// "<repo>=<sha>" lines when the workspace has multiple writable repos.
func ContainerHeadSHAScript(ws runtimekit.Workspace) string {
	wrs := ws.WritableRepos()
	if len(wrs) <= 1 {
		dir := ws.WorkDir
		if len(wrs) == 1 {
			dir = writableRepoDir(ws, wrs[0])
		}
		if dir == "" {
			return ""
		}
		return fmt.Sprintf("git -C %s rev-parse --verify --quiet HEAD || true\n", ShQuote(dir))
	}
	names := slices.Clone(wrs)
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		dir := writableRepoDir(ws, n)
		fmt.Fprintf(&b, "printf '%%s=%%s\\n' %s \"$(git -C %s rev-parse --verify --quiet HEAD || true)\"\n", ShQuote(n), ShQuote(dir))
	}
	return b.String()
}

// ContainerHasUnpushedScript prints the count of commits on HEAD not yet on any remote ref across
// all writable repos in the workspace.
func ContainerHasUnpushedScript(ws runtimekit.Workspace) string {
	wrs := ws.WritableRepos()
	if len(wrs) <= 1 {
		dir := ws.WorkDir
		if len(wrs) == 1 {
			dir = writableRepoDir(ws, wrs[0])
		}
		return fmt.Sprintf("set -eu\ngit -C %s rev-list --count HEAD --not --remotes\n", ShQuote(dir))
	}
	var b strings.Builder
	b.WriteString("set -eu\n_total=0\n")
	for _, n := range wrs {
		qdir := ShQuote(writableRepoDir(ws, n))
		fmt.Fprintf(&b, "_n=\"$(git -C %s rev-list --count HEAD --not --remotes)\"\n_total=$((_total + _n))\n", qdir)
	}
	b.WriteString("printf '%s\\n' \"$_total\"\n")
	return b.String()
}

// ContainerAheadOfBaseScript prints the count of commits on HEAD of repo that its base branch lacks.
func ContainerAheadOfBaseScript(ws runtimekit.Workspace, repo core.RepoSpec) string {
	qdir := ShQuote(writableRepoDir(ws, repo.Name))
	return fmt.Sprintf("set -eu\n_base=%s\ngit -C %s rev-list --count HEAD --not \"refs/remotes/origin/$_base\"\n", repoBaseExpr(repo, qdir), qdir)
}

// ContainerPushScript pushes HEAD of writable repos to origin/<branch> inside the container and
// prints the pushed SHA. When multiple repos are writable, only repos with unpushed commits are pushed.
func ContainerPushScript(ws runtimekit.Workspace, branch string) string {
	var b strings.Builder
	b.WriteString(askPassPrelude)
	qbr := ShQuote(branch)
	wrs := ws.WritableRepos()
	if len(wrs) <= 1 {
		dir := ws.WorkDir
		if len(wrs) == 1 {
			dir = writableRepoDir(ws, wrs[0])
		}
		qdir := ShQuote(dir)
		fmt.Fprintf(&b, "git -C %s push origin HEAD:refs/heads/%s\n", qdir, qbr)
		fmt.Fprintf(&b, "git -C %s rev-parse HEAD\n", qdir)
		return b.String()
	}
	for _, n := range wrs {
		qdir := ShQuote(writableRepoDir(ws, n))
		fmt.Fprintf(&b, "if [ \"$(git -C %s rev-list --count HEAD --not --remotes)\" != \"0\" ]; then\n", qdir)
		fmt.Fprintf(&b, "  git -C %s push origin HEAD:refs/heads/%s\n", qdir, qbr)
		fmt.Fprintf(&b, "  git -C %s rev-parse HEAD\n", qdir)
		b.WriteString("fi\n")
	}
	return b.String()
}

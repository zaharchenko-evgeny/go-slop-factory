// Package workspacekit prepares multi-repo run workspaces from shared bare mirrors:
// one writable worktree plus read-only siblings, side by side under one root.
package workspacekit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

const markerFile = ".workspace.json" // lives in RootDir, outside every repo dir

// Manager creates and removes run workspaces.
type Manager struct {
	state        *statekit.StateDir
	worktreeRoot string
}

// New returns a Manager; an empty worktreeRoot falls back to <state>/worktrees.
func New(stateDir *statekit.StateDir, worktreeRoot string) *Manager {
	return &Manager{state: stateDir, worktreeRoot: stateDir.WorktreeRoot(worktreeRoot)}
}

// FactoryRoot is the directory holding every run workspace of one factory.
func (m *Manager) FactoryRoot(factory string) string {
	return filepath.Join(m.worktreeRoot, factory)
}

// RunRoot is the workspace root directory of one run.
func (m *Manager) RunRoot(factory string, runID core.RunID) string {
	return filepath.Join(m.FactoryRoot(factory), string(runID))
}

func canonicalPath(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	// Walk ancestors until an existing prefix resolves symlinks, then re-join the tail.
	var tail []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(append([]string{r}, tail...)...)
		}
	}
}

// lockMirror takes an exclusive flock on <mirror>.lock and returns its release. flock binds to the
// open file description, so a fresh open per call excludes other goroutines and other processes alike.
func lockMirror(ctx context.Context, mirror string) (func(), error) {
	path := canonicalPath(mirror) + ".lock"
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open mirror lock %s: %w", path, err)
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, fmt.Errorf("lock mirror %s: %w", path, err)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, fmt.Errorf("lock mirror %s: %w", path, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func mirrorName(url string) string {
	sum := sha256.Sum256([]byte(url))
	base := filepath.Base(strings.TrimSuffix(strings.TrimRight(url, "/"), ".git"))
	return vcs.Slugify(base, 40) + "-" + hex.EncodeToString(sum[:])[:8]
}

// ensureMirror clones url once as a bare mirror and refreshes refs/remotes/origin/* on reuse.
// Local branches in the mirror (refs/heads) belong to run worktrees and are never fetched into.
func (m *Manager) ensureMirror(ctx context.Context, url string) (string, error) {
	dir := filepath.Join(m.state.MirrorsDir(), mirrorName(url)+".git")
	if err := os.MkdirAll(m.state.MirrorsDir(), 0o755); err != nil {
		return "", err
	}
	unlock, err := lockMirror(ctx, dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		_ = os.RemoveAll(dir)
		if _, err := git(ctx, "", "clone", "--bare", url, dir); err != nil {
			_ = os.RemoveAll(dir)
			return "", err
		}
	}
	if _, err := git(ctx, dir, "fetch", "--prune", "origin", "+refs/heads/*:refs/remotes/origin/*"); err != nil {
		return "", err
	}
	return dir, nil
}

func hasRef(ctx context.Context, dir, ref string) bool {
	_, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	return err == nil
}

// defaultBranch is repo.Branch, else the branch the mirror HEAD points at.
func defaultBranch(ctx context.Context, mirror string, repo core.RepoSpec) (string, error) {
	if repo.Branch != "" {
		return repo.Branch, nil
	}
	b, err := git(ctx, mirror, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return "", fmt.Errorf("repo %s: no default branch: %w", repo.Name, err)
	}
	return b, nil
}

type marker struct {
	Meta map[string]string `json:"meta"`
}

// Prepare builds (or returns the existing) workspace for spec.RunID.
func (m *Manager) Prepare(ctx context.Context, spec runtimekit.WorkspaceSpec) (ws runtimekit.Workspace, err error) {
	if m == nil || m.state == nil {
		return ws, errors.New("workspace manager is nil")
	}
	if spec.FactoryName == "" || spec.RunID == "" {
		return ws, errors.New("workspace spec needs factory name and run id")
	}
	root := m.RunRoot(spec.FactoryName, spec.RunID)
	ws = runtimekit.Workspace{
		RunID: spec.RunID, RootDir: root,
		RepoDirs: map[string]string{}, ReadOnlySet: map[string]bool{}, Meta: map[string]string{},
		OutDir: spec.OutDir, SkillsDir: spec.SkillsDir, ConfigDir: spec.ConfigDir,
	}
	seen := map[string]bool{}
	for _, r := range spec.Environment.Repos {
		if r.Name == "" || r.URL == "" || strings.ContainsAny(r.Name, `/\`) || r.Name == "." || r.Name == ".." || r.Name == ".git" {
			return ws, fmt.Errorf("invalid repo spec %+v", r)
		}
		if seen[r.Name] {
			return ws, fmt.Errorf("duplicate repo name %q", r.Name)
		}
		seen[r.Name] = true
	}
	writes := 0
	for _, r := range spec.Environment.Repos {
		if r.Write {
			writes++
		}
	}
	if writes > 0 && spec.Branch == "" {
		return ws, errors.New("a writable repo requires spec.Branch")
	}

	// Re-prepare: reuse the recorded workspace.
	if b, rerr := os.ReadFile(filepath.Join(root, markerFile)); rerr == nil {
		var mk marker
		if json.Unmarshal(b, &mk) == nil && mk.Meta != nil {
			ws.Meta = mk.Meta
			if m.fill(&ws, spec) == nil {
				return ws, nil
			}
		}
	}
	if spec.Restore {
		return ws, fmt.Errorf("original workspace unavailable for run %s", spec.RunID)
	}
	// Leftover from a crashed Prepare: start clean.
	if _, serr := os.Stat(root); serr == nil {
		_ = m.Teardown(ctx, ws)
	}
	defer func() {
		if err != nil {
			_ = m.Teardown(context.WithoutCancel(ctx), ws)
		}
	}()
	if err = os.MkdirAll(root, 0o755); err != nil {
		return ws, err
	}
	for _, r := range spec.Environment.Repos {
		mirror, merr := m.ensureMirror(ctx, r.URL)
		if merr != nil {
			return ws, merr
		}
		// Serialize worktree creation against the same bare mirror to avoid git config/packed-refs lock races.
		unlock, merr := lockMirror(ctx, mirror)
		if merr != nil {
			return ws, merr
		}
		base, merr := defaultBranch(ctx, mirror, r)
		if merr != nil {
			unlock()
			return ws, merr
		}
		baseRef := "refs/remotes/origin/" + base
		if !hasRef(ctx, mirror, baseRef) {
			unlock()
			return ws, fmt.Errorf("repo %s: branch %q not found on origin", r.Name, base)
		}
		dir := filepath.Join(root, r.Name)
		if r.Write {
			start := baseRef
			if remote := "refs/remotes/origin/" + spec.Branch; spec.Branch != "" && hasRef(ctx, mirror, remote) {
				start = remote
			}
			if spec.Detach {
				_, err = git(ctx, mirror, "worktree", "add", "--detach", dir, start)
			} else {
				// -B resets a stale local branch left by an earlier run to the chosen start point.
				_, err = git(ctx, mirror, "worktree", "add", "-B", spec.Branch, dir, start)
			}
		} else {
			_, err = git(ctx, mirror, "worktree", "add", "--detach", dir, baseRef)
		}
		unlock()
		if err != nil {
			return ws, err
		}
		if !r.Write {
			head, herr := git(ctx, dir, "rev-parse", "HEAD")
			if herr != nil {
				err = herr
				return ws, err
			}
			ws.Meta["ro_head:"+r.Name] = head
		}
	}
	if err = m.fill(&ws, spec); err != nil {
		return ws, err
	}
	if spec.OutDir != "" {
		if err = os.MkdirAll(spec.OutDir, 0o755); err != nil {
			return ws, err
		}
	}
	b, _ := json.Marshal(marker{Meta: ws.Meta})
	if err = os.WriteFile(filepath.Join(root, markerFile), b, 0o644); err != nil {
		return ws, err
	}
	return ws, nil
}

// fill derives paths and the work dir from spec; it fails if a repo dir is missing.
func (m *Manager) fill(ws *runtimekit.Workspace, spec runtimekit.WorkspaceSpec) error {
	ws.WriteRepo = ""
	ws.WriteRepos = nil
	ws.WorkDir = ""
	for _, r := range spec.Environment.Repos {
		dir := filepath.Join(ws.RootDir, r.Name)
		if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
			return fmt.Errorf("repo %s missing in workspace: %w", r.Name, err)
		}
		ws.RepoDirs[r.Name] = dir
		if r.Write {
			ws.WriteRepos = append(ws.WriteRepos, r.Name)
		} else {
			ws.ReadOnlySet[r.Name] = true
		}
	}
	switch len(ws.WriteRepos) {
	case 0:
		ws.WorkDir = ws.RootDir
		if len(spec.Environment.Repos) > 0 {
			ws.WorkDir = ws.RepoDirs[spec.Environment.Repos[0].Name]
		}
	case 1:
		ws.WriteRepo = ws.WriteRepos[0]
		ws.WorkDir = ws.RepoDirs[ws.WriteRepo]
	default:
		ws.WriteRepo = ws.WriteRepos[0]
		ws.WorkDir = ws.RootDir
	}
	return nil
}

// VerifyHygiene fails on a .factory entry in any repo, or on a modified/moved read-only repo.
func (m *Manager) VerifyHygiene(ctx context.Context, ws runtimekit.Workspace) error {
	var problems []string
	for name, dir := range ws.RepoDirs {
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.Name() == ".git" {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil // worktree gitfile
			}
			if d.Name() == ".factory" {
				problems = append(problems, fmt.Sprintf("%s: found %s", name, p))
				if d.IsDir() {
					return filepath.SkipDir
				}
			}
			return nil
		})
		if !ws.ReadOnlySet[name] {
			continue
		}
		st, err := git(ctx, dir, "status", "--porcelain")
		if err != nil {
			return err
		}
		if st != "" {
			problems = append(problems, fmt.Sprintf("%s: read-only repo has uncommitted changes:\n%s", name, st))
		}
		want := ws.Meta["ro_head:"+name]
		head, err := git(ctx, dir, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		if want == "" {
			problems = append(problems, fmt.Sprintf("%s: no recorded base sha", name))
		} else if head != want {
			problems = append(problems, fmt.Sprintf("%s: HEAD moved from %s to %s", name, want, head))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("workspace hygiene violated:\n%s", strings.Join(problems, "\n"))
	}
	return nil
}

// Teardown detaches every worktree from its mirror and deletes ws.RootDir.
func (m *Manager) Teardown(ctx context.Context, ws runtimekit.Workspace) error {
	if m == nil || ws.RootDir == "" {
		return nil
	}
	entries, err := os.ReadDir(ws.RootDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read workspace %s: %w", ws.RootDir, err)
	}
	for _, e := range entries {
		dir := filepath.Join(ws.RootDir, e.Name())
		if !e.IsDir() {
			continue
		}
		common, err := git(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			continue // not a worktree; RemoveAll below handles it
		}
		unlock, err := lockMirror(ctx, common)
		if err != nil {
			return err
		}
		_, _ = git(ctx, common, "worktree", "remove", "--force", dir)
		_, _ = git(ctx, common, "worktree", "prune")
		unlock()
	}
	if err := os.RemoveAll(ws.RootDir); err != nil {
		return fmt.Errorf("remove workspace %s: %w", ws.RootDir, err)
	}
	// Drop the now-empty <factory> dir if nobody else uses it.
	_ = os.Remove(filepath.Dir(ws.RootDir))
	return nil
}
